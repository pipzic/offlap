// Package e2e runs the real offlap against a server. By default the server is this machine behind
// a stand-in for ssh, which can also break the connection. With OFFLAP_TEST_ADDRESS it is a real one
// (and OFFLAP_TEST_SSH may name another ssh to reach it).
package e2e

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"
)

var bin, fake string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "offlap-e2e-")
	if err != nil {
		panic(err)
	}
	must := func(c *exec.Cmd) {
		c.Dir = ".."
		if out, err := c.CombinedOutput(); err != nil {
			fmt.Printf("%v: %v\n%s", c.Args, err, out)
			os.Exit(1)
		}
	}
	bin = os.Getenv("OFFLAP_TEST_BIN")
	if bin == "" {
		must(exec.Command("scripts/build.sh"))
		bin, _ = filepath.Abs("../dist/offlap")
	}
	if os.Getenv("OFFLAP_TEST_ADDRESS") == "" {
		fake = filepath.Join(dir, "ssh")
		must(exec.Command("go", "build", "-o", fake, "./e2e/fakessh"))
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

// box is a laptop with a project and a server.
type box struct {
	*testing.T
	dir, server string
	env         []string
	real        bool
}

type answer struct {
	code     int
	out, err string
	took     time.Duration
}

func newBox(t *testing.T) *box {
	t.Parallel()
	dir := t.TempDir()
	dir, _ = filepath.EvalSymlinks(dir)
	b := &box{T: t, dir: filepath.Join(dir, "project"), server: filepath.Join(dir, "server")}
	for _, kv := range os.Environ() {
		if name, _, _ := strings.Cut(kv, "="); name != "CLAUDECODE" && !strings.HasPrefix(name, "CODEX") && !strings.HasPrefix(name, "OFFLAP_") && name != "AI_AGENT" {
			b.env = append(b.env, kv)
		}
	}
	b.env = append(b.env, "XDG_CONFIG_HOME="+dir+"/config", "XDG_STATE_HOME="+dir+"/state")
	address := os.Getenv("OFFLAP_TEST_ADDRESS")
	if b.real = address != ""; !b.real {
		address = "me@test"
		b.env = append(b.env, "OFFLAP_SSH="+fake, "OFFLAP_TEST_SERVER="+b.server, "OFFLAP_TEST_DOWN="+dir+"/down")
	}
	if ssh := os.Getenv("OFFLAP_TEST_SSH"); b.real && ssh != "" {
		b.env = append(b.env, "OFFLAP_SSH="+ssh)
	}
	b.write("a.txt", "hello\n")
	b.sh("git init -q && git add -A")
	b.ok("server", "add", "box", address)
	t.Cleanup(func() {
		if !b.real {
			b.offlap("clean", "--all", "--yes")
			if out, _ := exec.Command("pgrep", "-fl", b.server).Output(); len(out) > 0 {
				t.Errorf("left running:\n%s", out)
			}
		} else {
			b.offlap("clean", "--yes")
		}
	})
	return b
}

func (b *box) write(name, text string) {
	b.Helper()
	p := filepath.Join(b.dir, name)
	os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
		b.Fatal(err)
	}
}

func (b *box) read(name string) string {
	data, _ := os.ReadFile(filepath.Join(b.dir, name))
	return string(data)
}

func (b *box) sh(script string) {
	b.Helper()
	c := exec.Command("sh", "-c", script)
	c.Dir = b.dir
	if out, err := c.CombinedOutput(); err != nil {
		b.Fatalf("%s: %v\n%s", script, err, out)
	}
}

func (b *box) command(args ...string) *exec.Cmd {
	c := exec.Command(bin, args...)
	c.Dir, c.Env = b.dir, b.env
	return c
}

func (b *box) offlap(args ...string) answer {
	b.Helper()
	var out, errs bytes.Buffer
	c := b.command(args...)
	c.Stdout, c.Stderr = &out, &errs
	began := time.Now()
	c.Run()
	return answer{c.ProcessState.ExitCode(), out.String(), errs.String(), time.Since(began)}
}

func (b *box) want(code int, args ...string) answer {
	b.Helper()
	a := b.offlap(args...)
	if a.code != code {
		b.Fatalf("offlap %q: code %d, want %d\n%s\n%s", args, a.code, code, a.out, a.err)
	}
	return a
}

func (b *box) ok(args ...string) answer { b.Helper(); return b.want(0, args...) }

type result struct {
	ID       string   `json:"id"`
	State    string   `json:"state"`
	Outcome  string   `json:"outcome"`
	ExitCode *int     `json:"exit_code"`
	Message  string   `json:"message"`
	Notes    []string `json:"notes"`
	WaitsFor []string `json:"waits_for"`
	WaitsWhy string   `json:"waits_why"`
	Tail     []string `json:"tail"`
	Seconds  float64  `json:"seconds"`
	Results  []struct{ Path, SHA256, Left string }
}

func (b *box) json(code int, args ...string) result {
	b.Helper()
	a := b.want(code, args...)
	var r result
	if err := json.Unmarshal([]byte(a.out), &r); err != nil {
		b.Fatalf("offlap %q: %v\n%s", args, err, a.out)
	}
	return r
}

func (b *box) until(what string, f func() bool) {
	b.Helper()
	for range 150 {
		if f() {
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	b.Fatalf("did not happen: %s", what)
}

// awkward are arguments that a shell on the way would change.
var awkward = []string{"a b", `"q"`, "$HOME", "it's", "*", `\n`, "", "[x]", "ü"}

func TestCommand(t *testing.T) {
	b := newBox(t)
	a := b.want(7, append([]string{"run", "--", "sh", "-c", `printf '<%s>\n' "$@"; echo problem >&2; exit 7`, "sh"}, awkward...)...)
	want := "<" + strings.Join(awkward, ">\n<") + ">\nproblem\n"
	if a.out != want {
		t.Errorf("got %q, want %q", a.out, want)
	}
	b.write("sub/dir/x", "deep\n")
	c := b.command("run", "cat x && pwd")
	c.Dir = filepath.Join(b.dir, "sub/dir")
	out, err := c.Output()
	if err != nil || !strings.HasPrefix(string(out), "deep\n") || !strings.HasSuffix(string(out), "/files/sub/dir\n") {
		t.Errorf("in a subdirectory: %v %q", err, out)
	}
	if a := b.want(127, "run", "--", "no-such-command"); !strings.Contains(a.out, "no such command") {
		t.Errorf("no explanation: %q", a.out)
	}
	b.want(119, "run")
	b.want(119, "help", "no-such-word")
	if r := b.json(119, "run", "--json", "--nope"); r.Outcome != "wrong-call" {
		t.Errorf("%+v", r)
	}
	if r := b.json(120, "run", "--json", "exit 120"); r.Outcome != "failed" || *r.ExitCode != 120 {
		t.Errorf("%+v", r)
	}
	b.want(119, "run", "--memory", "lots", "--", "true")
	b.want(119, "run", "--unknown", "--", "true")
}

func TestScript(t *testing.T) {
	b := newBox(t)
	c := b.command("run", "--script", "-", "one", "two words")
	c.Stdin = strings.NewReader("#!/bin/sh\necho \"$# $2\"\ncat a.txt\nexit 3\n")
	out, _ := c.Output()
	if string(out) != "2 two words\nhello\n" || c.ProcessState.ExitCode() != 3 {
		t.Errorf("code %d, %q", c.ProcessState.ExitCode(), out)
	}
}

func TestRepeat(t *testing.T) {
	b := newBox(t)
	for i := range 300 {
		b.write(fmt.Sprintf("many/%d.txt", i), fmt.Sprint("file ", i))
	}
	b.write("gone.txt", "gone")
	b.ok("run", "--", "sh", "-c", "touch extra; mkdir -p .venv node_modules/x; echo 1 > .venv/kept; echo changed > a.txt")
	os.Remove(filepath.Join(b.dir, "gone.txt"))
	fresh := fmt.Sprint("new", time.Now().UnixNano()) // not on the server from an earlier test
	b.write("many/7.txt", fresh)
	a := b.ok("run", "--", "sh", "-c", "cat a.txt many/7.txt .venv/kept; ls; ls many | wc -l")
	if !strings.Contains(a.err, "sent 1 file,") {
		t.Errorf("more than the change was sent: %s", a.err)
	}
	got := strings.Join(strings.Fields(a.out), " ")
	if got != "hello "+fresh+"1 a.txt many node_modules 300" {
		t.Errorf("the directory is not as on the laptop: %q", got)
	}
	if a := b.ok("run", "--fresh", "--", "ls", "-A"); strings.TrimSpace(a.out) != "a.txt\nmany" {
		t.Errorf("--fresh left something: %q", a.out)
	}
	if !b.real && a.took > 3*time.Second {
		t.Errorf("a repeated run took %s", a.took)
	}
}

// The files were sent over a connection that is older than the time to wait.
func TestWait(t *testing.T) {
	b := newBox(t)
	for _, how := range [][]string{{"--full"}, {"--short"}, {"--json"}} {
		args := append([]string{"run", "--wait", "1s"}, how...)
		a := b.want(121, append(args, "--", "sh", "-c", "echo begun; sleep 30")...)
		if a.took > 15*time.Second {
			t.Errorf("%s: --wait 1s took %s", how[0], a.took)
		}
		if !strings.Contains(a.out, "begun") {
			t.Errorf("%s: no output: %q", how[0], a.out)
		}
		b.ok("stop", "last")
	}
	c := b.command("run", "--", "sleep", "30")
	begun := time.Now()
	c.Start()
	time.Sleep(3 * time.Second)
	c.Process.Signal(os.Interrupt)
	c.Wait()
	if took := time.Since(begun); c.ProcessState.ExitCode() != 121 || took > 15*time.Second {
		t.Errorf("interrupted: code %d after %s", c.ProcessState.ExitCode(), took)
	}
	b.ok("stop", "last")
}

func TestLaptopGone(t *testing.T) {
	b := newBox(t)
	id := strings.TrimSpace(b.ok("run", "-d", "--get", "out/*", "--", "sh", "-c",
		"for i in 1 2 3 4 5; do echo line $i; sleep 1; done; mkdir -p out; echo made > out/file; exit 5").out)
	if r := b.json(121, "wait", id, "--wait", "1s", "--json"); r.State == "done" {
		t.Errorf("state %q", r.State)
	}
	// A client that is killed in the middle.
	c := b.command("wait", id)
	c.Start()
	time.Sleep(time.Second)
	c.Process.Kill()
	c.Wait()
	a := b.want(5, "wait", id)
	if a.out != "line 1\nline 2\nline 3\nline 4\nline 5\n" {
		t.Errorf("output: %q", a.out)
	}
	if b.read("out/file") != "made\n" {
		t.Error("the result did not come")
	}
	if a := b.ok("logs", id, "--grep", "[24]$"); a.out != "2:line 2\n4:line 4\n" {
		t.Errorf("grep: %q", a.out)
	}
	if a := b.ok("logs", "--tail", "2"); a.out != "line 4\nline 5\n" {
		t.Errorf("tail: %q", a.out)
	}
	if a := b.ok("logs", id, "--from", "21"); a.out != "line 4\nline 5\n" {
		t.Errorf("from: %q", a.out)
	}
	if a := b.ok("list"); !strings.Contains(a.out, id) || !strings.Contains(a.out, "failed (5)") {
		t.Errorf("list: %s", a.out)
	}
}

func TestSecrets(t *testing.T) {
	b := newBox(t)
	value := fmt.Sprintf("hidden-%d", time.Now().UnixNano())
	b.write(".env", "TOKEN="+value)
	b.write("deep/server.key", value)
	b.write("ignored.txt", value)
	b.write(".gitignore", "ignored.txt\n")
	b.sh("git add -f .env")
	b.env = append(b.env, "MY_TOKEN="+value)
	if a := b.ok("files"); strings.Contains(a.out, "key") || strings.Contains(a.out, "ignored.txt") || strings.Contains(a.out, ".env") {
		t.Errorf("files: %s", a.out)
	}
	script := `[ "$MY_TOKEN" = "$(cat a.txt)" ] && echo same; ls -A; ps -axww -o args > .ps; echo "seen $(grep -c -f a.txt .ps)"; rm .ps`
	b.write("a.txt", value)
	a := b.ok("run", "--secret", "MY_TOKEN", "--", "sh", "-c", script)
	if !strings.HasPrefix(a.out, "same\n") || !strings.HasSuffix(a.out, "seen 0\n") || strings.Contains(a.out, value) || strings.Contains(a.out, "server.key") {
		t.Errorf("output: %s", a.out)
	}
	if !b.real {
		b.write("a.txt", "nothing")
		b.ok("clean", "--yes")
		b.ok("run", "--secret", "MY_TOKEN", "--", "true")
		out, _ := exec.Command("grep", "-rl", value, b.server).Output()
		for f := range strings.FieldsSeq(string(out)) {
			if !strings.Contains(f, "/blobs/") {
				t.Errorf("the secret is on the disk of the server: %s", f)
			}
		}
	}
	b.want(119, "run", "--secret", "NOT_THERE", "--", "true")
	if a := b.ok("run", "--include", "ignored.txt", "--", "cat", "ignored.txt"); a.out != value {
		t.Errorf("include: %q", a.out)
	}
}

func TestTogether(t *testing.T) {
	b := newBox(t)
	b.write("a.txt", "one")
	first := strings.TrimSpace(b.ok("run", "-d", "--memory", "100M", "--", "sh", "-c", "sleep 3; cat a.txt; echo -one >> a.txt; cat a.txt").out)
	b.write("a.txt", "two")
	second := strings.TrimSpace(b.ok("run", "-d", "--memory", "100M", "--", "sh", "-c", "echo -two >> a.txt; sleep 3; cat a.txt").out)
	if a := b.ok("wait", first); a.out != "oneone-one\n" {
		t.Errorf("first: %q", a.out)
	}
	if a := b.ok("wait", second); a.out != "two-two\n" {
		t.Errorf("second: %q", a.out)
	}
}

func TestQueue(t *testing.T) {
	b := newBox(t)
	if b.real {
		t.Skip("others may use the server")
	}
	all := []string{"run", "-d", "--memory", "50%"}
	info := b.ok("server", "list", "--json").out
	m := regexp.MustCompile(`"memory": (\d+)`).FindStringSubmatch(info)
	if m == nil {
		t.Fatal(info)
	}
	var total int64
	fmt.Sscan(m[1], &total)
	all[3] = fmt.Sprintf("%dM", total*6/10>>20)
	first := strings.TrimSpace(b.ok(append(all, "--", "sleep", "3")...).out)
	second := strings.TrimSpace(b.ok(append(all, "--", "echo", "after")...).out)
	b.until("the second run waits", func() bool {
		r := b.json(0, "show", second, "--json")
		return r.State == "queued" && len(r.WaitsFor) == 1 && r.WaitsFor[0] == first && strings.Contains(r.WaitsWhy, "its limit is")
	})
	if a := b.want(124, append([]string{"run", "--no-wait"}, append(all[2:], "--", "true")...)...); !strings.Contains(a.err, first+", "+second+": its limit is") {
		t.Errorf("busy: %s", a.err)
	}
	if a := b.ok("wait", second); a.out != "after\n" {
		t.Errorf("second: %q", a.out)
	}
	if r := b.json(0, "show", first, "--json"); r.State != "done" {
		t.Errorf("the first was not done: %q", r.State)
	}
	b.want(119, "run", "--memory", fmt.Sprintf("%dM", total>>20), "--", "true")
}

func TestLimits(t *testing.T) {
	b := newBox(t)
	r := b.json(123, "run", "--json", "--memory", "100M", "--", "sh", "-c", "echo start; awk 'BEGIN { while (1) a[n++] = n \" takes memory until there is no more of it\" }'; echo after")
	if r.Outcome != "memory" || !strings.Contains(r.Message, "100 MB") || len(r.Tail) != 1 {
		t.Errorf("memory: %+v", r)
	}
	if a := b.offlap("run", "--", "cat", "/proc/self/oom_score_adj"); a.code == 0 && a.out != "500\n" {
		t.Errorf("the run is not the first to go when the server has no memory: %q", a.out)
	}
	r = b.json(123, "run", "--json", "--time", "2s", "--", "sh", "-c", "trap '' TERM; while :; do echo x; sleep 0.5; done")
	if r.Outcome != "time" || r.Seconds < 2 {
		t.Errorf("time: %+v", r)
	}
	r = b.json(123, "run", "--json", "--silence", "2s", "--", "sh", "-c", "echo start; sleep 60")
	if r.Outcome != "silence" || r.Seconds > 10 {
		t.Errorf("silence: %+v", r)
	}
}

func TestStop(t *testing.T) {
	b := newBox(t)
	name := fmt.Sprintf("61%d", time.Now().UnixNano()%1e6)
	id := strings.TrimSpace(b.ok("run", "-d", "--", "sh", "-c", "(sleep "+name+" &) ; (sh -c 'sleep "+name+" & sleep "+name+"' &); echo up; sleep "+name).out)
	b.until("the run works", func() bool { return strings.Contains(b.ok("logs", id).out, "up") })
	time.Sleep(1500 * time.Millisecond)
	b.ok("stop", id)
	r := b.json(123, "wait", id, "--json")
	if r.Outcome != "stopped" {
		t.Errorf("%+v", r)
	}
	if !b.real {
		if out, _ := exec.Command("pgrep", "-fl", "sleep "+name).Output(); len(out) > 0 {
			t.Errorf("left:\n%s", out)
		}
	}
	// What a command leaves in the background ends with it.
	b.ok("run", "--", "sh", "-c", "sleep "+name+" >/dev/null 2>&1 & sleep 1.5; echo done")
	if !b.real {
		if out, _ := exec.Command("pgrep", "-fl", "sleep "+name).Output(); len(out) > 0 {
			t.Errorf("left after a normal end:\n%s", out)
		}
	}
}

func TestDaemon(t *testing.T) {
	b := newBox(t)
	if runtime.GOOS == "linux" || b.real {
		// A program that left its parent and ended is not there for those who look.
		b.ok("run", "--time", "20s", "--", "sh", "-c", "(sleep 1 & echo $! > pid); while kill -0 $(cat pid) 2>/dev/null; do sleep 0.2; done")
	}
	if b.real {
		return
	}
	name := fmt.Sprint("daemon", time.Now().UnixNano())
	b.ok("run", "--", fake, "leave", name)
	if out, _ := exec.Command("pgrep", "-f", "stay "+name).Output(); len(out) > 0 {
		t.Error("a program that left its parent goes on after the run")
	}
}

func TestResults(t *testing.T) {
	b := newBox(t)
	b.write("src.txt", "mine")
	make := `mkdir -p dist/deep; echo A > dist/a.bin; head -c 3000000 /dev/urandom > dist/deep/big; chmod 755 dist/a.bin; ln -s a.bin dist/link; echo theirs > src.txt; cksum < dist/deep/big`
	a := b.ok("run", "--get", "dist", "--get", "src.txt", "--get", "nothing/*", "--", "sh", "-c", make)
	if b.read("src.txt") != "mine" || !strings.Contains(a.err, "not written: src.txt") {
		t.Errorf("a file of the project was replaced: %s", a.err)
	}
	if !strings.Contains(a.err, `no file matches "nothing/*"`) {
		t.Errorf("no word about a missing result: %s", a.err)
	}
	b.sh("[ -x dist/a.bin ] && [ \"$(readlink dist/link)\" = a.bin ] && [ \"$(cksum < dist/deep/big)\" = '" + strings.TrimSpace(a.out) + "' ]")
	b.ok("get", "--to", "elsewhere")
	if b.read("elsewhere/src.txt") != "theirs\n" || b.read("elsewhere/dist/a.bin") != "A\n" {
		t.Error("get --to")
	}
	b.ok("get", "--overwrite")
	if b.read("src.txt") != "theirs\n" {
		t.Error("get --overwrite")
	}
	b.write(".gitignore", "local.db\n")
	b.write("local.db", "the only copy")
	b.write("fresh.txt", "not added yet")
	b.ok("run", "--include", "local.db", "--get", "*.db", "--get", "fresh.txt", "--to", ".", "--", "sh", "-c", "echo x > local.db; echo x > fresh.txt")
	if got := b.read("local.db") + b.read("fresh.txt"); got != "the only copynot added yet" {
		t.Errorf("replaced: %q", got)
	}
	// Whatever the command made, git of the laptop stays as it is.
	a = b.ok("run", "--get", "**", "--", "sh", "-c", "mkdir -p .git/hooks deep/.GIT; echo x > .git/hooks/post-checkout; echo x > deep/.GIT/config; echo x > plain")
	if b.read("plain") != "x\n" || b.read(".git/hooks/post-checkout")+b.read("deep/.GIT/config") != "" || !strings.Contains(a.err, "into .git") {
		t.Errorf("results in .git: %s", a.err)
	}
}

// What a server answers may be wrong or worse; the laptop has its own opinion.
func TestBadServer(t *testing.T) {
	b := newBox(t)
	if b.real {
		t.Skip("changes files of the server")
	}
	b.write("src/main.go", "my work\n")
	b.sh("ln -s src other && git add -A")
	id := strings.TrimSpace(b.ok("run", "-d", "--get", "dist/*", "--get", "other/*", "--", "sh", "-c", "mkdir dist; echo x > dist/x").out)
	b.want(0, "wait", id, "--to", "../first")
	status := filepath.Join(b.server, "runs", id, "status.json")
	data, _ := os.ReadFile(status)
	try := func(results string) answer {
		var st map[string]any
		json.Unmarshal(data, &st)
		var r any
		if err := json.Unmarshal([]byte(results), &r); err != nil {
			t.Fatal(err)
		}
		st["results"] = r
		changed, _ := json.Marshal(st)
		os.WriteFile(status, changed, 0o600)
		return b.offlap("get", id)
	}
	file := `, "m": 493, "s": 2, "t": 1, "h": "73cb3858a687a8494ca3323053016282f3dad39d42cf62ca4e79dda2aac7d9ac"}]`
	if a := try(`[{"p": "dist/a", "l": "../.git"}, {"p": "dist/a/hooks/post-checkout"` + file); !strings.Contains(a.err, "into .git") || b.read(".git/hooks/post-checkout") != "" {
		t.Errorf("a link into .git: %s", a.err)
	}
	if a := try(`[{"p": "dist/../src/main.go"` + file); a.code != 125 || !strings.Contains(a.err, "bad path") {
		t.Errorf("code %d: %s", a.code, a.err)
	}
	if a := try(`[{"p": "other/main.go"` + file); !strings.Contains(a.err, "not written: other/main.go") {
		t.Errorf("through a link: %s", a.err)
	}
	if b.read("src/main.go") != "my work\n" {
		t.Error("a file of the project was replaced")
	}
}

func TestInterrupted(t *testing.T) {
	b := newBox(t)
	if b.real {
		t.Skip("needs the stand-in for ssh")
	}
	c := b.command("run", "--", "true")
	var errs bytes.Buffer
	c.Stderr = &errs
	c.Env = append(b.env, "OFFLAP_TEST_DELAY=5000") // no answer comes in time
	c.Start()
	time.Sleep(time.Second)
	c.Process.Signal(os.Interrupt)
	c.Wait()
	if c.ProcessState.ExitCode() != 130 || !strings.Contains(errs.String(), "interrupted") {
		t.Errorf("code %d: %s", c.ProcessState.ExitCode(), errs.String())
	}
}

func TestLogs(t *testing.T) {
	b := newBox(t)
	b.ok("run", "--", "sh", "-c", "for i in 1 2 3 4 5; do echo line $i; done")
	if a := b.ok("logs", "--tail", "2", "--from", "0"); a.out != "line 4\nline 5\n" || !strings.Contains(a.err, "--from 35") {
		t.Errorf("%q %q", a.out, a.err)
	}
	if a := b.ok("logs", "--from", "28"); a.out != "line 5\n" || !strings.Contains(a.err, "--from 35") {
		t.Errorf("%q %q", a.out, a.err)
	}
	b.want(119, "logs", "--grep", "x", "--follow")
	b.want(1, "logs", "--grep", "nothing like it")
}

func TestPrepare(t *testing.T) {
	b := newBox(t)
	b.write("requirements.txt", "one")
	b.write("offlap.toml", `
prepare = "mkdir -p .venv; cat requirements.txt > .venv/made; echo preparing; date >> .venv/times"
[env]
WHO = "world"
[tasks.test]
run = "cat .venv/made; echo; wc -l < .venv/times; echo hello $WHO"
[tasks.list]
run = ["printf", "%s;"]
[tasks.bad]
run = "true"
prepare = "echo broken >&2; exit 9"
`)
	got := func(a answer) string { return strings.Join(strings.Fields(a.out), " ") }
	a := b.ok("run", "test")
	if got(a) != "one 1 hello world" || !strings.Contains(a.err, "preparing") {
		t.Errorf("first: %q %q", a.out, a.err)
	}
	if a := b.ok("run", "test"); got(a) != "one 1 hello world" {
		t.Errorf("the environment was made again: %q", a.out)
	}
	b.write("requirements.txt", "two")
	if a := b.ok("run", "test", "--env", "WHO=you"); got(a) != "two 2 hello you" {
		t.Errorf("a change was missed: %q", a.out)
	}
	if a := b.ok("run", "list", "--", "a b", "-x"); a.out != "a b;-x;" {
		t.Errorf("arguments of a task: %q", a.out)
	}
	r := b.json(122, "run", "bad", "--json")
	if r.Outcome != "prepare-failed" || r.ExitCode != nil || len(r.Tail) != 1 || r.Tail[0] != "broken" {
		t.Errorf("%+v", r)
	}
	b.write("offlap.toml", "[tasks.test]\nrun = 'true'\nmemmory = '1G'\n")
	if a := b.want(119, "run", "test"); !strings.Contains(a.err, "line 3") {
		t.Errorf("no line in %q", a.err)
	}
}

// What a preparation made is there for the next run that needs it, whatever other runs name in keep.
func TestPreparedStays(t *testing.T) {
	b := newBox(t)
	b.write("src/x", "x")
	b.write("offlap.toml", `
[tasks.a]
prepare = "mkdir tool src/gen __pycache__; echo made > tool/bin; echo made > src/gen/f; date >> .venv-times"
keep = [".venv-times"]
run = "cat tool/bin src/gen/f; wc -l < .venv-times"
[tasks.break]
run = "rm -r tool"
`)
	want := func(times string) {
		t.Helper()
		if a := b.ok("run", "a"); strings.Join(strings.Fields(a.out), " ") != "made made "+times {
			t.Errorf("%q, want it made %s times", a.out, times)
		}
	}
	want("1")
	want("1")
	b.ok("run", "--", "sh", "-c", "touch junk src/junk; rm -r __pycache__")
	if a := b.ok("run", "--", "ls", "-A", ".", "src"); strings.Contains(a.out, "junk") {
		t.Errorf("more than the environment stays: %q", a.out)
	}
	want("1")
	b.ok("run", "break")
	want("2")
	b.write("requirements.txt", "new")
	want("3")
}

// Outside a container the temporary files can be in memory, and they never stay there.
func TestTemporaryInMemory(t *testing.T) {
	b := newBox(t)
	flags := []string{"run", "--memory", "100M", "--tmpfs", "/tmp", "--tmpfs", "/data", "--"}
	a := b.ok(append(flags, "sh", "-c", `echo x > "$TMPDIR/f"; echo "$TMPDIR"; df "$TMPDIR" | tail -1`)...)
	if !strings.Contains(a.err, "/data needs a container") {
		t.Errorf("no word about /data: %s", a.err)
	}
	if b.real {
		return
	}
	if runtime.GOOS != "linux" {
		if !strings.Contains(a.err, "/dev/shm") {
			t.Errorf("no word about the disk: %s", a.err)
		}
		return
	}
	dir, rest, _ := strings.Cut(a.out, "\n")
	gone := func(how, dir string) {
		t.Helper()
		if _, err := os.Stat(dir); err == nil || !strings.HasPrefix(dir, "/dev/shm/offlap-") {
			t.Errorf("%s: %q is left in memory", how, dir)
		}
	}
	if !strings.HasPrefix(rest, "tmpfs") {
		t.Errorf("not in memory: %q", a.out)
	}
	gone("a normal end", dir)
	if strings.Contains(b.ok("server", "list", "--json").out, `"limits": "system"`) {
		r := b.json(123, "run", "--json", "--memory", "100M", "--tmpfs", "/tmp", "--", "sh", "-c", `head -c 300000000 /dev/zero > "$TMPDIR/f"; sleep 5`)
		if r.Outcome != "memory" || !strings.Contains(r.Message, "--memory") {
			t.Errorf("the files do not count: %+v", r)
		}
		gone("too much memory", "/dev/shm/offlap-"+r.ID)
	}
	id := strings.TrimSpace(b.ok("run", "-d", "--memory", "100M", "--tmpfs", "/tmp", "--", "sh", "-c", "echo up; sleep 60").out)
	b.until("the run works", func() bool { return strings.Contains(b.ok("logs", id).out, "up") })
	exec.Command("pkill", "-KILL", "-f", "supervise "+id).Run()
	b.json(123, "wait", id, "--json")
	b.ok("run", "--", "true")
	gone("a supervisor that was killed", "/dev/shm/offlap-"+id)
}

func TestBadConnection(t *testing.T) {
	b := newBox(t)
	if b.real {
		t.Skip("needs the stand-in for ssh")
	}
	for i := range 40 {
		b.write(fmt.Sprintf("data/%d", i), strings.Repeat(fmt.Sprintf("%d %d\n", i, i*i), 3000))
	}
	b.env = append(b.env, "OFFLAP_TEST_CUT=400000", "OFFLAP_TEST_DELAY=1")
	want := &strings.Builder{}
	for i := 1; i <= 60000; i++ {
		fmt.Fprintf(want, "line %d\n", i)
	}
	a := b.want(4, "run", "--get", "copy", "--", "sh", "-c",
		"echo x >> .venv-count; cat data/* > copy; awk 'BEGIN{for(i=1;i<=60000;i++) print \"line \" i}'; exit 4")
	if a.out != want.String() {
		t.Errorf("the output has %d bytes, want %d", len(a.out), want.Len())
	}
	if !strings.Contains(a.err, "is lost") {
		t.Errorf("the connection never broke, the test shows nothing: %s", a.err)
	}
	b.sh("ls data | sort > /dev/null; cat data/* | cmp - copy")
	if n := strings.Count(b.ok("list").out, "failed (4)"); n != 1 {
		t.Errorf("%d runs instead of one", n)
	}
}

func TestFrozenConnection(t *testing.T) {
	b := newBox(t)
	if b.real || testing.Short() {
		t.Skip("needs the stand-in for ssh and 20 seconds")
	}
	b.env = append(b.env, "OFFLAP_TEST_STALL=9000")
	a := b.ok("run", "--", "sh", "-c", "for i in 1 2 3 4 5 6; do echo $i; head -c 1500 /dev/zero | tr '\\0' .; echo; sleep 0.3; done")
	if !strings.Contains(a.err, "is lost") || !strings.Contains(a.err, "is back") {
		t.Errorf("nothing about the connection: %s", a.err)
	}
	if n := strings.Count(a.out, "\n"); n != 12 || a.took > 40*time.Second {
		t.Errorf("%d lines in %s", n, a.took)
	}
}

func TestNoServer(t *testing.T) {
	b := newBox(t)
	if b.real {
		t.Skip("needs the stand-in for ssh")
	}
	id := strings.TrimSpace(b.ok("run", "-d", "--", "true").out)
	os.WriteFile(filepath.Join(filepath.Dir(b.dir), "down"), nil, 0o600)
	if a := b.want(120, "list"); !strings.Contains(a.out, id) || !strings.Contains(a.out, "unknown") {
		t.Errorf("a run is forgotten without a connection: %q\n%s", a.out, a.err)
	}
	a := b.want(120, "run", "--", "touch", "here")
	if !strings.Contains(a.err, "Network is unreachable") || b.read("here") != "" {
		t.Errorf("%s", a.err)
	}
	if r := b.json(120, "run", "--json", "--", "true"); r.Outcome != "no-connection" || !strings.Contains(r.Message, "unreachable") || !strings.Contains(r.Message, "nothing was started") {
		t.Errorf("%+v", r)
	}
	os.Remove(filepath.Join(filepath.Dir(b.dir), "down"))
	b.ok("server", "add", "other", "me@other")
	if a := b.want(119, "run", "--", "true"); !strings.Contains(a.err, "--on") || !strings.Contains(a.err, "processors") {
		t.Errorf("no list of servers: %s", a.err)
	}
	b.ok("run", "--on", "other", "--", "true")
}

// What people and agents choose a server by.
func TestServers(t *testing.T) {
	b := newBox(t)
	id := strings.TrimSpace(b.ok("run", "-d", "--memory", "100M", "--", "sleep", "60").out)
	a := b.ok("server", "list")
	for _, word := range []string{"system", "processors", "memory", "disk", "Podman", "internet", "tools", "sudo", "runs now", id} {
		if !strings.Contains(a.out, word) {
			t.Errorf("no %q in\n%s", word, a.out)
		}
	}
	var all []struct {
		Name string
		Can  struct {
			OS, Arch string
			CPUs     int
			Memory   int64
			Disk     int64 `json:"disk_free"`
		}
	}
	if err := json.Unmarshal([]byte(b.ok("server", "list", "--json").out), &all); err != nil {
		t.Fatal(err)
	}
	if can := all[0].Can; can.Arch == "" || can.OS == "" || can.CPUs < 1 || can.Memory < 1<<20 || can.Disk < 1<<20 || !b.real && can.Arch != runtime.GOARCH {
		t.Errorf("%+v", all)
	}
	b.ok("stop", id)
}

func TestLost(t *testing.T) {
	b := newBox(t)
	if b.real {
		t.Skip("kills the supervisor")
	}
	id := strings.TrimSpace(b.ok("run", "-d", "--", "sh", "-c", "echo before; while :; do echo lost >> made; sleep 0.2; done").out)
	b.until("the run works", func() bool { return strings.Contains(b.ok("logs", id).out, "before") })
	exec.Command("pkill", "-KILL", "-f", "supervise "+id).Run()
	r := b.json(123, "wait", id, "--json")
	if r.Outcome != "lost" || len(r.Tail) != 1 {
		t.Errorf("%+v", r)
	}
	// What the lost run left does not work on beside the next one.
	if a := b.ok("run", "--", "sh", "-c", "sleep 1; ls"); strings.Contains(a.out, "made") {
		t.Errorf("the lost command still works: %s", a.out)
	}
	if out, _ := exec.Command("sh", "-c", "ps -axww -o args | grep '[e]cho lost'").Output(); len(out) > 0 {
		t.Errorf("left: %s", out)
	}
}

// The next one in the queue does not work beside the command of a supervisor that was killed.
func TestQueuedLost(t *testing.T) {
	b := newBox(t)
	if b.real {
		t.Skip("kills the supervisor")
	}
	first := strings.TrimSpace(b.ok("run", "-d", "--", "sh", "-c", "echo up; while :; do echo first >> made; sleep 0.2; done").out)
	b.until("the run works", func() bool { return strings.Contains(b.ok("logs", first).out, "up") })
	var all []struct{ Can struct{ Memory int64 } }
	json.Unmarshal([]byte(b.ok("server", "list", "--json").out), &all)
	next := strings.TrimSpace(b.ok("run", "-d", "--memory", fmt.Sprintf("%dM", all[0].Can.Memory*6/10>>20), "--", "sh", "-c", "sleep 1; ls").out)
	if s := b.json(0, "show", next, "--json"); s.State != "queued" {
		t.Fatalf("%+v", s)
	}
	exec.Command("pkill", "-KILL", "-f", "supervise "+first).Run()
	if a := b.ok("wait", next); strings.Contains(a.out, "made") {
		t.Errorf("both work in one directory: %s", a.out)
	}
	if out, _ := exec.Command("sh", "-c", "ps -axww -o args | grep '[e]cho first'").Output(); len(out) > 0 {
		t.Errorf("left: %s", out)
	}
}

// A directory whose files git ignores is on the laptop only, but a command may be called there.
func TestIgnoredDirectory(t *testing.T) {
	b := newBox(t)
	b.write(".gitignore", "build/\n")
	b.write("build/x", "")
	c := b.command("run", "--", "sh", "-c", "basename $(pwd)")
	c.Dir = filepath.Join(b.dir, "build")
	if out, err := c.Output(); string(out) != "build\n" {
		t.Errorf("%q %v", out, err)
	}
}

func TestClean(t *testing.T) {
	b := newBox(t)
	b.ok("run", "--", "true")
	b.want(119, "clean")
	if a := b.ok("clean", "--dry-run"); !strings.Contains(a.out, "work directory") {
		t.Errorf("%s", a.out)
	}
	b.ok("clean", "--yes")
	if a := b.ok("list"); !strings.Contains(a.err, "no runs") {
		t.Errorf("%s%s", a.out, a.err)
	}
	if !b.real {
		b.ok("clean", "--all", "--yes")
		if _, err := os.Stat(b.server); err == nil {
			t.Errorf("%s is still there", b.server)
		}
	}
}

// terminal calls offlap in a terminal, types the text after the wait and gives what is on the screen.
func (b *box) terminal(wait time.Duration, text string, args ...string) string {
	b.Helper()
	c := exec.Command("script", append([]string{"-q", "/dev/null", bin}, args...)...)
	if runtime.GOOS == "linux" {
		c = exec.Command("script", "-qec", bin+" "+strings.Join(args, " "), "/dev/null")
	}
	c.Dir, c.Env = b.dir, append(b.env, "SHELL=/bin/sh")
	in, err := c.StdinPipe()
	if err != nil {
		b.Fatal(err)
	}
	var out bytes.Buffer
	c.Stdout, c.Stderr = &out, &out
	if err := c.Start(); err != nil {
		b.Skip(err)
	}
	time.Sleep(wait)
	fmt.Fprint(in, text)
	done := make(chan error)
	go func() { done <- c.Wait() }()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		c.Process.Kill()
		b.Errorf("offlap %q did not end", args)
	}
	return out.String()
}

func TestShell(t *testing.T) {
	b := newBox(t)
	b.want(119, "shell")
	b.write("offlap.toml", "[env]\nWHO = 'me'\n[tasks.test]\nrun = 'true'\nenv = {WHAT = 'it'}\n")
	out := b.terminal(4*time.Second, "echo $((40+2)) $WHO $WHAT; cat a.txt; exit\n", "shell", "test")
	if !strings.Contains(out, "42 me it") || !strings.Contains(out, "hello") {
		t.Errorf("%q", out)
	}
	b.until("the run ends with the shell", func() bool { return b.json(0, "show", "--json").State == "done" })
	// A shell asks for the same consent as a run.
	b.write("offlap.toml", "secrets = ['HOME']\n")
	if out := b.terminal(time.Second, "n\n", "shell"); !strings.Contains(out, "HOME of this laptop") || !strings.Contains(out, "nothing was started") {
		t.Errorf("no question: %s", out)
	}
	if out := b.terminal(time.Second, "\x03", "run", "true"); !strings.Contains(out, "interrupted") {
		t.Errorf("Ctrl-C at the question: %s", out)
	}
}
