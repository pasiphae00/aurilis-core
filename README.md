# Aurilis

An engine for a personal agent. It runs as a daemon that works for one person: it holds one
long conversation with you, acts for you through tools, and asks before it does anything
that reaches the outside world.

It is meant to be built on. Tools come from extensions, which are programs in any language
([RFC 0011](rfcs/0011-extensions.md)); the engine decides how far each one is trusted, and
you decide for it in the configuration. Surfaces are clients of one API
([RFC 0007](rfcs/0007-control-socket.md)): the command line, the web pages and the Mac app
in this repository are three, and none of them reaches into the daemon.

| Program | Language | What it is |
|---|---|---|
| `aurilisd` | Go | The daemon: engine, store, scheduler, control socket |
| `aurilis` | Go | Command-line client |
| `aurilis-web` | Go | The web pages, as a client of the daemon |
| `apps/dash` | Swift | macOS menu-bar client |

## Run it

    make build
    cp .env.example .env           # put ANTHROPIC_API_KEY in it (or: ant auth login)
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
- Credentials you save from the command line, which extensions can use and the model
  never sees.
- Mail, as an extension: search and read; send, archive and delete with your approval.
  Delete means the archive unless you set it to mean the trash.
- Extensions: any program that speaks the Model Context Protocol adds tools. A tool you
  haven't spoken for always asks first, and its output is always treated as a stranger's.

## Add a tool

[`examples/extension/jotter.py`](examples/extension/jotter.py) is a whole extension in one
file. Point the configuration at it and restart:

    [extensions.jotter]
    command = ["/usr/bin/python3", "/path/to/jotter.py"]

    [extensions.jotter.tools.read]     # reading needs no approval; adding still asks
    acts = false
    approval = "never"

`bin/aurilis status` shows each extension and anything of its that was left out.

## Give it your mail

Mail is an extension that ships with Aurilis ([`extensions/mail`](extensions/mail/mail.py)):
search, read, send and move, over IMAP and SMTP, with any provider that offers an app password.

    bin/aurilis secret set mail_password     # you type it; it isn't shown

Then switch it on in the configuration (`config.example.toml` has the block). The password
is kept in a file only the daemon can read, handed to the mail extension and nothing else,
and taken out of anything the model is about to read
([RFC 0012](rfcs/0012-credentials.md)). Sending always waits for your OK.

## Develop

    make dev                       # a daemon in .dev/, on a stand-in model: no key, no cost
    dev/aurilis chat               # in another terminal

[docs/development.md](docs/development.md) has the rest, including a test server.

What it doesn't do yet is in [docs/backlog.md](docs/backlog.md).

## How it's put together

Design is in [rfcs/](rfcs/0000-process.md); start with
[0001](rfcs/0001-architecture.md). Rules for working on it are in
[PRINCIPLES.md](PRINCIPLES.md).

    make check      # gofmt, vet, tests under the race detector

## License

Apache License 2.0: see [LICENSE](LICENSE) and [NOTICE](NOTICE). Aurilis acts for you with
the access you give it and comes with no warranty; read the [disclaimer](DISCLAIMER.md)
before you connect anything that matters. To report a security problem, see
[SECURITY.md](SECURITY.md).
