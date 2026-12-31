# The server

[Back to the README](../README.md)

Runs on the machine itself work at once, as the user you log in with. The server needs SSH and nothing else: no service, no root, no registry. SSH has to let you in without a question, with a key.

Some Linux servers end all processes of a user at logout, and a run would end with the connection. `offlap doctor` tells you, and `offlap setup` changes it for the user of the runs.

## Prepare it

`setup` gives the runs more:

```sh
offlap doctor     # what the server has and what is missing; changes nothing
offlap setup      # shows the commands, asks, runs them
```

- **A user of their own.** On Linux `setup` makes the user `offlap` with a group of the same name, and the runs work as that user. They cannot change your files, nor read those closed to other users, and their containers, caches and rights belong to them alone. The SSH keys that let you into the server let you in as `offlap` too. No user or group that was there before is changed.
- **Containers.** `setup` brings Podman and what it needs to work without root, and `crun` where only `runc` of Docker is there.
- **Virtual machines.** Where the server has `/dev/kvm`, the runs may use it.

`setup` cannot make this user when the server has another user `offlap` already, or when your account there has no SSH key. Then the runs stay with the user you log in with, and `setup` prepares that one.

An administrator does this once, through `sudo`. offlap keeps the address of the administrator for the next `setup` and enters as `offlap` for everything else. On another laptop: `offlap server add box offlap@buildbox.example.com`.

> [!WARNING]
> `offlap setup --undo` takes the user `offlap` away again with everything it had: runs, their files, containers and caches. The packages that `setup` installed stay.

## A Mac as the server

Without containers a Mac needs no setup, and the runs stay with the user you log in with.

For containers Podman makes a virtual machine there. `offlap setup` does that too and gives it half of the memory. It installs Podman with Homebrew; without Homebrew, install Podman yourself first. offlap works inside that machine as on any Linux server: limits, queue and files are its own. It is started when a run needs it.

A Mac does not fall asleep by itself while a run goes. Closing the lid still sends it to sleep.

## Several machines

```console
$ offlap server list
box      me@buildbox.example.com
  system      Ubuntu 24.04.4 LTS, amd64
  processors  30, AMD Ryzen 9
  memory      62.7 GB, free 58.0 GB
  ...
```

With one machine offlap uses it. With several you name one, `--on box` or `OFFLAP_ON=box`. offlap never chooses for you.

## Clean up

Old runs, caches and images go by themselves after 14 days, or earlier when less than 2 GB of the disk is free. When there are more than 200 finished runs, the oldest go too. No service does this: offlap cleans up when a run ends there.

`offlap clean` removes what this project left there, `offlap clean --all` everything of all projects, with the helper. Both ask first. `--all` refuses while a run is going on.
