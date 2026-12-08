# Backlog

What the prototype did that Aurilis doesn't yet, and what is known to be unfinished. Planned
work, not designed work: each item becomes a module (RFC 0005) or an RFC when it is picked up.

## Not yet verified

- **A live model call.** Everything is tested against a scripted model, and the request
  JSON is checked by test, but no request has been accepted by the real API from this tree.
- **The Mac app** builds and its client is checked against a live daemon; the panel itself
  has not been looked at on screen.

## Channels

- Signal and iMessage, so the assistant is reachable from a phone. Each is a channel that
  feeds `agent.Receive` and reads the outbox; `show_codes` semantics per channel.
- Device API: HTTP on the private network only, requests signed by a Secure Enclave key
  (RFC 0007, "Future"). Needed before the Mac app can talk to a daemon on another machine;
  until then it uses the local socket.

## Modules from the prototype

- Mail (read, search, draft, send with approval)
- Calendar
- Vault (credentials and cards the model can use but never read)
- Morning brief and other scheduled tasks (`agent.Task` exists; nothing schedules one yet)
- Travel, money, alerts
- Fleet (other machines' health), which is what ties the old dashboard to the assistant
- Self-edit (the assistant proposing changes to its own code)
- Published pages / web

## Engine

- Streaming replies, so a long answer appears as it is written.
- Per-channel approval policy (which channels see codes) beyond the one socket flag.
- Usage shown as cost, not only tokens.
- Notifications from the Mac app for reminders and approvals.
- A Safe transaction envelope shared with the wallet tooling.
