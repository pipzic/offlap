package server

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// A scope is a group of processes under systemd with limits of its own. An ordinary user can make
// one when their systemd runs, which is the case after a login over SSH on most systems.
type scope struct {
	unit string
	dir  string // of the control group, empty until it is found
	oom  int64  // processes the system stopped
	full bool   // the limit was reached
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

// wrap puts the command into the scope. systemd-run becomes the command, so its number stays. With
// each the rest goes on when the system stops one process for want of memory.
func (s *scope) wrap(argv []string, memory int64, cpus float64, each bool) []string {
	args := []string{"--scope", "--quiet", "--unit=" + s.unit,
		"-p", fmt.Sprintf("MemoryMax=%d", memory), "-p", "MemorySwapMax=0"}
	if cpus > 0 {
		args = append(args, "-p", fmt.Sprintf("CPUQuota=%d%%", int(cpus*100)))
	}
	if each {
		args = append(args, "-p", "Delegate=yes")
		if systemd() >= 253 { // an earlier one leaves the rest alone and does not know the word
			args = append(args, "-p", "OOMPolicy=continue")
		}
	}
	c := userManager("systemd-run", append(append(args, "--"), argv...)...)
	return append([]string{c.Path}, c.Args[1:]...)
}

// systemd is the number of its version, 0 when it does not tell.
func systemd() (version int) {
	out, _ := exec.Command("systemctl", "--version").Output()
	fmt.Sscanf(string(out), "systemd %d", &version)
	return version
}

// killTogether asks the system to stop all of this scope when memory ends. Otherwise it takes one
// process, and a command that does not look at its children ends well without a part of its work.
func killTogether() {
	if own := ownScope(); own != "" {
		os.WriteFile(cgroups+own+"/memory.oom.group", []byte("1"), 0)
	}
}

// nest makes room for the control groups of a build inside this scope, where its limits hold. A
// group with others in it may have no processes itself, so this one moves aside. The steps get
// less than the whole: when they use it up, the system stops one of them and not Podman, which has
// to take away what the build made so far. Every step has a group inside the one with this limit:
// its own group goes with it.
func nest(argv []string) {
	own := ownScope()
	if own == "" {
		return
	}
	aside := cgroups + own + "/podman"
	err := os.Mkdir(aside, 0o755)
	if err == nil {
		err = os.WriteFile(aside+"/cgroup.procs", []byte(strconv.Itoa(os.Getpid())), 0)
	}
	if err != nil {
		fail(125, "no control group for the build: %v", err)
	}
	if i := slices.Index(argv, "--cgroup-parent"); i >= 0 {
		argv[i+1] = own + "/steps/step"
		steps := cgroups + own + "/steps"
		os.WriteFile(cgroups+own+"/cgroup.subtree_control", []byte("+memory"), 0)
		if all := number(cgroups + own + "/memory.max"); all > 0 && os.Mkdir(steps, 0o755) == nil {
			os.WriteFile(steps+"/memory.max", []byte(strconv.FormatInt(all-min(all/2, 128<<20), 10)), 0)
		}
	}
}

// ownScope is the control group of this process when offlap made it.
func ownScope() string {
	data, _ := os.ReadFile("/proc/self/cgroup")
	for line := range strings.Lines(string(data)) {
		if p, ok := strings.CutPrefix(strings.TrimSpace(line), "0::"); ok && strings.HasPrefix(filepath.Base(p), "offlap-") {
			return p
		}
	}
	return ""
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

// killFirst makes this process and all it starts the first to go when the whole server is out of memory.
// By itself the system would rather stop the services of the user: with them go all their runs, and
// Podman does not work any more.
func killFirst() {
	const own = "/proc/self/oom_score_adj"
	if number(own) < 500 {
		os.WriteFile(own, []byte("500"), 0)
	}
}

// memory is what the processes use now, without the part of the file cache the system can drop, and
// how much of it are files in memory.
func (s *scope) memory() (used, files int64) {
	now := number(s.dir + "/memory.current")
	if now == 0 {
		return 0, 0
	}
	return max(now-keyed(s.dir+"/memory.stat", "inactive_file"), 0), keyed(s.dir+"/memory.stat", "shmem")
}

// killed tells whether the system stopped a process for want of memory.
func (s *scope) killed() bool {
	if s.dir != "" {
		s.oom = max(s.oom, keyed(s.dir+"/memory.events", "oom_kill"))
		s.full = s.full || keyed(s.dir+"/memory.events", "oom") > 0
	}
	return s.oom > 0
}

// short tells whether the system stopped a process although the limit was not reached.
func (s *scope) short() bool { return s != nil && s.oom > 0 && !s.full }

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
