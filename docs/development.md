# Developing Aurilis

## The checks

    make check      # gofmt, vet, every test under the race detector
    make dash       # the Mac app and its protocol check (needs the Swift toolchain)

Tests never touch the network. The model is scripted (`internal/llm/llmtest`), extensions
are real processes (`internal/extension/exttest`, and the Python ones are run if `python3`
is there), and the mail servers are stand-ins (`extensions/mail/test_mail.py`).

## A daemon to play with

    make dev                # builds, then runs a daemon with its state in .dev/
    dev/aurilis chat        # in another terminal: the aurilis command, pointed at it

Nothing in `~/.aurilis` is touched. The first run writes `.dev/config.toml` with the example
extension switched on; edit it freely, and delete `.dev/` to start over.

By default the daemon runs on a **stand-in model** (`aurilisd offline`): no key, no network,
no cost. It isn't a model. It does what it is told:

    tools                                  lists the tools on offer
    call jotter_add {"text": "oat milk"}   calls one, exactly as a model would

Everything around the model is real, which is the point: the tool runs or waits for
approval, its output is wrapped as untrusted, credentials are scrubbed. This is how to work
on an extension, a surface, or the engine's rules. The guards are off, because they are
model calls; `aurilis status` says so.

    make dev MODEL=live     # the real model; reads the key from .env (copy .env.example)

`.env` at the top of the repository is the local convention for the key. The daemon reads
it itself, from the directory it is started in, so a plain `go run ./cmd/aurilisd` works
the same way. What is already exported wins over the file, and the file is ignored by git.

Use that for what only a model can show: how it uses a tool's description, the guards, a
whole conversation.

## The web pages

    dev/aurilis-web serve           # leave it running: http://127.0.0.1:8788
    dev/aurilis-web link laptop     # in another terminal: a one-time sign-in link to open

This runs the pages as their own program, a client of the development daemon over its
control socket. It is also the example of how to build a surface: `internal/web` uses only
`control.Remote`, and `aurilis history` and `aurilis records` show the same data from the
command line.

## The Mac app

    make dev-dash       # builds, installs to ~/Applications, opens it on the .dev daemon

It lives in the menu bar (a moon) and has no window or Dock icon. Opened any other way,
the app talks to your own daemon in `~/.aurilis`, not this one. System notifications come
only from the installed app, never from the build folder.

## Trying mail

    dev/aurilis secret set mail_password

then add the `[extensions.mail]` block from `config.example.toml` to `.dev/config.toml`,
with the path to `extensions/mail/mail.py` in this checkout, and restart. With the stand-in
model: `call mail_search {"unread": true}`.

## Writing an extension

Start from `examples/extension/jotter.py`: it is the whole protocol in one file. RFC 0011
says what the daemon does with what an extension returns, and RFC 0012 how it gets a
credential. The trust settings live in the configuration, not in the extension.

## A test server

The same tarball and installer as any deployment (RFC 0010), on any Linux machine with
systemd: a small virtual machine at a cloud provider is enough.

    make dist                                        # dist/aurilis-VERSION-linux-{amd64,arm64}.tar.gz
    # copy one to the machine and unpack it, then, there:
    sudo ./install.sh --instance test

`--instance test` keeps it apart from any other instance on the machine: its own user,
state and service (`aurilisd@test`). Use it with `aurilis --instance test ...` over SSH; the
web surface and a reverse proxy are only needed to reach it from a browser.

To run a test server without a model key, change `ExecStart` in a drop-in for that one
instance to `/usr/local/bin/aurilisd offline`.

The mail extension needs `python3` on the machine. Nothing about a particular machine,
provider or network belongs in this repository: keep the commands that create one with
the deployment, not here.
