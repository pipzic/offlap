package server

import (
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/pipzic/offlap/internal/files"
	"github.com/pipzic/offlap/internal/wire"
)

// socketDirs is where sockets are: their paths have to be short, those of the runs may be long.
const socketDirs = "/tmp/offlap"

// root is the first process of a job, written down for the case that its supervisor is killed.
type root struct {
	PID   int    `json:"pid"`
	Start string `json:"start"` // another process can have the same number later
}

func (h Home) writeRoot(id, unit string, pid int) {
	for _, p := range processes() {
		if p.pid == pid {
			writeJSON(h.run(id, "root-"+unit+".json"), root{pid, p.start})
		}
	}
}

// bury stops what lost runs left behind. Without it the command of a killed supervisor works on in
// a directory the next run takes.
func (h Home) bury() {
	for _, st := range h.list() {
		if st.Outcome != wire.Lost {
			continue
		}
		mark := h.run(st.Spec.ID, "buried")
		if _, err := os.Stat(mark); err == nil {
			continue
		}
		launches, _ := filepath.Glob(h.run(st.Spec.ID, "launch-*.json"))
		for _, p := range launches {
			endUnit(strings.TrimSuffix(strings.TrimPrefix(filepath.Base(p), "launch-"), ".json") + ".scope")
		}
		t := &tree{root: -1, seen: map[int]string{}}
		t.join(marked(st.Spec.ID))
		roots, _ := filepath.Glob(h.run(st.Spec.ID, "root-*.json"))
		for _, p := range roots {
			var r root
			if readJSON(p, &r) != nil {
				continue
			}
			for _, now := range processes() {
				if now.pid == r.PID && now.start == r.Start {
					t.join([]proc{now})
				}
			}
		}
		t.end(time.Second)
		if st.Spec.InPodman() || len(st.Spec.Services) > 0 {
			login()
			if names := h.leftovers(st.Spec.ID); len(names) > 0 {
				discard(names...)
			}
		}
		for _, name := range []string{"tunnel", "shell"} { // files that name a socket in a directory of its own
			if at, err := os.ReadFile(h.run(st.Spec.ID, name)); err == nil && strings.HasPrefix(string(at), socketDirs) {
				os.RemoveAll(filepath.Dir(string(at)))
			}
		}
		files.Remove(memoryDir(st.Spec.ID))
		os.WriteFile(mark, nil, 0o600)
	}
}
