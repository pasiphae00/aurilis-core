# RFC 0001: Architecture and the turn pipeline

Status: accepted

## What Aurilis is

Aurilis is a set of programs for software engineers. The first is a personal assistant: a
daemon on the owner's own machine that holds one long conversation with one person, acts
through tools, and asks before it does anything that reaches the outside world. Later
programs share its kernel; none of them is assumed here.

The assistant's name is configuration. "Aurilis" is the product.

## Programs

| Program | Language | Role |
|---|---|---|
| `aurilisd` | Go | The daemon: engine, store, scheduler, control socket |
| `aurilis` | Go | The owner's command-line client |
| `apps/dash` | Swift | macOS menu-bar client |

1. The engine and every command-line program MUST be Go. Native apps are Swift. Other
   surfaces (web) are free to choose.
2. Clients MUST hold no state the daemon needs. Killing any client loses nothing.
3. The repository MUST NOT name a host, a person, or a deployment. Those are configuration.

## Layout

`cmd/` holds one small `main` per program. Everything else is under `internal/`, one package
per responsibility, and dependencies point one way:

    textsafe, store, llm            leaves: no Aurilis imports beyond each other
    approval, tool, usage, route, session, guard, channel, sched
    agent                           the turn pipeline
    module/*                        features: tools, tables, jobs
    control                         the socket protocol, server and client
    web                             the HTTP surface: /chat, /ops, /library
    daemon                          wiring; the only package that knows every other
    cli                             the aurilis command

4. Only `internal/llm/anthropic` MAY import a model provider's SDK. Everything else sees
   `llm.Client`.
5. Only `internal/daemon` MAY import modules by name.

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

6. One turn runs at a time. A second input waits.
7. Every rule that matters for safety MUST be enforced in code. The system prompt explains
   the rules so the model can work with them; it enforces none of them.
8. The stored conversation is append-only (RFC 0006). Nothing a turn did is rewritten later.
9. The system prompt MUST NOT contain anything that changes between turns (time, state): it
   is the cached prefix. The time rides on each owner message.
10. A failure in a guard, a job or a tool MUST NOT take the daemon down, and MUST be visible
    to the owner (`aurilis status`, `aurilis checks`, or the reply itself).
