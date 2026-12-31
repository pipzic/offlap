package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/pipzic/offlap/internal/client"
	"github.com/pipzic/offlap/internal/wire"
)

var viewFlags = []string{"wait=", "s,short", "full", "tail=", "json", "to=", "overwrite"}

var runFlags = parseFlags(append(viewFlags, "on=", "image=", "containerfile=", "native", "platform=", "user=", "podman=", "dir=",
	"env=", "secret=", "prepare=", "include=", "exclude=", "keep=", "cache=", "tmpfs=", "fresh", "get=", "memory=", "cpus=",
	"time=", "silence=", "d,detach", "no-wait", "script=", "tunnel=", "data=", "git")...)

// parseRun splits the arguments of `run`: flags of offlap, then a task or a command.
func parseRun(args []string, isTask func(string) bool) (o options, task string, rest []string, err error) {
	o = options{}
	for len(args) > 0 {
		switch {
		case args[0] == "--":
			return o, task, append(rest, args[1:]...), nil
		case isFlag(args[0]):
			if args, err = runFlags.take(args, o); err != nil {
				if task != "" {
					err = usagef("%v; arguments of the task go after --", err)
				}
				return nil, "", nil, err
			}
		case task == "" && isTask(args[0]) && !o.on("script"):
			task, args = args[0], args[1:]
		case task == "":
			return o, "", args, nil
		default:
			rest, args = append(rest, args[0]), args[1:]
		}
	}
	return o, task, rest, nil
}

func here() (*client.Project, error) {
	dir, err := os.Getwd()
	if err != nil {
		return nil, err
	}
	p, err := client.FindProject(dir)
	return p, plain(err)
}

func pick(name string) (client.Server, error) {
	cfg, err := client.LoadConfig()
	if err != nil {
		return client.Server{}, plain(err)
	}
	s, err := cfg.Pick(name)
	if errors.Is(err, client.ErrChoose) {
		showServers(context.Background(), cfg, os.Stderr)
	}
	return s, plain(err)
}

func link(s client.Server) *client.Link {
	return &client.Link{Server: s, Patience: 5 * time.Minute, Say: say}
}

func cmdRun(ctx context.Context, args []string) (int, error) {
	p, err := here()
	if err != nil {
		return 0, err
	}
	o, task, rest, err := parseRun(args, func(name string) bool { _, ok := p.Tasks[name]; return ok })
	if err != nil {
		return 0, err
	}
	v, err := newView(o)
	if err != nil {
		return 0, err
	}
	set, spec, secrets, err := describe(p, o, task, rest)
	if err != nil {
		return 0, err
	}
	r, err := start(ctx, p, o, set, spec, secrets)
	if err != nil {
		return 0, err
	}
	defer r.Close()
	server, spec := r.Server, r.st.Spec
	if o.on("detach") {
		if len(set.Tunnels) > 0 {
			say("the run needs this laptop (%s): keep `offlap wait %s` going", strings.Join(spec.Tunnels, ", "), spec.ID)
		}
		if v.json {
			return 0, printJSON(newResult(server.Name, &r.st))
		}
		say("run %s on %s: %s", spec.ID, server.Name, spec.Name)
		fmt.Println(spec.ID)
		return 0, nil
	}
	extra := ""
	if r.sent.Files > 0 {
		extra = fmt.Sprintf(" (sent %s, %s)", count(r.sent.Files, "file"), size(r.sent.Bytes))
	}
	say("run %s on %s: %s%s", spec.ID, server.Name, spec.Name, extra)
	v.project, v.tunnels, v.get, v.include = p, set.Tunnels, append([]string{}, spec.Get...), set.Include
	return v.follow(ctx, r.Link, spec.ID)
}

// started is a run on a server and the connection to it.
type started struct {
	*client.Link
	st   wire.Status
	sent client.Sent
}

// start sends what the run needs and hands it to the server.
func start(ctx context.Context, p *client.Project, o options, set client.Settings, spec wire.Spec, secrets map[string]string) (*started, error) {
	if err := agree(ctx, p); err != nil {
		return nil, err
	}
	server, err := pick(o.last("on"))
	if err != nil {
		return nil, err
	}
	l := link(server)
	fail := true
	defer func() {
		if fail {
			l.Close()
		}
	}()
	if spec.InPodman() {
		// The containers of a Mac run in a virtual machine, which has files and memory of its own.
		system, err := l.System(ctx)
		if err != nil {
			return nil, err
		}
		if system == "darwin" {
			l.Close()
			server.Inside = true
			l = link(server)
		}
	}
	// Connecting and reading the project take about the same time, so they go together.
	early := make(chan struct{})
	go func() {
		l.Do(ctx, func(*wire.Session) error { return nil })
		close(early)
	}()
	r := &started{Link: l}
	try := 0
send:
	spec.Data = nil
	for name, path := range set.Data {
		d, err := sendData(ctx, l, name, path)
		if err != nil {
			return nil, err
		}
		spec.Data = append(spec.Data, d)
	}
	for ; ; try++ {
		list, err := client.List(p.Root, set.Include, set.Exclude, set.Git)
		if err != nil {
			return nil, plain(err)
		}
		if len(list.Secrets) > 0 && try == 0 {
			say("not sent, they look like secrets: %s (send with --include)", few(list.Secrets, 5))
			if set.Git {
				say("but the history is sent, with those of them that were ever committed")
			}
		}
		if try == 0 {
			for _, f := range list.Absent(spec.Dir, spec.Argv, slices.Concat(set.Keep, set.Get, set.Exclude)) {
				why := "git ignores it"
				if client.Secret(f) {
					why = "it looks like a secret"
				}
				say("%s is not sent, %s; if the run needs it: --include %s", f, why, f)
			}
		}
		if len(list.Files) == 0 {
			return nil, plain(errors.New("the project has no files to send"))
		}
		spec.Commit, spec.Branch, spec.Changed = p.Version()
		<-early
		spec.Manifest, r.sent, err = l.Send(ctx, list.Files, false, list.Source)
		if err == nil {
			break
		}
		if !errors.Is(err, client.ErrChanging) || try == 3 {
			return nil, err
		}
	}
	// Written down first: whatever happens to this process, the run can be found.
	note := client.Record{ID: spec.ID, Server: server.Name, Address: server.Address, Inside: server.Inside, Root: p.Root, Name: spec.Name, Created: time.Now(), Tunnels: set.Tunnels, Get: spec.Get, Include: set.Include}
	if err := client.Remember(note); err != nil {
		return nil, err
	}
	current = spec.ID
	// The server answers at once. An interruption now would leave a run nobody knows of, so it
	// takes effect a few seconds later.
	calm, cancel := context.WithCancel(context.WithoutCancel(ctx))
	defer cancel()
	defer context.AfterFunc(ctx, func() { time.AfterFunc(5*time.Second, cancel) })()
	if err := l.Call(calm, wire.Start, wire.StartRequest{Spec: spec, Secrets: secrets, NoWait: o.on("no-wait")}, &r.st); err != nil {
		var refused *wire.Error
		if errors.As(err, &refused) {
			note.Refused, current = true, ""
			client.Remember(note)
			if refused.Kind == wire.KindChanged && try < 3 {
				try++ // somebody cleaned the server after the files came
				goto send
			}
			return nil, err
		}
		say("nobody knows whether run %s has started; see: offlap wait %s", spec.ID, spec.ID)
		if ctx.Err() != nil {
			err = client.ErrConnect
		}
		return nil, err
	}
	fail = false
	return r, nil
}

// agree makes sure a person knows what the project file wants from the laptop.
func agree(ctx context.Context, p *client.Project) error {
	if p.Allowed() {
		return nil
	}
	say("%s of this project wants to:", client.ProjectFile)
	for _, w := range p.Wishes() {
		fmt.Fprintln(os.Stderr, "  "+w)
	}
	if !client.Interactive() {
		return plain(errors.New("nothing was started; to agree, once: offlap allow"))
	}
	if yes, err := confirm(ctx, "agree?"); err != nil || !yes {
		return either(err, plain(errors.New("nothing was started")))
	}
	return p.Allow()
}

func cmdAllow(_ context.Context, args []string) (int, error) {
	if len(args) > 0 {
		return 0, usagef("allow takes no arguments")
	}
	p, err := here()
	if err != nil {
		return 0, err
	}
	if len(p.Wishes()) == 0 {
		say("the project file asks nothing from this laptop")
		return 0, nil
	}
	say("agreed; the project in %s may:", p.Root)
	for _, w := range p.Wishes() {
		fmt.Fprintln(os.Stderr, "  "+w)
	}
	return 0, p.Allow()
}

// sendData brings a directory from outside the project to the server. It stays there for later runs.
func sendData(ctx context.Context, l *client.Link, name, path string) (wire.Data, error) {
	for try := 0; ; try++ {
		root, file, list, err := client.ListData(path)
		if err != nil {
			return wire.Data{}, plain(fmt.Errorf("data %s: %w", name, err))
		}
		if len(list) == 0 {
			return wire.Data{}, plain(fmt.Errorf("data %s: there are no files in %s", name, path))
		}
		hash, sent, err := l.Send(ctx, list, true, func(p string) string { return filepath.Join(root, p) })
		if err == nil {
			if sent.Files > 0 {
				say("%s: sent %s, %s", name, count(sent.Files, "file"), size(sent.Bytes))
			}
			return wire.Data{Name: name, Manifest: hash, File: file}, nil
		}
		if !errors.Is(err, client.ErrChanging) || try == 3 {
			return wire.Data{}, err
		}
	}
}

// pairs reads flags like NAME=VALUE.
func pairs(o options, flag string) (map[string]string, error) {
	m := map[string]string{}
	for _, kv := range o[flag] {
		name, value, ok := strings.Cut(kv, "=")
		if !ok || value == "" {
			return nil, fmt.Errorf("--%s %s: write NAME=VALUE", flag, kv)
		}
		m[name] = value
	}
	return m, nil
}

// describe puts together the project file and the flags.
func describe(p *client.Project, o options, task string, rest []string) (set client.Settings, spec wire.Spec, secrets map[string]string, err error) {
	fail := func(err error) (client.Settings, wire.Spec, map[string]string, error) {
		return client.Settings{}, wire.Spec{}, nil, plain(err)
	}
	set = p.Settings
	if task != "" {
		set = set.With(p.Tasks[task])
	}
	over := client.Settings{Native: o.on("native"), Image: o.last("image"), Containerfile: o.last("containerfile"),
		Platform: o.last("platform"), User: o.last("user"), Dir: o.last("dir"), Prepare: o.last("prepare"),
		Memory: o.last("memory"), Time: o.last("time"), Silence: o.last("silence")}
	if n := o.last("cpus"); n != "" {
		if over.CPUs, err = strconv.ParseFloat(n, 64); err != nil || over.CPUs <= 0 {
			return fail(fmt.Errorf("--cpus: %q is not a number of processors", n))
		}
	}
	over.Env = map[string]string{}
	for _, kv := range o["env"] {
		name, value, ok := strings.Cut(kv, "=")
		if !ok {
			if value, ok = os.LookupEnv(name); !ok {
				return fail(fmt.Errorf("--env %s: there is no such variable on the laptop", name))
			}
		}
		over.Env[name] = value
	}
	over.Git = o.on("git")
	if over.Tunnels, err = pairs(o, "tunnel"); err != nil {
		return fail(err)
	}
	if over.Data, err = pairs(o, "data"); err != nil {
		return fail(err)
	}
	set = set.With(over)
	set.Secrets = append(set.Secrets, o["secret"]...)
	set.Include = append(set.Include, o["include"]...)
	set.Exclude = append(set.Exclude, o["exclude"]...)
	set.Keep = append(set.Keep, o["keep"]...)
	set.Cache = append(set.Cache, o["cache"]...)
	set.Tmpfs = append(set.Tmpfs, o["tmpfs"]...)
	set.Podman = append(set.Podman, o["podman"]...)
	set.Get = append(set.Get, o["get"]...)
	if task == "" && set.Dir == "" && p.Dir != "." {
		set.Dir = p.Dir
	}
	if spec, err = set.Spec(); err != nil {
		return fail(err)
	}
	if spec.Services, err = p.Beside(set); err != nil {
		return fail(err)
	}
	spec.Tunnels, _ = set.Targets()
	spec.Git = set.Git
	if set.Dir != "" {
		if st, err := os.Stat(filepath.Join(p.Root, set.Dir)); err != nil || !st.IsDir() {
			return fail(fmt.Errorf("there is no directory %q in the project", set.Dir))
		}
	}
	spec.ID, spec.Project, spec.ProjectName, spec.Fresh = client.NewID(), p.Key(), p.Name, o.on("fresh")
	switch {
	case task != "":
		if spec.Argv, err = set.Command(rest); err != nil {
			return fail(err)
		}
		spec.Name = strings.Join(append([]string{task}, rest...), " ")
	case o.on("script"):
		text, name, err := script(o.last("script"))
		if err != nil {
			return fail(err)
		}
		spec.Script, spec.Argv = text, rest
		spec.Name = strings.Join(append([]string{name}, rest...), " ")
	case len(rest) == 0:
		text := "say what to run: offlap run -- COMMAND"
		if len(p.Tasks) > 0 {
			text += ", or a task: " + strings.Join(p.TaskNames(), ", ")
		}
		return fail(errors.New(text))
	case len(rest) == 1 && strings.ContainsAny(rest[0], " \t\n"):
		spec.Argv, spec.Name = []string{"sh", "-c", rest[0]}, rest[0]
	default:
		spec.Argv, spec.Name = rest, strings.Join(rest, " ")
	}
	spec.Name = strings.Join(strings.Fields(spec.Name), " ")
	if r := []rune(spec.Name); len(r) > 100 {
		spec.Name = string(r[:99]) + "…"
	}
	secrets = map[string]string{}
	for _, name := range set.Secrets {
		value, ok := os.LookupEnv(name)
		if !ok {
			return fail(fmt.Errorf("the secret variable %s is not set on the laptop", name))
		}
		secrets[name] = value
	}
	spec.SecretNames = set.Secrets
	return set, spec, secrets, nil
}

func script(path string) (text, name string, err error) {
	if path == "-" {
		data, err := io.ReadAll(os.Stdin)
		if err == nil && len(strings.TrimSpace(string(data))) == 0 {
			err = errors.New("--script -: nothing came from stdin")
		}
		return string(data), "script", err
	}
	data, err := os.ReadFile(path)
	if err == nil && len(strings.TrimSpace(string(data))) == 0 {
		err = fmt.Errorf("--script %s: the file is empty", path)
	}
	return string(data), filepath.Base(path), err
}

func cmdWait(ctx context.Context, args []string) (int, error) {
	rest, o, err := parseFlags(append(viewFlags, "on=")...).parse(args)
	if err != nil {
		return 0, err
	}
	v, err := newView(o)
	if err != nil {
		return 0, err
	}
	l, id, err := find(rest, o)
	if err != nil {
		return 0, err
	}
	defer l.Close()
	v.recall(id)
	return v.follow(ctx, l, id)
}

// find understands the name of a run; without a name it is the last run of this project.
func find(rest []string, o options) (*client.Link, string, error) {
	if len(rest) > 1 {
		return nil, "", usagef("one run at a time")
	}
	var r *client.Record
	if len(rest) == 0 || rest[0] == "last" {
		p, err := here()
		if err != nil {
			return nil, "", err
		}
		if r = client.Last(p.Root); r == nil {
			return nil, "", plain(errors.New("this project has no runs yet; see all with: offlap list --all"))
		}
	} else if r = client.Known(rest[0]); r == nil {
		// Started from another laptop.
		s, err := pick(o.last("on"))
		if err != nil {
			return nil, "", err
		}
		return link(s), rest[0], nil
	}
	return link(serverOf(r)), r.ID, nil
}

// serverOf finds where a run is; the address of the server may have changed since. A run from before
// `offlap setup` stays with the user that started it.
func serverOf(r *client.Record) client.Server {
	s := client.Server{Name: r.Server, Address: r.Address}
	if cfg, err := client.LoadConfig(); err == nil {
		if now, ok := cfg.Servers[r.Server]; ok {
			s = now
			if now.Admin != "" && now.Admin == r.Address {
				s = now.Administrator()
			}
		}
	}
	s.Inside = r.Inside
	return s
}
