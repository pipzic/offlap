package server

import (
	"context"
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
	"time"

	"github.com/pipzic/offlap/internal/files"
	"github.com/pipzic/offlap/internal/wire"
)

// podman runs the command in a container. The project is at /work, everything written there and to
// the caches belongs to the user of the server, never to root.
type podman struct {
	*supervisor
	image string // what to run: a name or a tag of our own
	id    string // of the image
	user  string // "uid:gid" when the image does not work as root
	net   string // container whose network the others share
	stops []func()
}

const workdir = "/work"

func (p *podman) name() string { return "offlap-" + p.supervisor.id }

func podmanOut(args ...string) (string, error) {
	c := exec.Command("podman", append([]string{"--log-level=error"}, args...)...)
	c.Env = userEnv(os.Environ())
	out, err := c.Output()
	var e *exec.ExitError
	if errors.As(err, &e) && len(e.Stderr) > 0 {
		err = fmt.Errorf("podman %s: %s", args[0], strings.TrimSpace(string(e.Stderr)))
	}
	return strings.TrimSpace(string(out)), err
}

// step runs one podman command of the preparation with its output in prepare.log.
func (p *podman) step(ctx context.Context, args ...string) (int, error) {
	j := job{argv: append([]string{"podman", "--log-level=error"}, args...), env: p.login, dir: "/", cpus: p.st.Spec.CPUs}
	return p.stage(ctx, j)
}

func (p *podman) stage(ctx context.Context, j job) (int, error) {
	j.log, j.unit = p.home.run(p.supervisor.id, "prepare.log"), p.name()+"-prepare.scope"
	if runtime.GOOS != "darwin" {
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
	if p.id, err = podmanOut("image", "inspect", "--format", "{{.Id}}", p.image); err != nil {
		return 0, err
	}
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
	p.slot.state.Prepared = ""
	if err := p.slot.save(); err != nil {
		return 0, err
	}
	args, env := p.arguments(p.name()+"-prepare", "", []string{"sh", "-c", spec.Prepare})
	name := p.name() + "-prepare"
	defer podmanOut("rm", "-f", "-t", "0", name)
	code, err := p.stage(ctx, job{argv: args, env: env, dir: "/", cpus: spec.CPUs, kill: stopper(name)})
	if err == nil && code == 0 {
		p.slot.state.Prepared = mark
		err = p.slot.save()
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
		p.image = spec.Image
		// The same name can hold an image of another architecture.
		arch, err := podmanOut("image", "inspect", "--format", "{{.Os}}/{{.Architecture}}", p.image)
		if err == nil && strings.HasPrefix(platform, arch) {
			p.home.usedImage(p.image, false)
			return 0, nil
		}
		code, err := p.step(ctx, "pull", "--platform", platform, spec.Image)
		if err == nil && code == 0 {
			p.home.usedImage(p.image, true)
		}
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
	p.image = repo + ":" + mark[:16]
	if _, err := podmanOut("image", "inspect", "--format", "{{.Id}}", p.image); err == nil {
		p.home.usedImage(p.image, false)
		return 0, nil
	}
	args := []string{"build", "--platform", platform, "-t", p.image, "-f", file,
		"--label", "offlap.project=" + spec.Project, "--security-opt", "label=disable"}
	if !isSocket(getenv(userEnv(append(os.Environ(), p.login...)), "XDG_RUNTIME_DIR")+"/bus") && runtime.GOOS == "linux" {
		// Without the D-Bus of the user the steps of a build cannot get their control groups.
		args = append(args, "--isolation", "chroot")
	}
	for k, v := range spec.BuildArgs {
		args = append(args, "--build-arg", k+"="+v)
	}
	code, err := p.step(ctx, append(args, p.slot.files())...)
	if code == 0 && err == nil {
		p.home.usedImage(p.image, true)
		p.forget(repo)
	}
	return code, err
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
	list, _ := os.ReadDir(h.path("images"))
	for _, d := range list {
		mark := h.path("images", d.Name())
		if st, err := d.Info(); err != nil || !st.ModTime().Before(before) {
			continue
		}
		name, _ := os.ReadFile(mark)
		if _, err := podmanOut("rmi", string(name)); err == nil || strings.Contains(err.Error(), "not known") {
			os.Remove(mark)
		}
	}
}

func isSocket(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.Mode()&os.ModeSocket != 0
}

// forget removes old images of the project, the three newest stay.
func (p *podman) forget(repo string) {
	out, _ := podmanOut("images", "--sort", "created", "--format", "{{.Repository}}:{{.Tag}}", "--filter", "reference="+repo)
	for i, tag := range strings.Fields(out) {
		if i >= 3 && tag != p.image {
			podmanOut("rmi", tag)
		}
	}
}

var copies = regexp.MustCompile(`(?im)^\s*(?:COPY|ADD)\s+((?:.*\\\n)*.*)$`)

// sources lists what a Containerfile takes from the project. When it is not plain, everything is.
func sources(text string) []string {
	all := []string{"**"}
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
		if user, err = podmanOut("image", "inspect", "--format", "{{.Config.User}}", p.image); err != nil {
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
	args := []string{"run", "--rm", "--entrypoint", "", "--network", "none", "--security-opt", "label=disable", "--user", user}
	if runtime.GOOS == "linux" {
		args = append(args, "--cgroups=disabled")
	}
	out, err := podmanOut(append(args, p.image, "sh", "-c", `echo "$(id -u):$(id -g)"`)...)
	if err != nil {
		return "", err
	}
	os.MkdirAll(filepath.Dir(memo), 0o700)
	os.WriteFile(memo, []byte(out), 0o600)
	return out, nil
}

// arguments makes the command line of `podman run` and the environment for it.
func (p *podman) arguments(name, dir string, argv []string) (args, env []string) {
	spec := &p.st.Spec
	args = []string{"podman", "--log-level=error", "run", "--name", name, "--label", "offlap=" + p.supervisor.id,
		"--entrypoint", "", "--security-opt", "label=disable", "--pull", "never",
		"-v", p.slot.files() + ":" + workdir, "-w", filepath.Join(workdir, dir)}
	if runtime.GOOS == "linux" {
		// The scope around podman holds the limits.
		args = append(args, "--cgroups=disabled")
	} else {
		limit := fmt.Sprintf("%dm", spec.Memory>>20)
		args = append(args, "--memory", limit, "--memory-swap", limit)
		if spec.CPUs > 0 {
			args = append(args, "--cpus", fmt.Sprint(spec.CPUs))
		}
	}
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
	}
	for _, c := range spec.Cache {
		from := p.home.path("cache", spec.Project, strings.ReplaceAll(strings.Trim(c, "/"), "/", "_"))
		os.MkdirAll(from, 0o755)
		now := time.Now()
		os.Chtimes(filepath.Dir(from), now, now)
		args = append(args, "-v", from+":"+c)
	}
	if spec.Script != "" {
		args = append(args, "-v", p.home.run(p.supervisor.id, "script")+":/offlap:ro")
	}
	env = append([]string{}, p.login...)
	for k, v := range p.variables() {
		if _, hidden := p.secrets[k]; hidden {
			// The value goes through the environment of podman, not through its arguments.
			args = append(args, "--env", k)
			env = append(env, k+"="+v)
		} else {
			args = append(args, "--env", k+"="+v)
		}
	}
	return slices.Concat(args, []string{p.image}, argv), env
}

// hasInit tells whether Podman has its small first process; on a Mac it is in the virtual machine.
func hasInit() bool {
	for _, f := range []string{"/usr/libexec/podman/catatonit", "/usr/lib/podman/catatonit", "/usr/libexec/catatonit/catatonit"} {
		if _, err := os.Stat(f); err == nil {
			return true
		}
	}
	return runtime.GOOS == "darwin"
}

func stopper(name string) func(time.Duration) {
	return func(grace time.Duration) {
		podmanOut("stop", "-t", fmt.Sprint(int(grace.Seconds())), name)
	}
}

func (p *podman) command(argv []string) job {
	if p.st.Spec.Shell {
		argv = waiting
	}
	argv, err := p.script(argv, "/offlap/script")
	if err != nil {
		p.note("%v", err)
	}
	args, env := p.arguments(p.name(), p.st.Spec.Dir, argv)
	j := job{argv: args, env: env, dir: "/", kill: stopper(p.name())}
	if runtime.GOOS == "linux" {
		j.memory = p.st.Spec.Memory
	}
	return j
}

func (p *podman) files() (string, error) { return p.slot.files(), nil }

func (p *podman) outOfMemory() bool {
	if runtime.GOOS == "linux" {
		return false // the scope knows
	}
	out, _ := podmanOut("inspect", "--format", "{{.State.OOMKilled}}", p.name())
	return out == "true"
}

func (p *podman) close() {
	podmanOut("rm", "-f", "-t", "0", p.name())
	p.stop()
}
