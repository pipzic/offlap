# Commands

[Back to the README](../README.md)

`offlap help` lists all commands, `offlap help COMMAND` tells everything about one.

## Every day

```sh
offlap run -- make test                      # a command, exactly as you wrote it, without a shell
offlap run 'make && make test > report.txt'  # a line for the shell
offlap run --script ./check.sh               # a script that is only on the laptop
offlap run test                              # a task of the project file
offlap run --get 'dist/*' -- make package    # bring files back

offlap run -d -- make release                # start and leave
offlap wait                                  # come back: output, exit code, files
offlap wait --wait 5m                        # for 5 minutes at most; code 121 when it still runs

offlap list                                  # runs of this project
offlap logs --grep 'FAILED|Error' -C 5       # search the output on the server
offlap shell                                 # look around in the same environment
offlap exec RUN -- ps aux                    # one more command inside a container that is running
offlap stop                                  # stop with all its processes
offlap files                                 # what would be sent
```

Every run has a name, like `k3x9qa`. offlap prints it at the start, and `wait`, `logs`, `get`, `exec` and `stop` take it. Without a name they mean the last run of the project.

**Ctrl-C** ends only the waiting (code 121), the run goes on. Come back with `offlap wait`, or end it with `offlap stop`. Only `offlap shell` ends together with its terminal.

When a command names a file of the project that is not sent because git ignores it, offlap says so before the start. It looks at the words of a command, not into a line for the shell.

## Results

`--get`, or `get` in the project file, names what comes back: into the project, or into the directory of `--to`.

Without `--overwrite` your own files stay as they are: what git tracks or would add, what `include` names, and what looks like a secret. When `--to` names a directory outside the project, only two kinds of files stay as they are there: what git tracks and what looks like a secret. offlap says what it did not write and why. Nothing is ever written into `.git`.

## Limits and the queue

Every run has a memory limit. Unless you say otherwise it is half of what the machine can give (a tenth of the memory, at least 512 MB, is left to the system), so two such runs work side by side. A run over its limit is ended and says so; other runs do not suffer. On a Mac, and on a Linux server that cannot enforce the limit itself, offlap watches the run, and it may go over the limit for a moment. `offlap doctor` tells you which it is.

`--time` and `--silence` end a command that takes too long or prints nothing for too long. Without them there is no such limit. They do not count the preparation.

Runs whose memory limits fit together work at the same time, each in its own directory. The others wait in the order they came, and offlap says for whom and why. With `--no-wait` a run does not wait: offlap leaves with code 124. What counts is the limit, not the memory in use: give a small task a small one and it need not wait. Services count too, 512 MB each unless they have a `memory` of their own.

## Exit codes

The exit code is the one of your command. If a limit or a failure of offlap ended the run, the code and the message say so.

| Code | Meaning |
|------|---------|
| of the command | the command ran to its end |
| 119 | wrong call or project file, nothing was started |
| 120 | no connection; a run that was started goes on |
| 121 | the time of `--wait` is over or you pressed Ctrl-C, the run goes on |
| 122 | the environment was not made, the command did not start |
| 123 | the run was ended by memory, time, silence, a full disk, more than 1 GB of output, `offlap stop` or a restart of the server |
| 124 | the server is busy: `--no-wait` was given, or `offlap clean --all` found runs that are going on |
| 125 | offlap itself failed |
| 130 | interrupted before there was a run |

A command may return one of these numbers itself. With `--json` the field `outcome` tells them apart:

- `ok` and `failed` are the command, with its code in `exit_code`;
- `prepare-failed`, `memory`, `time`, `silence`, `disk`, `stopped` and `lost` are the ends of a run;
- `wrong-call`, `no-connection`, `busy`, `interrupted` and `error` are offlap.

When there is no `outcome`, the run still goes on; `state` says what it is doing.
