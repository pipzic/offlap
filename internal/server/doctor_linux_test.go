package server

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

func TestWantsKVM(t *testing.T) {
	for option, want := range map[string]bool{
		"--device=/dev/kvm": true, "--device=/dev/kvm:/dev/kvm:rw": true, "--device=/dev/net/tun": false, "--env=A=/dev/kvm": false,
	} {
		if got := wantsKVM([]string{"--cap-add=NET_ADMIN", option}); got != want {
			t.Errorf("%s: %v", option, got)
		}
	}
}

// The keys go to the own user with their limits and without the names of people.
func TestKeysWithoutNames(t *testing.T) {
	in := `# ssh-ed25519 AAAAold gone
ssh-ed25519 AAAAC3Nz+/= me@laptop
from="10.0.0.0/8,192.0.2.1",no-pty ssh-rsa AAAAB3Nz second key of me
ecdsa-sha2-nistp256 AAAAE2Vj
sk-ssh-ed25519@openssh.com AAAAGnNr me

words that are no key
`
	want := `ssh-ed25519 AAAAC3Nz+/= offlap
from="10.0.0.0/8,192.0.2.1",no-pty ssh-rsa AAAAB3Nz offlap
ecdsa-sha2-nistp256 AAAAE2Vj offlap
sk-ssh-ed25519@openssh.com AAAAGnNr offlap
`
	line, _, _ := strings.Cut(letIn, " %s |")
	c := exec.Command("sh", "-c", line)
	c.Stdin = strings.NewReader(in)
	if out, err := c.CombinedOutput(); err != nil || string(out) != want {
		t.Errorf("%v\n%s", err, out)
	}
	if !keyLine.MatchString(in) || keyLine.MatchString("# ssh-ed25519 AAAAold gone\nwords\n") {
		t.Error("keys are not recognized")
	}
}

func TestOwnDirs(t *testing.T) {
	if isRoot() {
		t.Skip("root may enter everything")
	}
	closed, mine := t.TempDir(), t.TempDir()
	os.Chmod(closed, 0)
	t.Setenv("XDG_CONFIG_HOME", closed+"/config")
	t.Setenv("XDG_DATA_HOME", mine)
	t.Setenv("XDG_CACHE_HOME", mine+"/new")
	t.Setenv("XDG_RUNTIME_DIR", "/")
	ownDirs()
	if os.Getenv("XDG_CONFIG_HOME") != "" || os.Getenv("XDG_DATA_HOME") != mine || os.Getenv("XDG_CACHE_HOME") != mine+"/new" || os.Getenv("XDG_RUNTIME_DIR") == "/" {
		t.Errorf("%q", os.Environ())
	}
}
