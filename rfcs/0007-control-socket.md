# RFC 0007: The client API and the control socket

Status: accepted

Every surface the owner uses (the command line, the Mac app, the web pages, whatever
someone builds next) is a client of the daemon, and this is the one API they are all built
on. It is served on a unix socket on the daemon's machine.

1a. A surface MUST be able to do everything it does through this API. Nothing in the
    daemon is reserved for a surface that happens to live in this repository: the web
    pages (RFC 0008) use it and nothing else, and run as a separate program to prove it.
1b. What a surface needs and the API lacks is added here, for every surface, not reached
    for some other way.

1. The socket is `control.sock` in the home directory unless configured. Its mode is 0600.
2. On accept, the daemon reads the peer's uid from the kernel (`SO_PEERCRED` on Linux,
   `LOCAL_PEERCRED` on macOS) and closes the connection unless it is the daemon's own uid
   or one listed in `[control] allow_uids`. Nothing is read from a refused peer.
3. When `allow_uids` is set the socket mode is 0666 and the uid check is the gate.
4. Everyone served is the owner. There are no lesser roles.

## Protocol

One JSON object per line, each way, at most 1 MiB a line.

The daemon speaks first:
`{"type":"result","data":{"protocol":1,"version":"…","name":"…","timezone":"…"}}`.
A client MUST check `protocol` and refuse to continue on a mismatch. Times cross the socket
as instants; `timezone` is the owner's, for showing them.

Requests carry `cmd`:

| cmd | Fields | Answer (`data`) |
|---|---|---|
| `say` | `text` | `{text}`: the reply, with any notices |
| `status` | | mode and the modes there are, guards, approvals waiting, jobs, extensions, the kinds of record kept, today's usage |
| `approvals` | | list of open actions |
| `approve` | `code`, `pick` | `{text}` |
| `deny` | `code` | `{text}` |
| `mode` | `mode`, `hours` | `{text}`; no `mode` asks |
| `checks` | | recent guard results |
| `listen` | | `{text}`; then `message` lines as they happen, each with its `level` (RFC 0016) |
| `history` | `max` | what the owner was shown on any surface, oldest first: `at`, `who`, `text`, `about` |
| `records` | `name` | one kind of thing the assistant keeps: `id`, `text`, `detail` |
| `record_add` | `name`, `text` | `{id}` |
| `record_delete` | `name`, `id` | `{text}` |
| `record_act` | `name`, `id`, `action` | `{text}`. One of the record's own actions |
| `watch` | | `{text}`; then `change` lines as things change |
| `secrets` | | saved credentials: name, when changed, which extensions are given it |
| `secret_set` | `name`, `value` | `{text}`. The value is never sent back (RFC 0012) |
| `secret_delete` | `name` | `{text}` |

Replies carry `type`: `result` (with `data`), `error` (with `error`), `message` (with
`message`, only after `listen`), or `change` (with `change`, only after `watch`).

5. Commands on one connection are answered in order, one at a time.
6. The protocol number changes only when an existing message changes meaning. New commands
   and new fields don't change it; clients MUST ignore fields they don't know.
7. Error text is the daemon's own. It MUST NOT carry model output, third-party text, or a
   credential's value.
8. `internal/control` (Go) and `apps/dash/Sources/AurilisKit` (Swift) are the two
   implementations and MUST stay in step; `kitcheck` decodes lines from the Go encoder.
9. **Records.** A module MAY offer what it keeps as a kind of record (RFC 0005): `notes`,
   `reminders`. `status` lists the kinds. A surface lists, adds to and deletes from a kind
   without knowing the module behind it; a kind that can't be added to or deleted from
   says so. These are the owner's own acts, with no model in between, so none asks for
   approval. A record can hold a stranger's words; the daemon sends its text with
   control and bidi characters removed, as it does the transcript.
9a. **A record's actions.** A record MAY list actions the owner can take on it (`pause`,
    `resume`, `switch_on`): lower-case words a surface shows as buttons without knowing
    what they mean. `record_act` does one. Like adding and deleting, it is the owner's
    own act and asks for no approval, including one that starts something acting
    unattended: the approval exists to put the owner between the model and the world,
    and here there is no model. `status` says, per kind, whether it can be added to and
    deleted from (`kinds`).
9b. **Changes.** After `watch` the daemon sends a `change` line whenever something a
    surface might be showing changes: `transcript`, `approvals`, `records` or `status`.
    A line names what to ask for again and carries nothing of it, so it is the same for
    every surface, whatever that surface is allowed to see. A surface that falls behind
    can miss a line; it MUST treat a line as "ask again", never as a count. A surface
    SHOULD watch and not ask on a timer.
9c. An approval's expiry is sent as an instant (`expires_at`) and, for a surface that
    only prints, as text (`expires`).
9d. **The transcript in parts.** What a turn produced is recorded as separate lines: the
    reply as the assistant's, and each thing the daemon's code added (a notice, an
    approval request) as the daemon's, so no surface shows the model as the author of
    the daemon's words. A line that asks for an approval carries `about: "approval"`; a
    surface that shows open approvals with buttons MAY leave such lines out.
9e. On a socket that isn't shown approval codes, an open approval's code MUST be hidden
    wherever text crosses: in the answer to `say`, `approve` and `deny`, and in `history`.
10. In Go, `control.Remote` is the API over the socket, a connection per call, so a long
    turn doesn't hold up anything else.

## Not built

- **Who a client is.** Everyone on the socket is the owner, and whether approval codes are
  shown is one setting for the whole socket. A surface on a second device should be able
  to be the one that sees codes while the others don't.
- **Streaming.** `say` answers when the turn is done.
- **A reply in parts.** The transcript carries the parts as separate lines (rule 9d). The
  answer to `say` is still one text with the parts joined.
- **Reaching it from another machine.** See "Future".

## Future

Browsers on other devices use the web surface (RFC 0008). Native apps off the machine
will want more than network identity. The intended design is HTTP on the
private network only, with every request signed by a device key held in the Secure Enclave,
a short time window and a nonce table. That is not built and gets its own RFC.
