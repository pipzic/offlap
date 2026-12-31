package e2e

import (
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// The real thing: ssh to this machine, a new user, containers and virtual machines of that user, and
// all of it gone at the end. It needs a machine nobody minds, as in CI.
func TestOwnUser(t *testing.T) {
	if os.Getenv("CI") == "" || os.Getenv("OFFLAP_TEST_ADDRESS") != "" || runtime.GOOS != "linux" || exec.Command("sudo", "-n", "true").Run() != nil {
		t.Skip("it changes the machine")
	}
	t.Parallel()
	dir := t.TempDir()
	b := &box{T: t, dir: filepath.Join(dir, "project"), real: true}
	me, _ := user.Current()
	b.write("a.txt", "hello\n")
	b.write("../ssh", fmt.Sprintf("#!/bin/sh\nexec ssh -i %s/key -o IdentitiesOnly=yes -o StrictHostKeyChecking=no -o UserKnownHostsFile=%[1]s/known \"$@\"\n", dir))
	b.sh(`git init -q && git add -A && chmod 755 ../ssh && ssh-keygen -q -t ed25519 -N '' -C "$(id -un)@laptop" -f ../key
		mkdir -p ~/.ssh && chmod 700 ~/.ssh && cat ../key.pub >> ~/.ssh/authorized_keys && chmod 600 ~/.ssh/authorized_keys
		sudo -n systemctl start ssh`)
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "OFFLAP_") {
			b.env = append(b.env, kv)
		}
	}
	b.env = append(b.env, "XDG_CONFIG_HOME="+dir+"/config", "XDG_STATE_HOME="+dir+"/state", "OFFLAP_SSH="+dir+"/ssh")
	address := me.Username + "@127.0.0.1"
	b.ok("server", "add", "box", address)
	early := b.json(0, "run", "--json", "--", "echo", "early").ID

	if a := b.want(119, "setup"); !strings.Contains(a.err, "as root: id -u offlap") || !strings.Contains(a.err, "nothing is changed") {
		t.Errorf("without consent: %s", a.err)
	}
	if _, err := user.Lookup("offlap"); err == nil {
		t.Fatal("the user is there without consent")
	}
	// A user of that name that somebody else made stays as it is.
	b.sh("sudo -n useradd --no-create-home --comment theirs offlap")
	if a := b.offlap("setup", "--yes"); !strings.Contains(a.out, "was not made by offlap") || strings.Contains(a.err, "useradd") {
		t.Errorf("the user of somebody else: %s\n%s", a.out, a.err)
	}
	if a := b.offlap("setup", "--undo", "--yes"); a.code == 0 || exec.Command("id", "-u", "offlap").Run() != nil {
		t.Errorf("the user of somebody else is gone: %d %s", a.code, a.err)
	}
	b.sh("sudo -n userdel offlap")

	a := b.ok("setup", "--yes")
	t.Logf("%s\n%s", a.out, a.err)
	if a := b.ok("server", "list", "--json"); !strings.Contains(a.out, `"offlap@127.0.0.1"`) {
		t.Errorf("the address: %s", a.out)
	}
	if a := b.ok("doctor"); strings.Contains(a.out, "\n- ") || strings.Contains(a.out, "\nNO ") {
		t.Errorf("something is missing: %s", a.out)
	}
	if a := b.ok("setup"); !strings.Contains(a.err, "nothing to do") {
		t.Errorf("again: %s", a.err)
	}

	if a := b.ok("run", "--", "sh", "-c", "id -un; id -Gn; cat a.txt; grep -c 'offlap$' ~/.ssh/authorized_keys; grep -c "+me.Username+" ~/.ssh/authorized_keys"+"; true"); !strings.HasPrefix(a.out, "offlap\nofflap\nhello\n") || !strings.HasSuffix(a.out, "\n0\n") {
		t.Errorf("on the machine: %q", a.out)
	}
	if a := b.ok("logs", early); a.out != "early\n" {
		t.Errorf("a run from before: %q", a.out)
	}
	if r := b.json(123, "run", "--json", "--memory", "100M", "--", "awk", "BEGIN { while (1) a[n++] = n \" takes memory\" }"); r.Outcome != "memory" {
		t.Errorf("the limit of memory: %+v", r)
	}
	// The registry limits how much one address may take, so the image goes over from the other user.
	b.sh("podman image exists " + image + " || podman pull -q " + image + `
		podman save ` + image + ` | ../ssh offlap@127.0.0.1 env -u XDG_CONFIG_HOME -u XDG_RUNTIME_DIR podman load`)
	in := []string{"run", "--image", image, "--memory", "200M"}
	if a := b.ok(append(in, "--", "cat", "a.txt")...); a.out != "hello\n" {
		t.Errorf("in a container: %q", a.out)
	}
	if _, err := os.Stat("/dev/kvm"); err == nil {
		open := []string{"--podman=--device=/dev/kvm", "--", "sh", "-c", "exec 3<>/dev/kvm && echo open"}
		if a := b.ok(append(in, open...)...); a.out != "open\n" {
			t.Errorf("a virtual machine: %q", a.out)
		}
		// As at a start of the server: the device comes without the entry, and udev is told about it.
		b.sh(`echo 'a+ /dev/kvm - - - - group:offlap:---' | sudo -n systemd-tmpfiles --create -
			sudo -n udevadm trigger --action=add --settle /sys/class/misc/kvm`)
		if a := b.ok(append(in, open...)...); a.out != "open\n" {
			t.Errorf("a virtual machine after a start of the server: %q", a.out)
		}
	} else {
		t.Log("no /dev/kvm here")
	}

	a = b.ok("setup", "--undo", "--yes")
	t.Logf("%s", a.err)
	if out, _ := exec.Command("sh", "-c", "getent passwd offlap; getent group offlap; grep offlap /etc/subuid /etc/subgid; ls -d /home/offlap /etc/tmpfiles.d/offlap.conf /etc/udev/rules.d/90-offlap.rules 2>/dev/null; find /tmp /var/tmp -nouser 2>/dev/null").Output(); len(out) > 0 {
		t.Errorf("left: %s", out)
	}
	if a := b.ok("run", "--", "id", "-un"); a.out != me.Username+"\n" {
		t.Errorf("after undo: %q", a.out)
	}
	b.ok("clean", "--all", "--yes")
}
