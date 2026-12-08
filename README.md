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

## On a server

    make dist                      # dist/aurilis-VERSION-linux-{amd64,arm64}.tar.gz
    # copy one to the server, unpack it, then:
    sudo ./install.sh --url https://aurilis.example.com --proxy-user caddy

That creates an instance: its own user, state and service ([RFC 0010](rfcs/0010-deployment.md)),
and prints a one-time link that signs your browser in ([RFC 0009](rfcs/0009-signing-in.md)).
Point any reverse proxy at its socket (`deploy/Caddyfile.example`) and open `/chat`, `/ops`
or `/library`. Run the installer again with `--instance NAME` to host someone else.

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
