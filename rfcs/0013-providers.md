# RFC 0013: Providers and choosing a model

Status: draft

Built: the three tiers as configuration (`[tiers]`), used by one caller, the question of
a standing instruction (RFC 0015). Nothing else here is built. RFC 0002 describes the
code as it is; when this is accepted, the parts of RFC 0002 it changes are changed in the
same commits.

Today every model call goes to one provider. Its outage, its rate limit or its spending
limit is the assistant's silence, and its prices are the only prices. The owner should be
able to choose what the assistant runs on, and the daemon should be able to use a cheap
model for cheap work without being told each time.

What MUST NOT change: nothing that keeps acting for someone safe depends on which model
is answering (RFC 0001, rule 8). Wrapping, the private and outside marks, approvals and
the guards are code. A different model is a different author of drafts and tool calls,
and no more than that.

## Providers

A provider is a place model calls are sent, named in configuration:

    [providers.main]
    kind = "anthropic"

    [providers.router]
    kind = "openai"                       # the chat-completions protocol many services speak
    base_url = "https://router.example/v1"
    secret = "router_key"                 # a saved credential (RFC 0012)
    private_data = false

1. There are two kinds. `anthropic` is the existing client. `openai` is one client for
   the chat-completions protocol, which a routing service, most vendors and a model
   server on the owner's own machine all speak. A third kind is added only when a
   provider can't be reached through either.
2. The `openai` kind MUST be written against `net/http`, with no SDK. One provider's SDK
   behind one package remains the rule (RFC 0001, rule 4).
3. A model is named `provider/model` wherever configuration names one. A bare name means
   the first provider, so existing configuration keeps its meaning.
4. A provider's key is a saved credential or the daemon's environment. It is never
   handed to an extension, whichever provider it is for (RFC 0012).
5. Every implementation of `llm.Client` MUST pass one shared set of tests, run against a
   stand-in server: a tool call and its result, a cut-off reply, each error of RFC 0002
   rule 9, and usage reported. Tests never use the network.

## What a provider can't do

The engine uses things only some providers offer: web search and fetch run by the
provider, an advisor model, fast output, re-serving a declined request, replies as JSON
matching a schema, and caching of the conversation's prefix.

6. Each kind declares what it can do. Configuration that asks a provider for something
   it can't do (a mode with `speed = "fast"`, an advisor) is an error from
   `aurilisd check`. It MUST NOT be dropped silently.
7. Hosted web tools are offered only on a provider that has them, and only if the owner
   switches them on. The assistant's own search and fetch (RFC 0014) are what the fact
   guard counts on, and they work on every provider.
8. A guard needs a reply as JSON. A provider that can't promise a schema is asked in the
   prompt and the reply is parsed strictly; a reply that doesn't parse is "can't answer"
   (RFC 0003, rules 9 and 15), never a guess.
9. Where a provider reports no cache figures, usage records none. Code MUST NOT estimate
   them.

## One conversation, more than one provider

A stored conversation holds blocks in the provider's own encoding, replayed byte for byte
(RFC 0002, rule 8). They mean nothing to another provider.

10. A session belongs to the provider that started it. A turn that has to run on another
    provider starts a new session from the recap (RFC 0006, rule 8), carrying the private
    and outside marks as any recap does.
11. Switching mode between two models of one provider keeps the session, as now.

## Who sees the owner's data

Every provider is one more party that reads what is sent to it.

12. A provider with `private_data = false` MUST NOT be sent a session carrying the
    private mark, a recap of one, or a job whose input is the owner's mail, calendar or
    records. The router enforces this; a role that would break it is a configuration
    error where it can be known in advance and a refused call where it can't.
13. The default is `true` for the first provider and `false` for every other, so adding
    a provider never widens where private data goes until the owner says so.
14. A reply written by anything other than the mode's own model says which model wrote
    it, in the daemon's words, not the model's.

## Whether a model can be trusted with outside text

Wrapping tells a model that a stranger's text is data. How well a given model keeps to
that is a measurement, not a property of the wrapper (RFC 0003).

15. The fixed set of hostile messages (backlog, "Hostile-text tests against a live
    model") is run per configured model by `aurilis`, on request, and the result is
    stored with the date. `aurilis status` shows it, and says "not measured" for a model
    that has none.
16. The daemon does not refuse to run an unmeasured model: the owner chose it. It does
    not hide that either.

## Roles and tiers

Model ids stay out of code (RFC 0002, rule 7). To let code ask for "a cheap model", there
are three tiers, which the owner maps to models once:

    [tiers]
    small = "main/claude-haiku-5-5"
    standard = "main/claude-opus-5-5"
    large = "main/claude-fable-5-2"

17. A call that isn't the owner's conversation names a role by its `Purpose`
    (`guard.policy`, `task`, `mail.triage`, `recap`), and a role has a tier. A module or
    an extension declares the tier its job wants; the owner's configuration MAY override
    any role with a tier or a model.
18. The owner's conversation runs on the mode, as now. A mode names a model or a tier.
19. An extension asks for a tier, never a model, and never gets a provider's key: the
    daemon makes the call for it. It can't ask for more than the tier the owner's
    configuration allows it.
20. A tier left empty is the default mode's model. The shipped defaults name a small
    model for the small tier, the one the guards use, so cheap work is cheap without
    any configuration. Guards keep their own settings for now.

## When a provider fails

21. A mode or a role MAY list `fallback` models, tried in order when a call ends in
    `ErrUnavailable`, `ErrRateLimited` or `ErrAuth` after the client's own retries.
    Rule 12 applies to each: a fallback that may not see private data is skipped for a
    private session, and the owner is told the turn failed and why.
22. A fallback changes nothing about what is allowed. The same tools are offered and the
    same approvals asked, because none of that rested on the model.
23. While a fallback is in use the daemon tries the first choice again at intervals, and
    tells the owner once when it is back.

## Choosing on its own

Choosing by role and tier is static: the same job always gets the same model. Beyond that
the daemon could choose by what a job turned out to need.

24. Whatever chooses, it chooses only among models the owner configured, only at the
    start of a turn (RFC 0002, rule 3), and never from anything a model or a stranger's
    text said (RFC 0002, rule 4). It is code reading the daemon's own records.
25. Every choice is recorded with its reason and shown by `aurilis usage`.
26. A choice MUST NOT raise a job above the tier its role allows. Moving up costs the
    owner money, so the owner does it, or sets a ceiling that permits it.

The first step that fits these rules: a small-tier job whose reply fails its own check
(a guard that can't parse, a triage with low confidence) is run once more one tier up,
within the ceiling, and counted. The counts tell the owner which roles are set too low.

## Cost

27. Usage is recorded in tokens per model, as now. Cost is tokens times a price, and
    prices are configuration with shipped defaults for the shipped default models. Where
    a provider reports the cost of a call, that figure is recorded instead.
28. A model with no known price shows its tokens and "price not set", never zero.

## Not built

All but `[tiers]`. The order that keeps each step useful on its own:

1. Providers in configuration, `provider/model` names, and the capability check, with
   only the `anthropic` kind. No behaviour changes.
2. The shared tests, then the `openai` kind against them.
3. Rules 10 to 14: sessions that belong to a provider, and `private_data`.
4. Tiers and roles, replacing the guards' own `model` keys.
5. Fallbacks.
6. The measurement of rule 15, prices, and the step up of "Choosing on its own".

## Who picks

Choosing a model is a core feature and there is more than one good answer to who does
it, so the answer is a setting and not a design:

- **The owner picks.** A tier or a role names a model. This is the default.
- **A router picks.** A provider may itself be a routing service; its "model" is then a
  name such as `router/auto` and the service chooses behind it. To the daemon it is one
  more model. Usage records the model the service reports it used.
- **The daemon picks**, under rules 24 to 26.

29. Nothing outside `route` and configuration MAY know which of these is in force. A
    caller names a role and gets a reply; adding a fourth way to pick MUST NOT touch a
    caller.
30. Adding a model of an existing kind is configuration alone, with no release.

## Open

- Whether an advisor should become an engine tool (ask a larger tier mid-turn) so it
  works on any provider, instead of a feature of one.

Settled: three tiers. The assistant's look at the world is its own, on every provider
(RFC 0014).
