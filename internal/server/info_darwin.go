package server

import (
	"os/exec"
	"strconv"
	"strings"
	"sync"

	"golang.org/x/sys/unix"

	"github.com/pipzic/offlap/internal/wire"
)

var totalMemory = sync.OnceValue(func() int64 {
	n, _ := unix.SysctlUint64("hw.memsize")
	return int64(n)
})

func system(i *wire.ServerInfo) {
	i.System = "macOS " + output("/usr/bin/sw_vers", "-productVersion")
	i.CPU, _ = unix.Sysctl("machdep.cpu.brand_string")
	// Pages the system can give at once.
	page := int64(16384)
	if n, err := unix.SysctlUint32("hw.pagesize"); err == nil {
		page = int64(n)
	}
	for line := range strings.Lines(output("/usr/bin/vm_stat")) {
		k, v, _ := strings.Cut(line, ":")
		switch k {
		case "Pages free", "Pages inactive", "Pages speculative", "Pages purgeable":
			n, _ := strconv.ParseInt(strings.Trim(v, " .\n"), 10, 64)
			i.Free += n * page
		}
	}
	if _, err := exec.LookPath("podman"); err == nil && i.Arch == "arm64" {
		i.Emulates = []string{"amd64"}
	}
}
