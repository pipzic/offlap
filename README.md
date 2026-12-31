# offlap

[![test](https://github.com/pipzic/offlap/actions/workflows/test.yml/badge.svg)](https://github.com/pipzic/offlap/actions/workflows/test.yml)
[![release](https://img.shields.io/github/v/release/pipzic/offlap)](https://github.com/pipzic/offlap/releases)
[![license](https://img.shields.io/github/license/pipzic/offlap)](LICENSE)

**Run the tests and builds of your project on a stronger machine, over SSH, while you keep working on your laptop.**

The tests take minutes, the fan is loud and the battery goes down. Meanwhile a stronger machine in the next room or in a data center has nothing to do. offlap sends your project there, runs the command and shows you the result. You edit here and run there: no commit, no push, no CI pipeline.

```mermaid
flowchart LR
  laptop[your laptop] -- "changed files" --> server[a stronger machine<br>runs your command]
  server -- "output, exit code,<br>files you asked for" --> laptop
```

![offlap runs the tests on another machine and brings the result back](docs/demo.svg)

## What you can do with it

- **Run what you have right now.** offlap sends the files git would commit, with the changes you have not committed yet. Next time only what changed is sent.
- **Close the laptop.** The run goes on without it, unless it uses a tunnel to the laptop. Come back tomorrow: the output, the exit code and the files wait for you.
- **Use the tools of that machine or a container.** [Any image](docs/containers.md) works, without root.
- **Give the tests what they need.** [A database beside them](docs/project-file.md#services-tunnels-and-data), a tunnel to something only your laptop can reach, big files, [a virtual machine](docs/containers.md#rights-and-devices).
- **Keep an environment alive for hours** and [run one step after another](docs/containers.md#an-environment-that-lives-for-hours) in it.
- **Let your AI agent use it.** It gets the last lines instead of megabytes of output, and can [search the rest](docs/ai-agents.md) without running anything again.

## Install

You need a laptop with macOS or Linux, `git` and `ssh`, and another machine with Linux or macOS that lets you in over SSH with a key. On the laptop, with [Homebrew](https://brew.sh):

```sh
brew install pipzic/tap/offlap
```

Or take the [archive](https://github.com/pipzic/offlap/releases) for your system and put `offlap` into your `PATH`. The other machine needs no installation: offlap puts a small helper into `~/.offlap` there, and no service stays when nothing runs.

## First steps

> [!WARNING]
> offlap is not a sandbox. Your code can do on the other machine everything that its user there can do, and before `offlap setup` this user is you. Use a machine you trust with it, and read [Security](docs/security.md) if other people work there too.

```sh
offlap server add box me@buildbox.example.com   # what you would give to ssh
offlap server list                              # what the machine can do

cd my-project
offlap run -- pytest -q                         # any command, on your files
offlap run --get 'dist/*' -- make package       # bring files back
```

You see the output of the command and get its exit code. `pytest` has to be on that machine. If it is not, use a container or let offlap [prepare the environment](docs/project-file.md#preparation).

Do you run the same command often? `offlap init` writes `offlap.toml`, the [project file](docs/project-file.md), where it gets a name. Then `offlap run test` is enough.

For containers, or to keep the runs away from your own files on a Linux server, call `offlap setup` once. It needs `sudo` there, makes a user `offlap` and installs Podman. It shows every command and asks first. [What it changes and how to undo it](docs/server.md).

## Good to know

- **Some files stay at home:** what git ignores, and files whose names look like secrets, such as `.env`. `offlap files` shows what would go.
- **Only what you ask for comes back.** Name it with `--get`. Files that belong to your project [are not replaced](docs/commands.md#results) unless you say `--overwrite`.
- **Ctrl-C does not stop a run.** `offlap wait` brings you back to it, `offlap stop` ends it.
- **Every run has a memory limit,** half of what the machine can give unless you set another. A run over its limit is ended. Runs that do not fit together [wait in a queue](docs/commands.md#limits-and-the-queue).
- **A project of a stranger asks first.** Its `offlap.toml` gets nothing extra from your laptop until you [agree](docs/project-file.md#a-file-from-a-stranger).
- **Results are kept for 14 days,** or less when the disk gets full.

## Read more

| Page | What you find there |
|---|---|
| [Commands](docs/commands.md) | Everyday commands, results, limits, exit codes |
| [Project file](docs/project-file.md) | Tasks, preparation, services, tunnels, data |
| [Containers](docs/containers.md) | Rights and devices, what is different from Docker |
| [The server](docs/server.md) | `offlap setup`, Mac servers, several machines |
| [AI agents](docs/ai-agents.md) | A short skill to copy for your agent |
| [Security](docs/security.md) | What stays on the laptop, what a run can do |
| [How it works](docs/how-it-works.md) | For the curious |

What is new: [changelog](CHANGELOG.md). Questions and bug reports are welcome in the [issues](https://github.com/pipzic/offlap/issues). To build it yourself, see [CONTRIBUTING.md](CONTRIBUTING.md).

## License

[Apache-2.0](LICENSE). The libraries inside: [NOTICE](NOTICE), [THIRD_PARTY_LICENSES](THIRD_PARTY_LICENSES).
