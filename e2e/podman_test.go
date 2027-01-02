package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// The official images are in two places, and each refuses an address that pulled too much.
var places = []string{"public.ecr.aws/docker/library/", "docker.io/library/"}

var image, twoSided, redis string

func init() { from(places[0]) }

func from(place string) {
	image, redis = place+"alpine:3", place+"redis:8-alpine"
	twoSided = place + "alpine:3.22" // for two architectures
}

// pullOnce brings the images before offlap needs them: it leaves alone what was there before it.
var pullOnce = sync.OnceFunc(func() {
	for _, place := range places {
		from(place)
		if pull(image) && pull(redis) {
			return
		}
	}
})

func pull(name string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	return exec.Command("podman", "image", "exists", name).Run() == nil || exec.CommandContext(ctx, "podman", "pull", "-q", name).Run() == nil
}

// Every box of the stand-in for ssh is a server of its own, but all have the Podman of this machine,
// and the end of a test removes the images it brought.
var podman sync.Mutex

// newPodmanBox is a box whose server has Podman, or the test is skipped.
func newPodmanBox(t *testing.T) *box {
	b := newBox(t)
	var all []struct{ Can struct{ Podman, OS string } }
	if err := json.Unmarshal([]byte(b.ok("server", "list", "--json").out), &all); err != nil || len(all) != 1 {
		t.Fatal(err)
	}
	if all[0].Can.Podman == "" {
		t.Skip("the server has no Podman")
	}
	if !b.real {
		podman.Lock()
		pullOnce()
		t.Cleanup(func() {
			b.offlap("clean", "--all", "--yes")
			podman.Unlock()
		})
	}
	return b
}

// onServer runs a line on the server past offlap, to look at what offlap left there.
func (b *box) onServer(line string) (string, error) {
	a := b.offlap("run", "--memory", "64M", "--", "sh", "-c", line)
	if a.code != 0 {
		return a.out, fmt.Errorf("code %d: %s", a.code, a.err)
	}
	return a.out, nil
}

func TestContainer(t *testing.T) {
	b := newPodmanBox(t)
	b.env = append(b.env, "TOKEN=hidden-value-1")
	a := b.want(6, "run", "--image", image, "--memory", "200M", "--secret", "TOKEN", "--env", "WHO=a b", "--get", "out", "--to", "../back", "--cache", "/root/.cache", "--",
		"sh", "-c", `. /etc/os-release; echo "$ID $(pwd) $WHO $TOKEN $(cat a.txt)"; mkdir out; echo made > out/f; echo 1 >> /root/.cache/n; exit 6`)
	if a.out != "alpine /work a b hidden-value-1 hello\n" {
		t.Errorf("%q", a.out)
	}
	if b.read("../back/out/f") != "made\n" {
		t.Error("no result")
	}
	// Files of the container belong to the user of the server, so the next run can change them.
	if a := b.ok("run", "--", "sh", "-c", "[ ! -e out ] && echo clean"); a.out != "clean\n" {
		t.Errorf("%q", a.out)
	}
	if a := b.ok("run", "--image", image, "--memory", "200M", "--cache", "/root/.cache", "--", "cat", "/root/.cache/n"); a.out != "1\n" {
		t.Errorf("the cache is gone: %q", a.out)
	}
	c := b.command("run", "--image", image, "--memory", "200M", "--script", "-", "x y")
	c.Stdin = strings.NewReader("echo \"$1\"; hostname > /dev/null; exit 3\n")
	if out, _ := c.Output(); string(out) != "x y\n" || c.ProcessState.ExitCode() != 3 {
		t.Errorf("a script: %d %q", c.ProcessState.ExitCode(), out)
	}
	r := b.json(122, "run", "--json", "--image", "docker.io/library/no-such-image-here:1", "--", "true")
	if r.Outcome != "prepare-failed" || !strings.Contains(strings.Join(r.Tail, "\n"), "no-such-image-here") {
		t.Errorf("%+v", r)
	}
}

// What a command gets and gives is the same in a container and on the machine itself.
func TestBothWays(t *testing.T) {
	b := newPodmanBox(t)
	args := append([]string{"--", "sh", "-c", `printf '<%s>\n' "$@"; echo problem >&2; exit 7`, "sh"}, awkward...)
	in := []string{"run", "--image", image, "--memory", "100M"}
	native, inside := b.want(7, append([]string{"run"}, args...)...), b.want(7, append(in, args...)...)
	if native.out != inside.out || strings.Count(native.out, "\n") != len(awkward)+1 {
		t.Errorf("on the machine: %q, in a container: %q", native.out, inside.out)
	}
	keys := func(args ...string) string {
		var m map[string]any
		json.Unmarshal([]byte(b.want(7, args...).out), &m)
		return fmt.Sprintf("%v %v %v %v", m["state"], m["outcome"], m["exit_code"], m["tail"])
	}
	if n, i := keys("run", "--json", "echo one; exit 7"), keys(append(in, "--json", "echo one; exit 7")...); n != i || n != "done failed 7 [one]" {
		t.Errorf("on the machine: %s, in a container: %s", n, i)
	}
}

// Without Podman a run in a container is a clear mistake and does not go to the machine itself.
func TestNoPodman(t *testing.T) {
	b := newBox(t)
	if strings.Contains(b.ok("server", "list", "--json").out, `"podman": "`) {
		t.Skip("the server has Podman")
	}
	if a := b.want(119, "run", "--image", image, "--", "touch", "here"); !strings.Contains(a.err, "Podman is") || !strings.Contains(a.err, "offlap ") {
		t.Errorf("%q", a.err)
	}
	if a := b.ok("list"); !strings.Contains(a.err, "no runs") {
		t.Errorf("something was started: %s", a.out)
	}
}

// The laptop goes away in the middle of a run in a container.
func TestContainerLaptopGone(t *testing.T) {
	b := newPodmanBox(t)
	c := b.command("run", "--image", image, "--memory", "100M", "--get", "out/*", "--", "sh", "-c",
		"for i in 1 2 3 4 5; do echo line $i; sleep 1; done; mkdir out; echo made > out/file; exit 5")
	var errs bytes.Buffer
	c.Stderr = &errs
	c.Start()
	b.until("the run works", func() bool { return strings.Contains(b.offlap("logs").out, "line 1\n") })
	c.Process.Kill()
	c.Wait()
	if a := b.want(5, "wait"); a.out != "line 1\nline 2\nline 3\nline 4\nline 5\n" || b.read("out/file") != "made\n" {
		t.Errorf("%q, the result %q\n%s", a.out, b.read("out/file"), errs.String())
	}
}

// Nothing of offlap is left on the server, and what is not its own is still there.
func TestContainerClean(t *testing.T) {
	b := newPodmanBox(t)
	if b.real {
		t.Skip("others may use the server")
	}
	theirs := fmt.Sprintf("theirs-%d", time.Now().UnixNano())
	podman := func(args ...string) string {
		out, err := exec.Command("podman", args...).CombinedOutput()
		if err != nil {
			t.Fatalf("podman %q: %s", args, out)
		}
		return string(out)
	}
	podman("tag", image, "localhost/"+theirs)
	podman("create", "--name", theirs, image, "true")
	t.Cleanup(func() {
		exec.Command("podman", "rm", theirs).Run()
		exec.Command("podman", "rmi", "localhost/"+theirs).Run()
	})
	b.write("offlap.toml", "name = 'n"+theirs+"'\nmemory = '100M'\n")
	b.write("Containerfile", "FROM "+image+"\nRUN echo "+theirs+" > /x\n")
	b.ok("run", "--", "true")
	b.ok("run", "--containerfile", "Containerfile", "--", "true")
	id := strings.TrimSpace(b.ok("run", "-d", "--image", image, "--", "sleep", "600").out)
	if !strings.Contains(podman("images"), "offlap/n"+theirs) {
		t.Errorf("the image has another name, the test shows nothing: %s", podman("images"))
	}
	if a := b.offlap("clean", "--all", "--yes"); a.code == 0 {
		t.Errorf("a run goes on and was removed: %s%s", a.out, a.err)
	}
	b.ok("stop", id)
	b.want(123, "wait", id)
	b.ok("clean", "--all", "--yes")
	if images := podman("images"); strings.Contains(images, "offlap/n"+theirs) || !strings.Contains(images, "localhost/"+theirs) {
		t.Errorf("images after the cleaning:\n%s", images)
	}
	if all := podman("ps", "-a", "--format", "{{.Names}}"); strings.Contains(all, id) || !strings.Contains(all, theirs) {
		t.Errorf("containers after the cleaning:\n%s", all)
	}
	if _, err := os.Stat(b.server); err == nil {
		t.Errorf("%s is still there", b.server)
	}
}

// The disk of the server gets full: a small one, which only this offlap sees.
func TestDiskFull(t *testing.T) {
	b := newPodmanBox(t)
	if b.real || runtime.GOOS != "linux" {
		t.Skip("needs a disk of its own")
	}
	on := func(size string, command string) (r result) {
		c := exec.Command("podman", "unshare", "sh", "-c", `mount -t tmpfs -o "size=$1" none "$2" && shift 2 && exec "$@"`, "sh", size, b.server, bin, "run", "--json", "--", "sh", "-c", command)
		var errs bytes.Buffer
		c.Dir, c.Env, c.Stderr = b.dir, b.env, &errs
		out, _ := c.Output()
		if err := json.Unmarshal(out, &r); err != nil || c.ProcessState.ExitCode() != 123 {
			t.Errorf("code %d: %s%s", c.ProcessState.ExitCode(), out, errs.String())
		}
		return r
	}
	if r := on("700M", "echo start; head -c 570000000 /dev/zero > big; sleep 30; echo after"); r.Outcome != "disk" || !strings.Contains(r.Message, "disk is left") || len(r.Tail) != 1 || r.Seconds > 20 {
		t.Errorf("the run takes the disk: %+v", r)
	}
	if r := on("300M", "echo start"); r.Outcome != "disk" || !strings.Contains(r.Message, "offlap clean") || len(r.Tail) != 0 {
		t.Errorf("no disk from the start: %+v", r)
	}
}

// Podman keeps the settings of a container on the disk; a secret is not among them.
func TestContainerSecret(t *testing.T) {
	b := newPodmanBox(t)
	b.env = append(b.env, "TOKEN=hidden-value-2")
	id := strings.TrimSpace(b.ok("run", "-d", "--image", image, "--memory", "100M", "--secret", "TOKEN", "--", "sh", "-c", "echo $TOKEN | cut -c1-6; cat; sleep 60").out)
	b.until("the run works", func() bool { return b.ok("logs", id).out == "hidden\n" })
	out, err := b.onServer("podman inspect offlap-" + id + " | grep -c '[h]idden-value'; ps -axww -o args | grep -c '[h]idden-value'; true")
	if err != nil || out != "0\n0\n" {
		t.Errorf("%q %v", out, err)
	}
	b.ok("stop", id)
	screen := b.terminal(8*time.Second, "echo $((40+2)) $TOKEN $(pwd); cat a.txt; exit\n", "shell", "--image", image, "--memory", "100M", "--secret", "TOKEN")
	if !strings.Contains(screen, "42 hidden-value-2 /work") || !strings.Contains(screen, "hello") {
		t.Errorf("a shell: %q", screen)
	}
	b.want(127, "run", "--image", image, "--memory", "100M", "--secret", "TOKEN", "--", "no-such-command")
	b.want(127, "run", "--image", image, "--memory", "100M", "--", "no-such-command")
	if a := b.want(127, "run", "--image", image, "--memory", "100M", "--prepare", "cp /bin/true /usr/bin/made", "--", "made"); !strings.Contains(a.err, "into the project directory") {
		t.Errorf("no word about what prepare keeps: %q", a.err)
	}
	b.ok("run", "--image", "tianon/true", "--memory", "100M", "--", "/true") // a short name, as Docker takes it
	if a := b.ok("run", "--image", image, "--memory", "100M", "--tmpfs", "/tmp", "--", "sh", "-c", "df /tmp | tail -1; echo x > /tmp/f; ls -ld /tmp"); !strings.HasPrefix(a.out, "tmpfs") || !strings.Contains(a.out, "drwxrwxrwt") {
		t.Errorf("%q", a.out)
	}
	if a := b.ok("run", "--image", image, "--memory", "100M", "--podman=--cap-add=NET_ADMIN", "--podman", "--sysctl=net.ipv4.ip_forward=1", "--",
		"sh", "-c", "ip link add dummy7 type dummy 2>/dev/null || ip route add 203.0.113.0/24 dev lo; cat /proc/sys/net/ipv4/ip_forward"); a.out != "1\n" {
		t.Errorf("options of podman: %q %q", a.out, a.err)
	}
	b.want(119, "run", "--image", image, "--podman", "NET_ADMIN", "--", "true")
}

// Another user of a container can make files that ours may not touch.
func TestContainerOtherUser(t *testing.T) {
	b := newPodmanBox(t)
	in := []string{"run", "--image", image, "--memory", "100M", "--"}
	b.ok(append(in, "sh", "-c", "mkdir -p made/deep; touch made/deep/f; chown -R 1234 made; chmod 700 made/deep made")...)
	if a := b.ok(append(in, "ls")...); a.out != "a.txt\n" {
		t.Errorf("%q", a.out)
	}
	b.ok(append(in, "sh", "-c", "mkdir -p .venv/deep; touch .venv/deep/f; chown -R 1234 .venv; chmod 700 .venv/deep")...)
	b.ok("clean", "--yes")
}

func TestContainerfile(t *testing.T) {
	b := newPodmanBox(t)
	mark := fmt.Sprint(time.Now().UnixNano())
	b.write("Containerfile", "FROM tianon/true AS other\nLABEL n="+mark+"\nFROM "+image+"\nCOPY --from=other /true /other\nARG WHAT=none\nCOPY needed.txt /\nRUN echo building; adduser -D -u 1234 app; echo $WHAT > /what\nUSER app\nENTRYPOINT [\"false\"]\n")
	b.write("needed.txt", mark)
	b.write("offlap.toml", `
containerfile = "Containerfile"
memory = "400M"
prepare = "mkdir -p .venv; echo prepared >> .venv/log"
[build_args]
WHAT = "it"
[tasks.test]
run = "cat /needed.txt; echo; cat /what .venv/log; id -u; echo x > made; mkdir -p d/e; ls -ld made | cut -c1-10"
get = ["made", "d"]
`)
	want := mark + "\nit\nprepared\n1234\n-rw-r--r--\n"
	a := b.ok("run", "test")
	if a.out != want || !strings.Contains(a.err, "building") || !strings.Contains(a.err, "preparing the environment") {
		t.Errorf("first: %q\n%s", a.out, a.err)
	}
	if a := b.ok("run", "--user", "root", "--", "id", "-u"); a.out != "0\n" {
		t.Errorf("--user root: %q", a.out)
	}
	b.write("other.txt", "not a part of the image")
	a = b.ok("run", "test")
	if a.out != want || strings.Contains(a.err, "building") || strings.Contains(a.err, "preparing the environment") {
		t.Errorf("the image was built again: %q\n%s", a.out, a.err)
	}
	b.write("needed.txt", mark+"-new")
	if a = b.ok("run", "test"); !strings.HasPrefix(a.out, mark+"-new\n") {
		t.Errorf("a change was missed: %q", a.out)
	}
	// The layers of the first stage have no name; offlap has to know them to remove them one day.
	b.ok("run", "--native", "--", "sh", "-c", `home=$(cd ../../../.. && pwd); for id in $(podman images -aq --no-trunc --filter label=n=`+mark+` --filter dangling=true); do
		grep -q "${id#sha256:}" "$home"/images/* || exit 1; found=1; done; [ "$found" ]`)
	b.write("Containerfile", "FROM "+image+"\nRUN echo problem >&2; exit 5\n")
	r := b.json(122, "run", "test", "--json")
	if r.Outcome != "prepare-failed" || !strings.Contains(strings.Join(r.Tail, "\n"), "problem") {
		t.Errorf("%+v", r)
	}
	// The limit holds for a build too, and an ended build leaves nothing behind.
	left := func() string {
		return b.ok("run", "--native", "--memory", "64M", "--", "sh", "-c", "podman ps -a --external | grep Storage | sort").out
	}
	before := left()
	for n := range 10 { // what the build is at when the memory ends is different every time
		b.write("Containerfile", fmt.Sprintf("FROM %s\nRUN echo one %d > /one\nRUN echo x | awk '{ while (1) a[i++] = i }'\n", image, n))
		r := b.json(123, "run", "--memory", "200M", "--json", "test")
		if r.Outcome != "memory" {
			t.Errorf("a build over its memory: %+v", r)
		}
		if after := left(); after != before {
			system, _ := exec.Command("sudo", "-n", "dmesg").Output()
			lines := strings.Split(strings.TrimSpace(string(system)), "\n")
			t.Errorf("build %d over its memory left something: %q, then %q\n%s\n%s", n, before, after,
				b.ok("logs", "--prepare", r.ID).out, strings.Join(lines[max(len(lines)-60, 0):], "\n"))
			before = after
		}
	}
	b.write("Containerfile", "FROM "+image+"\nRUN echo two > /two\nRUN echo waiting; sleep 600\n")
	id := strings.TrimSpace(b.ok("run", "-d", "test").out)
	b.until("the build works", func() bool { return strings.Contains(b.ok("logs", "--prepare", id).out, "waiting\n") })
	t.Logf("Podman itself takes %s bytes for a build", strings.TrimSpace(b.ok("run", "--native", "--memory", "64M", "--", "sh", "-c", "find /sys/fs/cgroup/user.slice -path '*/podman/memory.peak' -exec cat {} + 2>/dev/null; true").out))
	if limit := b.ok("run", "--native", "--memory", "64M", "--", "sh", "-c", "find /sys/fs/cgroup/user.slice -path '*/steps/memory.max' -exec cat {} + 2>/dev/null; true").out; strings.Contains(limit, "max") {
		t.Errorf("the second step of a build has no limit of its own: %q", limit)
	}
	b.ok("stop", id)
	b.want(123, "wait", id)
	if after := left(); after != before {
		t.Errorf("a stopped build left something: %q, then %q", before, after)
	}
}

func TestContainerLimits(t *testing.T) {
	b := newPodmanBox(t)
	in := func(more ...string) []string { return append([]string{"run", "--json", "--image", image}, more...) }
	if os.Getenv("CI") != "" && !b.real { // nobody else uses this Podman: its first command comes from offlap
		exec.Command("podman", "system", "migrate").Run()
		exec.Command("pkill", "-x", "catatonit").Run()
	}
	r := b.json(123, in("--memory", "100M", "--", "sh", "-c", "echo start; tail /dev/zero; echo after")...)
	if r.Outcome != "memory" || len(r.Tail) != 1 {
		t.Errorf("memory: %+v", r)
	}
	if out, _ := b.onServer("podman ps -a --format {{.Names}}"); strings.Contains(out, r.ID) {
		t.Errorf("memory ran out and a container is left: %s, notes %q", out, r.Notes)
	}
	r = b.json(123, in("--memory", "100M", "--time", "2s", "--", "sh", "-c", "trap '' TERM; while :; do echo x; sleep 0.5; done")...)
	if r.Outcome != "time" {
		t.Errorf("time: %+v", r)
	}
	name := fmt.Sprintf("61%d", time.Now().UnixNano()%1e6)
	id := strings.TrimSpace(b.ok("run", "-d", "--memory", "100M", "--image", image, "--", "sh", "-c", "sleep "+name+" & echo up; sleep "+name).out)
	b.until("the run works", func() bool { return strings.Contains(b.ok("logs", id).out, "up") })
	b.ok("stop", id)
	if out, err := b.onServer("ps -axww -o args | grep '[s]leep " + name + "' | grep -v 'sh -c' || true"); err != nil || out != "" {
		t.Errorf("left: %q %v", out, err)
	}
	if out, _ := b.onServer("podman ps -a --format {{.Names}}"); strings.Contains(out, id) {
		t.Errorf("a container is left: %s", out)
	}
}

// All processes of Podman are gone, and it still remembers a container.
func TestPodmanRevived(t *testing.T) {
	b := newPodmanBox(t)
	if os.Getenv("CI") == "" || b.real || runtime.GOOS != "linux" {
		t.Skip("somebody may use this Podman")
	}
	if out, err := exec.Command("podman", "run", "-d", "--name", "forgotten", image, "sleep", "7654").CombinedOutput(); err != nil {
		t.Fatalf("%s", out)
	}
	t.Cleanup(func() { exec.Command("podman", "rm", "-f", "-t", "0", "forgotten").Run() })
	for _, name := range []string{"conmon", "catatonit", "sleep 7654"} {
		exec.Command("pkill", "-KILL", "-f", name).Run()
	}
	if out, err := exec.Command("podman", "ps").CombinedOutput(); err == nil {
		t.Fatalf("Podman helped itself, so this proves nothing: %s", out)
	}
	b.ok("run", "--image", image, "--memory", "100M", "--", "true")
}

// A container without its supervisor goes when the next run ends.
func TestContainerLeft(t *testing.T) {
	b := newPodmanBox(t)
	id := strings.TrimSpace(b.ok("run", "-d", "--image", image, "--memory", "100M", "--", "sh", "-c", "echo up; sleep 600").out)
	b.until("the run works", func() bool { return strings.Contains(b.ok("logs", id).out, "up") })
	if out, err := b.onServer("pkill -KILL -f '[s]upervise " + id + "'"); err != nil {
		t.Skip("cannot kill the supervisor: ", out, err)
	}
	b.until("the run is lost", func() bool { return b.json(0, "show", id, "--json").Outcome == "lost" })
	b.ok("run", "--image", image, "--", "true")
	b.until("the container is gone", func() bool {
		out, _ := b.onServer("podman ps -a --format {{.Names}}")
		return !strings.Contains(out, id)
	})
}

func TestOtherArchitecture(t *testing.T) {
	b := newPodmanBox(t)
	var all []struct {
		Can struct {
			Arch     string
			Emulates []string
		}
	}
	json.Unmarshal([]byte(b.ok("server", "list", "--json").out), &all)
	if len(all[0].Can.Emulates) == 0 {
		t.Skip("the server emulates nothing")
	}
	arch := all[0].Can.Emulates[0]
	for range 2 {
		a := b.ok("run", "--memory", "200M", "--platform", "linux/"+arch, "--image", twoSided, "--", "uname", "-m")
		out, _ := exec.Command("uname", "-m").Output()
		if a.out == string(out) && all[0].Can.Arch == arch || a.out == "" {
			t.Errorf("%q", a.out)
		}
	}
	// The usual architecture of the same image is still at hand.
	if a := b.ok("run", "--memory", "200M", "--image", twoSided, "--", "uname", "-m"); !strings.Contains(map[string]string{"amd64": "x86_64", "arm64": "aarch64"}[all[0].Can.Arch], strings.TrimSpace(a.out)) {
		t.Errorf("%q", a.out)
	}
}
