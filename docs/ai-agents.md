# AI agents

[Back to the README](../README.md)

offlap notices when Claude Code, Codex, Gemini CLI or Cursor calls it and then prints only the last lines and the result. For another agent set the variable `AI_AGENT=1` or add `--short`. `--json` prints the result as JSON. The whole output stays on the server, and `offlap logs --grep` searches it there without running anything again.

Copy this into a file `SKILL.md` in the directory `offlap` where your agent keeps its skills, for Claude Code `~/.claude/skills/offlap/SKILL.md`. Then it uses offlap by itself. A few lines are enough, `offlap help` tells the agent the rest:

```markdown
---
name: offlap
description: Run tests and builds of a project on another machine with offlap instead of this laptop.
---
Run tests and builds with `offlap run --wait 9m -- COMMAND`, or `offlap run --wait 9m TASK` when the
project has an `offlap.toml`. After code 121, or 120 without "nothing was started", the run goes on:
call `offlap wait NAME` with the name offlap printed, do not start it again. To find out why a
run failed, use `offlap logs NAME --grep REGEXP`. The rest: `offlap help`.
```

`nothing was started` is a part of the message that comes with code 120 when there is no run yet. What the codes mean: [Exit codes](commands.md#exit-codes).
