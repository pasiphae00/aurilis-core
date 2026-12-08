# RFC 0008: Web surface

Status: accepted

The daemon serves HTTP for use from other devices on the owner's private network. It is
off unless `[http] listen` is set.

## Areas

Three areas, and everything new goes under one of them:

| Path | What it is |
|---|---|
| `/chat` | The conversation: what was said, and saying something |
| `/ops` | Running the assistant: status, approvals, mode, reminders, jobs, usage, guard results |
| `/library` | What the assistant keeps: notes today; documents and files later |

| Method and path | Fields | Does |
|---|---|---|
| `GET /chat` | | The last 100 lines of the transcript |
| `POST /chat` | `text` | Sends a message; answers when the turn is done |
| `GET /ops` | | Status, approvals, checks, reminders, modes |
| `POST /ops/approve` | `code`, `pick` | Approves (RFC 0004) |
| `POST /ops/deny` | `code` | Declines |
| `POST /ops/mode` | `mode`, `hours` | Switches mode (RFC 0002) |
| `GET /library` | | Notes |
| `POST /library/notes` | `text` | Saves a note |
| `DELETE /library/notes/{id}` | | Forgets one (`POST …/{id}/delete` from a form) |

1. Each path answers a browser (`Accept: text/html`) with a page and anything else with
   JSON. Fields are accepted as a form or as a JSON object. There is one set of handlers.
2. Pages are plain documents with no scripts. They MUST work with scripting off, and the
   Content-Security-Policy forbids scripts outright.
3. Every value on a page is escaped. Replies can quote text from anywhere.

## Who is served

4. The listener MUST be an address on the private network. It MUST NOT be reachable from
   the internet.
5. A caller is identified by asking the machine's own Tailscale daemon who holds the
   connecting address. Nothing a request carries (a header, a cookie, a token) is
   identification. A tagged device is not a person and is refused.
6. Only logins listed in `allow_logins` are served, and everyone served is the owner. If
   the list is empty, or the identity can't be established for any reason, the request is
   refused.
7. A request whose `Host` isn't in `hosts` is refused, so a hostile DNS name can't make a
   browser treat the daemon as its own origin.
8. A state-changing request that a browser says came from another site is refused.
9. Request bodies are limited to 256 KiB.
10. The web is an owner channel that is shown approval codes.
11. A turn started over HTTP runs to completion even if the client goes away.

## Transcript

12. What the owner was shown, on any channel, is recorded in a transcript: their messages,
    replies with the daemon's notices, and what the daemon said unprompted. It is separate
    from the model's history (RFC 0006) and is never sent to the model.

## Not built

TLS at this listener (the private network already encrypts; a reverse proxy can add a
certificate and then needs its own trusted way to pass the caller's address), streaming
replies, and the signed device API of RFC 0007.
