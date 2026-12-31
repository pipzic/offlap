package server

import (
	"fmt"
	"os/exec"
	"path/filepath"
	"runtime"

	"github.com/pipzic/offlap/internal/wire"
)

func checks(wire.DoctorRequest) []wire.Check {
	all := []wire.Check{{Name: "limits", OK: true, Text: "memory is limited by watching the run, it may exceed the limit for a moment"}}
	// The memory of the machine is taken only as it is needed, but it does not come back by itself.
	machine := func(podman string) string {
		return fmt.Sprintf("%s machine init --cpus %d --memory %d --disk-size 60 && %[1]s machine start", podman, runtime.NumCPU(), totalMemory()/2>>20)
	}
	version := podmanVersion()
	if version == "" {
		c := wire.Check{Name: "Podman", Optional: true, Text: "not installed, " + forContainers}
		if brew, err := exec.LookPath("brew"); err == nil {
			c.Fix = brew + " install podman && " + machine(filepath.Join(filepath.Dir(brew), "podman"))
		} else {
			c.Text += "; install it from https://podman.io and call this again"
		}
		return append(all, c)
	}
	podman, _ := exec.LookPath("podman")
	c := wire.Check{Name: "Podman", OK: true, Text: version}
	if output("podman", "machine", "list", "--quiet") == "" {
		c = wire.Check{Name: "Podman", Optional: true, Text: version + " has no virtual machine yet, " + forContainers, Fix: machine(quote(podman))}
	} else if err := podmanWorks(); err != nil {
		c.Text += "; its virtual machine is off, a run starts it"
	}
	return append(all, c)
}
