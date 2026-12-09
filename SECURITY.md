# Security

Aurilis reads text written by strangers and can act for its owner, so a flaw in it can
matter a great deal. Reports are welcome.

## Reporting a problem

Please report it privately, not in a public issue: use **Report a vulnerability** under the
Security tab of this repository. Say what you did, what happened, and what you expected.
A way to reproduce it against `make dev` (see `docs/development.md`) is the most useful
thing you can send.

Please give us a reasonable time to fix it before you publish.

## What counts

Anything that breaks a rule the design promises, in particular:

- an action that reaches the outside world running without the owner's approval, or running
  something other than what the owner was shown (RFC 0004);
- text from outside being read by the model as the owner's or the daemon's own (RFC 0003);
- a credential reaching the model, the database, a log or a reply (RFC 0012);
- someone other than the owner being served by the control socket or the web surface
  (RFC 0007, 0008, 0009);
- one hosted instance reaching another's state (RFC 0010).

## What is known

The design states its own limits, and these are not news: an extension runs as the
daemon's user and isn't confined from it (RFC 0011); credentials are not encrypted on disk
(RFC 0012); a language model can be misled by text it reads, and the measures against that
reduce the risk without removing it. Ways to make any of these better are welcome as
ordinary issues.
