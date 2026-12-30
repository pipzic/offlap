package server

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/pipzic/offlap/internal/wire"
)

func meminfo(key string) int64 {
	data, _ := os.ReadFile("/proc/meminfo")
	for line := range strings.Lines(string(data)) {
		if v, ok := strings.CutPrefix(line, key+":"); ok {
			kb, _ := strconv.ParseInt(strings.Fields(v)[0], 10, 64)
			return kb << 10
		}
	}
	return 0
}

func totalMemory() int64 { return meminfo("MemTotal") }

// Names QEMU gives to architectures, as images call them.
var emulated = map[string]string{"aarch64": "arm64", "x86_64": "amd64", "arm": "arm", "riscv64": "riscv64",
	"ppc64le": "ppc64le", "s390x": "s390x", "i386": "386"}

func system(i *wire.ServerInfo) {
	i.Free = meminfo("MemAvailable")
	i.System = "Linux"
	data, _ := os.ReadFile("/etc/os-release")
	for line := range strings.Lines(string(data)) {
		if v, ok := strings.CutPrefix(line, "PRETTY_NAME="); ok {
			i.System = strings.Trim(strings.TrimSpace(v), `"`)
		}
	}
	data, _ = os.ReadFile("/proc/cpuinfo")
	for line := range strings.Lines(string(data)) {
		if k, v, ok := strings.Cut(line, ":"); ok && strings.TrimSpace(k) == "model name" {
			i.CPU = strings.TrimSpace(v)
			break
		}
	}
	found, _ := filepath.Glob("/proc/sys/fs/binfmt_misc/*")
	for _, f := range found {
		name := strings.TrimPrefix(filepath.Base(f), "qemu-")
		if arch := emulated[name]; arch != "" && arch != i.Arch && name != filepath.Base(f) {
			i.Emulates = append(i.Emulates, arch)
		}
	}
}
