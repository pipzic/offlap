package server

import (
	"encoding/binary"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
)

// ours tells whether a connection from this machine comes from a process of this user or of root.
func ours(c net.Conn) bool {
	from, ok := c.RemoteAddr().(*net.TCPAddr)
	to, ok2 := c.LocalAddr().(*net.TCPAddr)
	if !ok || !ok2 || from.IP.To4() == nil {
		return false
	}
	address := func(a *net.TCPAddr) string {
		return fmt.Sprintf("%08X:%04X", binary.NativeEndian.Uint32(a.IP.To4()), a.Port)
	}
	data, _ := os.ReadFile("/proc/net/tcp")
	for line := range strings.Lines(string(data)) {
		if f := strings.Fields(line); len(f) > 9 && f[1] == address(from) && f[2] == address(to) {
			if f[9] == "0" {
				return false // closed already, and then the system does not know whose it was
			}
			uid, err := strconv.Atoi(f[7])
			return err == nil && (uid == os.Getuid() || uid == 0)
		}
	}
	return false
}
