package server

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// A scope is a group of processes under systemd with limits of its own. An ordinary user can make
// one when their systemd runs, which is the case after a login over SSH on most systems.
type scope struct {
	unit string
	dir  string // of the control group, empty until it is found
	oom  int64
}

const cgroups = "/sys/fs/cgroup"

func systemctl(args ...string) *exec.Cmd { return userManager("systemctl", args...) }

func userManager(name string, args ...string) *exec.Cmd {
	if os.Getuid() != 0 {
		args = append([]string{"--user"}, args...)
	}
	c := exec.Command(name, args...)
	c.Env = userEnv(os.Environ())
	return c
}

// userEnv adds the way to the systemd of the user, which some logins leave out.
func userEnv(env []string) []string {
	if os.Getenv("XDG_RUNTIME_DIR") == "" {
		if dir := fmt.Sprintf("/run/user/%d", os.Getuid()); isDir(dir) {
			env = append(env, "XDG_RUNTIME_DIR="+dir)
		}
	}
	return env
}

// scoped tells whether limits of the system work here.
func scoped() bool {
	if _, err := os.Stat(cgroups + "/cgroup.controllers"); err != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	probe := userManager("systemd-run", "--scope", "--quiet", "--collect", "-p", "MemoryMax=64M", "--",
		"sh", "-c", `cat "`+cgroups+`$(cut -d: -f3 /proc/self/cgroup)/memory.max"`)
	c := exec.CommandContext(ctx, probe.Path, probe.Args[1:]...)
	c.Env = probe.Env
	out, err := c.Output()
	return err == nil && strings.TrimSpace(string(out)) == strconv.Itoa(64<<20)
}

func newScope(unit string) *scope {
	systemctl("reset-failed", unit).Run()
	return &scope{unit: unit}
}

// wrap puts the command into the scope. systemd-run becomes the command, so its number stays.
func (s *scope) wrap(argv []string, memory int64, cpus float64) []string {
	args := []string{"--scope", "--quiet", "--unit=" + s.unit,
		"-p", fmt.Sprintf("MemoryMax=%d", memory), "-p", "MemorySwapMax=0"}
	if cpus > 0 {
		args = append(args, "-p", fmt.Sprintf("CPUQuota=%d%%", int(cpus*100)))
	}
	c := userManager("systemd-run", append(append(args, "--"), argv...)...)
	return append([]string{c.Path}, c.Args[1:]...)
}

// killTogether asks the system to stop all of this scope when memory ends. Otherwise it takes one
// process, and a command that does not look at its children ends well without a part of its work.
func killTogether() {
	data, _ := os.ReadFile("/proc/self/cgroup")
	for line := range strings.Lines(string(data)) {
		if p, ok := strings.CutPrefix(strings.TrimSpace(line), "0::"); ok && strings.HasPrefix(filepath.Base(p), "offlap-") {
			os.WriteFile(cgroups+p+"/memory.oom.group", []byte("1"), 0)
		}
	}
}

func (s *scope) look(pid int) {
	if s.dir != "" {
		return
	}
	data, _ := os.ReadFile(fmt.Sprintf("/proc/%d/cgroup", pid))
	for line := range strings.Lines(string(data)) {
		if p, ok := strings.CutPrefix(strings.TrimSpace(line), "0::"); ok && strings.Contains(p, "/"+s.unit) {
			s.dir = cgroups + p[:strings.Index(p, "/"+s.unit)+1+len(s.unit)]
		}
	}
}

// memory is what the processes use now, without the part of the file cache the system can drop.
func (s *scope) memory() int64 {
	now := number(s.dir + "/memory.current")
	if now == 0 {
		return 0
	}
	return max(now-keyed(s.dir+"/memory.stat", "inactive_file"), 0)
}

// killed tells whether the system stopped a process for want of memory.
func (s *scope) killed() bool {
	if s.dir != "" {
		s.oom = max(s.oom, keyed(s.dir+"/memory.events", "oom_kill"))
	}
	return s.oom > 0
}

// last asks systemd why the scope ended, for the case when the group was gone too fast.
func (s *scope) last() bool {
	out, _ := systemctl("show", s.unit, "-p", "Result", "--value").Output()
	systemctl("reset-failed", s.unit).Run()
	return strings.TrimSpace(string(out)) == "oom-kill"
}

// end kills everything that is left in the scope.
func (s *scope) end() {
	if s.dir == "" {
		return
	}
	for range 50 {
		pids := s.pids()
		if len(pids) == 0 {
			return
		}
		if os.WriteFile(s.dir+"/cgroup.kill", []byte("1"), 0) != nil { // Linux before 5.14
			for _, pid := range pids {
				if p, err := os.FindProcess(pid); err == nil {
					p.Kill()
				}
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// endUnit stops a scope whose supervisor is gone.
func endUnit(unit string) { systemctl("kill", "--signal=KILL", unit).Run() }

func (s *scope) pids() (pids []int) {
	filepath.WalkDir(s.dir, func(p string, d os.DirEntry, err error) error {
		if err == nil && d.Name() == "cgroup.procs" {
			data, _ := os.ReadFile(p)
			for f := range strings.FieldsSeq(string(data)) {
				if n, err := strconv.Atoi(f); err == nil {
					pids = append(pids, n)
				}
			}
		}
		return nil
	})
	return pids
}

func number(p string) int64 {
	data, _ := os.ReadFile(p)
	n, _ := strconv.ParseInt(strings.TrimSpace(string(data)), 10, 64)
	return n
}

func keyed(p, key string) int64 {
	data, _ := os.ReadFile(p)
	for line := range strings.Lines(string(data)) {
		if v, ok := strings.CutPrefix(line, key+" "); ok {
			n, _ := strconv.ParseInt(strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(v), "kB")), 10, 64)
			return n
		}
	}
	return 0
}

func stayAwake() (pid int) { return 0 }
