package main

var help = map[string]string{
	"": `
offlap runs tests and builds of your project on another machine over SSH.
The run belongs to that machine: close the laptop, come back later, take the result.

  offlap server add box me@buildbox.example.com   write down a machine
  offlap run -- pytest -q                          run a command there on your files
  offlap run test                                  run a task from offlap.toml

Commands
  run      send the project, run a command, show its output, return its exit code
  wait     wait for a run that was started earlier and show its result
  list     runs of this project
  show     everything about one run
  logs     output of a run: the last lines, a search, all of it
  shell    a terminal in the same environment, to look around
  exec     one more command inside a run that is going on
  get      bring back the files a run made
  stop     stop a run with all its processes
  init     write offlap.toml for this project
  allow    agree to what the project file wants from this laptop
  files    which files would be sent
  server   machines to run on and what they can do
  doctor   check what a server has and what is missing
  setup    bring what is missing: shows the commands and asks first
  clean    remove old runs, work directories and caches from a server

RUN in a command is the name offlap prints at the start. Without it the last run of this project
is meant. More about a command: offlap help run
All settings of offlap.toml, with examples: offlap help file

Exit codes: the one of your command, or
  119 wrong call           120 no connection, a started run goes on
  121 still running        122 the environment was not made
  123 ended by a limit, by "stop" or by a restart of the server
  124 the server is busy   125 offlap itself failed   130 interrupted before there was a run
`,
	"run": `
offlap run [flags] -- COMMAND [ARGUMENTS]     run a command in the project directory
offlap run [flags] TASK [-- ARGUMENTS]        run a task from offlap.toml
                                              (they are added to the end of its command)
offlap run [flags] --script FILE [ARGUMENTS]  run a script of the laptop, "-" reads it from stdin; it
                                              goes to sh when it does not begin with #!/bin/bash or so

A command of one argument with spaces goes to the shell: offlap run 'make && make test'
Ctrl-C leaves the run going. Stop it with: offlap stop

Where
  --on NAME            server; needed when you have several (see: offlap server list)
  --image IMAGE        in a container of this image, with Podman
  --containerfile FILE in a container of the image built from this file
  --native             on the machine itself (the usual way)
  --platform OS/ARCH   another architecture of the image, for example linux/arm64
  --user UID           user inside the container
  --podman=OPTION      one more option of "podman run", for example --podman=--cap-add=NET_ADMIN
  --dir DIR            directory inside the project; usually the one you are in

What it gets
  --env NAME=VALUE     variable; --env NAME takes the value from the laptop
  --secret NAME        variable from the laptop whose value is never shown or stored
  --prepare COMMAND    make the environment first; repeated only when its files change. In a
                       container only what it puts into the project directory stays for the
                       command, for example: python -m venv .venv && .venv/bin/pip install pytest
  --tunnel NAME=ADDR   a way to an address the laptop can reach, like localhost:5432; the command
                       finds the place to connect to in the variable NAME
  --data NAME=PATH     a file or directory of the laptop outside the project, sent once; its place
                       there is in the variable NAME
  --git                send the history too, for programs that look into git
  --include PATTERN    send files that git ignores or that look like secrets
  --exclude PATTERN    do not send these files
  --keep PATTERN       leave these files on the server for the next run
  --cache DIR          directory of the container that stays between runs
  --tmpfs DIR          directory of the container in memory, for example /tmp for a test database
                       on a slow disk; its files count as memory of the run where the system keeps
                       the limits (see: offlap doctor). Without a container only /tmp and only on
                       Linux; the command finds it as $TMPDIR
  --fresh              forget what earlier runs left

What comes back
  --get PATTERN        files to bring back, for example 'dist/*.whl'
  --to DIR             put them here and not into the project
  --overwrite          may replace files of the project and those that look like secrets

Limits
  --memory 4G  --cpus 8  --time 30m  --silence 10m (no output for so long)

How to wait
  -d, --detach         print the name of the run and leave
  --wait 5m            leave after this time with code 121, the run goes on
  --no-wait            do not stand in the queue: code 124 when the server is busy
  -s, --short          only the last lines and the result; usual for AI agents
  --full               all output as it comes; usual for people
  --tail N             how many last lines --short shows (30)
  --json               the result as JSON
`,
	"file": `
offlap.toml, in the root of the project. "offlap init" writes a first one; everything is optional.

  image   = "python:3.14"               # run in a container of this image
  prepare = "python -m venv .venv && .venv/bin/pip install -q -r requirements.txt"

  [tasks.test]                          # offlap run test
  run     = ".venv/bin/pytest -q"       # a line for the shell or a list: ["pytest", "-q"];
                                        # offlap run test -- -x   adds -x to its end
  silence = "10m"

  [tasks.build]                         # offlap run build
  run     = "make package"
  get     = ["dist/*"]                  # files to bring back

What stands above the tasks is for every task and for commands without one. A task replaces what it
names itself; env, build_args, tunnels and data are put together. A flag replaces both.

Where it runs
  image = "python:3.14"   containerfile = "Containerfile"   build_args = { NAME = "value" }
  native = true           on the machine itself, when the lines above say otherwise
  platform = "linux/arm64"   user = "1000"   dir = "backend"   name = "shop" (of the project)
  podman = ["--cap-add=NET_ADMIN", "--device=/dev/net/tun"]   more options of "podman run"
What it gets
  prepare = "..."         in a container only what goes into the project directory stays; there it
                          stays for all runs until prepare runs again
  prepare_inputs = ["requirements*.txt"]    files that make prepare run again when they change
  env = { NAME = "value" }   secrets = ["TOKEN"] (names of variables of the laptop)
  include = ["*.gen"]   exclude = ["docs/"]   git = true
What stays and comes back
  keep = [".venv"]        paths of the project that stay on the server for the next run
  cache = ["/root/.cache"]   directories of the container that stay between runs
  tmpfs = ["/tmp"]        directories of the container in memory; without one: $TMPDIR (Linux)
  get = ["dist/*"]
Limits
  memory = "4G"   cpus = 8   time = "30m"   silence = "10m"
Around it
  needs = ["DB"]          services that live as long as the run; the address is in the variable DB

  [services.DB]
  image   = "postgres:18"
  port    = 5432
  env     = { POSTGRES_PASSWORD = "test" }
  ready   = "pg_isready -U postgres"    # without it: somebody listens on the port
  # also: command = ["..."], tmpfs = ["/var/lib/postgresql"], memory = "1G",
  #       podman = ["--cap-add=NET_ADMIN"]

  [tasks.test.tunnels]
  API = "localhost:8080"                # an address the laptop can reach; the place is in API

  [tasks.test.data]
  MODELS = "~/models"                   # files outside the project; the place is in MODELS
`,
	"wait": `
offlap wait [RUN] [--wait 5m] [--short | --full] [--tail N] [--to DIR] [--overwrite] [--json]

Waits for the end of a run, shows its output and returns its exit code. Works from another terminal
and after the laptop was off. Leaves with code 121 when the time of --wait is over.
`,
	"list": `
offlap list [--all] [--on NAME] [--json]

Runs of this project, the newest first. --all shows every project, --on asks one server.
`,
	"show": `
offlap show [RUN] [--json]

State of a run, its exit code and why it ended, which code it was, time, memory, results.
`,
	"logs": `
offlap logs [RUN] [--tail N] [--grep REGEXP [--context N]] [--from BYTE] [--follow] [--prepare] [--all]

Output of a run, also while it goes. The search happens on the server, nothing is run again.
  offlap logs --tail 100
  offlap logs --grep 'FAILED|Error' --context 5
  --prepare            output of the preparation, not of the command
  --all                everything; an AI agent gets the last 200 lines without it
`,
	"shell": `
offlap shell [flags of run] [TASK]

Opens a shell on the server with the files of the project as they are now, in the environment of
the task or of the flags: the same image, services, tunnels and variables. Everything goes away
when you leave the shell.
`,
	"exec": `
offlap exec [RUN] -- COMMAND [ARGUMENTS]

Runs one more command in the container of a run that is going on, as often as you like. Its output
comes straight here and is not stored; the exit code is the one of the command. It has the files,
services and variables of the run, but not its secret variables, and counts in the limits of the run.
A command of one argument with spaces goes to the shell.

  offlap run -d stand                        a task that starts something and stays; prints k3x9qa
  offlap exec k3x9qa -- ./step-1.sh
  offlap exec k3x9qa -- 'ps aux | head'
  offlap stop k3x9qa
`,
	"init": `
offlap init

Writes offlap.toml for this project from what it finds: Python, Node.js, Go, Rust or a Makefile.
Look it over; every line in it is yours to change.
`,
	"get": `
offlap get [RUN] [--to DIR] [--overwrite] [--json]

Brings back the files the run was told to keep with --get. SHA-256 is checked. Files of the project
itself stay as they are unless --overwrite is given.
`,
	"stop": `
offlap stop [RUN]

Stops the run with all its processes. Its output stays.
`,
	"allow": `
offlap allow

A project file can ask for variables, files and addresses of this laptop. offlap uses them only
after you agreed, once; it asks again when the file asks for more.
`,
	"files": `
offlap files [--include PATTERN] [--exclude PATTERN] [--json]

Files that would go to the server: what git tracks or would add. Files that look like secrets
(.env, *.pem, *.key, id_*, tokens) stay on the laptop unless --include names them. A .pem that git
tracks goes when only public keys and certificates are in it.
`,
	"server": `
offlap server list [--json]             machines and what each can do
offlap server add NAME ADDRESS          ADDRESS is what you give to ssh: user@host, a name from
                                        ~/.ssh/config or ssh://user@host:port
offlap server remove NAME
`,
	"doctor": `
offlap doctor [--on NAME] [--json]

Checks the connection and everything a run may need, and tells how to mend what is missing. Changes
nothing. Code 1 when runs will not work.
`,
	"setup": `
offlap setup [--on NAME] [--yes]     bring what is missing
offlap setup [--on NAME] --undo      take the own user of the runs away again

Prepares a server, once. On Linux it makes the user "offlap" with a group of its own: runs work as
that user from then on, apart from your files, with containers and virtual machines of their own.
Your SSH keys on the server let you in as that user too. Brings Podman when it is not there.
Shows every command first and asks. Commands of an administrator go through sudo; it may ask for a
password. Runs work without setup too, then as the user of your address.
`,
	"clean": `
offlap clean [--on NAME] [--all] [--dry-run] [--yes] [--json]

Removes from the server the finished runs, work directories and caches of this project.
  --all                everything offlap has on the server, of all projects, with the helper
  --dry-run            only show what would be removed
Old things go by themselves after 14 days or when the disk gets full.
`,
}
