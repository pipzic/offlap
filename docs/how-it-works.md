# How it works

[Back to the README](../README.md)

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

offlap calls the `ssh` of your system, so your keys, `~/.ssh/config` and jump hosts work. It does not pass on your SSH agent, and it opens none of the forwarded ports in your settings. When a script or an agent calls offlap, `ssh` cannot ask for a password, so the key has to work without a question.

The first connection puts a helper of a few megabytes into `~/.offlap` on the server. Every run has a small process of its own there that holds the limits and writes the output to a file. No service stays when nothing runs.

A broken connection is picked up where it stopped. After five minutes without one offlap gives up with code 120, and the run goes on.

Old runs, caches and images [go by themselves](server.md#clean-up).
