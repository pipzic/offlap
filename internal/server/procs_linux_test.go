package server

import (
	"os"
	"os/exec"
	"path/filepath"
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
