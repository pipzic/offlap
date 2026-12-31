# Project file

[Back to the README](../README.md)

`offlap.toml` in the root of the project gives names to what you run often. You do not have to have one. `offlap init` writes a first version, and `offlap help file` shows all settings with examples.

```toml
prepare = "python3 -m venv .venv && .venv/bin/pip install -r requirements.txt"
memory  = "4G"

[tasks.test]
run     = ".venv/bin/pytest -q"
get     = ["report.xml"]
silence = "10m"

[tasks.build]
run = "make package"
get = ["dist/*"]
```

```sh
offlap run test
offlap run test -- -k login     # more arguments, added to the end of the command
```

What stands above the tasks is for every task and for commands without one.

## Preparation

`prepare` makes the environment before the first run. It runs again only when the files it depends on, the command itself or the image change, when something it made is gone, or with `--fresh`. Name these files with `prepare_inputs`; by default they are the usual ones, such as `requirements*.txt`, `pyproject.toml`, `package-lock.json` and `go.sum`.

What it made stays on the server between runs, and so do directories like `.venv`, `node_modules` and `target`. Add yours with `keep`. In a container only what goes into the project directory stays.

## Services, tunnels and data

```toml
[services.DB]                       # lives as long as the run, one for every run
image = "docker.io/library/postgres:18"
port  = 5432
env   = { POSTGRES_PASSWORD = "test" }
ready = "pg_isready -U postgres"    # without this line: when the port accepts connections
tmpfs = ["/var/lib/postgresql"]     # this directory is in memory; also for tasks in containers

[tasks.test]
run   = "pytest -q"
needs = ["DB"]
env   = { DATABASE_URL = "postgres://postgres:test@${DB}/postgres" }

[tasks.test.tunnels]
API = "localhost:8080"              # something only the laptop can reach

[tasks.test.data]
MODELS = "~/models"                 # big files outside the project, sent once
```

The command finds the addresses and the place of the data in the variables `DB`, `API` and `MODELS`, and `${DB}` works in the values of `env`. A service runs in a container, so the server needs Podman, even when the task itself runs without one.

The same on the command line: `--tunnel API=localhost:8080`, `--data MODELS=~/models`. A run with a tunnel needs the laptop until its end, and offlap says so.

`--git` or `git = true` sends the history of the repository too, with everything that was ever committed.

## A file from a stranger

A project file can come from somebody you do not know. What it asks from your laptop works only after you agreed once, with `offlap allow`:

- variables of the laptop (`secrets`);
- addresses the laptop can reach (`tunnels`);
- files outside the project (`data`);
- files that would stay at home (`include`);
- the history of the repository (`git`).

When the file asks for something else, offlap asks again.
