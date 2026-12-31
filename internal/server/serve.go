package server

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/pipzic/offlap/internal/files"
	"github.com/pipzic/offlap/internal/wire"
)

type pipe struct {
	io.Reader
	io.Writer
}

func (pipe) Close() error {
	os.Stdin.Close()
	return os.Stdout.Close()
}

// Serve answers one offlap over stdin and stdout until it leaves.
func Serve(h Home) error {
	if err := os.MkdirAll(h.path("runs"), 0o700); err != nil {
		return err
	}
	h.touchSelf()
	fmt.Println(wire.Magic, runtime.GOOS)
	// Tells `awake` that somebody is here.
	if l, err := lock(h.path("serving.lock"), syscall.LOCK_SH); err == nil {
		defer l.Close()
	}
	s, err := wire.NewSession(pipe{os.Stdin, os.Stdout}, false)
	if err != nil {
		return err
	}
	for {
		st, err := s.Accept()
		if err != nil {
			return nil
		}
		go func() {
			defer st.Close()
			h.answer(st)
		}()
	}
}

// touchSelf marks this helper as used, so that the cleaning leaves it.
func (h Home) touchSelf() {
	if self, err := os.Executable(); err == nil {
		now := time.Now()
		os.Chtimes(self, now, now)
	}
}

func (h Home) answer(st *wire.Stream) {
	var r wire.Request
	if st.Recv(&r) != nil {
		return
	}
	bad := func(err error) { st.Answer(nil, wire.Errorf(wire.KindBad, "request %s: %v", r.Method, err)) }
	switch r.Method {
	case wire.Info:
		st.Answer(h.info(), nil)
	case wire.List:
		st.Answer(h.list(), nil)
	case wire.Doctor:
		var q wire.DoctorRequest
		if err := json.Unmarshal(r.Params, &q); err != nil {
			bad(err)
			return
		}
		st.Answer(h.doctor(q), nil)
	case wire.Have:
		var q wire.HaveRequest
		if err := json.Unmarshal(r.Params, &q); err != nil {
			bad(err)
			return
		}
		have := h.have
		if q.Data {
			have = h.haveData
		}
		st.Answer(wire.HaveReply{Have: have(q.Manifest)}, nil)
	case wire.Missing:
		var m files.Manifest
		if err := json.Unmarshal(r.Params, &m); err != nil {
			bad(err)
			return
		}
		st.Answer(h.missing(m), m.Check())
	case wire.Put:
		st.Answer(wire.Empty{}, h.put(st))
	case wire.Start:
		var q wire.StartRequest
		if err := json.Unmarshal(r.Params, &q); err != nil {
			bad(err)
			return
		}
		st.Answer(h.start(q))
	case wire.Show, wire.Stop, wire.Watch, wire.Tunnel:
		var q wire.RunRequest
		if err := json.Unmarshal(r.Params, &q); err != nil {
			bad(err)
			return
		}
		switch r.Method {
		case wire.Show:
			st.Answer(h.load(q.ID))
		case wire.Stop:
			st.Answer(h.stop(q.ID))
		case wire.Tunnel:
			h.tunnel(st, q.ID)
		default:
			h.watch(st, q.ID)
		}
	case wire.Logs:
		var q wire.LogsRequest
		if err := json.Unmarshal(r.Params, &q); err != nil {
			bad(err)
			return
		}
		h.logs(st, q)
	case wire.Get:
		var q wire.GetRequest
		if err := json.Unmarshal(r.Params, &q); err != nil {
			bad(err)
			return
		}
		h.get(st, q)
	case wire.Clean:
		var q wire.CleanRequest
		if err := json.Unmarshal(r.Params, &q); err != nil {
			bad(err)
			return
		}
		st.Answer(h.clean(q))
	default:
		bad(errors.New("unknown"))
	}
}

func (h Home) have(manifest string) bool {
	store := h.blobs()
	m, err := store.Manifest(manifest)
	if err != nil {
		return false
	}
	return store.Use(manifest, -1) && len(h.missing(m)) == 0
}

func (h Home) missing(m files.Manifest) []wire.Want {
	store, seen := h.blobs(), map[string]bool{}
	want := []wire.Want{}
	for _, f := range m {
		if f.Hash == "" || seen[f.Hash] {
			continue
		}
		seen[f.Hash] = true
		if !store.Use(f.Hash, f.Size) {
			want = append(want, wire.Want{Hash: f.Hash, Offset: store.Offset(f.Hash)})
		}
	}
	return want
}

func (h Home) put(st *wire.Stream) error {
	var first error
	for {
		var b wire.BlobHead
		if err := st.Recv(&b); err != nil {
			return err
		}
		if b.Hash == "" {
			return first
		}
		err := h.blobs().Put(b.Hash, b.Offset, b.Size, st)
		if errors.Is(err, wire.ErrLost) || errors.Is(err, io.ErrUnexpectedEOF) {
			return err
		}
		if errors.Is(err, files.ErrChanged) {
			err = wire.Errorf(wire.KindChanged, "a file changed while it was being sent")
		}
		if first == nil {
			first = err
		}
	}
}

// start hands the run to a supervisor. The same request again gives the run that is already there.
func (h Home) start(q wire.StartRequest) (*wire.Status, error) {
	spec := q.Spec
	if !goodID.MatchString(spec.ID) || !goodName.MatchString(spec.Project) {
		return nil, wire.Errorf(wire.KindBad, "bad name of the run or of the project")
	}
	if st, err := h.load(spec.ID); err == nil {
		return st, nil
	}
	if len(spec.Argv) == 0 && spec.Script == "" {
		return nil, wire.Errorf(wire.KindBad, "there is no command to run")
	}
	if err := fit(&spec); err != nil {
		return nil, err
	}
	h.bury()
	if spec.InPodman() && runtime.GOOS == "darwin" {
		return nil, wire.Errorf(wire.KindBad, "containers of a Mac run in the virtual machine of Podman")
	}
	if spec.InPodman() || len(spec.Services) > 0 {
		login()
		if _, err := exec.LookPath("podman"); err != nil {
			return nil, wire.Errorf(wire.KindBad, "Podman is not installed on this server; see: offlap setup")
		}
		if _, err := os.Stat(kvm); err == nil && !mayUse(kvm) &&
			(spec.InPodman() && wantsKVM(spec.Podman) || slices.ContainsFunc(spec.Services, func(s wire.Service) bool { return wantsKVM(s.Podman) })) {
			return nil, wire.Errorf(wire.KindBad, "the user of the runs may not use %s on this server; see: offlap setup", kvm)
		}
	}
	st := wire.Status{Spec: spec, State: wire.Queued, Created: time.Now()}
	err := h.locked(func() error {
		// From here on the files are safe: the cleaning looks at the runs there are.
		for _, d := range spec.Data {
			if err := h.layData(d, &spec); err != nil {
				return err
			}
		}
		if !h.have(spec.Manifest) {
			return wire.Errorf(wire.KindChanged, "the files of the project are not on the server any more")
		}
		if ahead, why := turn(h.active(), &st); q.NoWait && len(ahead) > 0 {
			return wire.Errorf(wire.KindBusy, "the server is busy with %s: %s", strings.Join(ahead, ", "), why)
		}
		if err := os.Mkdir(h.run(spec.ID), 0o700); err != nil {
			return err
		}
		return writeJSON(h.run(spec.ID, "status.json"), &st)
	})
	if errors.Is(err, os.ErrExist) {
		return h.load(spec.ID)
	}
	if err != nil {
		return nil, err
	}
	if err := h.supervise(spec.ID, q.Secrets); err != nil {
		os.RemoveAll(h.run(spec.ID))
		return nil, fmt.Errorf("the supervisor of the run did not start: %w", err)
	}
	return h.load(spec.ID)
}

func (h Home) supervise(id string, secrets map[string]string) error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	log, err := os.Create(h.run(id, "supervisor.log"))
	if err != nil {
		return err
	}
	defer log.Close()
	c := exec.Command(self, "supervise", id)
	c.Dir, c.Stderr = "/", log
	c.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	in, err := c.StdinPipe()
	if err != nil {
		return err
	}
	out, err := c.StdoutPipe()
	if err != nil {
		return err
	}
	if err := c.Start(); err != nil {
		return err
	}
	go c.Wait()
	if err := json.NewEncoder(in).Encode(secrets); err != nil {
		return err
	}
	in.Close()
	if line, _ := bufio.NewReader(out).ReadString('\n'); line != ready {
		text, _ := os.ReadFile(h.run(id, "supervisor.log"))
		return fmt.Errorf("%s", text)
	}
	return nil
}

func (h Home) stop(id string) (*wire.Status, error) {
	st, err := h.load(id)
	if err != nil {
		return nil, err
	}
	if st.State == wire.Done {
		h.bury()
		return st, nil
	}
	if err := os.WriteFile(h.run(id, "stop"), nil, 0o600); err != nil {
		return nil, err
	}
	for until := time.Now().Add(grace + 15*time.Second); time.Now().Before(until); time.Sleep(100 * time.Millisecond) {
		if st, err = h.load(id); err != nil || st.State == wire.Done {
			return st, err
		}
	}
	return st, nil
}

// watch sends the status each time it changes.
func (h Home) watch(st *wire.Stream, id string) {
	last := ""
	for {
		now, err := h.load(id)
		if err != nil {
			st.Answer(nil, err)
			return
		}
		data, _ := json.Marshal(now)
		if string(data) != last {
			last = string(data)
			if st.Answer(now, nil) != nil {
				return
			}
		}
		if now.State == wire.Done {
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
}

func (h Home) logs(out *wire.Stream, q wire.LogsRequest) {
	_, err := h.load(q.ID)
	var re *regexp.Regexp
	if err == nil && q.Grep != "" {
		if re, err = regexp.Compile(q.Grep); err != nil {
			err = wire.Errorf(wire.KindBad, "%v", err)
		}
	}
	name := "output.log"
	if q.Prepare {
		name = "prepare.log"
	}
	path := h.run(q.ID, name)
	if q.Tail > 0 && re == nil {
		q.Offset = 0
		if f, err := os.Open(path); err == nil {
			q.Offset = tail(f, q.Tail)
			f.Close()
		}
	}
	if out.Answer(wire.LogsReply{At: q.Offset}, err) != nil || err != nil {
		return
	}
	if re != nil {
		grep(out, path, re, q.Context, q.Tail)
	} else {
		h.stream(out, path, q)
	}
	out.Flush()
}

// stream sends a file from the offset and, when asked, what is added to it until the run is done.
func (h Home) stream(out *wire.Stream, path string, q wire.LogsRequest) {
	at := q.Offset
	for {
		// First the state, then the file: what is written before the end is not missed.
		st, err := h.load(q.ID)
		over := err != nil || st.State == wire.Done || !q.Follow || q.Prepare && st.State == wire.Running
		if f, err := os.Open(path); err == nil {
			f.Seek(at, io.SeekStart)
			n, err := io.Copy(out, f)
			f.Close()
			at += n
			if err != nil || n > 0 && out.Flush() != nil {
				return
			}
		}
		if over {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// tailLimit is how much the last lines may have; a program can print a gigabyte without an end of line.
const tailLimit = 4 << 20

// tail finds where the last n lines begin.
func tail(f *os.File, n int) int64 {
	end, err := f.Seek(0, io.SeekEnd)
	if err != nil {
		return 0
	}
	buf := make([]byte, 64<<10)
	for at, first := end, true; at > 0; {
		size := min(at, int64(len(buf)))
		at -= size
		f.ReadAt(buf[:size], at)
		for i := size - 1; i >= 0; i-- {
			if buf[i] == '\n' && !(first && at+i == end-1) {
				if n--; n == 0 {
					return at + i + 1
				}
			}
		}
		first = false
		if end-at >= tailLimit {
			return at
		}
	}
	return 0
}

// grep sends the matching lines with their numbers, like grep -n -C; last > 0 leaves only the last ones.
func grep(out io.Writer, path string, re *regexp.Regexp, around, last int) {
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer f.Close()
	type line struct {
		n    int
		hit  bool
		text string
	}
	shown := 0
	show := func(l line) {
		if around > 0 && shown > 0 && l.n > shown+1 {
			io.WriteString(out, "--\n")
		}
		shown = l.n
		mark := ":"
		if !l.hit {
			mark = "-"
		}
		fmt.Fprintf(out, "%d%s%s", l.n, mark, l.text)
	}
	var before, kept []line
	found := func(l line) {
		if last == 0 {
			show(l)
		} else if kept = append(kept, l); len(kept) > last {
			kept = kept[1:]
		}
	}
	after := 0
	r := bufio.NewReaderSize(f, 1<<20)
	for n := 1; ; n++ {
		text, err := readLine(r)
		if text != "" {
			l := line{n, re.MatchString(strings.TrimRight(text, "\r\n")), text}
			switch {
			case l.hit:
				for _, b := range before {
					found(b)
				}
				found(l)
				before, after = nil, around
			case after > 0:
				found(l)
				after--
			case around > 0:
				if before = append(before, l); len(before) > around {
					before = before[1:]
				}
			}
		}
		if err != nil {
			break
		}
	}
	for _, l := range kept {
		show(l)
	}
}

// readLine reads a line with its end, which the last one may not have yet. Of a line without
// measure only the start is kept.
func readLine(r *bufio.Reader) (text string, err error) {
	for {
		part, err := r.ReadSlice('\n')
		if len(text) < r.Size() {
			text += string(part)
		}
		if err == bufio.ErrBufferFull {
			continue
		}
		if text != "" && !strings.HasSuffix(text, "\n") {
			text += "\n"
		}
		return text, err
	}
}

// get sends one file of the results.
func (h Home) get(out *wire.Stream, q wire.GetRequest) {
	f, err := func() (*os.File, error) {
		st, err := h.load(q.ID)
		if err != nil {
			return nil, err
		}
		for _, r := range st.Results {
			if r.Path == q.Path && r.Hash != "" {
				return os.Open(h.run(q.ID, "results", r.Path))
			}
		}
		return nil, wire.Errorf(wire.KindNotFound, "the run has no result %s", q.Path)
	}()
	if out.Answer(wire.Empty{}, err) != nil || err != nil {
		return
	}
	defer f.Close()
	f.Seek(q.Offset, io.SeekStart)
	io.Copy(out, f)
	out.Flush()
}
