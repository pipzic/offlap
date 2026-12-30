package server

import (
	"fmt"
	"os/exec"
	"runtime"

	"github.com/pipzic/offlap/internal/wire"
)

const macPath = `PATH="$PATH:/opt/homebrew/bin:/usr/local/bin:/opt/podman/bin"; `

func checks() []wire.Check {
	all := []wire.Check{{Name: "limits", OK: true, Text: "memory is limited by watching the run, it may exceed the limit for a moment"}}
	// The memory of the machine is taken only as it is needed, but it does not come back by itself.
	machine := fmt.Sprintf("podman machine init --cpus %d --memory %d --disk-size 60 && podman machine start", runtime.NumCPU(), totalMemory()/2>>20)
	version := podmanVersion()
	if version == "" {
		c := wire.Check{Name: "Podman", Optional: true, Text: "not installed, " + forContainers}
		if _, err := exec.LookPath("brew"); err == nil {
			c.Fix = macPath + "brew install podman && " + machine
		} else {
			c.Text += "; install it from https://podman.io and call this again"
		}
		return append(all, c)
	}
	c := wire.Check{Name: "Podman", OK: true, Text: version}
	if output("podman", "machine", "list", "--quiet") == "" {
		c = wire.Check{Name: "Podman", Optional: true, Text: version + " has no virtual machine yet, " + forContainers, Fix: macPath + machine}
	} else if err := podmanWorks(); err != nil {
		c.Text += "; its virtual machine is off, a run starts it"
	}
	return append(all, c)
}
