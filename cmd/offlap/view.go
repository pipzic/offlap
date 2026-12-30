package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/pipzic/offlap/internal/client"
	"github.com/pipzic/offlap/internal/wire"
)

// view is how the caller wants to see a run.
type view struct {
	short, json bool
	tail        int
	wait        time.Duration
	to          string
	overwrite   bool
	project     *client.Project
	tunnels     map[string]string
	get         []string
	include     []string
}

// recall finds what this laptop remembers of a run. A run of another laptop belongs to the project
// where the caller stands.
func (v *view) recall(id string) {
	r := client.Known(id)
	if r == nil {
		if v.project, _ = here(); v.project != nil {
			v.include = v.project.Settings.Include
		}
		return
	}
	v.project, _ = client.FindProject(r.Root)
	v.tunnels, v.get, v.include = r.Tunnels, append([]string{}, r.Get...), r.Include
}

// agent tells that an AI agent called: it needs the end of the output, not all of it.
func agent() bool {
	for _, name := range []string{"CLAUDECODE", "CODEX_THREAD_ID", "CODEX_SANDBOX", "GEMINI_CLI", "CURSOR_AGENT", "AI_AGENT"} {
		if os.Getenv(name) != "" {
			return true
		}
	}
	return false
}

func newView(o options) (*view, error) {
	v := &view{json: o.on("json"), tail: 30, to: o.last("to"), overwrite: o.on("overwrite")}
	v.short = v.json || o.on("short") || o.on("tail") || agent() && !o.on("full")
	var err error
	if n := o.last("tail"); n != "" {
		if v.tail, err = strconv.Atoi(n); err != nil || v.tail < 0 {
			return nil, usagef("--tail: %q is not a number of lines", n)
		}
	}
	if v.wait, err = client.ParseTime(o.last("wait")); err != nil {
		return nil, usagef("--wait: %v", err)
	}
	return v, nil
}

// Result is the answer of --json. Fields are only added, never renamed.
type Result struct {
	ID         string           `json:"id"`
	Server     string           `json:"server"`
	Project    string           `json:"project"`
	Name       string           `json:"name"`
	State      string           `json:"state"`             // queued, preparing, running, done; unknown in a list without a connection
	Outcome    string           `json:"outcome,omitempty"` // ok, failed, prepare-failed, memory, time, silence, disk, stopped, lost, error; more in judge
	ExitCode   *int             `json:"exit_code,omitempty"`
	Message    string           `json:"message,omitempty"`
	Notes      []string         `json:"notes,omitempty"`
	WaitsFor   []string         `json:"waits_for,omitempty"`
	WaitsWhy   string           `json:"waits_why,omitempty"`
	Commit     string           `json:"commit,omitempty"`
	Changed    bool             `json:"changed,omitempty"` // the code had changes that were not committed
	Created    time.Time        `json:"created"`
	Seconds    float64          `json:"seconds"`
	PeakMemory int64            `json:"peak_memory,omitempty"`
	PeakFiles  int64            `json:"peak_files,omitempty"` // the part of it that was files in memory
	LogBytes   int64            `json:"log_bytes"`
	LastOutput *time.Time       `json:"last_output,omitempty"`
	Results    []client.Fetched `json:"results,omitempty"`
	Tail       []string         `json:"tail,omitempty"`
}

func newResult(server string, st *wire.Status) *Result {
	r := &Result{ID: st.Spec.ID, Server: server, Project: st.Spec.ProjectName, Name: st.Spec.Name, State: st.State,
		Outcome: st.Outcome, ExitCode: st.Code, Message: st.Message, Notes: st.Notes, WaitsFor: st.Ahead, WaitsWhy: st.Why,
		Commit: st.Spec.Commit, Changed: st.Spec.Changed, Created: st.Created, PeakMemory: st.PeakMemory, PeakFiles: st.PeakFiles,
		LogBytes: st.LogSize, Seconds: float64(took(st).Milliseconds()) / 1000}
	if !st.LastOutput.IsZero() {
		r.LastOutput = &st.LastOutput
	}
	for _, f := range st.Results {
		r.Results = append(r.Results, client.Fetched{Path: f.Path, Size: f.Size, Hash: f.Hash})
	}
	return r
}

func printJSON(v any) error {
	answered = true
	e := json.NewEncoder(os.Stdout)
	e.SetEscapeHTML(false)
	e.SetIndent("", "  ")
	return e.Encode(v)
}

// took is the time of the command, or of everything when it did not start.
func took(st *wire.Status) time.Duration {
	from, to := st.Started, st.Finished
	if from.IsZero() {
		from = st.Created
	}
	if to.IsZero() {
		if st.State == wire.Done {
			return 0
		}
		to = time.Now()
	}
	return max(to.Sub(from), 0)
}

// exitCode turns the end of a run into the exit code of offlap.
func exitCode(st *wire.Status) int {
	if st.State != wire.Done {
		return exitWaiting
	}
	switch st.Outcome {
	case wire.OK:
		return 0
	case wire.Failed:
		return *st.Code
	case wire.PrepareFailed:
		return exitPrepare
	case wire.Broken:
		return exitBroken
	}
	return exitEnded
}

// follow shows the run until it ends or the caller has waited enough.
func (v *view) follow(ctx context.Context, l *client.Link, id string) (int, error) {
	current = id
	whole := ctx
	if v.wait > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, v.wait)
		defer cancel()
	}
	if len(v.tunnels) > 0 {
		_, targets := client.Settings{Tunnels: v.tunnels}.Targets()
		say("the run reaches %s through this laptop: keep it on until the end", strings.Join(targets, ", "))
		inner, done := context.WithCancel(ctx)
		defer done()
		l.Tunnels(inner, id, targets)
	}
	printed := make(chan error, 1)
	if v.short {
		printed <- nil
	} else {
		go func() {
			_, err := l.Follow(ctx, wire.LogsRequest{ID: id, Prepare: true, Follow: true}, os.Stderr)
			if err == nil {
				_, err = l.Follow(ctx, wire.LogsRequest{ID: id, Follow: true}, os.Stdout)
			}
			printed <- err
		}()
	}
	making, ahead, notes := false, "", 0
	st, err := l.Watch(ctx, id, func(st *wire.Status) error {
		// The free memory in the reason changes all the time, only other runs are news.
		if now := strings.Join(slices.Sorted(slices.Values(st.Ahead)), " "); st.State == wire.Queued && now != ahead {
			if ahead = now; now != "" {
				say("%s waits for %s", id, waits(st))
			}
		}
		if st.Making && !making {
			making = true
			say("%s: preparing the environment", id)
		}
		for ; notes < len(st.Notes); notes++ {
			say("note: %s", st.Notes[notes])
		}
		return nil
	})
	if err == nil {
		err = <-printed
	}
	if err != nil {
		if ctx.Err() == nil {
			if errors.Is(err, client.ErrConnect) || errors.Is(err, wire.ErrLost) {
				say("run %s goes on without us; see it later with: offlap wait %s", id, id)
			}
			return 0, err
		}
		return v.leave(l, id, st), nil
	}
	return v.finish(whole, l, st)
}

// waits says for which runs this one waits and why, nothing when it does not.
func waits(st *wire.Status) string {
	if len(st.Ahead) == 0 {
		return ""
	}
	return strings.Join(st.Ahead, ", ") + ": " + st.Why
}

// leave says how to come back to a run that goes on.
func (v *view) leave(l *client.Link, id string, st *wire.Status) int {
	if v.json {
		if st == nil {
			st = &wire.Status{Spec: wire.Spec{ID: id}, State: wire.Running}
		}
		r := newResult(l.Server.Name, st)
		r.Tail = v.last(l, st)
		printJSON(r)
		return exitWaiting
	}
	if st != nil && v.short {
		for _, line := range v.last(l, st) {
			fmt.Println(line)
		}
	}
	state := "goes on"
	if st != nil {
		state = "is still " + st.State + " (" + short(took(st)) + ")"
	}
	say("%s %s; wait for it: offlap wait %s, stop it: offlap stop %s", id, state, id, id)
	return exitWaiting
}

// last reads the end of the output that explains the state of the run.
func (v *view) last(l *client.Link, st *wire.Status) []string {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var b bytes.Buffer
	early := st.Outcome == wire.PrepareFailed || st.State == wire.Preparing || st.Started.IsZero()
	if v.tail == 0 {
		return nil
	}
	l.Follow(ctx, wire.LogsRequest{ID: st.Spec.ID, Prepare: early, Tail: v.tail}, &b)
	return tidy(b.String())
}

var colour = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]|\x1b\][^\x07]*\x07`)

// tidy removes colours and redrawn lines and cuts lines nobody can read.
func tidy(text string) []string {
	var lines []string
	for line := range strings.Lines(colour.ReplaceAllString(text, "")) {
		line = strings.TrimRight(line, "\r\n")
		if i := strings.LastIndexByte(line, '\r'); i >= 0 {
			line = line[i+1:]
		}
		if r := []rune(line); len(r) > 500 {
			line = string(r[:500]) + fmt.Sprintf(" … (%d more characters)", len(r)-500)
		}
		lines = append(lines, line)
	}
	return lines
}

func (v *view) finish(ctx context.Context, l *client.Link, st *wire.Status) (int, error) {
	var got []client.Fetched
	var gotErr error
	if len(st.Results) > 0 {
		got, gotErr = v.fetch(ctx, l, st)
	}
	r := newResult(l.Server.Name, st)
	r.Results = got
	if v.short {
		r.Tail = v.last(l, st)
	}
	code := exitCode(st)
	if v.json {
		if gotErr != nil {
			r.Notes = append(r.Notes, "results: "+gotErr.Error())
		}
		if err := printJSON(r); err != nil {
			return 0, err
		}
	} else {
		for _, line := range r.Tail {
			fmt.Println(line)
		}
		for _, f := range got {
			if f.Left != "" {
				say("not written: %s, %s", f.Path, f.Left)
			}
		}
		if len(got) > 0 {
			var names []string
			for _, f := range got {
				if f.Left == "" {
					names = append(names, f.Path)
				}
			}
			if len(names) > 0 {
				say("brought back to %s: %s", v.target(), few(names, 5))
			}
		}
		say("%s", summary(st))
		if v.short && int64(len(strings.Join(r.Tail, "\n")))+1 < st.LogSize {
			say("all output (%s): offlap logs %s, a search in it: offlap logs %s --grep REGEXP", size(st.LogSize), st.Spec.ID, st.Spec.ID)
		}
	}
	if errors.Is(gotErr, context.Canceled) {
		say("interrupted, not all results came; bring them with: offlap get %s", st.Spec.ID)
		return code, nil
	}
	if gotErr != nil {
		return 0, fmt.Errorf("the run is over, but its results did not come: %w; try again: offlap get %s", gotErr, st.Spec.ID)
	}
	return code, nil
}

// target is where the results go, empty when nobody knows.
func (v *view) target() string {
	if v.to == "" && v.project != nil {
		return v.project.Root
	}
	return v.to
}

// home tells whether the results go into the project itself.
func (v *view) home() bool {
	if v.to == "" || v.project == nil {
		return v.to == ""
	}
	a, err := os.Stat(v.to)
	b, err2 := os.Stat(v.project.Root)
	return err == nil && err2 == nil && os.SameFile(a, b)
}

func (v *view) fetch(ctx context.Context, l *client.Link, st *wire.Status) ([]client.Fetched, error) {
	if v.target() == "" {
		var left []client.Fetched
		for _, f := range st.Results {
			left = append(left, client.Fetched{Path: f.Path, Size: f.Size, Hash: f.Hash, Left: "the project is not here; name a directory with --to"})
		}
		return left, nil
	}
	take := client.Take{Get: v.get}
	if !v.overwrite {
		var err error
		if take.Guarded, err = client.Guarded(v.target(), !v.home(), v.include); err != nil {
			return nil, err
		}
	}
	return l.Fetch(ctx, st.Spec.ID, v.target(), st.Results, take)
}

// summary says in one line how the run ended.
func summary(st *wire.Status) string {
	text := st.Spec.ID + " "
	switch {
	case st.State != wire.Done:
		text += "is " + st.State
	case st.Outcome == wire.OK:
		text += "ok"
	case st.Outcome == wire.Failed:
		text += fmt.Sprintf("failed with code %d", *st.Code)
		if c := *st.Code; c >= exitUsage && c <= exitBroken || c == exitBreak {
			text += " of the command itself"
		}
	case st.Outcome == wire.PrepareFailed:
		text += "did not start: " + st.Message
	case st.Outcome == wire.Lost:
		text += "was lost: " + st.Message
	default:
		text += "ended: " + st.Message
	}
	text += ", " + short(took(st))
	if st.PeakMemory > 0 {
		text += ", memory up to " + size(st.PeakMemory)
		if st.PeakFiles > st.PeakMemory/10 {
			text += " (" + size(st.PeakFiles) + " of it files in tmpfs)"
		}
	}
	return text
}

func short(d time.Duration) string {
	if d < 10*time.Second {
		return d.Round(100 * time.Millisecond).String()
	}
	return d.Round(time.Second).String()
}

func size(n int64) string {
	switch {
	case n < 1<<10:
		return fmt.Sprintf("%d B", n)
	case n < 1<<20:
		return fmt.Sprintf("%d KB", n>>10)
	case n < 1<<30:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	}
	return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
}

func count(n int, what string) string {
	if n == 1 {
		return "1 " + what
	}
	return fmt.Sprintf("%d %ss", n, what)
}

func few(list []string, n int) string {
	if len(list) <= n {
		return strings.Join(list, ", ")
	}
	return strings.Join(list[:n], ", ") + fmt.Sprintf(" and %d more", len(list)-n)
}

var _ io.Writer = os.Stdout
