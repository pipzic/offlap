package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/pipzic/offlap/internal/client"
	"github.com/pipzic/offlap/internal/wire"
)

// cmdExec runs one more command inside a run that is going on.
func cmdExec(ctx context.Context, args []string) (int, error) {
	at := slices.Index(args, "--")
	if at < 0 || at == len(args)-1 {
		return 0, usagef("say what to run: offlap exec RUN -- COMMAND")
	}
	rest, o, err := parseFlags("on=").parse(args[:at])
	if err != nil {
		return 0, err
	}
	argv := args[at+1:]
	if len(argv) == 1 && strings.ContainsAny(argv[0], " \t\n") {
		argv = []string{"sh", "-c", argv[0]}
	}
	l, id, err := find(rest, o)
	if err != nil {
		return 0, err
	}
	defer l.Close()
	var st wire.Status
	if err := l.Call(ctx, wire.Show, wire.RunRequest{ID: id}, &st); err != nil {
		return 0, err
	}
	switch {
	case !st.Spec.InPodman():
		return 0, plain(fmt.Errorf("run %s works on the machine itself; `offlap exec` gets only into containers", id))
	case st.State != wire.Running:
		return 0, plain(fmt.Errorf("the command of run %s does not go now: %s", id, strings.TrimPrefix(summary(&st), id+" ")))
	}
	return l.Server.Exec(ctx, id, argv)
}

func cmdShell(ctx context.Context, args []string) (int, error) {
	p, err := here()
	if err != nil {
		return 0, err
	}
	rest, o, err := runFlags.parse(args)
	if err != nil {
		return 0, err
	}
	name, task := "shell", p
	switch {
	case len(rest) > 1:
		return 0, usagef("shell takes the name of one task and no command")
	case len(rest) == 1:
		t, ok := p.Tasks[rest[0]]
		if !ok {
			return 0, plain(fmt.Errorf("there is no task %q; tasks: %s", rest[0], strings.Join(p.TaskNames(), ", ")))
		}
		// A copy: the consent is about the file as it is.
		in := *p
		in.Settings, name = p.Settings.With(t), "shell of "+rest[0]
		task = &in
	}
	if !client.Interactive() {
		return 0, plain(errors.New("a shell needs a terminal; to look around without one: offlap run -- COMMAND"))
	}
	set, spec, secrets, err := describe(task, o, "", []string{"shell"})
	if err != nil {
		return 0, err
	}
	spec.Shell, spec.Name, spec.Get = true, name, nil
	r, err := start(ctx, p, o, set, spec, secrets)
	if err != nil {
		return 0, err
	}
	defer r.Close()
	say("run %s on %s: %s", spec.ID, r.Server.Name, name)
	_, targets := set.Targets()
	r.Tunnels(ctx, spec.ID, targets)

	up := errors.New("up")
	go r.Follow(ctx, wire.LogsRequest{ID: spec.ID, Prepare: true, Follow: true}, os.Stderr)
	st, err := r.Watch(ctx, spec.ID, func(st *wire.Status) error {
		if st.State == wire.Running {
			return up
		}
		return nil
	})
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		r.Call(ctx, wire.Stop, wire.RunRequest{ID: spec.ID}, nil)
	}()
	if err == nil {
		say("%s", summary(st))
		return exitCode(st), nil
	}
	if !errors.Is(err, up) {
		return 0, err
	}
	time.Sleep(300 * time.Millisecond) // the command is only starting
	err = r.Server.Attach(ctx, spec.ID)
	var exit *exec.ExitError
	switch {
	case err == nil || ctx.Err() != nil:
		return 0, nil
	case errors.As(err, &exit) && exit.ExitCode() != 255: // the helper has said why
		return 0, errors.New("the shell did not open")
	}
	return 0, fmt.Errorf("%w: the shell ended: %v", client.ErrConnect, err)
}

// kinds are projects `init` knows by a file in their root.
var kinds = []struct{ file, text string }{
	{"uv.lock", `prepare = "uv sync"

[tasks.test]
run = "uv run pytest -q"
`},
	{"requirements.txt", `prepare = "python3 -m venv .venv && .venv/bin/pip install -q -r requirements.txt"

[tasks.test]
run = ".venv/bin/python -m pytest -q"
`},
	{"pyproject.toml", `prepare = "python3 -m venv .venv && .venv/bin/pip install -q -e . pytest"

[tasks.test]
run = ".venv/bin/python -m pytest -q"
`},
	{"pnpm-lock.yaml", `prepare = "pnpm install --frozen-lockfile"

[tasks.test]
run = "pnpm test"
`},
	{"package-lock.json", `prepare = "npm ci"

[tasks.test]
run = "npm test"
`},
	{"go.mod", `[tasks.test]
run = "go test ./..."

[tasks.build]
run = "go build -o dist/ ./..."
get = ["dist/*"]
`},
	{"Cargo.toml", `[tasks.test]
run = "cargo test"

[tasks.build]
run = "cargo build --release"
`},
	{"Makefile", `[tasks.test]
run = "make test"

[tasks.build]
run = "make"
# get = ["dist/*"]
`},
	{"", `[tasks.test]
run = "echo write your command here"
`},
}

func cmdInit(_ context.Context, args []string) (int, error) {
	if len(args) > 0 {
		return 0, usagef("init takes no arguments")
	}
	p, err := here()
	if err != nil {
		return 0, err
	}
	path := filepath.Join(p.Root, client.ProjectFile)
	if _, err := os.Lstat(path); err == nil {
		return 0, plain(fmt.Errorf("%s is there already", path))
	}
	text := "# How to run this project on another machine: https://github.com/pipzic/offlap\n# All settings: offlap help file\n"
	for _, file := range []string{"Containerfile", "Dockerfile"} {
		if _, err := os.Stat(filepath.Join(p.Root, file)); err == nil {
			text += fmt.Sprintf("# containerfile = %q   # run in the image of this file, with Podman\n", file)
			break
		}
	}
	text += "# image = \"docker.io/library/debian:13\"   # run in this image\n# memory = \"4G\"\n"
	for _, k := range kinds {
		if _, err := os.Stat(filepath.Join(p.Root, k.file)); err == nil {
			text += k.text
			break
		}
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return 0, plain(err)
	}
	defer f.Close()
	if _, err := f.WriteString(text); err != nil {
		return 0, err
	}
	fmt.Print(text)
	say("written to %s; now: offlap run test", path)
	return 0, nil
}
