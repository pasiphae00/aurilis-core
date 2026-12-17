# RFC 0001: Architecture and the turn pipeline

Status: accepted

## What Aurilis is

Aurilis is an engine for a personal agent: a daemon that works for one person. It holds one
long conversation with its owner, is given access to the owner's accounts and information,
acts for them through tools, and asks before it does anything that reaches the outside
world.

It is an engine, not an application. What the agent can do, and where the owner talks to
it, are meant to be built by other people:

- **Tools** come from modules compiled into the daemon (RFC 0005) and from extensions, which
  are separate programs in any language (RFC 0011).
- **Surfaces** are clients of one API (RFC 0007). The command line, the Mac app and the web
  pages are all built on it; none reaches into the daemon.

What the engine keeps for itself is what makes acting for someone safe: the turn pipeline,
the treatment of untrusted text and private data, approvals, and the guards. Nothing built
on top can switch those off.

The assistant's name is configuration. "Aurilis" is the product.

## Programs

| Program | Language | Role |
|---|---|---|
| `aurilisd` | Go | The daemon: engine, store, scheduler, control socket |
| `aurilis` | Go | The owner's command-line client |
| `aurilis-web` | Go | The web pages, as a client (RFC 0008) |
| `apps/dash` | Swift | macOS menu-bar client |

1. The engine and every command-line program MUST be Go. Native apps are Swift. Other
   surfaces (web) are free to choose.
2. Clients MUST hold no state the daemon needs. Killing any client loses nothing.
3. The repository MUST NOT name a host, a person, or a deployment. Those are configuration.

## Layout

`cmd/` holds one small `main` per program. Everything else is under `internal/`, one package
per responsibility, and dependencies point one way:

    textsafe, store, llm, secret    leaves: no Aurilis imports beyond each other
    approval, tool, usage, route, session, guard, channel, sched, extension
    agent                           the turn pipeline
    module/*                        features: tools, tables, jobs
    control                         the socket protocol, server and client
    web                             the web pages, built on control alone
    daemon                          wiring; the only package that knows every other
    cli, webcmd                     the aurilis and aurilis-web commands

4. Only `internal/llm/anthropic` MAY import a model provider's SDK. Everything else sees
   `llm.Client`. `internal/llm/offline` is a stand-in that calls nothing, for development
   (`aurilisd offline`); with it the guards and the provider's web tools are off, and
   `aurilis status` says so.
5. Only `internal/daemon` MAY import modules by name.
6. A tool that isn't a module is an extension. The daemon MUST NOT trust an extension to
   describe itself (RFC 0011).

## The turn pipeline

A turn starts with an owner message, an event, or a scheduled task, and ends with a reply.
In order:

1. **Inbound.** Invisible characters are removed and counted (RFC 0003).
2. **Approval reply.** If the text answers an open approval, code handles it and the model
   is not called for the decision (RFC 0004).
3. **Policy screen.** Owner text that trips a keyword screen gets a policy check before the
   model sees it (RFC 0003).
4. **Loop.** The model is called with the conversation and the tools. Each tool call is run,
   stored for approval, or refused, by code. Tools in one step run in order, not in parallel.
   The loop ends when the model stops calling tools or after a fixed number of steps.
5. **Fact check.** The draft reply is reviewed; at most one extra pass asks the model to
   verify or label what it stated from memory (RFC 0003).
6. **Reply.** The reply and any notices the daemon added (approval requests, guard notes)
   go to the channel the turn came from.

Requirements:

7. One turn runs at a time. A second input waits.
8. Every rule that matters for safety MUST be enforced in code. The system prompt explains
   the rules so the model can work with them; it enforces none of them.
9. The stored conversation is append-only (RFC 0006). Nothing a turn did is rewritten later.
   A turn that fails part-way is marked as failed in the conversation, so its message
   isn't answered or acted on by a later turn.
10. The system prompt MUST NOT contain anything that changes between turns (time, state): it
   is the cached prefix. The time rides on each owner message.
11. A failure in a guard, a job or a tool MUST NOT take the daemon down, and MUST be visible
    to the owner (`aurilis status`, `aurilis checks`, or the reply itself).
