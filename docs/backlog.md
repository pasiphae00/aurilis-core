# Backlog

Planned work, not designed work: each item becomes an RFC, an extension (RFC 0011) or a
module (RFC 0005) when it is picked up.

Aurilis is the engine for a personal agent (RFC 0001). The order below is the order that
makes it one: first what lets other people build on it, then what lets it act for its
owner, then the surfaces.

## Not yet verified

- **A live model call.** Everything is tested against a scripted model, and the request
  JSON is checked by test, but no request has been accepted by the real API from this tree.
- **The mail extension** against a real IMAP and SMTP server.
- **The installer** copying the shipped extensions: `deploy/install_test.sh` runs only on
  Linux and wasn't run after that change.
- **The Mac app** builds and its client is checked against a live daemon; the panel itself
  has not been looked at on screen.

## The engine's boundary

- **Signing in with a provider.** Credentials the owner types are kept (RFC 0012). What
  isn't built is OAuth: the daemon running the consent flow and handing extensions
  short-lived tokens, so "connect my Google account" is a link to open, not an app
  password to make. Also the system keystores, and saving a credential from the web
  surface. See RFC 0012, "Not built".
- **The owner's profile.** The personal information the agent works from (who they are,
  addresses, preferences), as something structured the owner can see and correct, beside
  free-form notes.
- **Finish moving the web surface out.** The pages are built on the client API alone
  (RFC 0007) and run as `aurilis-web`, a program of their own; a test proves it against a
  real daemon. What is left is deployment: a service unit for `aurilis-web`, the installer
  running it and making the first sign-in link with it, then deleting `[http]`,
  `aurilis web link` and the Tailscale check from the daemon. Not done here because the
  installer's test runs only on Linux.
- **Who a client is.** Approval codes are shown or hidden for the whole control socket. A
  client should be able to be the one device that sees them (RFC 0007, "Not built"). Until
  then `aurilis-web` is shown codes only if every socket client is.
- **Records from extensions.** A module can offer what it keeps to every surface; an
  extension can't yet.
- **Extensions, further** (RFC 0011, "Not built"): evidence that counts as a live lookup,
  jobs and events from an extension, the protocol over HTTP.

## Acting for the owner

Each of these is an extension unless it turns out to need the engine's tables.

- Mail is built (`extensions/mail`: search, read, send with approval, over IMAP and SMTP)
  and tested against stand-ins for the servers. **It has not been run against a real
  mailbox.** Still to do: drafts, attachments, folders other than by name, marking as
  read, and a copy in Sent for providers that don't keep one.
- Calendar.
- Scheduled tasks, starting with a morning brief (`agent.Task` exists; nothing schedules
  one yet).
- A channel on the owner's phone (Signal or iMessage), so an approval can be answered from
  anywhere. Each is a channel that feeds `agent.Receive` and reads the outbox;
  `show_codes` semantics per channel.

## Engine

- **Reading, then fetching.** The largest open hole in the handling of outside text
  (RFC 0003, "Not built"): after the conversation has read private data and a stranger's
  text, the provider's web fetch is still offered, and a fetch can carry what was read to
  someone else's server. Decide between withholding fetch in such a conversation, asking
  the owner for each address, and allowing only addresses the owner typed.
- **Two versions of one message.** Mail with a plain part and an HTML part that differ:
  read both and say when they disagree.
- **Hostile-text tests against a live model.** The tests prove the wrapper can't be closed
  and the marks are set. Whether a model obeys text inside a wrapper is a measurement: a
  fixed set of attack messages run against the configured model, with the rate reported.

- Streaming replies, so a long answer appears as it is written.
- Usage shown as cost, not only tokens.
- Direct tests for `guard`, `tool`, `control` and `sched`, which are covered only through
  the packages that use them.

## From the prototype, not planned

Things the earlier system did that are not assumed to belong here. Any of them can be
built on the engine; none shapes it. Travel, money and alerts; fleet health; the assistant
proposing changes to its own code; published pages; a signed device API for native apps
off the machine (RFC 0007, "Future"); a hosting front door (RFC 0010, "Not built").
