# Contributing

Reports of problems are as welcome as code. For a bug please add the output of `offlap doctor`, the
version (`offlap version`) and the systems of both machines. For a bigger change open an issue first,
so that nobody works in vain: offlap is meant to stay small.

## Build and test

You need Go 1.27 or newer.

```sh
scripts/build.sh     # dist/offlap for this machine, with the helpers for all systems inside
go vet ./...
go test ./...
```

The end-to-end tests in `e2e` use this machine as the server, behind a stand-in for `ssh`. With Podman
on it they also run containers; the images of Alpine and Redis stay for the next time. To run the tests
against a real server:

```sh
go test -c -o e2e.test ./e2e
OFFLAP_TEST_BIN=$PWD/dist/offlap OFFLAP_TEST_ADDRESS=me@buildbox.example.com ./e2e.test -test.v
```

Or let offlap do it: `offlap run test` runs them in a container on your server, `offlap run machine` on
the server itself, with the tests that need Podman. `scripts/tests.sh TestClean` runs the named tests and
fails when one of them is skipped.

## Where things are

| Directory | What is there |
|-----------|---------------|
| `cmd/offlap` | the program of the laptop: commands, messages, help |
| `cmd/offlap-helper` | the helper that works on the server |
| `internal/client` | settings, the list of files, the connection |
| `internal/server` | runs, queue, limits, Podman, cleaning |
| `internal/wire` | what the two say to each other |
| `internal/files` | patterns, storage by content, copying |

## Rules of the house

- A change of behaviour comes with a test that fails without it.
- Messages say what happened and what to do next, in plain words.
- No new dependency without a strong reason; no service on the server, and nothing
  there that needs root outside `offlap setup`.
- `gofmt`, `go vet` and the tests pass on Linux and macOS.

By sending a change you agree that it is published under the Apache License 2.0.
