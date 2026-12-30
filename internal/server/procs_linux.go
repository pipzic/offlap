package server

import (
	"bytes"
	"fmt"
	"os"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

// adopts: processes that lose their parent become children of the supervisor.
const adopts = true

func adopt() { unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0) }

// used is the memory of a process, with a fair part of what it shares with others.
func used(p proc) int64 {
	if kb := keyed(fmt.Sprintf("/proc/%d/smaps_rollup", p.pid), "Pss:"); kb > 0 {
		return kb << 10
	}
	return p.memory
}

// marked finds the processes of a run by the variable all its commands have: a program that left its
// parent at once was never seen in the tree.
func marked(id string) (found []proc) {
	mark := []byte("OFFLAP_RUN=" + id + "\x00")
	for _, p := range processes() {
		if env, err := os.ReadFile(fmt.Sprintf("/proc/%d/environ", p.pid)); err == nil && bytes.Contains(env, mark) {
			found = append(found, p)
		}
	}
	return found
}

func processes() []proc {
	entries, _ := os.ReadDir("/proc")
	page := int64(os.Getpagesize())
	var all []proc
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		data, err := os.ReadFile("/proc/" + e.Name() + "/stat")
		if err != nil {
			continue
		}
		// The name in parentheses may hold spaces and parentheses.
		f := strings.Fields(string(data[bytes.LastIndexByte(data, ')')+1:]))
		if len(f) < 22 {
			continue
		}
		p := proc{pid: pid, start: f[19], dead: f[0] == "Z" || f[0] == "X"}
		p.ppid, _ = strconv.Atoi(f[1])
		p.pgid, _ = strconv.Atoi(f[2])
		rss, _ := strconv.ParseInt(f[21], 10, 64)
		p.memory = rss * page
		all = append(all, p)
	}
	return all
}
