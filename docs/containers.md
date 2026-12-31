# Containers

[Back to the README](../README.md)

By default a command uses the tools of the server, as if you had logged in. With an image it runs in a container, with Podman and without root:

```sh
offlap run --image docker.io/library/golang:1.27 -- go test ./...
offlap run --containerfile Containerfile -- make test   # the image of your file, built when it changes
offlap run --image docker.io/library/debian:13 --platform linux/arm64 -- make
```

Everything else is the same: files, output, exit codes, limits, results. offlap never switches from one way to the other by itself.

An image of another architecture works only where the server can emulate it, and slowly. `offlap server list` shows what it can.

## Rights and devices

A container that needs more than usual gets it with options of `podman run`, in a task or in a service:

```toml
[tasks.network]
image  = "docker.io/library/alpine:3"
podman = ["--cap-add=NET_ADMIN", "--device=/dev/net/tun", "--sysctl=net.ipv4.ip_forward=1"]
run    = "apk add -q iproute2 && ip tuntap add dev tun0 mode tun && ip addr add 10.0.0.1/24 dev tun0"
```

| Your test needs | Options |
|---|---|
| `ping`, raw sockets | `--cap-add=NET_RAW` |
| virtual machines | `--device=/dev/kvm` |
| `ip netns exec` | `--cap-add=NET_ADMIN`, `--cap-add=SYS_ADMIN`, `--volume=/sys:/run/sys:ro`; without the last one, mounting a new `/sys` fails |

Podman runs without root, so these options give rights inside the container only, never more than the user of the runs has on the server.

## If you come from Docker

- **`ping` needs an option,** see above. Docker gives this right to everybody, Podman does not, so a test that ignores the error of `ping` may wrongly report that the network is closed.
- **`root` in the container** is the user of the runs outside, not the root of the server.
- **There is no Docker inside.** What tests need beside them goes into [`[services]`](project-file.md#services-tunnels-and-data).
- **Podman has to work with `crun`,** the program that starts the containers. Where only `runc` of Docker is there, [`offlap setup`](server.md) adds it.

## An environment that lives for hours

Start a run that stays, with `-d`, and work in it step by step. Every command sees its files, services and variables:

```sh
offlap run -d --image alpine:3 -- sleep 6h     # prints the name of the run: k3x9qa
offlap exec k3x9qa -- ./step-1.sh              # as often as you like, with the exit code
offlap stop k3x9qa
```

The output of `exec` comes straight to you and is not stored. Variables given with `--secret` are not there. `exec` works only for a run in a container.
