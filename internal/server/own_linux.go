package server

import (
	"encoding/binary"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/pipzic/offlap/internal/wire"
)

// The runs get a user of their own on the server. offlap makes it, gives it what the runs need and
// can take all of it away again; users and groups that were there before stay as they are.

// aKey is a key in authorized_keys. What stands before it are its limits, what stands after it is a
// comment, often a name.
const aKey = `^([^#].*[ ,])?((ssh|ecdsa|sk)-[^ ]+ +AAAA[A-Za-z0-9+/=]+).*`

var keyLine = regexp.MustCompile(`(?m)` + aKey)

const (
	makeUser = `id -u ` + wire.User + ` >/dev/null 2>&1 || useradd --create-home --user-group --password '*' ` +
		`--shell "$(command -v bash || echo /bin/sh)" --comment '` + wire.UserMark + `' ` + wire.User

	// The new user writes into its own directory itself: root would follow any link there.
	letIn = `sed -En 's!` + aKey + `!\1\2 offlap!p' %s | su - ` + wire.User + ` -c 'umask 077 && mkdir -p .ssh && ` +
		`cat >> .ssh/authorized_keys && sort -u -o .ssh/authorized_keys .ssh/authorized_keys'`

	// The group of the device stays as it is. The device is made anew at every start of the server,
	// mostly after systemd-tmpfiles had its turn, so udev calls it once more.
	giveKVM = `echo 'a+ ` + kvm + ` - - - - group:` + wire.User + `:rw' > /etc/tmpfiles.d/offlap.conf && ` +
		`systemd-tmpfiles --create /etc/tmpfiles.d/offlap.conf` + "\n" +
		`if command -v udevadm >/dev/null; then mkdir -p /etc/udev/rules.d && ` +
		`echo 'KERNEL=="kvm", SUBSYSTEM=="misc", RUN+="'"$(command -v systemd-tmpfiles)"' --create /etc/tmpfiles.d/offlap.conf"' ` +
		`> /etc/udev/rules.d/90-offlap.rules; udevadm control --reload || true; fi`
)

// ownDirs forgets directories of another user. /etc/environment, su and sudo may pass them on; Podman
// and systemd would fail on them.
func ownDirs() {
	for _, name := range []string{"XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME"} {
		if dir := os.Getenv(name); dir != "" && unix.Access(dir, unix.R_OK|unix.X_OK) == unix.EACCES {
			os.Unsetenv(name)
		}
	}
	mine := func(dir string) bool {
		var st unix.Stat_t
		return unix.Stat(dir, &st) == nil && int(st.Uid) == os.Getuid()
	}
	if dir := os.Getenv("XDG_RUNTIME_DIR"); dir == "" || mine(dir) {
		return
	}
	os.Unsetenv("XDG_RUNTIME_DIR")
	os.Unsetenv("DBUS_SESSION_BUS_ADDRESS")
	if dir := "/run/user/" + strconv.Itoa(os.Getuid()); mine(dir) {
		os.Setenv("XDG_RUNTIME_DIR", dir)
	}
}

// ownUser tells whether the runs have it. entered means that the caller can log in as it already.
func ownUser(entered bool) wire.Check {
	c := wire.Check{Name: wire.OwnUser, OK: true, Text: "runs work as " + wire.User}
	if userName() == wire.User {
		return c
	}
	u, err := user.Lookup(wire.User)
	if err == nil && entered {
		return c
	}
	c = wire.Check{Name: wire.OwnUser, Optional: true, Text: "runs work as " + userName() + " and reach the files of that user"}
	if err == nil && u.Name != wire.UserMark {
		c.Text += "; the user " + wire.User + " of this server was not made by offlap, so it stays as it is"
		return c
	}
	home, _ := os.UserHomeDir()
	keys := filepath.Join(home, ".ssh", "authorized_keys")
	if data, err := os.ReadFile(keys); err != nil || !keyLine.Match(data) {
		c.Text += "; ~/.ssh/authorized_keys has no key that could let you in as " + wire.User
		return c
	}
	c.Text += "; setup makes the user " + wire.User + " for them, with the same SSH keys"
	c.Fix, c.Root = makeUser+"\n"+strings.Replace(letIn, "%s", quote(keys), 1), true
	if _, err := exec.LookPath("apk"); err == nil {
		c.Fix = "apk add shadow\n" + c.Fix // brings useradd
	}
	return c
}

// virtualMachines tells whether the user of the runs may use the device for them, nothing when there
// is no such device.
func virtualMachines() *wire.Check {
	st, err := os.Stat(kvm)
	if err != nil {
		return nil
	}
	c := &wire.Check{Name: "machines", OK: true, Text: "runs may start virtual machines"}
	if userName() == wire.User && mayUse(kvm) || st.Mode().Perm()&0o006 == 0o006 || granted(kvm, wire.User) {
		return c
	}
	c = &wire.Check{Name: "machines", Optional: true, Text: "runs may not use " + kvm + ", only needed to start virtual machines"}
	if _, err := exec.LookPath("systemd-tmpfiles"); err == nil {
		c.Fix, c.Root = giveKVM, true
	}
	return c
}

// granted tells whether a file has an entry of its own for the group, with the right to read and write.
func granted(path, group string) bool {
	g, err := user.LookupGroup(group)
	if err != nil {
		return false
	}
	buf := make([]byte, 4096)
	n, err := unix.Getxattr(path, "system.posix_acl_access", buf)
	if err != nil {
		return false
	}
	const groupEntry = 0x08
	for e := buf[min(4, n):n]; len(e) >= 8; e = e[8:] { // a version, then entries: kind, rights, number
		id := strconv.Itoa(int(binary.LittleEndian.Uint32(e[4:])))
		if binary.LittleEndian.Uint16(e) == groupEntry && binary.LittleEndian.Uint16(e[2:])&6 == 6 && id == g.Gid {
			return true
		}
	}
	return false
}
