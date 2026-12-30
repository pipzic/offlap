package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/pipzic/offlap/internal/files"
	"github.com/pipzic/offlap/internal/wire"
)

// supervisor is a process of its own for every run. It has no connection with SSH, so the run goes
// on whatever happens to the laptop.
type supervisor struct {
	home    Home
	id      string
	st      wire.Status
	secrets map[string]string
	login   []string // environment of the user
	scoped  bool     // the system can limit memory
	apart   apart
	slot    *slot
	places  map[string]string // of services, tunnels and data, for the variables of the command
	tunnels *tunnels
	gone    atomic.Bool // the laptop was not there when the command needed it
}

const ready = "ready\n"

// Supervise carries out the run. It is called in a new session; stdin has the secrets, stdout takes
// one word when the run is safely in its hands.
func Supervise(h Home, id string) error {
	l, err := lock(h.run(id, "lock"), syscall.LOCK_EX)
	if err != nil {
		return err
	}
	defer l.Close()
	os.Remove(h.run(id, "buried")) // it was only slow to come
	s := &supervisor{home: h, id: id, places: map[string]string{}}
	if err := json.NewDecoder(os.Stdin).Decode(&s.secrets); err != nil {
		return err
	}
	if err := readJSON(h.run(id, "status.json"), &s.st); err != nil {
		return err
	}
	fmt.Print(ready)
	os.Stdout.Close()
	os.Stdin.Close()

	adopt()
	s.apart.add(stayAwake())
	ctx, cancel := context.WithCancelCause(context.Background())
	go s.listen(cancel)

	outcome, code, err := s.carry(ctx)
	var e *ending
	switch {
	case errors.As(err, &e):
		s.st.Outcome, s.st.Message = e.outcome, e.text
		if e.outcome == wire.OutOfMemory {
			s.st.Message += "; give it more with --memory or `memory` in offlap.toml"
		}
	case err != nil:
		s.st.Outcome, s.st.Message = wire.Broken, err.Error()
	default:
		s.st.Outcome = outcome
	}
	if code >= 0 {
		s.st.Code = &code
	}
	s.st.State, s.st.Finished, s.st.Memory, s.st.Ahead, s.st.Why = wire.Done, time.Now(), 0, nil, ""
	err = s.save()
	if s.slot != nil {
		s.slot.lock.Close()
	}
	h.tidy()
	return err
}

// listen turns a request to stop into the end of ctx.
func (s *supervisor) listen(cancel context.CancelCauseFunc) {
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGTERM, syscall.SIGINT)
	signal.Ignore(syscall.SIGHUP)
	tick := time.NewTicker(200 * time.Millisecond)
	for {
		select {
		case <-sig:
			cancel(&ending{wire.Stopped, "the supervisor of the run was told to end"})
			return
		case <-tick.C:
			if _, err := os.Stat(s.home.run(s.id, "stop")); err == nil {
				cancel(&ending{wire.Stopped, "the run was stopped by request"})
				return
			}
		}
	}
}

func (s *supervisor) save() error { return writeJSON(s.home.run(s.id, "status.json"), &s.st) }

func (s *supervisor) note(format string, a ...any) {
	s.st.Notes = append(s.st.Notes, fmt.Sprintf(format, a...))
}

// making tells the caller that the environment is not ready from earlier.
func (s *supervisor) making() {
	if !s.st.Making && s.st.State == wire.Preparing {
		s.st.Making = true
		s.save()
	}
}

// carry takes the run from the queue to its results. The code is -1 when the command did not run.
func (s *supervisor) carry(ctx context.Context) (outcome string, code int, err error) {
	spec := &s.st.Spec
	if err := s.wait(ctx); err != nil {
		return "", -1, err
	}
	s.login = loginEnv()
	s.scoped = scoped()

	if freeDisk(string(s.home)) < wantFree {
		s.home.tidy()
	}
	if free := freeDisk(string(s.home)); free < 2*minDisk {
		return "", -1, &ending{wire.OutOfDisk, fmt.Sprintf("only %s of disk is left on the server; free some with: offlap clean", size(free))}
	}
	if s.slot, err = s.home.take(spec.Project); err != nil {
		return "", -1, err
	}
	s.home.bury() // the one who had the directory before may have been killed a moment ago
	if err := s.slot.lay(s.home, spec); err != nil {
		return "", -1, err
	}
	s.placeData()
	defer func() { s.tunnels.close() }()
	if err := s.openTunnels(); err != nil {
		return "", -1, err
	}
	var eng engine = &native{supervisor: s}
	if spec.InPodman() {
		eng = &podman{supervisor: s}
	}
	defer eng.close()
	code, err = eng.prepare(ctx)
	if err == nil && code != 0 {
		err = &ending{wire.PrepareFailed, fmt.Sprintf("the preparation ended with code %d, the command did not start", code)}
	}
	var e *ending
	if errors.As(err, &e) && e.outcome != wire.PrepareFailed && e.outcome != wire.Stopped {
		e.text += " (while the environment was being prepared)"
	}
	if err != nil {
		return "", -1, err
	}

	j := eng.command(spec.Argv)
	j.log, j.unit = s.home.run(s.id, "output.log"), "offlap-"+s.id+".scope"
	j.cpus, j.report, j.guest = spec.CPUs, s.report, spec.Shell
	j.time, j.silence = time.Duration(spec.Time)*time.Second, time.Duration(spec.Silence)*time.Second
	if spec.CPUs > 0 && !s.scoped && !spec.InPodman() {
		s.note("this server cannot limit processors for a run outside Podman")
	}
	s.st.State, s.st.Started = wire.Running, time.Now()
	if err := s.save(); err != nil {
		return "", -1, err
	}
	code, err = s.do(ctx, j)
	if err == nil && code != 0 && freeDisk(string(s.home)) < 2*minDisk {
		s.note("the disk of the server is almost full, the command may have failed because of it")
	}
	if code == 127 && spec.InPodman() && spec.Prepare != "" {
		s.note("in a container the command sees only what `prepare` put into the project directory, for example a .venv there")
	}
	if s.gone.Load() {
		s.note("the laptop was away when the command asked for an address behind it, so some connections failed")
	}
	if got := s.collect(eng); got != nil && err == nil {
		err = got
	}
	if code == 0 {
		return wire.OK, 0, err
	}
	return wire.Failed, code, err
}

func (s *supervisor) report(memory int64) {
	s.st.Memory = memory
	s.st.PeakMemory = max(s.st.PeakMemory, memory)
	s.save()
}

// wait stands in the queue until the memory of the server has room for the run.
func (s *supervisor) wait(ctx context.Context) error {
	for {
		var free bool
		err := s.home.locked(func() error {
			ahead, why := turn(s.home.active(), &s.st)
			free = len(ahead) == 0
			if free {
				s.st.State, s.st.Prepared = wire.Preparing, time.Now()
			} else if slices.Equal(ahead, s.st.Ahead) && why == s.st.Why {
				return nil
			}
			s.st.Ahead, s.st.Why = ahead, why
			return s.save()
		})
		if err != nil || free {
			return err
		}
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case <-time.After(500 * time.Millisecond):
		}
	}
}

func (s *supervisor) collect(eng engine) error {
	spec := &s.st.Spec
	if len(spec.Get) == 0 {
		return nil
	}
	dir, err := eng.files()
	if err != nil {
		return err
	}
	found, notes, err := files.Collect(dir, s.home.run(s.id, "results"), spec.Get)
	s.st.Results = found
	for _, n := range notes {
		s.note("%s", n)
	}
	if err != nil {
		return fmt.Errorf("results of the run: %w", err)
	}
	return nil
}

// engine is a way to run: on the machine itself or in Podman.
type engine interface {
	prepare(ctx context.Context) (code int, err error)
	command(argv []string) job
	files() (dir string, err error) // where the project is after the command
	close()
}

// slot is a directory where one run at a time works. The next run of the project finds there the
// files that did not change and what `keep` names.
type slot struct {
	dir   string
	lock  *os.File
	state slotState
}

type slotState struct {
	Run      string   `json:"run"`
	Manifest string   `json:"manifest"` // empty while the files are being changed
	Prepared string   `json:"ready"`    // what the environment in it was made from
	Made     []string `json:"made"`     // where the environment is: every run of the project leaves it there
}

func (h Home) take(project string) (*slot, error) {
	for n := 0; ; n++ {
		dir := h.path("work", project, strconv.Itoa(n))
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, err
		}
		l, err := lock(filepath.Join(dir, "lock"), syscall.LOCK_EX|syscall.LOCK_NB)
		if errors.Is(err, fs.ErrNotExist) { // the cleaning took it at this moment
			n--
			continue
		}
		if errors.Is(err, syscall.EWOULDBLOCK) {
			continue
		}
		if err != nil {
			return nil, err
		}
		s := &slot{dir: dir, lock: l}
		readJSON(filepath.Join(dir, "state.json"), &s.state)
		return s, nil
	}
}

func (s *slot) files() string { return filepath.Join(s.dir, "files") }
func (s *slot) save() error   { return writeJSON(filepath.Join(s.dir, "state.json"), s.state) }

// Directories that make the next run faster and that a project rarely tracks.
var kept = append([]string{".venv", "venv", "node_modules", ".tox", ".nox", "target", ".gradle"}, caches...)

// An environment is good without these.
var caches = []string{".mypy_cache", ".ruff_cache", ".pytest_cache", "__pycache__"}

func stays(spec *wire.Spec) files.Globs { return files.NewGlobs(slices.Concat(spec.Keep, kept)) }

// remake makes the place ready for a new preparation: of what the last one made only the files that
// `keep` names stay.
func (s *supervisor) remake() error {
	s.slot.state.Prepared = ""
	if err := s.slot.save(); err != nil {
		return err
	}
	keep := stays(&s.st.Spec)
	for _, p := range s.slot.state.Made {
		if !keep.Match(p) {
			if err := s.home.wipe(filepath.Join(s.slot.files(), p)); err != nil {
				return err
			}
		}
	}
	s.slot.state.Made = nil
	return s.slot.save()
}

// made writes down that the environment is ready and where it is.
func (s *supervisor) made(mark string) error {
	m, err := s.home.blobs().Manifest(s.st.Spec.Manifest)
	if err != nil {
		return err
	}
	made := slices.DeleteFunc(m.Extra(s.slot.files()), files.NewGlobs(append(caches, "/.git/config")).Match)
	s.slot.state.Prepared, s.slot.state.Made = mark, made
	return s.slot.save()
}

// lay puts the files of the run into the slot.
func (s *slot) lay(h Home, spec *wire.Spec) error {
	store := h.blobs()
	m, err := store.Manifest(spec.Manifest)
	if err != nil {
		return fmt.Errorf("the list of files is gone from the server: %w", err)
	}
	var was files.Manifest
	if s.state.Manifest != "" {
		was, _ = store.Manifest(s.state.Manifest)
	}
	s.state.Run, s.state.Manifest = spec.ID, ""
	keep := files.Keep{Globs: stays(spec), Paths: s.state.Made}
	if was == nil {
		// Nobody knows which of the files there are old ones of the project.
		keep, s.state.Prepared, s.state.Made = files.Keep{}, "", nil
	}
	if spec.Fresh {
		if err := h.wipe(s.files()); err != nil {
			return err
		}
		was, s.state.Prepared, s.state.Made = nil, "", nil
	}
	if err := s.save(); err != nil {
		return err
	}
	if err := store.Layout(s.files(), m, was, keep); err != nil {
		// What a command left there can be closed for us; start with an empty directory.
		if e := h.wipe(s.files()); e != nil {
			return errors.Join(err, e)
		}
		s.state.Prepared, s.state.Made = "", nil
		if err := store.Layout(s.files(), m, nil, files.Keep{}); err != nil {
			return err
		}
	}
	for _, p := range s.state.Made {
		if _, err := os.Lstat(filepath.Join(s.files(), p)); err != nil {
			s.state.Prepared = "" // a command removed a part of the environment
		}
	}
	if err := os.MkdirAll(filepath.Join(s.files(), spec.Dir), 0o755); err != nil { // git ignores all in it
		return err
	}
	if spec.Git {
		// The settings of the repository stay on the laptop: they can hold a password.
		text := "[core]\n\trepositoryformatversion = 0\n\tfilemode = true\n\tbare = false\n"
		if err := os.WriteFile(filepath.Join(s.files(), ".git", "config"), []byte(text), 0o644); err != nil {
			return err
		}
	}
	s.state.Manifest = spec.Manifest
	return s.save()
}

// Files that usually say what an environment is made of.
var dependencies = []string{"requirements*.txt", "pyproject.toml", "uv.lock", "poetry.lock", "Pipfile.lock", "setup.py",
	"setup.cfg", "package.json", "package-lock.json", "pnpm-lock.yaml", "yarn.lock", "bun.lock", "go.mod", "go.sum",
	"Cargo.toml", "Cargo.lock", "Gemfile", "Gemfile.lock", "composer.lock", "pom.xml", "*.gradle", "*.gradle.kts"}

// mark names the state an environment is made from: the command, the files it reads and the rest.
func (s *supervisor) mark(inputs []string, rest ...string) (string, error) {
	m, err := s.home.blobs().Manifest(s.st.Spec.Manifest)
	if err != nil {
		return "", err
	}
	globs := files.NewGlobs(inputs)
	var b strings.Builder
	for _, r := range rest {
		fmt.Fprintf(&b, "%q\n", r)
	}
	for _, f := range m {
		if globs.Match(f.Path) {
			fmt.Fprintf(&b, "%q %s %s %o\n", f.Path, f.Hash, f.Link, f.Mode)
		}
	}
	return files.HashBytes([]byte(b.String())), nil
}

func (s *supervisor) inputs() []string {
	if in := s.st.Spec.PrepareInputs; len(in) > 0 {
		return in
	}
	return dependencies
}

// script saves the script of the run, if it has one, and tells how to call it.
func (s *supervisor) script(argv []string, at string) ([]string, error) {
	text := s.st.Spec.Script
	if text == "" {
		return argv, nil
	}
	p := s.home.run(s.id, "script", "script")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return nil, err
	}
	if err := os.WriteFile(p, []byte(text), 0o755); err != nil {
		return nil, err
	}
	if at == "" {
		at = p
	}
	if strings.HasPrefix(text, "#!") {
		return append([]string{at}, argv...), nil
	}
	return append([]string{"sh", at}, argv...), nil
}

// variables of the run itself, without those of the user.
func (s *supervisor) variables() map[string]string {
	env := map[string]string{"OFFLAP_RUN": s.id}
	if n := s.st.Spec.CPUs; n > 0 {
		env["OFFLAP_CPUS"] = strconv.Itoa(max(int(n), 1))
	}
	for k, v := range s.places {
		env[k] = v
	}
	for k, v := range s.st.Spec.Env {
		env[k] = s.expand(v)
	}
	for k, v := range s.secrets {
		env[k] = v
	}
	return env
}
