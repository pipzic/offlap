package server

import (
	"os/exec"
	"strconv"
	"strings"
)

const adopts = false

func adopt() {}

func processes() []proc {
	c := exec.Command("/bin/ps", "-axo", "pid=,ppid=,pgid=,rss=,state=,lstart=")
	c.Env = []string{"LC_ALL=C"}
	out, _ := c.Output()
	self := 0
	if c.Process != nil {
		self = c.Process.Pid
	}
	var all []proc
	for line := range strings.Lines(string(out)) {
		f := strings.Fields(line)
		if len(f) < 6 {
			continue
		}
		p := proc{dead: strings.HasPrefix(f[4], "Z"), start: strings.Join(f[5:], " ")}
		p.pid, _ = strconv.Atoi(f[0])
		p.ppid, _ = strconv.Atoi(f[1])
		p.pgid, _ = strconv.Atoi(f[2])
		kb, _ := strconv.ParseInt(f[3], 10, 64)
		p.memory = kb << 10
		if p.pid != self {
			all = append(all, p)
		}
	}
	return all
}
