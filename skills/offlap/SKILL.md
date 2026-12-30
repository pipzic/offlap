---
name: offlap
description: Run tests and builds of the current project on a powerful remote machine over SSH with the offlap CLI instead of this laptop. Use when the project has an offlap.toml, when the user mentions offlap or asks to run tests or a build remotely, or when a test suite, compilation or container build is too heavy for the laptop.
---

# offlap

`offlap run` sends the files as they are now, also changes that are not committed, runs the command
on another machine and returns its exit code. Edit here, run there; no commit or push is needed.

## Start

```sh
offlap server list          # machines; none: ask the user which one to add
offlap run test             # a task of offlap.toml
offlap run -- pytest -q     # any command
```

- One machine is taken by itself. With several offlap lists them and starts nothing: choose by
  system, architecture, free memory and tools, then say `--on NAME`.
- Without `offlap.toml` run commands directly. For more than one run let `offlap init` write a first
  one; every setting with examples: `offlap help file`.
- By default the tools of the machine are used. `--image IMAGE` or `--containerfile FILE` runs in a
  container. If something is missing there, prefer a container to changing the machine.
- Install dependencies with `prepare`, into the project directory: in a container nothing else of it
  stays. `python -m venv .venv && .venv/bin/pip install -q -r requirements.txt`, then `.venv/bin/pytest`.

## Long runs

You get the last lines and the result, not all the output.

```sh
offlap run --wait 9m test   # code 121: still running, nothing is lost
offlap wait --wait 9m       # go on waiting; repeat until another code
offlap run -d build         # or start, do other work, then offlap wait
```

Keep `--wait` below the time limit of your shell tool. Never start the same run again because of
code 120 or 121: it goes on, `offlap wait` brings its result.

## When it fails

Search the output on the server instead of running again:

```sh
offlap logs --grep 'FAILED|Error|panic' --context 5
offlap logs --tail 200
offlap logs --prepare       # when the environment was not made (code 122)
```

These mean the last run of the project; for an earlier one take its name from `offlap list`.

| Code | What to do |
|------|------------|
| 119 | wrong call or offlap.toml: read the message |
| 120 | no connection: wait a minute, then `offlap wait` |
| 121 | still running: `offlap wait` |
| 122 | preparation failed: `offlap logs --prepare` |
| 123 | ended by a limit or a stop: the message says which; raise `--memory` or `--time` only with a reason |
| 124 | the machine is busy: run without `--no-wait` to stand in the queue |
| 125 | offlap failed: show the message to the user |
| 130 | interrupted before there was a run: nothing was started |
| other | the code of the command itself |

The command may return one of these numbers itself; offlap then says "of the command itself". With
`--json` look at `outcome`: `failed` is the command, with its code in `exit_code`; `no-connection`,
`prepare-failed`, `error` and the like are not. No `outcome`: the run still goes on.

## Files

- Results come back only when named: `--get 'dist/*'` or `get` of the task.
- A file the command does not find was probably not sent: `offlap files` shows what goes. Files git
  ignores need `--include`; files that look like secrets stay here on purpose.
- Tests that need a database: `[services.NAME]`; something only the laptop reaches: `--tunnel`;
  big files outside the project: `--data`. See `offlap help run`.

## Ask the user first

- `offlap setup` (installs programs on the machine) and `offlap allow` (lets the project file read
  from this laptop): show what it wants, let the user decide.
- `offlap clean --all`, `offlap server remove`, `--include` of a file that looks like a secret.
- Pass secrets only with `--secret NAME`, never inside a command.
