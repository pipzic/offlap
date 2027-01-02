package e2e

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fetch is a shell function that reads an address with whatever the system has.
const fetch = `fetch() { if command -v curl >/dev/null; then curl -sS "$1"; elif command -v wget >/dev/null; then wget -qO- "$1"; ` +
	`else python3 -c "import urllib.request,sys; sys.stdout.write(urllib.request.urlopen(sys.argv[1]).read().decode())" "$1"; fi; }; `

// laptopServer is something only the laptop can reach.
func laptopServer(t *testing.T) string {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/big" {
			io.CopyN(w, zeros{}, 3_000_000)
			return
		}
		fmt.Fprintf(w, "laptop %s\n", r.URL.Path)
	}))
	t.Cleanup(s.Close)
	return s.Listener.Addr().String()
}

type zeros struct{}

func (zeros) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = 'z'
	}
	return len(p), nil
}

func TestTunnel(t *testing.T) {
	b := newBox(t)
	at := laptopServer(t)
	a := b.ok("run", "--tunnel", "API="+at, "--env", "URL=http://${API}/env", "--", "sh", "-c",
		fetch+`fetch "http://$API/one"; fetch "$URL"; fetch "http://$API/big" | wc -c; for i in 1 2 3 4 5 6 7 8 9; do fetch "http://$API/$i" & done; wait`)
	if !strings.Contains(a.err, "through this laptop: keep it on") {
		t.Errorf("no word that the run needs the laptop: %s", a.err)
	}
	if !strings.HasPrefix(a.out, "laptop /one\nlaptop /env\n") || !strings.Contains(a.out, "3000000") || strings.Count(a.out, "laptop") != 11 {
		t.Errorf("%q\n%s", a.out, a.err)
	}
	// Started and left; the laptop comes back later.
	id := strings.TrimSpace(b.ok("run", "-d", "--tunnel", "API="+at, "--", "sh", "-c", fetch+`fetch "http://$API/later"`).out)
	time.Sleep(2 * time.Second)
	if a := b.ok("wait", id); a.out != "laptop /later\n" {
		t.Errorf("%q\n%s", a.out, a.err)
	}
	// Nothing listens there.
	l, _ := net.Listen("tcp", "127.0.0.1:0")
	l.Close()
	if a := b.offlap("run", "--tunnel", "API="+l.Addr().String(), "--", "sh", "-c", fetch+`fetch "http://$API/" || exit 9`); a.code != 9 || !strings.Contains(a.err, "cannot reach it") {
		t.Errorf("code %d\n%s", a.code, a.err)
	}
}

// The laptop goes away for good while the command needs something behind it.
func TestTunnelGone(t *testing.T) {
	b := newBox(t)
	if testing.Short() {
		t.Skip("needs a minute")
	}
	a := b.ok("run", "-d", "--tunnel", "API="+laptopServer(t), "--", "sh", "-c", fetch+`fetch "http://$API/" || exit 9`)
	if !strings.Contains(a.err, "needs this laptop") {
		t.Errorf("no word that the run needs the laptop: %s", a.err)
	}
	time.Sleep(65 * time.Second)
	if r := b.json(9, "wait", strings.TrimSpace(a.out), "--json"); !strings.Contains(strings.Join(r.Notes, " "), "the laptop was away") {
		t.Errorf("%+v", r)
	}
}

func TestData(t *testing.T) {
	b := newBox(t)
	dir := filepath.Join(filepath.Dir(b.dir), "models")
	mark := fmt.Sprint(time.Now().UnixNano())
	os.MkdirAll(filepath.Join(dir, "blobs"), 0o755)
	os.WriteFile(filepath.Join(dir, "blobs/x"), []byte(mark), 0o644)
	os.WriteFile(filepath.Join(dir, "token"), []byte("hidden"), 0o644)
	os.Symlink("blobs/x", filepath.Join(dir, "model"))
	line := `cat "$MODELS/model"; [ -e "$MODELS/token" ] && echo token; (echo x >> "$MODELS/blobs/x") 2>/dev/null; touch "$MODELS/lock"`
	for i := range 2 {
		a := b.ok("run", "--data", "MODELS="+dir, "--", "sh", "-c", line)
		if a.out != mark {
			t.Errorf("%q", a.out)
		}
		// Root can write there all the same; then the data is sent again.
		if sent := strings.Contains(a.err, "MODELS: sent"); sent != (i == 0) && os.Getuid() != 0 {
			t.Errorf("sent: %v at %d\n%s", sent, i, a.err)
		}
	}
	if a := b.ok("run", "--data", "ONE="+dir+"/blobs/x", "--", "sh", "-c", `cat "$ONE"`); a.out != mark {
		t.Errorf("%q", a.out)
	}
}

func TestGit(t *testing.T) {
	b := newBox(t)
	if !strings.Contains(b.ok("server", "list").out, "git") {
		t.Skip("the server has no git")
	}
	b.sh(`git config user.name t; git config user.email t@example.com; git commit -qm one; git tag v1.2; git worktree add -q ../second; cd ../second; echo more > more.txt; git add more.txt; git commit -qm two; echo changed >> a.txt`)
	line := `git describe --tags; git status --porcelain; git log --format=%s | tr '\n' ' '`
	if a := b.offlap("run", "--", "git", "log"); a.code == 0 {
		t.Error("the history was sent without --git")
	}
	if a := b.ok("run", "--git", "--", "sh", "-c", line); a.out != "v1.2\none " {
		t.Errorf("%q", a.out)
	}
	c := b.command("run", "--git", "--", "sh", "-c", line)
	c.Dir = filepath.Join(filepath.Dir(b.dir), "second")
	out, _ := c.Output()
	if s := string(out); !strings.HasPrefix(s, "v1.2-1-g") || !strings.HasSuffix(s, " M a.txt\ntwo one ") {
		t.Errorf("a second working tree: %q", s)
	}
}

func TestAllow(t *testing.T) {
	b := newBox(t)
	b.env = append(b.env, "KEY=value")
	b.write("offlap.toml", "secrets = ['KEY']\n[tasks.test]\nrun = 'echo $KEY'\n")
	if a := b.want(119, "run", "test"); !strings.Contains(a.err, "offlap allow") || !strings.Contains(a.err, "KEY") {
		t.Errorf("%s", a.err)
	}
	b.ok("allow")
	if a := b.ok("run", "test"); a.out != "value\n" {
		t.Errorf("%q", a.out)
	}
	b.write("offlap.toml", "secrets = ['KEY']\n[tasks.test]\nrun = 'echo $KEY'\ndata = {HOME_DIR = '~/.config'}\n")
	b.want(119, "run", "test")
}

func TestServices(t *testing.T) {
	b := newPodmanBox(t)
	at := laptopServer(t)
	b.write("offlap.toml", `
memory = "200M"
[services.DB]
image = "`+redis+`"
port = 6379
tmpfs = ["/data"]
memory = "200M"
[tasks.test]
image = "`+redis+`"
needs = ["DB"]
run = "redis-cli -u redis://$DB set a 1; redis-cli -u $URL get a"
env = {URL = "redis://${DB}/0"}
[tasks.native]
native = true
needs = ["DB"]
run = "bash ping.sh"
[tasks.both]
image = "`+redis+`"
needs = ["DB"]
run = "redis-cli -u redis://$DB ping; wget -qO- http://$API/in"
[tasks.broken]
image = "`+image+`"
needs = ["BAD"]
run = "true"
[services.BAD]
image = "`+image+`"
port = 1
command = ["sh", "-c", "echo cannot start; exit 3"]
`)
	// Two at once do not meet: each has a database of its own on the same port.
	second := strings.TrimSpace(b.ok("run", "-d", "test").out)
	if a := b.ok("run", "test"); a.out != "OK\n1\n" {
		t.Errorf("%q\n%s", a.out, a.err)
	}
	if a := b.ok("wait", second); a.out != "OK\n1\n" {
		t.Errorf("%q\n%s", a.out, a.err)
	}
	if a := b.ok("run", "--tunnel", "API="+at, "both"); a.out != "PONG\nlaptop /in\n" {
		t.Errorf("%q\n%s", a.out, a.err)
	}
	b.write("ping.sh", "#!/bin/bash\nexec 3<>/dev/tcp/${DB%:*}/${DB#*:}; echo PING >&3; head -n 1 <&3\n")
	if a := b.ok("run", "native"); a.out != "+PONG\r\n" {
		t.Errorf("%q\n%s", a.out, a.err)
	}
	r := b.json(122, "run", "broken", "--json")
	if !strings.Contains(r.Message, "BAD") || !strings.Contains(r.Message, "cannot start") {
		t.Errorf("%+v", r)
	}
	if out, _ := b.onServer("podman ps -a --format {{.Names}}"); strings.Contains(out, second) {
		t.Errorf("containers are left: %s", out)
	}
}

func TestContainerLinks(t *testing.T) {
	b := newPodmanBox(t)
	at := laptopServer(t)
	dir := filepath.Join(filepath.Dir(b.dir), "models")
	os.MkdirAll(dir, 0o755)
	os.WriteFile(filepath.Join(dir, "m"), []byte("model"), 0o644)
	a := b.ok("run", "--memory", "200M", "--image", image, "--tunnel", "API="+at, "--data", "MODELS="+dir, "--", "sh", "-c",
		`wget -qO- "http://$API/box"; cat "$MODELS/m"; echo " $MODELS"; wget -qO /dev/null https://github.com && echo internet`)
	if a.out != "laptop /box\nmodel /data/MODELS\ninternet\n" {
		t.Errorf("%q\n%s", a.out, a.err)
	}
}

// A command inside a run that goes on: the same files, services and variables, its own code.
func TestExec(t *testing.T) {
	b := newPodmanBox(t)
	b.write("offlap.toml", `
memory = "200M"
image = "`+redis+`"
[services.DB]
image = "`+redis+`"
port = 6379
tmpfs = ["/data"]
memory = "200M"
podman = ["--cap-add=NET_RAW", "--env=EXTRA=yes"]
ready = "[ \"$EXTRA\" = yes ] && redis-cli ping"
[tasks.stand]
needs = ["DB"]
dir = "sub"
env = { WHO = "stand" }
run = "echo up > state; sleep 300"
`)
	b.write("sub/a.txt", "a")
	id := strings.TrimSpace(b.ok("run", "-d", "stand").out)
	b.until("the stand is up", func() bool { return b.offlap("exec", id, "--", "cat", "state").out == "up\n" })
	if a := b.ok("exec", id, "--", `redis-cli -u redis://$DB set k "it's $WHO" && echo two > state`); a.out != "OK\n" {
		t.Errorf("%q %s", a.out, a.err)
	}
	if a := b.ok("exec", "--", "sh", "-c", `redis-cli -u redis://$DB get k; cat state; echo "$1"`, "sh", `a "b" $c`); a.out != "it's stand\ntwo\na \"b\" $c\n" {
		t.Errorf("%q %s", a.out, a.err)
	}
	if a := b.offlap("exec", id, "--", "sh", "-c", "exit 7"); a.code != 7 {
		t.Errorf("code %d %s", a.code, a.err)
	}
	b.want(119, "exec", id)
	b.ok("stop", id)
	b.want(123, "wait", id)
	if a := b.want(119, "exec", id, "--", "true"); !strings.Contains(a.err, "does not go now") {
		t.Error(a.err)
	}
	native := strings.TrimSpace(b.ok("run", "-d", "--native", "--", "sleep", "60").out)
	if a := b.want(119, "exec", native, "--", "true"); !strings.Contains(a.err, "on the machine itself") {
		t.Error(a.err)
	}
	b.ok("stop", native)
}
