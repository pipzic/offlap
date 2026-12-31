# offlap

[![test](https://github.com/pipzic/offlap/actions/workflows/test.yml/badge.svg)](https://github.com/pipzic/offlap/actions/workflows/test.yml)
[![release](https://img.shields.io/github/v/release/pipzic/offlap)](https://github.com/pipzic/offlap/releases)
[![license](https://img.shields.io/github/license/pipzic/offlap)](LICENSE)

**Run the tests and builds of your project on another machine, over SSH, as if they ran on your
laptop.** Edit here, run there: no commit, no push, no CI pipeline.

![offlap runs the tests on another machine and brings the result back](docs/demo.svg)

- **Nothing to prepare.** You need SSH access to a Linux or macOS machine. No service, no root, no
  registry. offlap brings its small helper along and keeps it in `~/.offlap`.
- **Your files as they are.** What git would commit now, with changes you have not committed. Only
  what the server does not have is sent.
- **The run belongs to the server.** Close the laptop, change the network, come back tomorrow:
  the run goes on and its output, exit code and files wait for you.
- **The answer is exact.** The exit code is the one of your command. If a limit or a failure of
  offlap ended the run, the code and the message say so.
- **On the machine or in a container.** With the tools of the server, or in any image with Podman,
  without root.
- **Made for people and for AI agents.** An agent gets the last lines and the reason of a failure
  instead of megabytes, and can search the output later without running anything again.

## Contents

[Install](#install) · [Quick start](#quick-start) · [Commands](#commands) ·
[Containers](#on-the-machine-itself-or-in-a-container) · [Several machines](#several-machines) ·
[Project file](#project-file) · [Services, tunnels, data](#what-tests-need-around-them) ·
[Exit codes](#exit-codes) · [AI agents](#ai-agents) · [How it works](#how-it-works) ·
[Security](#security)

## Install

With [Homebrew](https://brew.sh), on macOS and Linux:

```sh
brew install pipzic/tap/offlap
```

Or take the archive for your system from the [releases](https://github.com/pipzic/offlap/releases)
and put `offlap` into your `PATH`. Or build it, with Go 1.27 or newer: `scripts/build.sh` makes
`dist/offlap`.

Only the laptop needs offlap. The machine that runs things needs an SSH server and nothing else.

## Quick start

```sh
offlap server add box me@buildbox.example.com   # what you would give to ssh
offlap server list                              # what the machine can do

cd my-project
offlap run -- pytest -q                         # any command, on your files
offlap init                                     # or give names to what you run often
offlap run test
```

## Commands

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
one way to the other by itself.

### Prepare a server

Runs on the machine itself work at once, as the user you log in with. `setup` gives them more:

```sh
offlap doctor     # what the server has and what is missing; changes nothing
offlap setup      # shows the commands, asks, runs them
```

- **A user of their own.** On Linux `setup` makes the user `offlap` with a group of the same name, and
  the runs work as that user: they cannot change your files, nor read those closed to other users, and
  their containers, caches and rights belong to them alone. The SSH keys that let you into the server let you in as `offlap` too. No user
  or group that was there before is changed.
- **Containers.** `setup` brings Podman when it is not there. It has to work with `crun`; where Docker
  brought `runc`, `setup` adds it.
- **Virtual machines.** Where the server has `/dev/kvm`, the runs may use it.

An administrator does this once, through `sudo`. offlap remembers that address for the next `setup`
and enters as `offlap` for everything else. On another laptop: `offlap server add box
offlap@buildbox.example.com`. `offlap setup --undo` takes the user away again with all it had.

A Mac server needs no setup for native runs, and they stay with the user you log in with. For containers Podman makes a virtual machine there;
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
offlap run test -- -k login     # more arguments, added to the end of the command
```

All settings with examples: `offlap help file`.

A container that needs more than usual gets it with options of `podman run`:

```toml
[tasks.network]
image  = "docker.io/library/alpine:3"
podman = ["--cap-add=NET_ADMIN", "--device=/dev/net/tun", "--sysctl=net.ipv4.ip_forward=1"]
run    = "apk add -q iproute2 && ip tuntap add dev tun0 mode tun && ip addr add 10.0.0.1/24 dev tun0"
```

Podman runs without root, so they give rights inside the container only, never more than the user of
the runs has on the server. Tests that start virtual machines take `podman = ["--device=/dev/kvm"]`.
Tests that call `ip netns exec` take `podman = ["--cap-add=NET_ADMIN", "--cap-add=SYS_ADMIN",
"--volume=/sys:/run/sys:ro"]`: without the last one the system refuses them a new `/sys`.

If you come from Docker:

- `ping` and raw sockets need `podman = ["--cap-add=NET_RAW"]`. Docker gives this right to everybody,
  Podman does not, and a test that hides the error of `ping` takes it for a closed network.
- `root` in the container is the user of the runs outside, not the root of the server.
- There is no Docker inside. What tests need beside them goes into `[services]`.

A run can also be a stand that lives for hours. Start it with `-d` and work in it step by step; every
command sees its files, services and variables:

```sh
offlap run -d --image alpine:3 -- sleep 6h     # prints the name of the run: k3x9qa
offlap exec k3x9qa -- ./step-1.sh              # as often as you like, with the exit code
offlap stop k3x9qa
```

`prepare` runs once and again only when the files it depends on change (`prepare_inputs`; by default
the usual ones: `requirements*.txt`, `pyproject.toml`, `package-lock.json`, `go.sum`, …) or when
something it made is gone. What it made stays on the server between runs, and so do directories like
`.venv`, `node_modules` and `target`; add yours with `keep`.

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
two such runs work side by side. Runs whose limits fit together work at the same time, each in its
own directory; the others wait in the order they came, and offlap says for whom and why. What counts
is the limit, not the memory in use, so give a small task a small one and it need not wait. A run over
its memory ends alone and says so.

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

## AI agents

offlap notices when an AI agent calls it and then prints only the last lines and the result; `--json`
gives the same as data.

Make a skill for your agent, and it will use offlap by itself. A few lines are enough, `offlap help`
tells the agent the rest:

```markdown
---
name: offlap
description: Run tests and builds of a project on another machine with offlap instead of this laptop.
---
Run tests and builds with `offlap run --wait 9m -- COMMAND`, or `offlap run --wait 9m TASK` when the
project has an `offlap.toml`. After code 121, or 120 without "nothing was started", the run goes on:
call `offlap wait NAME` with the name offlap printed, do not start it again. Look for the reason of a
failure with `offlap logs NAME --grep REGEXP`. The rest: `offlap help`.
```

## How it works

```mermaid
flowchart LR
  subgraph laptop
    cli[offlap]
  end
  subgraph server
    helper[helper] --> queue[queue by memory]
    queue --> prepare[prepare, once]
    prepare --> command[your command]
    command --> kept[(output, code, files)]
  end
  cli -- "changed files, over ssh" --> helper
  kept -- "when you ask" --> cli
```

offlap calls the `ssh` of your system, so your keys, `~/.ssh/config` and jump hosts work as always. The
first connection puts a helper of a few megabytes into `~/.offlap` on the server. Every run has a
small process of its own there that holds the limits and writes the output to a file; no service
stays when nothing runs. A broken connection is picked up where it stopped. Old runs, caches and
images go by themselves after 14 days or when the disk gets full, and `offlap clean --all` removes
everything at once.

## Security

Files whose names look like secrets (`.env`, `*.pem`, `*.key`, SSH keys like `id_work`, cloud
credentials) stay on the laptop even when git tracks them; `--include` sends one you name. offlap
looks at names, not into the files, with one exception: a `.pem` that git tracks goes when only public
keys and certificates are in it. `offlap files` shows what would go. Variables of the laptop are not
passed on. `--secret NAME` passes one: its value goes through the encrypted connection straight to
your command; offlap never puts it on a command line, into a log or on a disk.

offlap runs your code on a machine you trust with it. It is not a sandbox. After `offlap setup` the
runs have a user of their own on a Linux server and can do there what any other user can; before that
they can do what you can. If other people have
accounts there: the port of a service is open to them while a native run goes, and on a Mac the port
of a tunnel too. In containers both are closed to them, and on Linux a tunnel serves only you.

Found a hole? Please report it as [SECURITY.md](SECURITY.md) says.

## Contributing

Bug reports and ideas are welcome in the [issues](https://github.com/pipzic/offlap/issues);
[CONTRIBUTING.md](CONTRIBUTING.md) tells how to build and test. What changed between versions is in
the [changelog](CHANGELOG.md).

## License

[Apache-2.0](LICENSE). The libraries inside and their licenses: [NOTICE](NOTICE),
[THIRD_PARTY_LICENSES](THIRD_PARTY_LICENSES).
