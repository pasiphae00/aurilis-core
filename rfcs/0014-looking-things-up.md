# RFC 0014: Looking things up

Status: draft

Nothing here is built. Today the assistant's only look at the world is the model
provider's hosted search and fetch (RFC 0002): the daemon can't see what was asked, can't
limit where a fetch goes, and has no look at all on a provider without them (RFC 0013).

A model's memory of the world is old on the day it ships. An assistant that recommends a
shop that closed months ago has failed in the way that matters most to the person relying
on it. The fact guard exists for this (RFC 0003, rules 11 to 15); it needs lookups that
belong to the daemon to stand on.

## The tools

The engine offers three tools of its own, as a module (RFC 0005), on every provider:

- **search**: a query to a search service, returning titles, addresses and extracts.
- **fetch**: one page, by the daemon's own HTTP request, as text.
- **render**: one page loaded in a headless browser, for pages that are empty without
  scripts. Slower and riskier than fetch, so it is used only when fetch came back empty.

1. All three read and never act. Their results are private to nobody but come from
   strangers: they are `Untrusted`, they set the outside mark (RFC 0003, rule 18), and
   they are `Live` evidence for the fact guard.
2. Every result carries when it was fetched and the address it came from. The model is
   told to give the address with the claim. A result is evidence only for the turn it
   was fetched in.
3. Search MUST work with no account beyond the model's. Where the model provider has a
   hosted search, that is the default and the owner sets up nothing. A search service of
   the owner's choosing is one block of configuration: a kind, and a saved credential
   (RFC 0012) or an address. The kinds planned are one commercial search API and one
   self-hosted search the owner runs; another is added without touching a caller. With
   no search at all, `aurilis status` says so.
4. The provider's hosted fetch is switched off once the daemon's own is built: rule 7
   can't be enforced on it. Its hosted search stays as the default of rule 3; what it
   returns is `Live` evidence only as far as the provider hands the results back.
5. A new owner MUST NOT need more than the model's key for the assistant to look things
   up. Everything else here is an improvement they can add, never a step they must take.

## Fetching safely

A fetch is a request the daemon makes on a stranger's say-so. Two things can go wrong: it
can be aimed at something inside the owner's network, and it can carry what the
conversation knows to someone else's server.

6. Fetch and render MUST refuse any address that isn't public: loopback, private,
   link-local and the like, checked on the address actually connected to, and again on
   every redirect. Only `http` and `https`. No cookies, no credentials, no headers from
   the conversation. A size limit and a time limit.
7. Fetch and render MUST open only an address that already appears, character for
   character, in what the owner typed, in a search result, or in a page fetched earlier
   in the session. An address the model composed is refused. Text can then leave only
   through an address someone else wrote before the model read anything.
8. A search query is written by the model, so it is a way out too, a narrow one. In a
   session carrying the private mark, each query is recorded for the report of what left
   the machine (backlog), and the owner MAY set such sessions to ask before searching.
9. This settles "reading, then fetching" (RFC 0003, "Not built") for the daemon's own
   tools. It stays open for a provider's hosted tools, which is why rule 4 turns them
   off.

## The browser

10. The browser MUST NOT run in the daemon's process or as the daemon's user with the
    daemon's files in reach. It is a separate program with no credentials, a fresh
    profile for each page, and no way to reach the control socket or the store.
11. It is optional. Without it, render is not offered.
12. It reads pages. Filling in forms, signing in and clicking through a purchase are
    acting for the owner, need approvals and credentials (RFC 0012, "Using a credential
    without holding it"), and are not this RFC.

## The fact guard, with lookups it can see

13. A reply that states a changing fact (a place and whether it is open, hours, a price,
    who holds a post) passes only if a `Live` result from this turn supports it. The
    guard is given the results, not only the fact that a tool ran, so "it searched for
    something" is no longer enough.
14. Before the assistant recommends a place, the lookup is made by rule, in code, for
    each place named (RFC 0003, rule 13). A place that can't be confirmed is left out or
    labelled unverified; it is never stated plainly.
15. A specific source beats a search: an extension for places, transport or prices can
    be marked `Live` by the owner's configuration (RFC 0011, "Not built: Evidence"), and
    its results count the same way.
16. When a lookup fails, the reply says it couldn't check. A failed lookup is never
    answered from memory without the label.

## Not built

All of it. In order:

1. Fetch, with rules 6 and 7, and its tests against a stand-in server: redirects into
   private addresses, a composed address, an oversized page.
2. Search, with one shipped kind.
3. Rule 13: the guard reading the results.
4. `Live` for an extension's tool.
5. Render, in its own process.

## Open

- Whether fetch should read through a text-extraction step in the daemon or hand the
  model the page's own text. Each new format is a new place to hide text from the person
  and show it to the model (RFC 0003, "Not built").
- Whether pages fetched are kept, so the owner can see later what a claim rested on.
