package server

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"strings"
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
