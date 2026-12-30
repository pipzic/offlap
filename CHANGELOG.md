# Changelog

## Unreleased

- Runs on another Linux or macOS machine over ordinary SSH: files, output, exit code, results.
- Runs belong to the server: they survive a lost connection and a closed laptop.
- Several runs at once, a queue by memory, limits of memory, processors, time and silence.
- Tasks in `offlap.toml`, an environment that is made once and used again.
- Secrets stay on the laptop unless they are named, and never reach a command line, a log or a disk.
