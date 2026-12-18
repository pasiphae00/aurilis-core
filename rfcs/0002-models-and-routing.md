# RFC 0002: Models and routing

Status: accepted

## Modes

The owner switches models by switching **mode**. A mode is a named profile in configuration:
model, effort, speed, an optional advisor model, whether server-side fallbacks are on, and
how long the mode lasts before the conversation returns to the default.

1. Modes are data. Adding one MUST NOT need a code change.
2. One mode is the default. A non-default mode with a `lapse` MUST lapse back on its own;
   an expensive mode left on by accident is a bill.
3. The mode is read once, at the start of a turn, and holds for the whole turn.
4. Only a turn the owner started MAY change the mode (`mode_set` is owner-only; so is the
   socket). Text in an email, a web page or a task can't.
5. A switch applies from the owner's next message. The conversation carries over; thinking
   blocks from the earlier model are stripped when the cached prefix changes (RFC 0006).
6. If a fast mode is rate-limited the router falls back to standard speed for ten minutes
   rather than failing the turn.
7. Model ids appear only in configuration and its defaults. Code MUST NOT branch on a model
   id.

7a. The owner's configured modes are added to the built-in ones. One with a built-in's
   name replaces it whole; a built-in mode is taken away with `disabled = true`.

Three modes are built in. `standard`, the default: `claude-opus-5-5`, medium effort.
`smart`: `claude-fable-5-2`, high effort, lapsing after four hours. `fast`:
`claude-opus-5-5` at fast output speed, lapsing after an hour. All have fallbacks on.

Not built: choosing the mode for the owner. Today the owner picks, and a turn nobody is
waiting on asks for a tier (RFC 0013). The engine choosing per turn (a harder question
gets the stronger model, a quick one the quicker) would sit above modes: the owner's
explicit choice MUST still win, and what a mode may cost MUST still be the owner's to cap. Guards default to `claude-haiku-5-5`.

## The provider boundary

`llm.Client` is one method, `Complete(ctx, *Request)`. `Request.Purpose` labels what the
call is for (`owner`, `event`, `task`, `approval`, `guard.policy`, `guard.facts`,
`standing.question`) and is how usage is attributed.

8. Blocks the engine doesn't interpret (thinking, hosted-tool results) are kept as the raw
   JSON the provider returned and replayed byte for byte. The provider checks that history
   wasn't edited; a re-encoded block can fail that check.
9. Provider errors are mapped to `ErrContextTooLong`, `ErrRateLimited`, `ErrAuth` and
   `ErrUnavailable`. The agent rolls the session over on the first and reports the rest.
10. Every call's token usage MUST be recorded, guards included.
11. Requests are non-streaming today. A streaming path is future work and MUST NOT change
    `llm.Client` for callers that don't want it.
