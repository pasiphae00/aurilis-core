# Backlog

Planned work, not designed work: each item becomes an RFC, an extension (RFC 0011) or a
module (RFC 0005) when it is picked up.

Aurilis is the engine for a personal agent (RFC 0001). The order below is the order that
makes it one: first what lets other people build on it, then what lets it act for its
owner, then the surfaces.

## Not yet verified

- **A live model call.** Everything is tested against a scripted model, and the request
  JSON is checked by test, but no request has been accepted by the real API from this tree.
- **Hosted web results.** The provider's web search and fetch return blocks the engine
  keeps as they came. Whether that text reaches the model outside the untrusted wrapper of
  RFC 0003 hasn't been traced. If it does, the RFC names the exception or a hosted web
  call marks the session.
- **The Mac app** builds and its client is checked against a live daemon; the panel itself
  has not been looked at on screen.

## The engine's boundary

- **Connections.** A store for the owner's connected accounts (OAuth tokens, keys, cards)
  that tools can use and the model can never read. Extensions get secrets through
  `pass_env` until it exists. It is engine, not a feature: every tool that acts for the
  owner depends on it. Needs an RFC.
- **The owner's profile.** The personal information the agent works from (who they are,
  addresses, preferences), as something structured the owner can see and correct, beside
  free-form notes.
- **A client API for surfaces.** The control socket is nine commands shaped for the CLI and
  the Mac app, and the web surface calls the daemon in-process and reaches into two
  modules. One versioned API that every surface uses, the web included, so a surface can be
  written without touching the daemon.
- **Move the web surface out.** Once that API exists, `/chat`, `/ops` and `/library` are a
  reference client, and the Tailscale lock is a deployment choice instead of engine code.
- **Extensions, further** (RFC 0011, "Not built"): evidence that counts as a live lookup,
  jobs and events from an extension, the protocol over HTTP.

## Acting for the owner

Each of these is an extension unless it turns out to need the engine's tables.

- Mail (read, search, draft, send with approval). The first one: it is what the product is
  for, and it uses every safety rule at once.
- Calendar.
- Scheduled tasks, starting with a morning brief (`agent.Task` exists; nothing schedules
  one yet).
- A channel on the owner's phone (Signal or iMessage), so an approval can be answered from
  anywhere. Each is a channel that feeds `agent.Receive` and reads the outbox;
  `show_codes` semantics per channel.

## Engine

- Streaming replies, so a long answer appears as it is written.
- Per-channel approval policy (which channels see codes) beyond the one socket flag.
- Usage shown as cost, not only tokens.
- Direct tests for `guard`, `tool`, `control` and `sched`, which are covered only through
  the packages that use them.

## From the prototype, not planned

Things the earlier system did that are not assumed to belong here. Any of them can be
built on the engine; none shapes it. Travel, money and alerts; fleet health; the assistant
proposing changes to its own code; published pages; a signed device API for native apps
off the machine (RFC 0007, "Future"); a hosting front door (RFC 0010, "Not built").
