package server

import (
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"strconv"
	"strings"

	"github.com/pipzic/offlap/internal/wire"
)

// installers are the package managers offlap knows, with the packages rootless Podman needs. crun is
// named too: where Docker brought runc, Podman is content with that, and offlap is not.
var installers = []struct{ tool, install, podman, bus string }{
	{"apt-get", "apt-get update; DEBIAN_FRONTEND=noninteractive apt-get install -y ", "podman uidmap crun", "dbus-user-session"},
	{"dnf", "dnf install -y ", "podman crun", ""},
	{"zypper", "zypper --non-interactive install ", "podman crun", ""},
	{"pacman", "pacman -S --noconfirm --needed ", "podman passt crun", ""},
	{"apk", "apk add ", "podman crun", ""},
}

func checks(q wire.DoctorRequest) []wire.Check {
	var all []wire.Check
	// Whose runs it is about: of the own user when there is or can be one.
	own, name := ownUser(q.Entered), userName()
	if own.OK || own.Fix != "" {
		name = wire.User
	}
	_, absent := user.Lookup(name)
	podman, bus, crun := "", "", ""
	for _, i := range installers {
		if _, err := exec.LookPath(i.tool); err == nil {
			podman, crun = i.install+i.podman, i.install+"crun"
			if i.bus != "" {
				bus = i.install + i.bus
			}
			break
		}
	}

	limits := wire.Check{Name: "limits", OK: true, Text: "kept by the system"}
	if !scoped() {
		limits = wire.Check{Name: "limits", Optional: true, Text: "kept by watching the run, it may exceed them for a moment"}
		dir := or(os.Getenv("XDG_RUNTIME_DIR"), fmt.Sprintf("/run/user/%d", os.Getuid()))
		if _, err := exec.LookPath("systemd-run"); err == nil && !isRoot() && !isSocket(dir+"/bus") && bus != "" {
			limits.Fix, limits.Root = bus, true
		}
	}
	all = append(all, limits, own) // the user comes first, the rest needs it

	if output("busctl", "get-property", "org.freedesktop.login1", "/org/freedesktop/login1", "org.freedesktop.login1.Manager", "KillUserProcesses") == "b true" {
		if _, err := os.Stat("/var/lib/systemd/linger/" + name); err != nil {
			all = append(all, wire.Check{Name: "logout", Text: "this server ends the processes of a user at logout, so a run would not outlive the connection",
				Fix: "loginctl enable-linger " + quote(name), Root: true})
		}
	}

	if c := virtualMachines(); c != nil && name == wire.User {
		all = append(all, *c)
	}

	version := podmanVersion()
	if version == "" {
		c := wire.Check{Name: "Podman", Optional: true, Text: "not installed, " + forContainers, Fix: podman, Root: true}
		if podman == "" {
			c.Text += "; install the package `podman` of your system"
		}
		all = append(all, c)
	}
	if ids := subordinate(name); ids != "" && absent == nil { // a new user usually gets them at once
		all = append(all, wire.Check{Name: "user numbers", Optional: true, Text: "none are set aside for the containers of " + name + ", " + forContainers, Fix: ids, Root: true})
	}
	if version != "" {
		c := wire.Check{Name: "Podman", OK: true, Text: version}
		if err := podmanWorks(); err != nil {
			c = wire.Check{Name: "Podman", Optional: true, Text: version + " does not work: " + firstLine(err)}
		} else if runtime := output("podman", "info", "--format", "{{.Host.OCIRuntime.Name}}"); runtime == "runc" {
			c = wire.Check{Name: "Podman", Optional: true, Text: version + " works with runc, offlap needs crun", Fix: crun, Root: true}
		}
		all = append(all, c)
	}
	return all
}

func userName() string {
	if u, err := user.Current(); err == nil {
		return u.Username
	}
	return strconv.Itoa(os.Getuid())
}

// subordinate gives the command that sets numbers aside for the users inside containers, or
// nothing when the user has them.
func subordinate(name string) string {
	u, err := user.Lookup(name)
	if err != nil || u.Uid == "0" {
		return ""
	}
	next := int64(100000)
	var missing []string
	for file, flag := range map[string]string{"/etc/subuid": "--add-subuids", "/etc/subgid": "--add-subgids"} {
		data, _ := os.ReadFile(file)
		have := false
		for line := range strings.Lines(string(data)) {
			f := strings.Split(strings.TrimSpace(line), ":")
			if len(f) != 3 {
				continue
			}
			have = have || f[0] == name || f[0] == u.Uid
			from, _ := strconv.ParseInt(f[1], 10, 64)
			n, _ := strconv.ParseInt(f[2], 10, 64)
			next = max(next, from+n)
		}
		if !have {
			missing = append(missing, flag)
		}
	}
	if len(missing) == 0 {
		return ""
	}
	command := "usermod"
	for _, flag := range missing {
		command += fmt.Sprintf(" %s %d-%d", flag, next, next+65535)
	}
	return command + " " + quote(name)
}

func isSocket(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.Mode()&os.ModeSocket != 0
}
