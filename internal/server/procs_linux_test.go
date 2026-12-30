package server

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestPauseIsNotOurs(t *testing.T) {
	dir := t.TempDir()
	for name, want := range map[string]int{"catatonit": 0, "other": 1} {
		p := filepath.Join(dir, name)
		os.WriteFile(p, []byte("#!/bin/sh\nread x\n"), 0o755)
		c := exec.Command(p, "-P")
		c.StdinPipe()
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
		time.Sleep(200 * time.Millisecond) // it becomes the script
		found, _ := (&tree{root: c.Process.Pid, seen: map[int]string{}}).list()
		if len(found) != want {
			t.Errorf("%s: %d processes to end, want %d", name, len(found), want)
		}
		c.Process.Kill()
		c.Wait()
	}
}

func TestWhoseMemoryEnded(t *testing.T) {
	for events, want := range map[string]string{
		"low 0\nhigh 0\nmax 9\noom 1\noom_kill 3\noom_group_kill 1\n": "more than its limit",
		"low 0\nhigh 0\nmax 0\noom 0\noom_kill 3\noom_group_kill 1\n": "the server had no memory left",
	} {
		s := &scope{dir: t.TempDir()}
		os.WriteFile(filepath.Join(s.dir, "memory.events"), []byte(events), 0o600)
		if !s.killed() {
			t.Errorf("%q: nothing was killed", events)
		}
		if text := memoryEnding(1<<30, s).text; !strings.Contains(text, want) {
			t.Errorf("%q: %s", events, text)
		}
	}
}
