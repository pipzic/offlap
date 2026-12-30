# offlap

Runs the tests and builds of your project on another machine, over SSH, as if they ran on your
laptop.

```console
$ offlap server add box me@buildbox.example.com
$ offlap run -- pytest -q
offlap: run k7m2qa on box: pytest -q (sent 214 files, 1.9 MB)
........................................................................ [100%]
412 passed in 38.11s
offlap: k7m2qa ok, 39s, memory up to 1.2 GB
```

- **Nothing to prepare.** You need SSH access to a Linux or macOS machine. No service, no root, no
  registry, no CI pipeline. offlap brings its small helper along and keeps it in `~/.offlap`.
- **Your files as they are.** What git would commit now, with changes you have not committed. Only
  what the server does not have is sent.
- **The run belongs to the server.** Close the laptop, change the network, come back tomorrow:
  the run goes on and its output, exit code and files wait for you.
- **The answer is exact.** The exit code is the one of your command. If a limit or a failure of
  offlap ended the run, the code and the message say so.
- **Made for people and for AI agents.** An agent gets the last lines and the reason of a failure
  instead of megabytes, and can search the output later without running anything again.

## Install

Build it from source; Go 1.27 or newer is needed:

```sh
scripts/build.sh        # makes dist/offlap for this machine
```

## Use

```sh
offlap run -- make test                      # a command, exactly as you wrote it
offlap run 'make && make test > report.txt'  # a line for the shell
offlap run --script ./check.sh               # a script that is only on the laptop
offlap run --get 'dist/*' -- make package    # bring files back

offlap run -d -- make release                # start and leave
offlap wait                                  # come back: output, exit code, files
offlap wait --wait 5m                        # code 121 when it is still running

offlap list                                  # runs of this project
offlap logs --grep 'FAILED|Error' -C 5       # search the output on the server
offlap shell                                 # look around in the same environment
offlap stop                                  # stop with all its processes
offlap files                                 # what would be sent
```

`offlap help COMMAND` tells the rest.

### On the machine itself or in a container

By default the command uses the tools of the server, as if you had logged in. With an image it runs
in a container, with Podman and without root:

```sh
offlap run --image docker.io/library/golang:1.27 -- go test ./...
offlap run --containerfile Containerfile -- make test   # the image of your file, built when it changes
offlap run --image docker.io/library/debian:13 --platform linux/arm64 -- make
```

Everything else is the same: files, output, exit codes, limits, results. offlap never switches from
one way to the other by itself. If the server has no Podman, bring it once (on Linux with `crun`, also when Docker brought `runc`):

```sh
offlap doctor     # what the server has and what is missing; changes nothing
offlap setup      # shows the commands, asks, runs them
```

A Mac server needs no setup for native runs. For containers Podman makes a virtual machine there;
`offlap setup` does that too and gives it half of the memory. offlap works inside that machine as on
any Linux server: limits, queue and files are its own. It is started when a run needs it, and the
Mac does not fall asleep while a run goes.

### Several machines

```console
$ offlap server list
box      me@buildbox.example.com
  system      Ubuntu 24.04.4 LTS, amd64
  processors  30, AMD Ryzen 9
  memory      62.7 GB, free 58.0 GB
  ...
```

With one machine offlap uses it. With several you name one, `--on box` or `OFFLAP_ON=box`; offlap
never chooses for you.

### Project file

Optional. `offlap.toml` in the root of the project gives names to what you run often:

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
offlap run test -- -k login     # more arguments for the command
```

`prepare` runs once and again only when the files it depends on change (`prepare_inputs`; by default
the usual ones: `requirements*.txt`, `pyproject.toml`, `package-lock.json`, `go.sum`, …). Directories
like `.venv`, `node_modules` and `target` stay on the server between runs; add yours with `keep`.

### What tests need around them

```toml
[services.DB]                       # lives as long as the run, one for every run
image = "docker.io/library/postgres:18"
port  = 5432
env   = { POSTGRES_PASSWORD = "test" }
ready = "pg_isready -U postgres"    # without it: somebody listens on the port
tmpfs = ["/var/lib/postgresql"]     # data in memory; a task in a container may have it too

[tasks.test]
run   = "pytest -q"
needs = ["DB"]
env   = { DATABASE_URL = "postgres://postgres:test@${DB}/postgres" }

[tasks.test.tunnels]
API = "localhost:8080"              # something only the laptop can reach

[tasks.test.data]
MODELS = "~/models"                 # big files outside the project, sent once
```

The command finds the addresses and the place of the data in the variables `DB`, `API` and
`MODELS`, and `${DB}` works in the values of `env`. The same on the command line:
`--tunnel API=localhost:8080`, `--data MODELS=~/models`. A run with a tunnel needs the laptop until
its end, and offlap says so. `--git` or `git = true` sends the history of the repository too, with
everything that was ever committed.

A project file can come from a stranger. What it asks from your laptop (variables, files that would
stay there, addresses, the history) works only after you agreed once, with `offlap allow`; when the
file asks for something else, offlap asks again.

### Results

`get` names what comes back, into the project or into the directory of `--to`. Without `--overwrite`
your own files stay as they are: what git tracks or would add, what `include` names, and what looks
like a secret. In a directory of `--to` that is not the project, only what git tracks there and what
looks like a secret. offlap says what it did not write and why. Nothing is ever written into `.git`.

### Limits and the queue

Every run has a memory limit; unless you say otherwise it is half of what the machine can give, so
two such runs work side by side. Runs whose limits fit
together work at the same time, each in its own directory; the others wait in the order they came,
and offlap says for whom. A run over its memory ends alone and says so.

### Exit codes

| Code | Meaning |
|------|---------|
| of the command | the command ran to its end |
| 119 | wrong call or project file, nothing was started |
| 120 | no connection; a run that was started goes on |
| 121 | the time of `--wait` is over, the run goes on |
| 122 | the environment was not made, the command did not start |
| 123 | the run was ended by memory, time, silence, a full disk, `offlap stop` or a restart of the server |
| 124 | the server is busy and `--no-wait` was given |
| 125 | offlap itself failed |
| 130 | interrupted before there was a run |

A command may return one of these numbers itself. With `--json` the field `outcome` tells them apart:
`ok` and `failed` are the command, with its code in `exit_code`; `prepare-failed`, `memory`, `time`,
`silence`, `disk`, `stopped`, `lost` are the ends of a run; `wrong-call`, `no-connection`, `busy`,
`interrupted` and `error` are offlap. Without `outcome` the run still goes on, see `state`.

## Secrets

Files whose names look like secrets (`.env`, `*.pem`, `*.key`, SSH keys like `id_work`, cloud
credentials) stay on the laptop even when git tracks them; `--include` sends one you name. offlap
looks at names, not into the files: `offlap files` shows what would go. Variables of the laptop are not
passed on. `--secret NAME` passes one: its value goes through the encrypted connection straight to
your command; offlap never puts it on a command line, into a log or on a disk.

offlap runs your code on a machine you trust with it. It is not a sandbox. If other people have
accounts there: the port of a service is open to them while a native run goes, and on a Mac the port
of a tunnel too. In containers both are closed to them, and on Linux a tunnel serves only you.

## Licence

Apache-2.0
