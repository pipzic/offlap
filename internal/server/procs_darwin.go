package server

import (
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"unsafe"
)

const adopts = false

func adopt() {}

// used is the memory of a process as macOS itself counts it, without what it shares with others.
func used(p proc) int64 {
	const procInfo, usage = 336, 9 // SYS_proc_info, PROC_INFO_CALL_PIDRUSAGE
	var info struct {
		_         [16]byte
		_         [7]uint64
		footprint uint64
		_         [2]uint64
	}
	if _, _, err := syscall.Syscall6(procInfo, usage, uintptr(p.pid), 0, 0, uintptr(unsafe.Pointer(&info)), 0); err != 0 || info.footprint == 0 {
		return p.memory
	}
	return int64(info.footprint)
}

// marked finds the processes of a run by the variable all its commands have: a program that left its
// parent at once was never seen in the tree. Programs of macOS itself do not show their variables.
func marked(id string) (found []proc) {
	out, _ := exec.Command("/bin/ps", "-axEww", "-o", "pid=,command=").Output()
	with := map[string]bool{}
	for line := range strings.Lines(string(out)) {
		if f := strings.Fields(line); len(f) > 0 && slices.Contains(f[1:], "OFFLAP_RUN="+id) {
			with[f[0]] = true
		}
	}
	for _, p := range processes() {
		if with[strconv.Itoa(p.pid)] {
			found = append(found, p)
		}
	}
	return found
}

func processes() []proc {
	c := exec.Command("/bin/ps", "-axo", "pid=,ppid=,pgid=,rss=,state=,lstart=")
	c.Env = []string{"LC_ALL=C"}
	out, _ := c.Output()
	self := 0
	if c.Process != nil {
		self = c.Process.Pid
	}
	var all []proc
	for line := range strings.Lines(string(out)) {
		f := strings.Fields(line)
		if len(f) < 6 {
			continue
		}
		p := proc{dead: strings.HasPrefix(f[4], "Z"), start: strings.Join(f[5:], " ")}
		p.pid, _ = strconv.Atoi(f[0])
		p.ppid, _ = strconv.Atoi(f[1])
		p.pgid, _ = strconv.Atoi(f[2])
		kb, _ := strconv.ParseInt(f[3], 10, 64)
		p.memory = kb << 10
		if p.pid != self {
			all = append(all, p)
		}
	}
	return all
}
