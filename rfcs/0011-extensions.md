# RFC 0011: Extensions

Status: accepted

Aurilis is an engine other people build on (RFC 0001). A module (RFC 0005) is compiled into
the daemon, so only this repository can add one. An extension is how anyone else adds
tools: a separate program, in any language, that the owner installs and the daemon runs.

## The protocol

1. An extension speaks the Model Context Protocol over its standard input and output: one
   JSON-RPC message per line. The daemon is the client. It uses `initialize`, `tools/list`
   and `tools/call`, and nothing else.
2. The daemon offers an extension nothing: no model calls, no files, no questions to the
   owner. A request from the extension other than `ping` is refused.
3. The tool list is read once, when the extension starts. It is part of the model's cached
   prefix (RFC 0005), so a later change is ignored until the daemon restarts.
4. A tool is offered to the model as `NAME_tool`, where NAME is the extension's name in the
   configuration. A tool whose name collides with another, or whose input schema isn't an
   object, is left out and the status report says so.

## Trust

The owner decided to install the extension. That is the only thing it is trusted for.

5. An extension MUST NOT be able to say how its own tools are treated. The flags of
   RFC 0005 come from the owner's configuration, per tool.
6. A tool the configuration doesn't mention is treated as strictly as a tool can be: it
   `Acts`, its output is `Private`, and its approval is `Always`.
7. Every extension tool is `Untrusted`, and the owner can't change that: what another
   program returns is always wrapped as data (RFC 0003). That covers its errors and the
   outcome of a call the owner approved.
8. The rule for built-in tools holds here too: a tool that acts can't have approval
   `never`. The configuration is refused.
9. A tool's description is the extension's words in the model's prompt. It is cut to a
   fixed length, neutralised like any untrusted text, and labelled with the extension's
   name. The descriptions and titles inside its input schema are the same and are treated
   the same; nothing in a schema keeps a hidden character, and a schema nested too deeply
   is refused.
10. The approval request for an extension tool is the stored input, one field to a line,
    printed by the daemon. The extension contributes no words to it (RFC 0004).
11. Text written by an extension MUST NOT appear in the log above debug level, or in the
    status report. What the daemon says about an extension is in the daemon's own words.

## The process

12. The extension runs as the daemon's user, with an environment the daemon builds: `PATH`,
    `LANG`, `TZ`, a `HOME` that is a directory of its own under the daemon's home,
    `AURILIS_SECRETS` (the credentials it was granted, RFC 0012), and the variables the
    owner lists in `pass_env`. It gets nothing else of the daemon's, and `pass_env` MUST NOT
    name the model provider's credentials.
13. An extension that can't start, or stops, MUST NOT take the daemon down (RFC 0001). Its
    tools fail with a plain error, `aurilis status` shows it, and it is started again when
    one of its tools is next called, at most once every few seconds.
14. One call runs at a time per extension, with a time limit. A call that runs out of time
    stops the process: the daemon can't tell a slow call from a dead one, and says the
    action may or may not have happened. It is never retried (RFC 0004).

## What this is not

An extension is not sandboxed from the machine: it is a program running as the daemon's
user, inside whatever confinement the service has (RFC 0010). The rules above protect the
conversation and the owner's approval from an extension's *output*. They don't protect the
machine from an extension's *code*. Installing one is trusting its author with that.

## Shipped with Aurilis

`extensions/mail` reads a mailbox over IMAP, archives and deletes messages and puts them
back, and sends over SMTP. It is an extension like any other: it has no access the protocol
doesn't give it, and its `send` and `move` ask every time because the configuration leaves
them strict. It never removes a message for good: "delete" moves it to the archive, or to
the mail provider's trash if the owner chose that, and the model can't choose.

It reaches Proton Mail through Proton Mail Bridge on the same machine (`--proton-bridge`).
Bridge's certificate is one it made for itself, so the extension is given a copy and trusts
only a server that holds it; a local address is not a reason to skip that.

## Not built

- `when_outside` as an approval rule for an extension's tool. An extension that keeps
  things for later (a memory, a task list) can only be `always` or `never` today.
- Evidence. An extension tool that reads is `Lookup`; none can be marked `Live`, so the
  fact guard doesn't count one as a look at the world.
- Jobs and events. An extension can't start a turn; only modules can. It can be asked
  on a timer what is new, for standing instructions (RFC 0015), which involve no turn.
- Remote extensions (the protocol over HTTP).
