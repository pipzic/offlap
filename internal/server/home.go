// Package server is the part of offlap that works on the server: it answers requests, keeps the
// runs and watches over them.
package server

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"syscall"
	"time"

	"github.com/pipzic/offlap/internal/files"
	"github.com/pipzic/offlap/internal/wire"
)

// Home is the only directory offlap uses on a server.
//
//	bin/                    the helper
//	blobs/                  files of the projects by the hash of their content
//	runs/ID/                one run: spec, status, output, results
//	work/PROJECT/N/files/   directories the runs work in
//	cache/PROJECT/          caches of containers
type Home string

func DefaultHome() Home {
	if dir := os.Getenv("OFFLAP_HOME"); dir != "" {
		return Home(dir)
	}
	dir, err := os.UserHomeDir()
	if err != nil {
		dir = "/"
	}
	return Home(filepath.Join(dir, ".offlap"))
}

func (h Home) path(parts ...string) string {
	return filepath.Join(append([]string{string(h)}, parts...)...)
}

func (h Home) blobs() files.Store { return files.Store{Dir: h.path("blobs")} }
func (h Home) run(id string, p ...string) string {
	return h.path(append([]string{"runs", id}, p...)...)
}

var goodID = regexp.MustCompile(`^[a-z0-9]{4,16}$`)
var goodName = regexp.MustCompile(`^[A-Za-z0-9._-]{1,120}$`)

// lock waits for the lock file; shared locks do not exclude each other. Closing the file unlocks.
func lock(path string, how int) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	for {
		err = syscall.Flock(int(f.Fd()), how)
		if err != syscall.EINTR {
			break
		}
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// alive tells whether the supervisor of the run holds its lock.
func (h Home) alive(id string) bool {
	f, err := lock(h.run(id, "lock"), syscall.LOCK_SH|syscall.LOCK_NB)
	if err != nil {
		return errors.Is(err, syscall.EWOULDBLOCK)
	}
	f.Close()
	return false
}

func writeJSON(path string, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	tmp := path + ".new"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func readJSON(path string, v any) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, v)
}

// load reads the status of a run as it is now.
func (h Home) load(id string) (*wire.Status, error) {
	if !goodID.MatchString(id) {
		return nil, wire.Errorf(wire.KindNotFound, "%q is not the name of a run", id)
	}
	// The lock is looked at first: a run that ends in between has its final status by then.
	alive := h.alive(id)
	var st wire.Status
	if err := readJSON(h.run(id, "status.json"), &st); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, wire.Errorf(wire.KindNotFound, "there is no run %s on this server", id)
		}
		return nil, err
	}
	if log, err := os.Stat(h.run(id, "output.log")); err == nil {
		st.LogSize = log.Size()
		if log.Size() > 0 {
			st.LastOutput = log.ModTime()
		}
	}
	// A supervisor takes its lock right after the status appears.
	if st.State != wire.Done && !alive && time.Since(st.Created) > 10*time.Second {
		st.Message = "the server was restarted or the supervisor of the run was killed (it was " + st.State + ")"
		st.State, st.Outcome = wire.Done, wire.Lost
		st.Finished = st.LastOutput
	}
	return &st, nil
}

// list returns all runs, the newest first.
func (h Home) list() []wire.Status {
	entries, _ := os.ReadDir(h.path("runs"))
	var all []wire.Status
	for _, e := range entries {
		if st, err := h.load(e.Name()); err == nil {
			all = append(all, *st)
		}
	}
	sort.Slice(all, func(i, j int) bool { return all[i].Created.After(all[j].Created) })
	return all
}

func (h Home) active() []wire.Status {
	var out []wire.Status
	for _, st := range h.list() {
		if st.State != wire.Done {
			out = append(out, st)
		}
	}
	return out
}
