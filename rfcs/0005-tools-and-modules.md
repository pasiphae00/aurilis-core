# RFC 0005: Tools and modules

Status: accepted

## Tools

A tool is a name, a description, an input type and a function. What the agent must know
about it is declared as data:

| Flag | Meaning |
|---|---|
| `Private` | Output may hold the owner's private data (RFC 0003) |
| `Untrusted` | Output may hold a stranger's words; wrap it |
| `OwnerOnly` | Only a turn the owner started may call it |
| `Acts` | Reaches a third party or the outside world; the policy guard judges each call |
| `Approval` | `Never`, `Always`, `WhenPrivate` or `WhenOutside` (RFC 0003, 0004) |
| `Evidence` | `Lookup`, `State` or `Live`: what a call proves, for the fact guard |

1. The JSON schema is generated from the Go input type. Input is decoded strictly: unknown
   fields are an error, and a type MAY add a `Validate` method.
2. A tool that `Acts` MUST have `Approval` other than `Never`; one that doesn't is refused
   when it is built.
3. Every tool has `Summarize`, which validates the input and renders it for the owner
   without calling the model. A tool MAY supply its own; the default prints the input.
4. Tool errors go back to the model as error results. They MUST NOT contain secrets.
5. Tool results over the size limit are cut, and the model is told.
6. Tools offered to the model are sorted by name, so the cached prefix is stable.

## Modules

A module is one feature: its tools, its tables (own migration set), its periodic jobs,
optionally a paragraph of opening context for a fresh conversation, and optionally the
records it keeps, offered to every surface by kind (RFC 0007).

7. A module MUST NOT read another module's tables.
8. A module that is off contributes nothing. The model is never offered a tool that can't
   work.
9. Jobs are plain code on a timer. A job MUST NOT call the conversation's model, or any
   model with tools, to decide whether to act; it MAY hand the agent an event. The one
   exception is the question of a standing instruction the owner approved: a model with
   no tools answers yes or no about one item, under the rules of RFC 0015.
10. A job that fails or panics is logged, shown in `aurilis status`, and runs again on its
    next tick.

Shipped: `notes` (long-term memory), `reminders`, `modes`, `standing` (RFC 0015), `tasks`
(RFC 0016).

A module is compiled in, so it is trusted to declare its own flags. A tool from anywhere
else is an extension, and isn't (RFC 0011).
