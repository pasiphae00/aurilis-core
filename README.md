# Aurilis

Software for software engineers. The first program is a personal assistant that runs as a
daemon on your own machine: it holds one long conversation with you, acts through tools,
and asks before it does anything that reaches the outside world.

| Program | Language | What it is |
|---|---|---|
| `aurilisd` | Go | The daemon: engine, store, scheduler, control socket |
| `aurilis` | Go | Command-line client |
| `apps/dash` | Swift | macOS menu-bar client |

## Run it

    make build
    ant auth login                 # or: export ANTHROPIC_API_KEY=...
    bin/aurilisd &                 # state lives in ~/.aurilis (or $AURILIS_HOME)
    bin/aurilis chat

    bin/aurilis status
    bin/aurilis mode
    bin/aurilis approvals
    bin/aurilis approve K7RA
    bin/aurilis checks

Configuration is optional: copy `config.example.toml` to `~/.aurilis/config.toml`.
`bin/aurilisd check` validates it. Standing preferences for the assistant go in
`~/.aurilis/prompt.md`.

From another device on your tailnet, set `[http]` in the config and open `/chat`, `/ops`
or `/library` ([RFC 0008](rfcs/0008-web-surface.md)). To install as a service on Linux:
`deploy/install.sh`.

The Mac app: `make dash`, then `apps/dash/scripts/install.sh`.

## What it does today

- A conversation that survives restarts, rolls over when it gets long, and carries a recap.
- Model switching by mode (`aurilis mode smart --hours 4`, or ask the assistant).
- Input made safe: invisible characters stripped, outside text wrapped and neutralised, a
  policy check on actions.
- Output checked: replies are reviewed for unverified claims about the changing world.
- Approvals: outside actions are stored, shown with a code, and run only on your OK.
- Notes (long-term memory), reminders, and the provider's web search and fetch.

What it doesn't do yet is in [docs/backlog.md](docs/backlog.md).

## How it's put together

Design is in [rfcs/](rfcs/0000-process.md); start with
[0001](rfcs/0001-architecture.md). Rules for working on it are in
[PRINCIPLES.md](PRINCIPLES.md).

    make check      # gofmt, vet, tests under the race detector
