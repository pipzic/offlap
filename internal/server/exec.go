package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	report  func(memory int64)        // called about twice a second
	beside  bool                      // a service, not a part of the command
}

// launch is what the helper needs to become the command. The arguments go through a file because
// systemd-run would look for variables in its own.
type launch struct {
	Argv []string `json:"argv"`
	Dir  string   `json:"dir"`
	Stay bool     `json:"stay,omitempty"` // the helper stays above the command and takes in what it loses
}

// Exec turns the helper into the command from the file.
func Exec(path string) {
	fail := func(code int, format string, a ...any) {
		fmt.Fprintf(os.Stderr, "offlap: "+format+"\n", a...)
		os.Exit(code)
	}
	var l launch
	if err := readJSON(path, &l); err != nil {
		fail(125, "%v", err)
	}
	killTogether()
	if err := os.Chdir(l.Dir); err != nil {
		fail(125, "%v", err)
	}
	os.Setenv("PWD", l.Dir)
	bin, err := exec.LookPath(l.Argv[0])
	if err != nil && !errors.Is(err, exec.ErrDot) {
		if errors.Is(err, os.ErrPermission) {
			fail(126, "%s: the file is not executable", l.Argv[0])
		}
		fail(127, "%s: no such command on this server", l.Argv[0])
	}
	if l.Stay {
		adopt()
		c := exec.Command(bin, l.Argv[1:]...)
		c.Stdout, c.Stderr = os.Stdout, os.Stderr
		c.Run()
		os.Exit(max(c.ProcessState.ExitCode(), 0))
	}
	err = syscall.Exec(bin, l.Argv, os.Environ())
	if errors.Is(err, syscall.ENOEXEC) { // a script without its first line
		err = syscall.Exec("/bin/sh", append([]string{"sh", bin}, l.Argv[1:]...), os.Environ())
	}
	fail(126, "%s: %v", l.Argv[0], err)
}

// do runs the job to its end. An *ending is an error of the job itself: over a limit or stopped;
// other errors are failures of offlap.
func (s *supervisor) do(ctx context.Context, j job) (code int, err error) {
	self, err := os.Executable()
	if err != nil {
		return 0, err
	}
	file := s.home.run(s.id, "launch-"+strings.TrimSuffix(j.unit, ".scope")+".json")
	if err := writeJSON(file, launch{j.argv, j.dir, j.beside}); err != nil {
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
		argv = sc.wrap(argv, j.memory, j.cpus)
	}
	c := exec.Command(argv[0], argv[1:]...)
	c.Env, c.Dir, c.Stdout, c.Stderr = userEnv(j.env), "/", log, log
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := c.Start(); err != nil {
		return 0, err
	}
	began, done := time.Now(), make(chan error, 1)
	go func() { done <- c.Wait() }()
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
		if j.kill != nil {
			j.kill(wait)
		}
		t.end(wait)
	}
	// Nothing the command left behind goes on without it.
	if sc != nil {
		if over == nil && sc.killed() {
			over = memoryEnding(j.memory)
		}
		sc.end()
	}
	t.end(2 * time.Second)
	if over != nil {
		<-done
	}
	code = c.ProcessState.ExitCode()
	if ws, ok := c.ProcessState.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		code = 128 + int(ws.Signal())
	}
	if sc != nil && over == nil && code != 0 && sc.last() {
		over = memoryEnding(j.memory)
	}
	if over != nil {
		return code, over
	}
	return code, nil
}

func memoryEnding(limit int64) *ending {
	return &ending{wire.OutOfMemory, fmt.Sprintf("the run used more than its limit of %s of memory", size(limit))}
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
				return memoryEnding(j.memory)
			}
		}
		if n%2 == 0 {
			continue
		}
		var used int64
		if sc != nil {
			used = sc.memory()
		} else {
			_, used = t.list()
			if j.memory > 0 && used > j.memory {
				return memoryEnding(j.memory)
			}
		}
		if j.report != nil {
			j.report(used)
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
