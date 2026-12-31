package server

import (
	"os"
	"os/exec"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/pipzic/offlap/internal/wire"
)

// doctor looks at everything a run may need and tells how to mend what is missing. It changes nothing.
func (h Home) doctor(q wire.DoctorRequest) []wire.Check {
	login()
	var all []wire.Check
	if free := freeDisk(h.existing()); free < 5<<30 {
		all = append(all, wire.Check{Name: "disk", OK: free > 2*minDisk, Text: "only " + size(free) + " is free, images and builds need gigabytes"})
	} else {
		all = append(all, wire.Check{Name: "disk", OK: true, Text: size(free) + " free"})
	}
	if online() {
		all = append(all, wire.Check{Name: "internet", OK: true, Text: "yes"})
	} else {
		all = append(all, wire.Check{Name: "internet", Optional: true, Text: "no; images and packages have to be there already"})
	}
	return append(all, checks(q)...)
}

// kvm is the device that makes virtual machines fast.
const kvm = "/dev/kvm"

// mayUse tells whether this user can read and write a device.
func mayUse(path string) bool { return unix.Access(path, unix.R_OK|unix.W_OK) == nil }

const forContainers = "only needed to run in containers"

// podmanWorks asks Podman to do what a run needs, without any image.
func podmanWorks() error {
	_, err := podmanOut("info", "--format", "{{.Host.Arch}}")
	return err
}

func podmanVersion() string {
	if _, err := exec.LookPath("podman"); err != nil {
		return ""
	}
	return or(output("podman", "version", "--format", "{{.Client.Version}}"), "?")
}

func or(s, other string) string {
	if s == "" {
		return other
	}
	return s
}

func firstLine(err error) string {
	line, _, _ := strings.Cut(err.Error(), "\n")
	return line
}

func isRoot() bool { return os.Getuid() == 0 }

func quote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
