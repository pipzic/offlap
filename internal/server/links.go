package server

import (
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pipzic/offlap/internal/files"
	"github.com/pipzic/offlap/internal/wire"
)

// A tunnel leads from the server to an address the laptop can reach. The supervisor listens on a
// port of its own; the helper that talks with the laptop keeps a few connections waiting at a
// socket of the supervisor and passes them on. While the laptop is away new connections wait.
type tunnels struct {
	dir     string // of the socket
	socket  net.Listener
	ports   []int
	listens []net.Listener
	waiting chan net.Conn
	away    sync.Once
}

const awayTime = time.Minute

func (s *supervisor) openTunnels() error {
	names := s.st.Spec.Tunnels
	if len(names) == 0 {
		return nil
	}
	t := &tunnels{waiting: make(chan net.Conn, 64)}
	s.tunnels = t
	var err error
	// The path of a socket may have about a hundred letters, the one of the run can be longer.
	if t.dir, err = os.MkdirTemp("/tmp", "offlap"); err != nil {
		return err
	}
	if t.socket, err = net.Listen("unix", filepath.Join(t.dir, "s")); err != nil {
		return err
	}
	if err := os.WriteFile(s.home.run(s.id, "tunnel"), []byte(filepath.Join(t.dir, "s")), 0o600); err != nil {
		return err
	}
	go func() {
		for {
			c, err := t.socket.Accept()
			if err != nil {
				return
			}
			t.waiting <- c
		}
	}()
	for i := range names {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return err
		}
		t.listens = append(t.listens, l)
		t.ports = append(t.ports, l.Addr().(*net.TCPAddr).Port)
		go func() {
			for {
				c, err := l.Accept()
				if err != nil {
					return
				}
				go s.passOn(t, byte(i), c)
			}
		}()
	}
	return nil
}

// passOn joins a connection of the command with the laptop.
func (s *supervisor) passOn(t *tunnels, which byte, c net.Conn) {
	defer c.Close()
	over := time.After(awayTime)
	for {
		select {
		case l := <-t.waiting:
			if _, err := l.Write([]byte{which}); err != nil {
				l.Close() // that laptop is gone
				continue
			}
			join(c, l)
			return
		case <-over:
			t.away.Do(func() {
				fmt.Fprintf(os.Stderr, "the laptop was away for %s, a connection to %s was refused\n", awayTime, s.st.Spec.Tunnels[which])
				s.gone.Store(true)
			})
			return
		}
	}
}

func (t *tunnels) close() {
	if t == nil {
		return
	}
	for _, l := range t.listens {
		l.Close()
	}
	if t.socket != nil {
		t.socket.Close()
	}
	for {
		select {
		case c := <-t.waiting:
			c.Close()
			continue
		default:
		}
		break
	}
	os.RemoveAll(t.dir)
}

type halfCloser interface {
	io.ReadWriteCloser
	CloseWrite() error
}

// join copies both ways until both sides are done.
func join(a, b net.Conn) {
	var wg sync.WaitGroup
	pass := func(to, from net.Conn) {
		io.Copy(to, from)
		if h, ok := to.(halfCloser); ok {
			h.CloseWrite()
		} else {
			to.Close()
		}
	}
	wg.Go(func() { pass(a, b) })
	wg.Go(func() { pass(b, a) })
	wg.Wait()
	a.Close()
	b.Close()
}

// tunnel keeps one connection of the laptop waiting for the command and then passes it on.
func (h Home) tunnel(st *wire.Stream, id string) {
	run, err := h.load(id)
	if err == nil && run.State == wire.Done {
		err = wire.Errorf(wire.KindNotFound, "the run is over")
	}
	if err != nil {
		st.Answer(nil, err)
		return
	}
	path, err := os.ReadFile(h.run(id, "tunnel"))
	if err != nil {
		st.Answer(false, nil) // the run has not come so far
		return
	}
	c, err := net.Dial("unix", string(path))
	if err != nil {
		st.Answer(false, nil)
		return
	}
	if st.Answer(true, nil) != nil {
		c.Close()
		return
	}
	st.Join(c)
}

// network joins a container with what the run needs outside of it. The addresses tell the command
// where the tunnels are.
func (p *podman) network() []string {
	t := p.tunnels
	if t == nil {
		return nil
	}
	host, args := "127.0.0.1", []string{"--network", "host"}
	switch {
	case runtime.GOOS == "darwin":
		host, args = "host.containers.internal", nil
	case hasProgram("pasta"):
		list := ""
		for _, port := range t.ports {
			list += fmt.Sprintf(",-T,%d", port)
		}
		args = []string{"--network", "pasta:" + list[1:]}
	case hasProgram("slirp4netns"):
		host, args = "10.0.2.2", []string{"--network", "slirp4netns:allow_host_loopback=true"}
	}
	for i, name := range p.st.Spec.Tunnels {
		p.places[name] = fmt.Sprintf("%s:%d", host, t.ports[i])
	}
	return args
}

// services starts what the tests need beside them, each in a container of its own, and waits until
// they answer.
func (p *podman) services(ctx context.Context, inside bool) error {
	for i := range p.st.Spec.Services {
		sv := &p.st.Spec.Services[i]
		if err := p.service(ctx, sv, inside); err != nil {
			return err
		}
	}
	return nil
}

func (p *podman) service(ctx context.Context, sv *wire.Service, inside bool) error {
	fail := func(format string, a ...any) error {
		return &ending{wire.PrepareFailed, fmt.Sprintf("service %s: ", sv.Name) + fmt.Sprintf(format, a...)}
	}
	if _, err := podmanOut("image", "exists", sv.Image); err != nil {
		if code, err := p.step(ctx, "pull", sv.Image); err != nil || code != 0 {
			return or2(err, fail("the image %s did not come", sv.Image))
		}
		p.home.usedImage(sv.Image, true)
	} else {
		p.home.usedImage(sv.Image, false)
	}
	name := p.name() + "-" + sv.Name
	args := []string{"podman", "--log-level=error", "run", "--rm", "--name", name, "--label", "offlap=" + p.supervisor.id,
		"--security-opt", "label=disable", "--pull", "never"}
	j := job{dir: "/", env: p.login, beside: true, unit: name + ".scope",
		log: p.home.run(p.supervisor.id, "service-"+sv.Name+".log")}
	if runtime.GOOS == "linux" {
		args, j.memory = append(args, "--cgroups=disabled"), sv.Memory
	} else {
		args = append(args, "--memory", fmt.Sprintf("%dm", sv.Memory>>20))
	}
	switch {
	case !inside:
		args = append(args, "-p", fmt.Sprintf("127.0.0.1::%d", sv.Port))
	case p.net == "":
		args = append(args, p.network()...)
		p.net = name
	default:
		args = append(args, "--network", "container:"+p.net)
	}
	for _, dir := range sv.Tmpfs {
		args = append(args, "--tmpfs", dir+":rw,exec")
	}
	for k, v := range sv.Env {
		args = append(args, "--env", k+"="+p.expand(v))
	}
	args = append(append(args, sv.Image), sv.Command...)

	j.argv, j.kill = args, func(time.Duration) { podmanOut("rm", "-f", "-t", "2", name) }
	life, stop := context.WithCancel(context.Background())
	ended := make(chan string, 1)
	go func() {
		code, err := p.do(life, j)
		switch {
		case err != nil:
			ended <- err.Error()
		default:
			ended <- fmt.Sprintf("it ended with code %d", code)
		}
		close(ended)
	}()
	p.stops = append(p.stops, func() {
		stop()
		for range ended {
		}
	})

	for until := time.Now().Add(2 * time.Minute); ; {
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case why := <-ended:
			return fail("%s\n%s", why, p.end(j.log))
		case <-time.After(200 * time.Millisecond):
		}
		if p.answers(name, sv) {
			break
		}
		if time.Now().After(until) {
			return fail("it is not ready after 2 minutes\n%s", p.end(j.log))
		}
	}
	p.places[sv.Name] = fmt.Sprintf("127.0.0.1:%d", sv.Port)
	if !inside {
		at, err := podmanOut("port", name, strconv.Itoa(sv.Port))
		if err != nil {
			return err
		}
		p.places[sv.Name] = strings.TrimSpace(strings.Split(at, "\n")[0])
	}
	return nil
}

// end is the last words of a service, for the message about its failure.
func (p *podman) end(log string) string {
	f, err := os.Open(log)
	if err != nil {
		return ""
	}
	defer f.Close()
	at := tail(f, 10)
	f.Seek(at, io.SeekStart)
	data, _ := io.ReadAll(io.LimitReader(f, 4000))
	return strings.TrimSpace(string(data))
}

// answers tells whether a service is ready: its own check passes, or someone listens on its port.
func (p *podman) answers(name string, sv *wire.Service) bool {
	if sv.Ready != "" {
		_, err := podmanOut("exec", name, "sh", "-c", sv.Ready)
		return err == nil
	}
	out, err := podmanOut("exec", name, "cat", "/proc/net/tcp", "/proc/net/tcp6")
	return listens(out, sv.Port) || err != nil && strings.Contains(err.Error(), "executable file")
}

func listens(table string, port int) bool {
	end := fmt.Sprintf(":%04X", port)
	for line := range strings.Lines(table) {
		if f := strings.Fields(line); len(f) > 3 && strings.HasSuffix(f[1], end) && f[3] == "0A" {
			return true
		}
	}
	return false
}

func or2(a, b error) error {
	if a != nil {
		return a
	}
	return b
}

func hasProgram(name string) bool {
	_, err := os.Stat("/usr/bin/" + name)
	return err == nil
}

var place = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_-]*)\}`)

// expand puts the addresses of services and tunnels and the places of data into a value: ${NAME}.
func (s *supervisor) expand(v string) string {
	return place.ReplaceAllStringFunc(v, func(m string) string {
		if p, ok := s.places[m[2:len(m)-1]]; ok {
			return p
		}
		return m
	})
}

// haveData tells whether data is in place. When a run changed it, it goes and has to be sent again.
func (h Home) haveData(manifest string) bool {
	m, err := h.blobs().Manifest(manifest)
	dir := h.data(manifest)
	if err != nil || !isDir(dir) {
		return false
	}
	if !m.Intact(dir) {
		files.Remove(dir)
		return false
	}
	now := time.Now()
	return h.blobs().Use(manifest) && os.Chtimes(dir, now, now) == nil
}

// layData puts what was sent into place.
func (h Home) layData(d wire.Data) error {
	return h.locked(func() error {
		if h.haveData(d.Manifest) {
			return nil
		}
		m, err := h.blobs().Manifest(d.Manifest)
		if err != nil || len(h.missing(m)) > 0 {
			return wire.Errorf(wire.KindBad, "the files of %s are not on the server", d.Name)
		}
		tmp := h.data(d.Manifest) + ".new"
		files.Remove(tmp)
		if err := h.blobs().Move(tmp, m); err != nil {
			return fmt.Errorf("data %s: %w", d.Name, err)
		}
		return os.Rename(tmp, h.data(d.Manifest))
	})
}

// placeData tells the command where its data is.
func (s *supervisor) placeData() {
	for _, d := range s.st.Spec.Data {
		s.places[d.Name] = filepath.Join(s.home.data(d.Manifest), d.File)
		if s.st.Spec.InPodman() {
			s.places[d.Name] = filepath.Join("/data", d.Name, d.File)
		}
	}
}

func (h Home) data(manifest string) string { return h.path("data", manifest) }
