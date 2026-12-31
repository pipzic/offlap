package client

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/BurntSushi/toml"

	"github.com/pipzic/offlap/internal/wire"
)

// ProjectFile is the name of the file a project may have in its root.
const ProjectFile = "offlap.toml"

// Settings say how to run. They stand at the top of offlap.toml for all tasks, a task may replace
// any of them, a flag on the command line replaces both.
type Settings struct {
	Run           any               `toml:"run"` // text for the shell or a list of arguments
	Dir           string            `toml:"dir"`
	Native        bool              `toml:"native"`
	Image         string            `toml:"image"`
	Containerfile string            `toml:"containerfile"`
	BuildArgs     map[string]string `toml:"build_args"`
	Platform      string            `toml:"platform"`
	User          string            `toml:"user"`
	Podman        []string          `toml:"podman"` // more options of `podman run`
	Prepare       string            `toml:"prepare"`
	PrepareInputs []string          `toml:"prepare_inputs"`
	Env           map[string]string `toml:"env"`
	Secrets       []string          `toml:"secrets"`
	Keep          []string          `toml:"keep"`
	Cache         []string          `toml:"cache"`
	Tmpfs         []string          `toml:"tmpfs"`
	Get           []string          `toml:"get"`
	Include       []string          `toml:"include"`
	Exclude       []string          `toml:"exclude"`
	Memory        string            `toml:"memory"`
	CPUs          float64           `toml:"cpus"`
	Time          string            `toml:"time"`
	Silence       string            `toml:"silence"`
	Git           bool              `toml:"git"`     // send the history too
	Tunnels       map[string]string `toml:"tunnels"` // name -> address the laptop can reach
	Data          map[string]string `toml:"data"`    // name -> path on the laptop
	Needs         []string          `toml:"needs"`   // names of services
}

// Service is a program the tests talk to, in a container beside the command.
type Service struct {
	Image   string            `toml:"image"`
	Port    int               `toml:"port"`
	Env     map[string]string `toml:"env"`
	Command []string          `toml:"command"`
	Ready   string            `toml:"ready"`
	Tmpfs   []string          `toml:"tmpfs"`
	Memory  string            `toml:"memory"`
	Podman  []string          `toml:"podman"` // more options of `podman run`
}

type Project struct {
	Root string // of the working copy
	Name string
	Dir  string // where the caller stands inside it
	Settings
	Tasks    map[string]Settings
	Services map[string]Service
}

// FindProject looks for offlap.toml from dir up, then for the root of the repository. Without
// both the directory itself is the project.
func FindProject(dir string) (*Project, error) {
	dir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, err
	}
	root := ""
	for d := dir; ; d = filepath.Dir(d) {
		if _, err := os.Stat(filepath.Join(d, ProjectFile)); err == nil {
			root = d
			break
		}
		if d == filepath.Dir(d) {
			break
		}
	}
	if root == "" {
		root = dir
		if out, err := git(dir, "rev-parse", "--show-toplevel"); err == nil {
			root = strings.TrimSpace(out)
		}
	}
	if home, _ := os.UserHomeDir(); root == "/" || root == home {
		return nil, fmt.Errorf("%s is not a project; go to the directory of one", root)
	}
	p := &Project{Root: root, Name: filepath.Base(root)}
	if p.Dir, err = filepath.Rel(root, dir); err != nil {
		return nil, err
	}
	return p, p.read()
}

func (p *Project) read() error {
	path := filepath.Join(p.Root, ProjectFile)
	text, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var f struct {
		Name string `toml:"name"`
		Settings
		Tasks    map[string]Settings `toml:"tasks"`
		Services map[string]Service  `toml:"services"`
	}
	md, err := toml.Decode(string(text), &f)
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	if odd := md.Undecoded(); len(odd) > 0 {
		key := odd[0][len(odd[0])-1]
		hint := ""
		switch {
		case key == "command" && odd[0][0] != "services":
			hint = "; the command of a task is `run`"
		case key == "run" && odd[0][0] == "services":
			hint = "; the command of a service is `command`"
		}
		return fmt.Errorf("%s: line %d: unknown setting %q%s", path, lineOf(string(text), key), odd[0].String(), hint)
	}
	if f.Run != nil {
		return fmt.Errorf("%s: `run` belongs to a task: [tasks.test]", path)
	}
	if f.Name != "" {
		p.Name = f.Name
	}
	p.Settings, p.Tasks, p.Services = f.Settings, f.Tasks, f.Services
	rooted := func(s Settings) {
		for name, at := range s.Data {
			if !filepath.IsAbs(at) && !strings.HasPrefix(at, "~/") {
				s.Data[name] = filepath.Join(p.Root, at)
			}
		}
	}
	rooted(p.Settings)
	for _, t := range p.Tasks {
		rooted(t)
	}
	for name, s := range p.Services {
		if s.Image == "" || s.Port < 1 || s.Port > 65535 || !variable.MatchString(name) {
			return fmt.Errorf("%s: service %q needs `image`, `port` and a name fit for a variable", path, name)
		}
		if _, err := ParseSize(s.Memory); err != nil {
			return fmt.Errorf("%s: service %q: memory: %w", path, name, err)
		}
		if err := checkPodman(s.Podman); err != nil {
			return fmt.Errorf("%s: service %q: %w", path, name, err)
		}
	}
	for name, t := range p.Tasks {
		if t.Run == nil {
			return fmt.Errorf("%s: task %q has no `run`", path, name)
		}
		merged := p.Settings.With(t)
		if err := merged.Check(); err != nil {
			return fmt.Errorf("%s: task %q: %w", path, name, err)
		}
	}
	if err := p.Settings.Check(); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

func lineOf(text, key string) int {
	re := regexp.MustCompile(`^\s*\[*[\w."-]*` + regexp.QuoteMeta(key) + `"?\s*[\]=]`)
	n := 0
	for line := range strings.Lines(text) {
		n++
		if re.MatchString(line) {
			return n
		}
	}
	return n
}

// With returns s with everything o sets on top of it.
func (s Settings) With(o Settings) Settings {
	if o.Native || o.Image != "" || o.Containerfile != "" {
		s.Native, s.Image, s.Containerfile = o.Native, o.Image, o.Containerfile
	}
	if o.Run != nil {
		s.Run = o.Run
	}
	text := func(to *string, from string) {
		if from != "" {
			*to = from
		}
	}
	list := func(to *[]string, from []string) {
		if from != nil {
			*to = from
		}
	}
	text(&s.Dir, o.Dir)
	text(&s.Platform, o.Platform)
	text(&s.User, o.User)
	text(&s.Prepare, o.Prepare)
	text(&s.Memory, o.Memory)
	text(&s.Time, o.Time)
	text(&s.Silence, o.Silence)
	list(&s.Podman, o.Podman)
	list(&s.PrepareInputs, o.PrepareInputs)
	list(&s.Secrets, o.Secrets)
	list(&s.Keep, o.Keep)
	list(&s.Cache, o.Cache)
	list(&s.Tmpfs, o.Tmpfs)
	list(&s.Get, o.Get)
	list(&s.Include, o.Include)
	list(&s.Exclude, o.Exclude)
	if o.CPUs > 0 {
		s.CPUs = o.CPUs
	}
	s.Env, s.BuildArgs = join(s.Env, o.Env), join(s.BuildArgs, o.BuildArgs)
	s.Tunnels, s.Data = join(s.Tunnels, o.Tunnels), join(s.Data, o.Data)
	s.Git = s.Git || o.Git
	list(&s.Needs, o.Needs)
	return s
}

func join(a, b map[string]string) map[string]string {
	if len(a)+len(b) == 0 {
		return nil
	}
	out := maps.Clone(a)
	if out == nil {
		out = map[string]string{}
	}
	maps.Copy(out, b)
	return out
}

func (s Settings) Check() error {
	n := 0
	for _, on := range []bool{s.Native, s.Image != "", s.Containerfile != ""} {
		if on {
			n++
		}
	}
	if n > 1 {
		return errors.New("choose one of `native`, `image` and `containerfile`")
	}
	if _, err := ParseSize(s.Memory); err != nil {
		return fmt.Errorf("memory: %w", err)
	}
	for name, v := range map[string]string{"time": s.Time, "silence": s.Silence} {
		if _, err := ParseTime(v); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	}
	for name, dirs := range map[string][]string{"cache": s.Cache, "tmpfs": s.Tmpfs} {
		for _, d := range dirs {
			if !strings.HasPrefix(d, "/") {
				return fmt.Errorf("%s: %q must be a full path inside the container", name, d)
			}
		}
	}
	if err := checkPodman(s.Podman); err != nil {
		return err
	}
	for _, m := range []map[string]string{s.Tunnels, s.Data} {
		for name := range m {
			if !variable.MatchString(name) {
				return fmt.Errorf("%q is not a name for a variable", name)
			}
		}
	}
	if s.Dir != "" && !filepath.IsLocal(s.Dir) {
		return fmt.Errorf("dir: %q is outside the project", s.Dir)
	}
	return nil
}

func checkPodman(options []string) error {
	for _, o := range options {
		if !strings.HasPrefix(o, "-") {
			return fmt.Errorf("podman: %q is not an option; write name and value as one: \"--device=/dev/net/tun\"", o)
		}
	}
	return nil
}

var variable = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// Beside finds the services the settings need.
func (p *Project) Beside(s Settings) (all []wire.Service, err error) {
	for _, name := range s.Needs {
		d, ok := p.Services[name]
		if !ok {
			return nil, fmt.Errorf("needs: there is no [services.%s] in %s", name, ProjectFile)
		}
		memory, _ := ParseSize(d.Memory)
		all = append(all, wire.Service{Name: name, Image: d.Image, Port: d.Port, Env: d.Env, Command: d.Command,
			Ready: d.Ready, Tmpfs: d.Tmpfs, Memory: memory, Podman: d.Podman})
	}
	return all, nil
}

// Targets gives the tunnels as names and addresses in the same order.
func (s Settings) Targets() (names, targets []string) {
	names = slices.Sorted(maps.Keys(s.Tunnels))
	for _, n := range names {
		targets = append(targets, address(s.Tunnels[n]))
	}
	return names, targets
}

// Spec turns the settings into what the server understands.
func (s Settings) Spec() (wire.Spec, error) {
	if err := s.Check(); err != nil {
		return wire.Spec{}, err
	}
	memory, _ := ParseSize(s.Memory)
	limit, _ := ParseTime(s.Time)
	silence, _ := ParseTime(s.Silence)
	return wire.Spec{Dir: s.Dir, Env: s.Env, Image: s.Image, Containerfile: s.Containerfile, BuildArgs: s.BuildArgs,
		Platform: s.Platform, User: s.User, Podman: s.Podman, Prepare: s.Prepare, PrepareInputs: s.PrepareInputs, Keep: s.Keep, Cache: s.Cache,
		Tmpfs: s.Tmpfs, Get: s.Get, Memory: memory, CPUs: s.CPUs, Time: int64(limit.Seconds()), Silence: int64(silence.Seconds())}, nil
}

// Command turns `run` of a task and more arguments into what to execute.
func (s Settings) Command(more []string) ([]string, error) {
	switch run := s.Run.(type) {
	case string:
		if len(more) == 0 {
			return []string{"sh", "-c", run}, nil
		}
		return append([]string{"sh", "-c", strings.TrimRight(run, " \n") + ` "$@"`, "sh"}, more...), nil
	case []any:
		var argv []string
		for _, a := range run {
			text, ok := a.(string)
			if !ok {
				return nil, fmt.Errorf("run: %v is not a text", a)
			}
			argv = append(argv, text)
		}
		if len(argv) > 0 {
			return append(argv, more...), nil
		}
	}
	return nil, errors.New("run: a text or a list of texts is needed")
}

func (p *Project) TaskNames() []string { return slices.Sorted(maps.Keys(p.Tasks)) }

// Key names the project on a server.
func (p *Project) Key() string { return projectKey(p.Root, p.Name) }

// Version tells which code it is: the commit, the branch and whether something is not committed.
func (p *Project) Version() (commit, branch string, changed bool) {
	out, err := git(p.Root, "rev-parse", "HEAD")
	if err != nil {
		return "", "", false
	}
	commit = strings.TrimSpace(out)
	if out, err = git(p.Root, "branch", "--show-current"); err == nil {
		branch = strings.TrimSpace(out)
	}
	out, err = git(p.Root, "status", "--porcelain", "-z", "--", ".")
	return commit, branch, err == nil && out != ""
}

var sized = regexp.MustCompile(`(?i)^(\d+(?:\.\d+)?)\s*([kmgt]?)(?:i?b)?$`)

// ParseSize reads 500M, 4G, 1.5GB. Empty is 0.
func ParseSize(s string) (int64, error) {
	if s == "" {
		return 0, nil
	}
	m := sized.FindStringSubmatch(strings.TrimSpace(s))
	if m == nil {
		return 0, fmt.Errorf("%q is not a size, write 500M or 4G", s)
	}
	n, _ := strconv.ParseFloat(m[1], 64)
	n *= float64(int64(1) << (10 * strings.Index(" kmgt", strings.ToLower(m[2] + " ")[:1])))
	if n < 16<<20 {
		return 0, fmt.Errorf("%q is too little, write 500M or 4G", s)
	}
	return int64(n), nil
}

// ParseTime reads 90s, 30m, 1h30m. Empty is 0.
func ParseTime(s string) (time.Duration, error) {
	if s == "" {
		return 0, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil || d < time.Second {
		return 0, fmt.Errorf("%q is not a time, write 90s, 30m or 1h30m", s)
	}
	return d, nil
}
