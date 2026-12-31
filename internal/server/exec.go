package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/pipzic/offlap/internal/wire"
)

// ending is why a run stops before its command does.
type ending struct {
	outcome string
	text    string
}

func (e *ending) Error() string { return e.text }

const (
	grace   = 10 * time.Second
	minDisk = 200 << 20
	maxLog  = 1 << 30

	guestTime = 5 * time.Minute // for a person to come into a shell
)

// job is one command of a run: the preparation or the command itself.
type job struct {
	argv    []string
	env     []string
	dir     string
	log     string // file that takes the output
	unit    string // name of the scope
	memory  int64  // 0: something else limits it
	cpus    float64
	time    time.Duration
	silence time.Duration
	kill    func(grace time.Duration) // stops what is not a child, like a container
	report  func(memory, files int64) // called about twice a second
	beside  bool                      // a service, not a part of the command
	began   func() bool               // tells whether the command itself came to run
	guest   bool                      // the command waits for a person with a terminal
	stdin   []byte
	build   bool // Podman makes an image and has to clean up when a step is ended
}

// launch is what the helper needs to become the command. The arguments go through a file because
// systemd-run would look for variables in its own.
type launch struct {
	Argv []string `json:"argv"`
	Dir  string   `json:"dir"`
	Stay bool     `json:"stay,omitempty"` // the helper stays above the command and takes in what it loses
	Mark string   `json:"mark"`           // file that tells that the command is about to start
	Each bool     `json:"each,omitempty"` // without memory the system stops one process, not all
}

func fail(code int, format string, a ...any) {
	fmt.Fprintf(os.Stderr, "offlap: "+format+"\n", a...)
	os.Exit(code)
}

// Exec turns the helper into the command from the file.
func Exec(path string) {
	var l launch
	if err := readJSON(path, &l); err != nil {
		fail(125, "%v", err)
	}
	if l.Each {
		nest(l.Argv)
	} else {
		killTogether()
	}
	killFirst()
	if err := os.Chdir(l.Dir); err != nil {
		fail(125, "%v", err)
	}
	os.WriteFile(l.Mark, nil, 0o600)
	os.Setenv("PWD", l.Dir)
	if l.Stay {
		adopt()
		c := exec.Command(program(l.Argv[0]), l.Argv[1:]...)
		c.Stdout, c.Stderr = os.Stdout, os.Stderr
		c.Run()
		os.Exit(max(c.ProcessState.ExitCode(), 0))
	}
	Become(l.Argv)
}

// Unwrap works inside a container: it takes the secret variables from stdin and becomes the
// command. Podman writes the settings of a container to the disk, and this way they are not there.
func Unwrap(argv []string) {
	var secrets map[string]string
	if err := json.NewDecoder(os.Stdin).Decode(&secrets); err != nil {
		fail(125, "secret variables: %v", err)
	}
	for k, v := range secrets {
		os.Setenv(k, v)
	}
	null, err := os.Open(os.DevNull)
	if err == nil {
		err = unix.Dup2(int(null.Fd()), 0)
	}
	if err != nil {
		fail(125, "%v", err)
	}
	Become(argv)
}

func program(name string) string {
	bin, err := exec.LookPath(name)
	if err != nil && !errors.Is(err, exec.ErrDot) {
		if errors.Is(err, os.ErrPermission) {
			fail(126, "%s: the file is not executable", name)
		}
		fail(127, "%s: there is no such command", name)
	}
	return bin
}

// Become turns this process into the command.
func Become(argv []string) {
	bin := program(argv[0])
	err := syscall.Exec(bin, argv, os.Environ())
	if errors.Is(err, syscall.ENOEXEC) { // a script without its first line
		err = syscall.Exec("/bin/sh", append([]string{"sh", bin}, argv[1:]...), os.Environ())
	}
	fail(126, "%s: %v", argv[0], err)
}

// do runs the job to its end. An *ending is an error of the job itself: over a limit or stopped;
// other errors are failures of offlap.
func (s *supervisor) do(ctx context.Context, j job) (code int, err error) {
	self, err := os.Executable()
	if err != nil {
		return 0, err
	}
	unit := strings.TrimSuffix(j.unit, ".scope")
	file, mark := s.home.run(s.id, "launch-"+unit+".json"), s.home.run(s.id, "began-"+unit)
	os.Remove(mark)
	if err := writeJSON(file, launch{j.argv, j.dir, j.beside, mark, j.build}); err != nil {
		return 0, err
	}
	log, err := os.OpenFile(j.log, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return 0, err
	}
	defer log.Close()

	argv := []string{self, "exec", file}
	var sc *scope
	if s.scoped && j.memory > 0 {
		sc = newScope(j.unit)
		argv = sc.wrap(argv, j.memory, j.cpus, j.build)
	}
	c := exec.Command(argv[0], argv[1:]...)
	c.Env, c.Dir, c.Stdout, c.Stderr = userEnv(j.env), "/", log, log
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if j.stdin != nil {
		c.Stdin = bytes.NewReader(j.stdin)
	}
	if err := c.Start(); err != nil {
		return 0, err
	}
	began, done := time.Now(), make(chan error, 1)
	go func() { done <- c.Wait() }()
	s.home.writeRoot(s.id, unit, c.Process.Pid)
	t := &tree{root: c.Process.Pid, apart: &s.apart, seen: map[int]string{}}
	if j.beside {
		s.apart.add(c.Process.Pid)
		t.apart = nil
	}

	over := s.watch(ctx, j, c.Process.Pid, sc, t, began, done)
	if over != nil {
		wait := grace
		if over.outcome == wire.OutOfMemory || over.outcome == wire.OutOfDisk {
			wait = 0
		}
		if over.outcome == wire.OutOfMemory && sc != nil && !j.build {
			sc.end() // the system is at it already; Podman has to find all of it ended
		}
		t.settle()
		if j.kill != nil {
			j.kill(wait)
		}
		if j.build {
			endBuild(t)
		}
		t.end(wait)
	}
	// Nothing the command left behind goes on without it.
	if sc != nil {
		if over == nil && sc.killed() {
			over = memoryEnding(j.memory, sc)
		}
		sc.end()
	}
	if !j.beside {
		t.join(marked(s.id))
	}
	t.end(2 * time.Second)
	if over != nil {
		<-done
	}
	t.settle()
	code = c.ProcessState.ExitCode()
	if ws, ok := c.ProcessState.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		code = 128 + int(ws.Signal())
	}
	if sc != nil && over == nil && code != 0 && sc.last() {
		over = memoryEnding(j.memory, sc)
	}
	if over != nil {
		return code, over
	}
	if _, err := os.Stat(mark); code != 0 && err != nil || code == 125 && j.began != nil && !j.began() {
		why := lastWords(j.log)
		if strings.Contains(why, "NoCgroups") {
			why += "\nPodman works with runc here, offlap needs crun; bring it with: offlap setup"
		}
		return code, fmt.Errorf("the command did not start: %s", why)
	}
	return code, nil
}

// lastWords are the last lines of an output, for the message about a failure.
func lastWords(log string) string {
	f, err := os.Open(log)
	if err != nil {
		return ""
	}
	defer f.Close()
	f.Seek(tail(f, 10), io.SeekStart)
	data, _ := io.ReadAll(io.LimitReader(f, 4000))
	return strings.TrimSpace(string(data))
}

// memoryEnding tells whose memory ended: the run came to its limit, or the server had none left before.
func memoryEnding(limit int64, sc *scope) *ending {
	text := "the run used more than its limit of %s of memory; give it more with --memory or `memory` in offlap.toml"
	if sc.short() {
		text = "the server had no memory left, the run was still below its limit of %s; run less there at once"
	}
	return &ending{wire.OutOfMemory, fmt.Sprintf(text, size(limit))}
}

// watch returns when the command ended (nil) or has to be stopped.
func (s *supervisor) watch(ctx context.Context, j job, pid int, sc *scope, t *tree, began time.Time, done chan error) *ending {
	tick := time.NewTicker(250 * time.Millisecond)
	defer tick.Stop()
	for n := 0; ; n++ {
		select {
		case err := <-done:
			done <- err
			return nil
		case <-ctx.Done():
			var e *ending
			if errors.As(context.Cause(ctx), &e) {
				return e
			}
			return &ending{wire.Stopped, "the run was stopped"}
		case <-tick.C:
		}
		if sc != nil {
			sc.look(pid)
			if sc.killed() {
				return memoryEnding(j.memory, sc)
			}
		}
		if n%2 == 0 {
			continue
		}
		var used, inMemory int64
		if sc != nil {
			used, inMemory = sc.memory()
			t.reap(processes())
		} else {
			_, used = t.list()
			if j.memory > 0 && used > j.memory {
				return memoryEnding(j.memory, sc)
			}
		}
		if j.report != nil {
			j.report(used, inMemory)
		}
		if j.guest && time.Since(began) > guestTime {
			if _, err := os.Stat(s.home.run(s.id, "attached")); err != nil {
				return &ending{wire.Stopped, fmt.Sprintf("nobody came into the shell for %s", guestTime)}
			}
		}
		if j.time > 0 && time.Since(began) > j.time {
			return &ending{wire.OutOfTime, fmt.Sprintf("the run did not end in %s", j.time)}
		}
		st, err := os.Stat(j.log)
		if err != nil {
			continue
		}
		last := began
		if st.Size() > 0 && st.ModTime().After(began) {
			last = st.ModTime()
		}
		if j.silence > 0 && time.Since(last) > j.silence {
			return &ending{wire.Silent, fmt.Sprintf("the run printed nothing for %s", j.silence)}
		}
		if st.Size() > maxLog {
			return &ending{wire.OutOfDisk, fmt.Sprintf("the output of the run is over %s", size(maxLog))}
		}
		if free := freeDisk(string(s.home)); free < minDisk {
			return &ending{wire.OutOfDisk, fmt.Sprintf("only %s of disk is left on the server", size(free))}
		}
	}
}

func freeDisk(dir string) int64 {
	var st unix.Statfs_t
	if unix.Statfs(dir, &st) != nil {
		return 1 << 62
	}
	return int64(st.Bavail) * int64(st.Bsize)
}

// loginEnv is the environment of a login shell: SSH gives a shorter PATH, without tools of the user.
func loginEnv() []string {
	shell := os.Getenv("SHELL")
	if shell == "" {
		shell = "/bin/sh"
	}
	self, err := os.Executable()
	if err != nil {
		return os.Environ()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	c := exec.CommandContext(ctx, shell, "-l", "-c", `"$OFFLAP_SELF" env`)
	c.Env = append(os.Environ(), "OFFLAP_SELF="+self)
	c.WaitDelay = time.Second
	out, _ := c.Output()
	env := os.Environ()
	if _, after, ok := strings.Cut(string(out), envMark); ok {
		var got []string
		if json.NewDecoder(strings.NewReader(after)).Decode(&got) == nil {
			env = got
		}
	}
	var clean []string
	for _, kv := range env {
		name, _, _ := strings.Cut(kv, "=")
		if !strings.HasPrefix(name, "SSH_") && !strings.HasPrefix(name, "OFFLAP_") && name != "_" && name != "SHLVL" && name != "OLDPWD" {
			clean = append(clean, kv)
		}
	}
	return morePath(clean)
}

const envMark = "\x01offlap-env\x01"

// PrintEnv is the other half of loginEnv.
func PrintEnv() {
	data, _ := json.Marshal(os.Environ())
	fmt.Print(envMark + string(data))
}

// morePath adds the usual places of tools that a login shell may not know.
func morePath(env []string) []string {
	path, at := "/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin", -1
	for i, kv := range env {
		if v, ok := strings.CutPrefix(kv, "PATH="); ok {
			path, at = v, i
		}
	}
	have := ":" + path + ":"
	home, _ := os.UserHomeDir()
	for _, dir := range []string{home + "/.local/bin", home + "/.cargo/bin", home + "/go/bin", "/opt/homebrew/bin",
		"/usr/local/bin", "/usr/local/go/bin", "/opt/podman/bin"} {
		if !strings.Contains(have, ":"+dir+":") && isDir(dir) {
			path += ":" + dir
		}
	}
	if at < 0 {
		return append(env, "PATH="+path)
	}
	env[at] = "PATH=" + path
	return env
}

func isDir(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}

// getenv reads a variable from a list.
func getenv(env []string, name string) string {
	for i := len(env) - 1; i >= 0; i-- {
		if v, ok := strings.CutPrefix(env[i], name+"="); ok {
			return v
		}
	}
	return ""
}
