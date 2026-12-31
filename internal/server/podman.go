package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/pipzic/offlap/internal/files"
	"github.com/pipzic/offlap/internal/wire"
)

// podman runs the command in a container. The project is at /work, everything written there and to
// the caches belongs to the user of the server, never to root.
type podman struct {
	*supervisor
	id    string // of the image
	user  string // "uid:gid" when the image does not work as root
	net   string // container whose network the others share
	stops []func()
}

const (
	workdir      = "/work"
	helperInside = "/offlap-helper" // this program inside the container; it needs nothing of the image
)

func (p *podman) name() string { return "offlap-" + p.supervisor.id }

func podmanOut(args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	return podmanIn(ctx, args...)
}

func podmanIn(ctx context.Context, args ...string) (string, error) {
	out, err := podmanCall(ctx, args...)
	if !lost(err) {
		return out, err
	}
	// One at a time: a second one would end the containers that work again after the first.
	if l, e := lock(filepath.Join(os.TempDir(), fmt.Sprintf("offlap-podman-%d.lock", os.Getuid())), syscall.LOCK_EX); e == nil {
		defer l.Close()
	}
	if out, err = podmanCall(ctx, args...); !lost(err) {
		return out, err
	}
	podmanCall(ctx, "system", "migrate")
	return podmanCall(ctx, args...)
}

// lost tells whether Podman remembers containers of which no process is left, not even its own pause
// process, for example after the server had no memory. It refuses everything then, until it is told
// to begin anew. No container can work at that moment, so none is lost by it.
func lost(err error) bool {
	return err != nil && strings.Contains(err.Error(), "system migrate") && strings.Contains(err.Error(), "could not find any running process")
}

func podmanCall(ctx context.Context, args ...string) (string, error) {
	c := exec.CommandContext(ctx, "podman", append([]string{"--log-level=error"}, args...)...)
	c.WaitDelay = time.Second
	c.Env = userEnv(os.Environ())
	out, err := c.Output()
	var e *exec.ExitError
	if errors.As(err, &e) && len(e.Stderr) > 0 {
		err = fmt.Errorf("podman %s: %s", args[0], strings.TrimSpace(string(e.Stderr)))
	}
	return strings.TrimSpace(string(out)), err
}

// discard removes containers. When memory ran out, the process Podman watches a container with died
// too; then Podman fails once, writes down that the container is over and removes it next time.
func discard(names ...string) (err error) {
	for n := range 10 {
		if n > 1 { // a slow machine may still be busy with the end of the container
			time.Sleep(300 * time.Millisecond)
		}
		if _, err = podmanOut(append([]string{"rm", "-f", "-i", "-t", "0"}, names...)...); err == nil {
			return nil
		}
	}
	return err
}

// labels are the marks of a container: its run and the home of offlap it belongs to.
func (h Home) labels(id string) []string {
	return []string{"--label", "offlap=" + id, "--label", "offlap.home=" + string(h)}
}

// leftovers finds containers whose runs are over: the supervisor was killed and removed nothing.
// only names one run, empty means all.
func (h Home) leftovers(only string) (names []string) {
	for line := range strings.Lines(output("podman", "ps", "-a", "--filter", "label=offlap.home="+string(h), "--format", `{{index .Labels "offlap"}} {{.Names}}`)) {
		id, name, _ := strings.Cut(strings.TrimSpace(line), " ")
		if only != "" && id != only {
			continue
		}
		if st, err := h.load(id); name != "" && (err != nil || st.State == wire.Done) {
			names = append(names, name)
		}
	}
	return names
}

// step runs one podman command of the preparation with its output in prepare.log.
func (p *podman) step(ctx context.Context, args ...string) (int, error) {
	j := job{argv: append([]string{"podman", "--log-level=error"}, args...), env: p.login, dir: "/", cpus: p.st.Spec.CPUs}
	return p.stage(ctx, j)
}

func (p *podman) stage(ctx context.Context, j job) (int, error) {
	p.making()
	j.log, j.unit = p.home.run(p.supervisor.id, "prepare.log"), p.name()+"-prepare.scope"
	if runtime.GOOS == "linux" { // on a Mac only services get here
		j.memory = p.st.Spec.Memory
	}
	return p.do(ctx, j)
}

// start wakes Podman up and brings the services.
func (p *podman) start(ctx context.Context, inside bool) error {
	os.Setenv("PATH", getenv(p.login, "PATH"))
	if err := p.machine(ctx); err != nil {
		return err
	}
	return p.services(ctx, inside)
}

func (p *podman) stop() {
	for i := len(p.stops) - 1; i >= 0; i-- {
		p.stops[i]()
	}
	p.stops = nil
}

func (p *podman) prepare(ctx context.Context) (int, error) {
	spec := &p.st.Spec
	if err := p.start(ctx, true); err != nil {
		return 0, err
	}
	if code, err := p.obtain(ctx); code != 0 || err != nil {
		return code, err
	}
	var err error
	if p.user, err = p.whose(); err != nil {
		return 0, err
	}
	if spec.Prepare == "" {
		return 0, nil
	}
	mark, err := p.mark(p.inputs(), "podman", spec.Prepare, p.id)
	if err != nil || p.slot.state.Prepared == mark {
		return 0, err
	}
	if err := p.remake(); err != nil {
		return 0, err
	}
	name := p.name() + "-prepare"
	defer discard(name)
	j := p.container(name, "", []string{"sh", "-c", spec.Prepare})
	j.cpus = spec.CPUs
	code, err := p.stage(ctx, j)
	if err == nil && code == 0 {
		err = p.made(mark)
	}
	return code, err
}

// machine starts the virtual machine Podman needs on a Mac.
func (p *podman) machine(ctx context.Context) error {
	if runtime.GOOS != "darwin" {
		return nil
	}
	if _, err := podmanOut("info", "--format", "{{.Host.Arch}}"); err == nil {
		return nil
	}
	code, err := p.step(ctx, "machine", "start")
	if err == nil && code != 0 {
		err = &ending{wire.PrepareFailed, "the virtual machine of Podman did not start"}
	}
	return err
}

// obtain makes sure the image is on the server: pulls it or builds it from the file of the project.
func (p *podman) obtain(ctx context.Context) (int, error) {
	spec := &p.st.Spec
	platform := spec.Platform
	if platform == "" {
		platform = "linux/" + runtime.GOARCH
	}
	if spec.Containerfile == "" {
		var code int
		var err error
		p.id, code, err = p.pull(ctx, spec.Image, platform)
		return code, err
	}
	file := filepath.Join(p.slot.files(), spec.Containerfile)
	text, err := os.ReadFile(file)
	if err != nil {
		return 0, &ending{wire.PrepareFailed, fmt.Sprintf("containerfile: there is no %s in the project", spec.Containerfile)}
	}
	parts := []string{platform}
	for k, v := range spec.BuildArgs {
		parts = append(parts, k+"="+v)
	}
	sort.Strings(parts)
	mark, err := p.mark(append(sources(string(text)), "/"+spec.Containerfile, ".containerignore", ".dockerignore"), parts...)
	if err != nil {
		return 0, err
	}
	repo := "localhost/offlap/" + strings.ToLower(spec.Project)
	tag := repo + ":" + mark[:16]
	if p.id, err = podmanOut("image", "inspect", "--format", "{{.Id}}", tag); err == nil {
		p.home.usedImage(tag, false)
		return 0, nil
	}
	// Left alone, Podman gives every step a control group outside of ours, where no limit holds.
	groups := []string{"--isolation", "chroot"}
	args := []string{"podman", "--log-level=error"}
	if p.scoped {
		groups = []string{"--cgroup-parent", ""} // the helper knows it, see nest
		args = append(args, "--cgroup-manager=cgroupfs")
	}
	args = append(append(args, "build", "--platform", platform, "-t", tag, "-f", file,
		"--label", "offlap.home="+string(p.home), "--security-opt", "label=disable"), groups...)
	for k, v := range spec.BuildArgs {
		args = append(args, "--build-arg", k+"="+v)
	}
	if err := p.shortNames(); err != nil {
		return 0, err
	}
	before := images()
	code, err := p.stage(ctx, job{argv: append(args, p.slot.files()), env: p.login, dir: "/", cpus: spec.CPUs, build: true})
	for id, name := range images() {
		// What the build pulled and its layers. An image with a name of this machine is not ours.
		if _, old := before[id]; !old && before != nil && !strings.HasPrefix(name, "localhost/") {
			p.home.usedImage(id, true)
		}
	}
	if code == 0 && err == nil {
		p.home.usedImage(tag, true)
		p.forget(repo, tag)
		p.id, err = podmanOut("image", "inspect", "--format", "{{.Id}}", tag)
	}
	return code, err
}

// pull finds an image or brings it and gives its number. A name can lead to an image of another
// architecture, even change to it while other runs work, so only the number is used later.
func (p *podman) pull(ctx context.Context, name, platform string) (id string, code int, err error) {
	for try := 0; ; try++ {
		out, err := podmanOut("image", "inspect", "--format", "{{.Id}} {{.Os}}/{{.Architecture}}", name)
		if id, arch, _ := strings.Cut(out, " "); err == nil && (platform == arch || strings.HasPrefix(platform, arch+"/")) {
			p.home.usedImage(name, try > 0)
			p.home.usedImage(id, try > 0) // it loses its name when the same one comes for another architecture
			return id, 0, nil
		}
		if try == 3 {
			return "", 0, &ending{wire.PrepareFailed, fmt.Sprintf("there is no image %s for %s", name, platform)}
		}
		if err := p.shortNames(); err != nil {
			return "", 0, err
		}
		if code, err := p.step(ctx, "pull", "--platform", platform, name); err != nil || code != 0 {
			return "", code, err
		}
	}
}

const registriesConf = "CONTAINERS_REGISTRIES_CONF"

// shortNames lets Podman find an image like "python:3" where Docker does. Debian and Ubuntu name no
// place to look at, and Podman refuses such names there. The settings of the server stay as they
// are: Podman reads a copy of them with one line more.
func (p *podman) shortNames() error {
	if runtime.GOOS != "linux" || getenv(p.login, registriesConf) != "" {
		return nil
	}
	if places, err := podmanOut("info", "--format", "{{json .Registries}}"); err != nil || strings.Contains(places, `"search"`) {
		return nil // an error shows itself in the next step
	}
	text, err := os.ReadFile(filepath.Join(or(getenv(p.login, "XDG_CONFIG_HOME"), filepath.Join(getenv(p.login, "HOME"), ".config")), "containers/registries.conf"))
	if err != nil {
		text, _ = os.ReadFile("/etc/containers/registries.conf")
	}
	if strings.Contains(string(text), "[registries.") {
		return nil // the old format does not go together with the line
	}
	own := p.home.run(p.supervisor.id, "registries.conf")
	if err := os.WriteFile(own, append([]byte("unqualified-search-registries = [\"docker.io\"]\n"), text...), 0o600); err != nil {
		return err
	}
	p.login = append(p.login, registriesConf+"="+own)
	return nil
}

// usedImage keeps the time an image was used. Only images offlap itself brought are written down,
// so it never removes what somebody else put there.
func (h Home) usedImage(name string, ours bool) {
	mark := h.path("images", files.HashBytes([]byte(name)))
	now := time.Now()
	if os.Chtimes(mark, now, now) != nil && ours {
		os.MkdirAll(filepath.Dir(mark), 0o700)
		os.WriteFile(mark, []byte(name), 0o600)
	}
}

func (h Home) dropImages(before time.Time) {
	for again := true; again; { // an image goes only after those that are built on it
		again = false
		list, _ := os.ReadDir(h.path("images"))
		for _, d := range list {
			mark := h.path("images", d.Name())
			if st, err := d.Info(); err != nil || !st.ModTime().Before(before) {
				continue
			}
			name, _ := os.ReadFile(mark)
			if _, err := podmanOut("rmi", string(name)); err == nil || strings.Contains(err.Error(), "not known") {
				if os.Remove(mark) == nil {
					again = true
				}
			}
		}
	}
}

// images lists what Podman has, also layers without a name; nil when it does not answer.
func images() map[string]string {
	out, err := podmanOut("images", "-a", "--no-trunc", "--format", "{{.ID}} {{.Repository}}")
	if err != nil {
		return nil
	}
	all := map[string]string{}
	for line := range strings.Lines(out) {
		id, name, _ := strings.Cut(strings.TrimSpace(line), " ")
		all[strings.TrimPrefix(id, "sha256:")] = name
	}
	return all
}

// endBuild ends the step of a build that is going on. Podman takes it for a failure and removes what
// it has made so far; killed itself, it would leave that on the disk for ever.
func endBuild(t *tree) {
	for until := time.Now().Add(2 * grace); time.Now().Before(until); time.Sleep(100 * time.Millisecond) {
		list, _ := t.list()
		if len(list) == 0 {
			return
		}
		for _, p := range list {
			line, _ := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", p.pid))
			name, _, _ := strings.Cut(string(line), "\x00")
			if filepath.Base(name) != "podman" && !strings.HasPrefix(name, "buildah-copier") && !strings.HasPrefix(name, "storage-") {
				syscall.Kill(p.pid, syscall.SIGKILL) // the others are Podman under other names, at work on files
			}
		}
	}
}

// forget removes old images of the project, the three newest stay.
func (p *podman) forget(repo, newest string) {
	out, _ := podmanOut("images", "--sort", "created", "--format", "{{.Repository}}:{{.Tag}}", "--filter", "reference="+repo)
	for i, tag := range strings.Fields(out) {
		if i >= 3 && tag != newest {
			podmanOut("rmi", tag)
		}
	}
}

var copies = regexp.MustCompile(`(?im)^\s*(?:COPY|ADD)\s+((?:.*\\\n)*.*)$`)

// Things that make a Containerfile hard to read: files of the project mounted into a step, a comment
// inside a long line, other ends of lines, another sign for a long line.
var odd = regexp.MustCompile(`(?im)--mount|\\\n\s*#|\r|^#\s*escape\s*=|^\s*COPY\s.*<<`)

// sources lists what a Containerfile takes from the project. When it is not plain, everything is.
func sources(text string) []string {
	all := []string{"**"}
	if odd.MatchString(text) {
		return all
	}
	var found []string
	for _, m := range copies.FindAllStringSubmatch(text, -1) {
		words := strings.Fields(strings.ReplaceAll(m[1], "\\\n", " "))
		var paths []string
		stage := false
		for _, w := range words {
			if strings.HasPrefix(w, "--") {
				stage = stage || strings.HasPrefix(w, "--from=")
				continue
			}
			paths = append(paths, w)
		}
		if stage {
			continue
		}
		if len(paths) < 2 || strings.ContainsAny(m[1], `$["<`) {
			return all
		}
		for _, s := range paths[:len(paths)-1] {
			s = strings.Trim(strings.TrimPrefix(s, "./"), "/")
			switch {
			case s == "" || s == ".":
				return all
			case !strings.Contains(s, "://"):
				found = append(found, "/"+s)
			}
		}
	}
	return found
}

// whose finds the user of the image. Its files in /work must belong to us, so a user that is not
// root is mapped to the one of the server.
func (p *podman) whose() (string, error) {
	user := p.st.Spec.User
	if user == "" {
		var err error
		if user, err = podmanOut("image", "inspect", "--format", "{{.Config.User}}", p.id); err != nil {
			return "", err
		}
	}
	if user == "" || user == "root" || user == "0" || strings.HasPrefix(user, "0:") {
		return "", nil
	}
	if m := regexp.MustCompile(`^(\d+)(?::(\d+))?$`).FindStringSubmatch(user); m != nil {
		if m[2] == "" {
			m[2] = m[1]
		}
		return m[1] + ":" + m[2], nil
	}
	memo := p.home.path("cache", ".users", p.id+"-"+files.HashBytes([]byte(user))[:8])
	if data, err := os.ReadFile(memo); err == nil {
		return string(data), nil
	}
	args := []string{"run", "--rm", "--entrypoint", "", "--network", "none", "--security-opt", "label=disable",
		"--cgroups=disabled", "--user", user}
	out, err := podmanOut(append(args, p.id, "sh", "-c", `echo "$(id -u):$(id -g)"`)...)
	if err != nil {
		return "", err
	}
	os.MkdirAll(filepath.Dir(memo), 0o700)
	os.WriteFile(memo, []byte(out), 0o600)
	return out, nil
}

// wantsKVM tells whether options of podman run ask for the device of virtual machines.
func wantsKVM(options []string) bool {
	return slices.ContainsFunc(options, func(o string) bool {
		device, ok := strings.CutPrefix(o, "--device=")
		from, _, _ := strings.Cut(device, ":")
		return ok && from == kvm
	})
}

// container is a job that runs a command in a container of its own.
func (p *podman) container(name, dir string, argv []string) job {
	spec := &p.st.Spec
	args := append([]string{"podman", "--log-level=error", "run", "--name", name}, p.home.labels(p.supervisor.id)...)
	args = append(args,
		"--entrypoint", "", "--security-opt", "label=disable", "--pull", "never",
		"--cgroups=disabled", // the scope around podman holds the limits
		"-v", p.slot.files()+":"+workdir, "-w", filepath.Join(workdir, dir))
	if p.net != "" {
		args = append(args, "--network", "container:"+p.net)
	} else {
		args = append(args, p.network()...)
	}
	for _, d := range spec.Data {
		args = append(args, "-v", p.home.data(d.Manifest)+":/data/"+d.Name+":ro")
	}
	if hasInit() {
		// A shell as the first process of a container does not hear a request to end.
		args = append(args, "--init")
	}
	if spec.Platform != "" {
		args = append(args, "--platform", spec.Platform)
	}
	if p.user != "" {
		uid, gid, _ := strings.Cut(p.user, ":")
		args = append(args, "--userns", "keep-id:uid="+uid+",gid="+gid, "--user", p.user)
	} else if spec.User != "" {
		args = append(args, "--user", spec.User)
	}
	args = append(args, spec.Podman...)
	if wantsKVM(spec.Podman) && !slices.ContainsFunc(spec.Podman, func(o string) bool { return strings.HasPrefix(o, "--group-add") }) {
		args = append(args, "--group-add=keep-groups") // the right to the device comes from a group
	}
	for _, c := range spec.Cache {
		from := p.home.path("cache", spec.Project, strings.ReplaceAll(strings.Trim(c, "/"), "/", "_"))
		os.MkdirAll(from, 0o755)
		now := time.Now()
		os.Chtimes(filepath.Dir(from), now, now)
		args = append(args, "-v", from+":"+c)
	}
	for _, dir := range spec.Tmpfs {
		args = append(args, "--tmpfs", dir+":rw,exec,mode=1777")
	}
	if spec.Script != "" {
		args = append(args, "-v", p.home.run(p.supervisor.id, "script")+":/offlap:ro")
	}
	for k, v := range p.variables() {
		if _, hidden := p.secrets[k]; !hidden {
			args = append(args, "--env", k+"="+v)
		}
	}
	j := job{env: p.login, dir: "/", kill: stopper(name), began: func() bool {
		out, err := podmanOut("inspect", "--format", "{{.State.StartedAt.IsZero}}", name)
		return err == nil && out == "false"
	}}
	// This program starts the command: it says plainly when there is no such command, and it takes
	// the secret variables, which are not in the settings of the container that way.
	self, _ := os.Executable()
	args = append(args, "-v", self+":"+helperInside+":ro")
	how := "become"
	if len(p.secrets) > 0 {
		args, how = append(args, "-i"), "unwrap"
		j.stdin, _ = json.Marshal(p.secrets)
	}
	argv = append([]string{helperInside, how}, argv...)
	j.argv = slices.Concat(args, []string{p.id}, argv)
	return j
}

// hasInit tells whether Podman has its small first process.
func hasInit() bool {
	for _, f := range []string{"/usr/libexec/podman/catatonit", "/usr/lib/podman/catatonit", "/usr/libexec/catatonit/catatonit"} {
		if _, err := os.Stat(f); err == nil {
			return true
		}
	}
	return false
}

func stopper(name string) func(time.Duration) {
	return func(grace time.Duration) {
		podmanOut("stop", "-t", fmt.Sprint(int(grace.Seconds())), name)
	}
}

func (p *podman) command(argv []string) job {
	if p.st.Spec.Shell {
		argv = []string{helperInside, "hold", heldInside}
	}
	argv, err := p.script(argv, "/offlap/script")
	if err != nil {
		p.note("%v", err)
	}
	j := p.container(p.name(), p.st.Spec.Dir, argv)
	j.memory = p.st.Spec.Memory
	return j
}

func (p *podman) files() (string, error) { return p.slot.files(), nil }

func (p *podman) close() {
	if err := discard(p.name()); err != nil {
		p.note("the container is still on the server, a later run removes it: %v", err)
	}
	p.stop()
}
