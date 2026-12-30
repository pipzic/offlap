package server

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/pipzic/offlap/internal/wire"
)

func TestTurn(t *testing.T) {
	now := time.Now()
	run := func(id, state string, share float64, age time.Duration) wire.Status {
		return wire.Status{Spec: wire.Spec{ID: id, Memory: int64(share * float64(room()))}, State: state, Created: now.Add(-age)}
	}
	for _, c := range []struct {
		name   string
		active []wire.Status
		share  float64
		want   string
	}{
		{"alone", nil, 1, ""},
		{"fits beside another", []wire.Status{run("a", wire.Running, 0.5, 1)}, 0.4, ""},
		{"does not fit", []wire.Status{run("a", wire.Running, 0.5, 1)}, 0.6, "a"},
		{"preparing counts", []wire.Status{run("a", wire.Preparing, 0.5, 1)}, 0.6, "a"},
		{"small ones do not overtake", []wire.Status{run("a", wire.Running, 0.5, 2), run("b", wire.Queued, 0.9, 1)}, 0.1, "b"},
		{"later ones do not matter", []wire.Status{run("c", wire.Queued, 0.9, -1)}, 0.5, ""},
	} {
		me := run("me", wire.Queued, c.share, 0)
		if got := strings.Join(turn(append(c.active, me), &me), " "); got != c.want {
			t.Errorf("%s: waits for %q, want %q", c.name, got, c.want)
		}
	}
}

func TestTailAndGrep(t *testing.T) {
	path := filepath.Join(t.TempDir(), "log")
	for _, c := range []struct {
		text string
		n    int
		want string
	}{
		{"a\nb\nc\n", 2, "b\nc\n"},
		{"a\nb\nc", 2, "b\nc"},
		{"a\nb\n", 5, "a\nb\n"},
		{"", 5, ""},
		{strings.Repeat("x", 200_000) + "\nend\n", 1, "end\n"},
		{strings.Repeat("y\n", 100_000), 3, "y\ny\ny\n"},
	} {
		os.WriteFile(path, []byte(c.text), 0o600)
		f, _ := os.Open(path)
		if got := c.text[tail(f, c.n):]; got != c.want {
			t.Errorf("the last %d of %.10q: %.20q", c.n, c.text, got)
		}
		f.Close()
	}
	os.WriteFile(path, []byte("one\ntwo\r\nthree\nfour\nfive\nsix\ntwo"), 0o600)
	for _, c := range []struct {
		re           string
		around, last int
		want         string
	}{
		{"^two$", 0, 0, "2:two\r\n7:two\n"},
		{"^two$", 1, 0, "1-one\n2:two\r\n3-three\n--\n6-six\n7:two\n"},
		{"o", 0, 1, "7:two\n"},
	} {
		var b bytes.Buffer
		grep(&b, path, regexp.MustCompile(c.re), c.around, c.last)
		if b.String() != c.want {
			t.Errorf("%s around %d: %q, want %q", c.re, c.around, b.String(), c.want)
		}
	}
}

func TestTidy(t *testing.T) {
	h := Home(t.TempDir())
	old := time.Now().Add(-keepTime - time.Hour)
	make := func(when time.Time, parts ...string) {
		p := h.path(parts...)
		os.MkdirAll(filepath.Dir(p), 0o700)
		os.WriteFile(p, []byte("x"), 0o600)
		os.Chtimes(p, when, when)
		os.Chtimes(filepath.Dir(p), when, when)
	}
	run := func(id, state string, when time.Time) *os.File {
		os.MkdirAll(h.run(id), 0o700)
		writeJSON(h.run(id, "status.json"), &wire.Status{Spec: wire.Spec{ID: id, Project: "p-" + id}, State: state, Created: when})
		l, err := lock(h.run(id, "lock"), syscall.LOCK_EX) // as its supervisor does
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	run("aold", wire.Done, old).Close()
	run("anew", wire.Done, time.Now()).Close()
	defer run("busy", wire.Running, old).Close()
	for name, when := range map[string]time.Time{"old": old, "new": time.Now()} {
		make(when, "work", "p-"+name, "0", "state.json")
		make(when, "cache", "p-"+name, "f")
		make(when, "blobs", "aa", name)
		make(when, "data", name, "f")
	}
	make(old, "cache", "p-busy", "f")
	h.tidy()
	var left []string
	for _, pattern := range []string{"runs/*", "work/*/*", "cache/*", "blobs/*/*", "data/*"} {
		found, _ := filepath.Glob(h.path(pattern))
		for _, f := range found {
			rel, _ := filepath.Rel(string(h), f)
			left = append(left, rel)
		}
	}
	want := "runs/anew runs/busy work/p-new/0 cache/p-busy cache/p-new blobs/aa/new data/new"
	if got := strings.Join(left, " "); got != want {
		t.Errorf("left %s\nwant %s", got, want)
	}
}
