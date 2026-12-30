package server

import (
	"os"
	"syscall"
	"time"
)

type proc struct {
	pid, ppid, pgid int
	memory          int64
	start           string // tells a process from a later one with the same number
	dead            bool   // ended, waits for its parent
}

// tree is a process with all it started. A process that left its parent stays in the tree when it
// was seen there before.
type tree struct {
	root int
	skip int // a child of the supervisor that is not part of the run
	seen map[int]string
}

func newTree(root, skip int) *tree { return &tree{root, skip, map[int]string{}} }

func (t *tree) list() (found []proc, memory int64) {
	all := processes()
	in := map[int]bool{t.root: true}
	self := os.Getpid()
	for _, p := range all {
		orphan := p.ppid == self && p.pid != t.skip && adopts
		if start, ok := t.seen[p.pid]; ok && start == p.start || orphan || p.pgid == t.root {
			in[p.pid] = true
		}
	}
	for grew := true; grew; {
		grew = false
		for _, p := range all {
			if !in[p.pid] && in[p.ppid] {
				in[p.pid], grew = true, true
			}
		}
	}
	for _, p := range all {
		if in[p.pid] && !p.dead && p.pid != self {
			t.seen[p.pid] = p.start
			found = append(found, p)
			memory += p.memory
		}
	}
	return found, memory
}

// end stops the whole tree: politely first, by force after the grace time.
func (t *tree) end(grace time.Duration) {
	signal := func(sig syscall.Signal) int {
		list, _ := t.list()
		for _, p := range list {
			syscall.Kill(p.pid, sig)
		}
		return len(list)
	}
	if grace > 0 {
		signal(syscall.SIGTERM)
		for until := time.Now().Add(grace); time.Now().Before(until); time.Sleep(100 * time.Millisecond) {
			if list, _ := t.list(); len(list) == 0 {
				return
			}
		}
	}
	for range 50 {
		if signal(syscall.SIGKILL) == 0 {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
}
