package server

import (
	"os"
	"os/exec"
	"strconv"
)

// macOS has no memory limit for an ordinary user; the supervisor watches instead.
type scope struct{}

func scoped() bool                                                       { return false }
func newScope(string) *scope                                             { return nil }
func (s *scope) wrap(argv []string, _ int64, _ float64, _ bool) []string { return argv }
func (s *scope) look(int)                                                {}
func (s *scope) memory() (used, files int64)                             { return 0, 0 }
func (s *scope) short() bool                                             { return false }
func (s *scope) killed() bool                                            { return false }
func (s *scope) last() bool                                              { return false }
func (s *scope) end()                                                    {}
func userEnv(env []string) []string                                      { return env }

// stayAwake keeps the Mac from falling asleep while the supervisor lives.
func stayAwake() (pid int) {
	c := exec.Command("/usr/bin/caffeinate", "-i", "-w", strconv.Itoa(os.Getpid()))
	if c.Start() != nil {
		return 0
	}
	go c.Wait()
	return c.Process.Pid
}

func killTogether() {}

func killFirst() {}

func nest([]string) {}

func endUnit(string) {}
