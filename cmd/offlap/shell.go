package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/pipzic/offlap/internal/client"
	"github.com/pipzic/offlap/internal/wire"
)

func cmdShell(ctx context.Context, args []string) (int, error) {
	p, err := here()
	if err != nil {
		return 0, err
	}
	rest, o, err := runFlags.parse(args)
	if err != nil {
		return 0, err
	}
	name := "shell"
	switch {
	case len(rest) > 1:
		return 0, usagef("shell takes the name of one task and no command")
	case len(rest) == 1:
		t, ok := p.Tasks[rest[0]]
		if !ok {
			return 0, plain(fmt.Errorf("there is no task %q; tasks: %s", rest[0], strings.Join(p.TaskNames(), ", ")))
		}
		p.Settings, name = p.Settings.With(t), "shell of "+rest[0]
	}
	if !client.Interactive() {
		return 0, plain(errors.New("a shell needs a terminal; to look around without one: offlap run -- COMMAND"))
	}
	set, spec, secrets, err := describe(p, o, "", []string{"shell"})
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
	r.Server.Attach(ctx, spec.ID)
	return 0, nil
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
	if _, err := os.Stat(path); err == nil {
		return 0, plain(fmt.Errorf("%s is there already", path))
	}
	text := "# How to run this project on another machine: https://github.com/pipzic/offlap\n"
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
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		return 0, err
	}
	fmt.Print(text)
	say("written to %s; now: offlap run test", path)
	return 0, nil
}
