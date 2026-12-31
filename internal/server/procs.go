package server

import (
	"os"
	"sync"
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
	root  int
	apart *apart // nil: everything it loses comes back to its root
	seen  map[int]string
	ended map[int]string // children nobody has taken note of yet
}

// apart are children of the supervisor that do not belong to the command: services and the
// process that keeps a Mac awake.
type apart struct {
	sync.Mutex
	pids map[int]bool
}

func (a *apart) add(pid int) {
	a.Lock()
	defer a.Unlock()
	if a.pids == nil {
		a.pids = map[int]bool{}
	}
	a.pids[pid] = true
}

func (a *apart) has(pid int) bool {
	a.Lock()
	defer a.Unlock()
	return a.pids[pid]
}

func (t *tree) list() (found []proc, memory int64) {
	all := processes()
	in := map[int]bool{t.root: true}
	self := os.Getpid()
	for _, p := range all {
		orphan := adopts && t.apart != nil && p.ppid == self && !t.apart.has(p.pid)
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
			memory += used(p)
		}
	}
	t.reap(all)
	return found, memory
}

// reap takes note of the ends of programs that left their parents and became ours: until then they
// look alive to those who wait for them. Our own children have somebody who waits for them, so
// those are never found dead twice.
func (t *tree) reap(all []proc) {
	if !adopts || t.apart == nil {
		return
	}
	now := map[int]string{}
	for _, p := range all {
		if !p.dead || p.ppid != os.Getpid() || p.pid == t.root || t.apart.has(p.pid) {
			continue
		}
		if t.ended[p.pid] == p.start {
			syscall.Wait4(p.pid, nil, syscall.WNOHANG, nil)
		} else {
			now[p.pid] = p.start
		}
	}
	t.ended = now
}

// settle takes note of all ends there are. Podman waits long for the process of a container that is
// over when nobody did.
func (t *tree) settle() {
	for range 20 {
		if t.reap(processes()); len(t.ended) == 0 {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func (t *tree) join(more []proc) {
	for _, p := range more {
		t.seen[p.pid] = p.start
	}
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
