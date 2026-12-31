# Security

[Back to the README](../README.md)

## What stays on the laptop

**Files that look like secrets** stay, even when git tracks them: `.env`, `*.pem`, `*.key`, SSH keys like `id_work`, cloud credentials. `--include` sends one you name. offlap looks at names, not into the files, with one exception: a `.pem` that git tracks goes when only public keys and certificates are in it. `offlap files` shows what would go.

**Variables of the laptop** are not passed on unless you name them. For a secret use `--secret NAME`: its value goes through the encrypted connection straight to your command, and offlap never puts it on a command line, into a log or on a disk. `--env NAME` passes a variable too, but its value is stored on the server with the run.

**A project file** can come from a stranger. What it asks from your laptop works only [after you agreed](project-file.md#a-file-from-a-stranger).

## What a run can do on the server

offlap runs your code on a machine you trust with it. It is not a sandbox.

- Before [`offlap setup`](server.md) the runs can do there what you can.
- After it they have a user of their own on a Linux server and can do what any other user can.
- On a Mac they stay with the user you log in with.

**If other people have accounts there:** while a run without a container is going on, they can connect to its services, and on a Mac to its tunnels too. When the run is in a container, both are closed to them, and on Linux a tunnel serves only you. The one exception is a container with a tunnel on a server that has neither `pasta` nor `slirp4netns`: it shares the network of the server, and so do its services.

Found a hole? Please report it as [SECURITY.md](../SECURITY.md) says.
