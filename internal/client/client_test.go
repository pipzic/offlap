package client

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pipzic/offlap/internal/files"
)

func TestValues(t *testing.T) {
	for text, want := range map[string]int64{"": 0, "500M": 500 << 20, "4g": 4 << 30, "1.5GB": 3 << 29, "2 GiB": 2 << 30,
		"33554432": 32 << 20, "4": -1, "lots": -1, "-1G": -1, "0": -1} {
		if got, err := ParseSize(text); got != want && (want >= 0 || err == nil) {
			t.Errorf("%q: %d %v", text, got, err)
		}
	}
	for text, want := range map[string]time.Duration{"": 0, "90s": 90 * time.Second, "1h30m": 90 * time.Minute, "10": -1, "0s": -1} {
		if got, err := ParseTime(text); got != want && (want >= 0 || err == nil) {
			t.Errorf("%q: %s %v", text, got, err)
		}
	}
}

func TestSettings(t *testing.T) {
	top := Settings{Image: "python:3.14", Memory: "1G", Env: map[string]string{"A": "1", "B": "2"}, Get: []string{"x"}}
	got := top.With(Settings{Native: true, Env: map[string]string{"B": "3"}, Get: []string{}})
	if got.Image != "" || !got.Native || got.Memory != "1G" || got.Env["A"]+got.Env["B"] != "13" || len(got.Get) != 0 {
		t.Errorf("%+v", got)
	}
	if top.Env["B"] != "2" {
		t.Error("the settings of the project were changed")
	}
	argv, _ := Settings{Run: "go test\n"}.Command([]string{"-run", "A B"})
	if strings.Join(argv, "|") != `sh|-c|go test "$@"|sh|-run|A B` {
		t.Errorf("%q", argv)
	}
	if (Settings{Image: "a", Native: true}).Check() == nil {
		t.Error("both an image and native were taken")
	}
}

func TestUnknownSetting(t *testing.T) {
	for text, want := range map[string]string{
		"[tasks.a]\ncommand = \"x\"\n":  "line 2: unknown setting \"tasks.a.command\"; the command of a task is `run`",
		"[services.a]\nrun = [\"x\"]\n": "line 2: unknown setting \"services.a.run\"; the command of a service is `command`",
		"[tasks.a]\nmemry = \"1G\"\n":   "line 2: unknown setting \"tasks.a.memry\"",
	} {
		p := &Project{Root: t.TempDir()}
		os.WriteFile(filepath.Join(p.Root, ProjectFile), []byte(text), 0o644)
		if err := p.read(); err == nil || !strings.HasSuffix(err.Error(), want) {
			t.Errorf("%q: %v", text, err)
		}
	}
}

func TestList(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	root := t.TempDir()
	for _, p := range []string{"a.go", ".gitignore", ".env", ".env.example", "deep/x.pem", "new.txt", "ignored/big.bin",
		"node_modules/m.js", "gone.txt", "тест.txt", "-dash", "sp ace"} {
		os.MkdirAll(filepath.Dir(filepath.Join(root, p)), 0o755)
		os.WriteFile(filepath.Join(root, p), []byte(p), 0o644)
	}
	os.WriteFile(filepath.Join(root, ".gitignore"), []byte("ignored/\n"), 0o644)
	for _, args := range [][]string{{"init", "-q"}, {"add", "a.go", ".env", "deep", "gone.txt"}} {
		c := exec.Command("git", args...)
		c.Dir = root
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("%s", out)
		}
	}
	os.Remove(filepath.Join(root, "gone.txt"))
	check := func(include, exclude []string, want, secrets string) {
		t.Helper()
		l, err := List(root, include, exclude, false)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, f := range l.Files {
			got = append(got, f.Path)
		}
		if strings.Join(got, "|") != want || strings.Join(l.Secrets, "|") != secrets {
			t.Errorf("include %q exclude %q:\n%q %q", include, exclude, got, l.Secrets)
		}
	}
	check(nil, nil, "-dash|.env.example|.gitignore|a.go|new.txt|sp ace|тест.txt", ".env|deep/x.pem")
	check([]string{"ignored", ".env"}, []string{"*.txt", "-dash"}, ".env|.env.example|.gitignore|a.go|ignored/big.bin|sp ace", "deep/x.pem")
	check([]string{"*.bin"}, []string{"*.txt", "-dash"}, ".env.example|.gitignore|a.go|ignored/big.bin|sp ace", ".env|deep/x.pem")
	if _, err := List(root, []string{"../x"}, nil, false); err == nil {
		t.Error("a file outside the project was taken")
	}
	// A second look takes the hashes from the cache and still sees a change.
	os.WriteFile(filepath.Join(root, "a.go"), []byte("b.go"), 0o644)
	os.Chtimes(filepath.Join(root, "a.go"), time.Now(), time.Now().Add(time.Second))
	before, _ := List(root, nil, nil, false)
	os.WriteFile(filepath.Join(root, "a.go"), []byte("c.go"), 0o644)
	after, _ := List(root, nil, nil, false)
	if before.Files[3].Hash == after.Files[3].Hash {
		t.Error("a change of the same size was missed")
	}
}

func TestLooksSecret(t *testing.T) {
	for p, want := range map[string]bool{"id_work": true, "x/ID_RSA": true, "id_map.go": false, ".ENV": true, ".env.example": false,
		"gcp-credentials-prod.json": true, "client_secret_1.json": true, "a/.docker/config.json": true, "config.json": false,
		"key.go": false, "Server.KEY": true, "putty.ppk": true} {
		if looksSecret(p) != want {
			t.Errorf("%s: %v", p, !want)
		}
	}
}

func TestPublicPEM(t *testing.T) {
	p := filepath.Join(t.TempDir(), "a.pem")
	block := func(kind string) string { return "-----BEGIN " + kind + "-----\nAAAA\n-----END " + kind + "-----\n" }
	for text, want := range map[string]bool{
		block("PUBLIC KEY"): true, block("CERTIFICATE") + block("CERTIFICATE"): true, "": false, "AAAA": false,
		block("PRIVATE KEY"): false, block("CERTIFICATE") + block("EC PRIVATE KEY"): false, block("OPENSSH PRIVATE KEY"): false,
		block("SOMETHING NEW"): false, block("PUBLIC KEY") + "PRIVATE": false,
	} {
		os.WriteFile(p, []byte(text), 0o600)
		if publicPEM(p) != want {
			t.Errorf("%q: %v", text, !want)
		}
	}
}

func TestIncludeThroughLink(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	root, other := t.TempDir(), t.TempDir()
	os.WriteFile(filepath.Join(other, "private"), nil, 0o600)
	os.WriteFile(filepath.Join(root, "a"), nil, 0o600)
	os.Symlink(other, filepath.Join(root, "link"))
	if l, err := List(root, []string{"link/private"}, nil, false); err == nil {
		t.Errorf("a file outside the project was taken: %+v", l.Files)
	}
}

func TestWishes(t *testing.T) {
	root := t.TempDir()
	os.WriteFile(filepath.Join(root, ProjectFile), []byte("git = true\ninclude = ['.env', \"a\\u001b[2Kb\"]\n[data]\nD = 'link'\n"), 0o600)
	first, second := t.TempDir(), t.TempDir()
	os.Symlink(first, filepath.Join(root, "link"))
	wishes := func() string {
		p, err := FindProject(root)
		if err != nil {
			t.Fatal(err)
		}
		return strings.Join(p.Wishes(), "\n")
	}
	was := wishes()
	real, _ := filepath.EvalSymlinks(first)
	for _, want := range []string{"history", ".env", real} {
		if !strings.Contains(was, want) {
			t.Errorf("no %q in\n%s", want, was)
		}
	}
	if strings.Contains(was, "\x1b") {
		t.Errorf("a control character is shown: %q", was)
	}
	os.Remove(filepath.Join(root, "link"))
	os.Symlink(second, filepath.Join(root, "link"))
	if wishes() == was {
		t.Error("the data are from another place and the wish is the same")
	}
}

func TestGuarded(t *testing.T) {
	root := t.TempDir()
	for _, p := range []string{"tracked", "new", "ignored"} {
		os.WriteFile(filepath.Join(root, p), nil, 0o600)
	}
	os.WriteFile(filepath.Join(root, ".gitignore"), []byte("ignored\n"), 0o600)
	for _, args := range [][]string{{"init", "-q"}, {"add", "tracked"}} {
		if out, err := exec.Command("git", append([]string{"-C", root}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("%s", out)
		}
	}
	for _, named := range []bool{false, true} {
		f, err := Guarded(root, named, []string{"ignored"})
		if err != nil {
			t.Fatal(err)
		}
		for p, want := range map[string]bool{"tracked": true, "Tracked": true, "new": !named, "ignored": !named, "fresh": false, "x/.env": true} {
			if f(p) != want {
				t.Errorf("named %v, %s: %v", named, p, !want)
			}
		}
	}
	if f, err := Guarded(filepath.Join(root, "no", "such"), true, nil); err != nil || f("tracked") {
		t.Error("a directory that is not there: ", err)
	}
}

func TestOwnAddress(t *testing.T) {
	for address, want := range map[string]string{
		"me@box.example.com": "offlap@box.example.com", "box": "offlap@box", "ssh://me@box:2222": "ssh://offlap@box:2222",
		"ssh://box": "ssh://offlap@box", "me@corp@gate": "offlap@gate", "offlap@box": "offlap@box",
	} {
		own := Server{Name: "b", Address: address}.Own()
		if own.Address != want || own.Admin != address || own.Administrator().Address != address || own.Own() != own {
			t.Errorf("%s: %+v", address, own)
		}
	}
}

func TestAbsent(t *testing.T) {
	root := t.TempDir()
	for _, p := range []string{"sent.sh", "sub/a.sh", "sub/.env", ".venv/bin/pytest", "target/app", "dist/x"} {
		os.MkdirAll(filepath.Dir(filepath.Join(root, p)), 0o755)
		os.WriteFile(filepath.Join(root, p), nil, 0o644)
	}
	l := &Listing{root: root, Files: files.Manifest{{Path: "sent.sh"}}}
	words := []string{"sh", "sub/a.sh", "./sub/a.sh", "sent.sh", "sub", "none.sh", "/etc/passwd", "../x", ".venv/bin/pytest", "target/app", "dist/x", "sub/.env"}
	if got := strings.Join(l.Absent("", words, []string{"dist/*"}), " "); got != "sub/a.sh sub/.env" {
		t.Error(got)
	}
	if got := strings.Join(l.Absent("sub", []string{"a.sh", "../sent.sh"}, nil), " "); got != "sub/a.sh" {
		t.Error(got)
	}
}
