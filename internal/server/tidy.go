package server

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/pipzic/offlap/internal/files"
	"github.com/pipzic/offlap/internal/wire"
)

// What offlap keeps on a server without being asked.
const (
	keepTime = 14 * 24 * time.Hour
	keepRuns = 200
	wantFree = 2 << 30 // below this the old goes first
)

// tidy removes what nobody will miss. It never touches a run that is not done or a slot in use.
func (h Home) tidy() {
	l, err := lock(h.path("tidy.lock"), syscall.LOCK_EX|syscall.LOCK_NB)
	if err != nil {
		return
	}
	defer l.Close()
	h.bury()
	old := time.Now().Add(-keepTime)
	runs := h.list()
	// A long run is old by its start and new by its end, and only the end matters.
	sort.SliceStable(runs, func(i, j int) bool { return runs[i].Finished.After(runs[j].Finished) })
	for i, st := range runs {
		if st.State == wire.Done && (i >= keepRuns && time.Since(st.Finished) > time.Hour || st.Finished.Before(old)) {
			h.wipe(h.run(st.Spec.ID))
		}
	}
	h.slots(func(dir string, used time.Time) {
		if used.Before(old) {
			h.away(dir)
		}
	})
	if isDir(h.path("images")) { // Podman was used here
		if names := h.leftovers(""); len(names) > 0 {
			discard(names...)
		}
	}
	h.dropData(old)
	h.dropCaches(old)
	h.dropImages(old)
	h.dropBlobs(old)
	h.dropHelpers(old)
	low := func() bool { return freeDisk(string(h)) < wantFree }
	if !low() {
		return
	}
	h.slots(func(dir string, used time.Time) {
		if low() && time.Since(used) > time.Hour {
			h.away(dir)
		}
	})
	if low() {
		day := time.Now().Add(-24 * time.Hour)
		h.dropBlobs(day)
		h.dropData(day)
		h.dropCaches(day)
		h.dropImages(day)
	}
	for i := len(runs) - 1; i >= 0 && low(); i-- {
		if st := runs[i]; st.State == wire.Done && time.Since(st.Finished) > 24*time.Hour {
			h.wipe(h.run(st.Spec.ID))
		}
	}
}

// slots calls f for every slot nobody works in.
func (h Home) slots(f func(dir string, used time.Time)) {
	dirs, _ := filepath.Glob(h.path("work", "*", "*"))
	for _, dir := range dirs {
		if strings.Contains(filepath.Base(dir), goneMark) {
			h.wipe(dir) // somebody was stopped while removing it
			continue
		}
		l, err := lock(filepath.Join(dir, "lock"), syscall.LOCK_EX|syscall.LOCK_NB)
		if err != nil {
			continue
		}
		if st, err := os.Stat(filepath.Join(dir, "state.json")); err == nil {
			f(dir, st.ModTime())
		} else if !isDir(filepath.Join(dir, "files")) {
			f(dir, time.Time{})
		}
		l.Close()
		os.Remove(filepath.Dir(dir)) // only when it is empty
	}
}

// dropCaches removes the caches of projects that were not run since then.
func (h Home) dropCaches(before time.Time) {
	used := map[string]bool{".users": true}
	for _, st := range h.active() {
		used[st.Spec.Project] = true
	}
	list, _ := os.ReadDir(h.path("cache"))
	for _, d := range list {
		if st, err := d.Info(); err == nil && st.ModTime().Before(before) && !used[d.Name()] {
			h.wipe(h.path("cache", d.Name()))
		}
	}
}

// dropData removes data no run used since then; a run marks what it uses.
func (h Home) dropData(before time.Time) {
	used := map[string]bool{}
	for _, st := range h.active() {
		for _, d := range st.Spec.Data {
			used[d.Manifest] = true
		}
	}
	list, _ := os.ReadDir(h.path("data"))
	for _, d := range list {
		name, _, _ := strings.Cut(d.Name(), ".")
		if st, err := d.Info(); err == nil && st.ModTime().Before(before) && !used[name] {
			h.away(h.path("data", d.Name()))
		}
	}
}

func (h Home) dropBlobs(before time.Time) {
	needed := h.needed()
	filepath.WalkDir(h.path("blobs"), func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || needed[d.Name()] {
			return nil
		}
		if st, err := d.Info(); err == nil && st.ModTime().Before(before) {
			os.Remove(p)
		}
		return nil
	})
}

// dropHelpers removes helpers of versions nobody uses any more.
func (h Home) dropHelpers(before time.Time) {
	self, _ := os.Executable()
	list, _ := filepath.Glob(h.path("bin", "*"))
	for _, p := range list {
		if st, err := os.Stat(p); err == nil && st.ModTime().Before(before) && filepath.Base(p) != filepath.Base(self) {
			os.Remove(p)
		}
	}
}

// clean removes finished runs, slots and caches: of one project, of all, or everything there is.
func (h Home) clean(r wire.CleanRequest) (*wire.CleanReply, error) {
	if r.Project != "" && !goodName.MatchString(r.Project) {
		return nil, wire.Errorf(wire.KindBad, "bad name of a project")
	}
	if active := h.active(); r.All && len(active) > 0 {
		var ids []string
		for _, st := range active {
			ids = append(ids, st.Spec.ID)
		}
		return nil, wire.Errorf(wire.KindBusy, "runs are still going: %s; wait for them or stop them first", strings.Join(ids, ", "))
	}
	if !r.DryRun {
		h.bury()
	}
	reply := &wire.CleanReply{}
	var failed error
	drop := func(what, p string) {
		n := files.Size(p)
		reply.Bytes += n
		reply.What = append(reply.What, fmt.Sprintf("%s (%s)", what, size(n)))
		if !r.DryRun {
			if err := h.wipe(p); err != nil && failed == nil {
				failed = fmt.Errorf("%s is not removed: %w", what, err)
			}
		}
	}
	busy := map[string]bool{".users": true}
	for _, st := range h.active() {
		busy[st.Spec.Project] = true
	}
	mine := func(project string) bool { return r.Project == "" || r.Project == project }
	pod := false
	for _, st := range h.list() {
		if st.State == wire.Done && mine(st.Spec.Project) {
			pod = pod || st.Spec.InPodman()
			drop("run "+st.Spec.ID+" "+st.Spec.ProjectName+": "+st.Spec.Name, h.run(st.Spec.ID))
		}
	}
	h.slots(func(dir string, _ time.Time) {
		if p := filepath.Base(filepath.Dir(dir)); mine(p) {
			if r.DryRun {
				drop("work directory of "+p, dir)
			} else if gone := dir + goneMark + "clean"; os.Rename(dir, gone) == nil {
				drop("work directory of "+p, gone)
			}
		}
	})
	caches, _ := filepath.Glob(h.path("cache", "*"))
	for _, dir := range caches {
		if p := filepath.Base(dir); mine(p) && !busy[p] {
			pod = true
			drop("caches of "+p, dir)
		}
	}
	if pod || r.All {
		h.cleanPodman(r, reply)
	}
	if r.All {
		drop("data", h.path("data"))
		drop("files of projects", h.path("blobs"))
		drop("all the rest of offlap", string(h))
	}
	return reply, failed
}

func (h Home) cleanPodman(r wire.CleanRequest, reply *wire.CleanReply) {
	login()
	if output("podman", "version", "--format", "{{.Client.Version}}") == "" {
		return
	}
	for _, name := range h.leftovers("") {
		reply.What = append(reply.What, "container "+name)
		if !r.DryRun {
			discard(name)
		}
	}
	ref := "localhost/offlap/*"
	if r.Project != "" {
		ref = "localhost/offlap/" + strings.ToLower(r.Project)
	}
	for tag := range strings.FieldsSeq(output("podman", "images", "--format", "{{.Repository}}:{{.Tag}}", "--filter", "reference="+ref, "--filter", "label=offlap.home="+string(h))) {
		reply.What = append(reply.What, "image "+tag)
		if !r.DryRun {
			output("podman", "rmi", tag)
		}
	}
	if brought, _ := os.ReadDir(h.path("images")); r.All && len(brought) > 0 {
		reply.What = append(reply.What, fmt.Sprintf("images and layers that offlap brought (%d)", len(brought)))
		if !r.DryRun {
			h.dropImages(time.Now().Add(time.Minute))
		}
	}
}
