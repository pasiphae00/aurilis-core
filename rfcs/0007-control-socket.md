# RFC 0007: Control socket

Status: accepted

The daemon's local interface is a unix socket. The network interface, off by default, is
RFC 0008.

1. The socket is `control.sock` in the home directory unless configured. Its mode is 0600.
2. On accept, the daemon reads the peer's uid from the kernel (`SO_PEERCRED` on Linux,
   `LOCAL_PEERCRED` on macOS) and closes the connection unless it is the daemon's own uid
   or one listed in `[control] allow_uids`. Nothing is read from a refused peer.
3. When `allow_uids` is set the socket mode is 0666 and the uid check is the gate.
4. Everyone served is the owner. There are no lesser roles.

## Protocol

One JSON object per line, each way, at most 1 MiB a line.

The daemon speaks first: `{"type":"result","data":{"protocol":1,"version":"…","name":"…"}}`.
A client MUST check `protocol` and refuse to continue on a mismatch.

Requests carry `cmd`:

| cmd | Fields | Answer (`data`) |
|---|---|---|
| `say` | `text` | `{text}`: the reply, with any notices |
| `status` | | mode, guards, approvals waiting, jobs, extensions, today's usage |
| `approvals` | | list of open actions |
| `approve` | `code`, `pick` | `{text}` |
| `deny` | `code` | `{text}` |
| `mode` | `mode`, `hours` | `{text}`; no `mode` asks |
| `checks` | | recent guard results |
| `listen` | | `{text}`; then `message` lines as they happen |
| `secrets` | | saved credentials: name, when changed, which extensions are given it |
| `secret_set` | `name`, `value` | `{text}`. The value is never sent back (RFC 0012) |
| `secret_delete` | `name` | `{text}` |

Replies carry `type`: `result` (with `data`), `error` (with `error`), or `message` (with
`message`, only after `listen`).

5. Commands on one connection are answered in order, one at a time.
6. The protocol number changes only when an existing message changes meaning. New commands
   and new fields don't change it; clients MUST ignore fields they don't know.
7. Error text is the daemon's own. It MUST NOT carry model output, third-party text, or a
   credential's value.
8. `internal/control` (Go) and `apps/dash/Sources/AurilisKit` (Swift) are the two
   implementations and MUST stay in step; `kitcheck` decodes lines from the Go encoder.

## Future

Browsers on other devices use the web surface (RFC 0008). Native apps off the machine
will want more than network identity. The intended design is HTTP on the
private network only, with every request signed by a device key held in the Secure Enclave,
a short time window and a nonce table. That is not built and gets its own RFC.
