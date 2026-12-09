# RFC 0008: Web surface

Status: accepted

The web surface lets the owner reach the assistant from a browser, on any device. It makes
no assumption about the network it is on: the same pages work on a private network and on
the internet.

It is a client of the daemon, not part of it.

0a. The pages MUST be built on the client API (RFC 0007) and nothing else of the daemon's.
    `internal/web` imports `control`, and a test fails if it imports the agent, a module
    or the daemon.
0b. They run in one of two places, with the same code:
    - **inside the daemon**, when `[http] listen` is set. This is what the installer sets
      up today. Here the pages are shown approval codes whatever the socket is (rule 10).
    - **as `aurilis-web`**, a program of its own on the same machine, reaching the daemon
      over the control socket. It keeps its sign-ins in a directory of its own, and
      `aurilis-web link` makes a sign-in link. Whether it is shown approval codes is the
      socket's setting, because the socket can't yet tell one client from another.
0c. Hosting inside the daemon is how it started, not where it is going: once `aurilis-web`
    is what the installer runs, `[http]` and the Tailscale check leave the daemon.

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
| `GET /ops` | | Status, approvals, checks, reminders, modes, signed-in devices |
| `POST /ops/approve` | `code`, `pick` | Approves (RFC 0004) |
| `POST /ops/deny` | `code` | Declines |
| `POST /ops/mode` | `mode`, `hours` | Switches mode (RFC 0002) |
| `POST /ops/devices` | `name` | Makes a sign-in link for another device (RFC 0009) |
| `POST /ops/devices/{id}/revoke` | | Signs a device out |
| `GET /library` | | Notes |
| `POST /library/notes` | `text` | Saves a note |
| `DELETE /library/notes/{id}` | | Forgets one (`POST …/{id}/delete` from a form) |

1. Each path answers a browser (`Accept: text/html`) with a page and anything else with
   JSON. Fields are accepted as a form or as a JSON object. There is one set of handlers.
2. Pages are plain documents with no scripts. They MUST work with scripting off, and the
   Content-Security-Policy forbids scripts outright.
3. Every value on a page is escaped. Replies can quote text from anywhere.

## Who is served

4. Every request except the sign-in pages and the stylesheet MUST come from a signed-in
   device (RFC 0009). Everyone signed in is the owner.
5. The daemon does not terminate TLS. Off the machine it MUST be reached over HTTPS, through
   a reverse proxy on the same machine; `url` says how. When `url` is HTTPS the cookie is
   HTTPS-only and HSTS is sent.
6. Behind a proxy the daemon listens on a unix socket. Any local user can open a socket
   file, so the daemon reads the peer's uid from the kernel and serves only the proxy's
   user (`proxy_uid`).
7. A request whose `Host` isn't the one in `url` (or listed in `hosts`) is refused, so a
   hostile DNS name can't make a browser treat the daemon as its own origin.
8. A state-changing request that a browser says came from another site is refused.
9. Request bodies are limited to 256 KiB.
10. Hosted in the daemon, the web is an owner channel that is shown approval codes.
11. A turn started over HTTP runs to completion even if the client goes away.
12. **Optional second lock.** On a machine with Tailscale, `allow_logins` also requires the
    caller's address to belong to a listed login, by asking the machine's own Tailscale
    daemon. It is checked before sign-in, so the sign-in page itself is unreachable to
    anyone else. Behind a proxy the address is the last `X-Forwarded-For` entry, believed
    only because of rule 6. A tagged device is not a person and is refused.

## Transcript

13. What the owner was shown, on any channel, is recorded in a transcript: their messages,
    replies with the daemon's notices, and what the daemon said unprompted. It is separate
    from the model's history (RFC 0006) and is never sent to the model.

## Not built

Streaming replies, and the signed device API of RFC 0007.
