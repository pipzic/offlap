# Changelog

## 0.3.0 (2026-12-31)

- offlap says so before the start when the command names a file of the project that is not sent because
  git ignores it.
- `offlap exec RUN -- COMMAND` runs one more command in the container of a run that is going on: a stand
  can live for hours while you work in it step by step.
- A service takes more options of `podman run` too: `podman = ["--device=/dev/kvm"]` in `[services.X]`.
- The help and the README tell where the arguments after `--` go and what is different from Docker.
- The second and later steps of an image build had no limit of their own, so an end of memory could take
  Podman instead of the step and leave its working containers on the disk.
- A container over its limit of memory is removed at once. Sometimes that took from five seconds to more
  than a minute, and the container could stay until the next run.

## 0.2.1 (2026-12-31)

- `offlap logs`, `wait`, `get` and `show` find runs from before `offlap setup` again.
- An image build with a small limit of memory leaves more of it to Podman, which has to clean up after
  a step that took too much.

## 0.2.0 (2026-12-31)

- `offlap setup` makes a user of its own for the runs on a Linux server, `offlap`, with a group of the
  same name. They cannot change your files any more, nor read those closed to other users, and no user
  or group that was there before gets anything. Your SSH keys on the server let you in as that user. Servers without it work as before.
- Runs may start virtual machines after `setup`: `podman = ["--device=/dev/kvm"]` works in a container.
- `offlap setup --undo` takes that user away again.
- The helper does not follow settings and runtime directories of another user, which some servers pass
  to everybody through `/etc/environment`.

## 0.1.5 (2026-12-31)

There is no release 0.1.4.

- `podman = ["--cap-add=NET_ADMIN", "--device=/dev/net/tun"]` and `--podman=OPTION`: more options of
  `podman run` for tests that need a tunnel, a device or a setting of the kernel.
- A `.pem` file that git tracks goes to the server when only public keys and certificates are in it.
- When the whole server is out of memory, the runs go first. The system chose the services of the user
  before them, and with those went every run and Podman ("invalid internal status").
- The end of such a run says that the server had no memory left; it named the limit of the run.
- offlap brings Podman back by itself when it refuses everything with "invalid internal status".
- A waiting run names the runs it waits for once, not again with every change of the free memory.
- A build that comes to its limit of memory leaves nothing behind: the system stops the step, not Podman.
- The summary tells how much of the memory was files in `tmpfs`.
- `command` in a task and `run` in a service are answered with the right name of the setting.

## 0.1.3 (2026-12-30)

- What `prepare` made stays for the next run that needs it. Another run of the project without the same
  `keep` removed it, and offlap still took the environment for ready. It is also made again when a
  command removed a part of it. After the update every environment is made once more.
- A container over its memory does not break Podman on the server any more. When offlap was the first to
  use Podman after a login, every later command failed with "invalid internal status", also for others,
  until `podman system migrate`.
- `tmpfs = ["/tmp"]` works on the machine itself: `$TMPDIR` is in memory (Linux) and goes away after
  every end of the run. What cannot be in memory there is told of; it was passed over in silence.
- A run that waits says why: its limit of memory and what the limits of the others leave.
- A run over its memory says how to give it more.

## 0.1.2 (2026-12-30)

- `offlap run --wait` returns when the time is over. It waited for the end of the run, because the
  connection had been opened before for the files; `offlap wait --wait` was right.

## 0.1.1 (2026-12-30)

- The limits of a run hold for the build of its Containerfile too. Podman gave every step of a build a
  control group of its own, and a step could take all the memory of the server.
- A build that was stopped or ran out of memory leaves nothing on the disk of the server.

## 0.1.0 (2026-12-30)

The first release.

- Runs on another Linux or macOS machine over ordinary SSH: files, output, exit code, results.
- Runs belong to the server: they survive a lost connection and a closed laptop.
- Several runs at once, a queue by memory, limits of memory, processors, time and silence.
- Runs in containers with rootless Podman: an image or the Containerfile of the project. On a Mac
  they run inside the virtual machine of Podman.
- `offlap doctor` and `offlap setup` check a server and bring what is missing after a question.
- Short image names like `python:3` work as with Docker; directories in memory with `tmpfs`.
- Services beside the tests, tunnels to the laptop, data from outside the project, git history.
- A shell in the environment of a task.
- Tasks in `offlap.toml`, an environment that is made once and used again.
- Secrets stay on the laptop unless they are named, and never reach a command line, a log or a disk.
- A project file is asked about once before it takes variables, files, addresses or the history.
- Results never replace files of the project without `--overwrite` and never go into `.git`.
