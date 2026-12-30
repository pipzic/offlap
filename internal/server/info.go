package server

import (
	"context"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/pipzic/offlap/internal/files"
	"github.com/pipzic/offlap/internal/wire"
)

// Programs worth knowing about before choosing a server.
var tools = []string{"git", "make", "cmake", "ninja", "gcc", "clang", "go", "rustc", "cargo", "python3", "uv", "node", "npm",
	"pnpm", "bun", "java", "ruby", "php", "swift", "docker"}

func output(name string, args ...string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c := exec.CommandContext(ctx, name, args...)
	c.WaitDelay = time.Second
	out, err := c.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// login is loginEnv once per process: a shell with many plugins starts slowly.
var login = sync.OnceValue(func() []string {
	env := loginEnv()
	os.Setenv("PATH", getenv(env, "PATH"))
	return env
})

func (h Home) info() *wire.ServerInfo {
	login()
	i := &wire.ServerInfo{OS: runtime.GOOS, Arch: runtime.GOARCH, CPUs: runtime.NumCPU(), Memory: totalMemory(),
		Disk: freeDisk(h.existing()), Limits: "watch", Active: h.active()}
	system(i)
	for _, t := range tools {
		p, err := exec.LookPath(t)
		if err != nil {
			continue
		}
		// Without the developer tools a Mac has stubs that only offer to install them.
		if runtime.GOOS == "darwin" && filepath.Dir(p) == "/usr/bin" && !developer() && t != "ruby" {
			continue
		}
		i.Tools = append(i.Tools, t)
	}
	var wg sync.WaitGroup
	wg.Go(func() { i.Internet = online() })
	wg.Go(func() {
		i.Sudo = os.Getuid() == 0 || os.Getenv("OFFLAP_NO_SUDO") == "" && exec.Command("sudo", "-n", "true").Run() == nil
	})
	wg.Go(func() {
		if scoped() {
			i.Limits = "system"
		}
	})
	wg.Go(func() { i.Podman = output("podman", "version", "--format", "{{.Client.Version}}") })
	wg.Go(func() { i.UsedBytes = files.Size(string(h)) })
	wg.Wait()
	return i
}

var developer = sync.OnceValue(func() bool { return exec.Command("/usr/bin/xcode-select", "-p").Run() == nil })

func (h Home) existing() string {
	if isDir(string(h)) {
		return string(h)
	}
	return filepath.Dir(string(h))
}

func online() bool {
	if runtime.GOOS == "darwin" {
		// Asks the system for a way there and connects to nothing: firewalls of a Mac show a question
		// for every new version of the helper that does.
		return strings.HasPrefix(output("/usr/sbin/scutil", "-r", "github.com"), "Reachable")
	}
	for _, a := range []string{"github.com:443", "1.1.1.1:443"} {
		if c, err := net.DialTimeout("tcp", a, 3*time.Second); err == nil {
			c.Close()
			return true
		}
	}
	return false
}
