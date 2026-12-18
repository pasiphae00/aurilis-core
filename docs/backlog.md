# Backlog

Planned work, not designed work: each item becomes an RFC, an extension (RFC 0011) or a
module (RFC 0005) when it is picked up.

Aurilis is the engine for a personal agent (RFC 0001). The order below is the order that
makes it one: first what lets other people build on it, then what lets it act for its
owner, then the surfaces.

## Not yet verified

- **A live model call** has been made from this tree: a reply, a tool call, an approved
  batch, the provider's web search, both guards and a reminder. Not yet seen live: a
  guard refusing or sending a reply back, a session rolling over, a non-default mode.
- **The mail extension** has searched, read and sent on a real mailbox, through Proton
  Mail Bridge. Not yet run against a provider's own IMAP and SMTP servers.
- **The Mac app** builds and its client is checked against a live daemon; the panel itself
  has not been looked at on screen, including its reading of the shared conversation and
  its system notifications.
- **Scheduled tasks and alerts** are tested against a scripted model only. Not yet seen
  live: a task writing a useful report, a model replying NOTHING when it should, quiet
  hours holding a message overnight, an urgent message repeating on a real surface.
- **Standing instructions** have run on a real mailbox with a live model, in rehearsal: a
  promotion marked, an order left alone. Not yet seen live: one switched on and moving
  mail, a relayed address, a pause after too many in an hour.
- **The web pages** have been signed in to and talked to in a browser. Not yet seen
  there: approving a batch item by item, a record's actions, the page updating from a
  change made on another surface, a browser with scripting off.

## The engine's boundary

- **Signing in with a provider.** Credentials the owner types are kept (RFC 0012). What
  isn't built is OAuth: the daemon running the consent flow and handing extensions
  short-lived tokens, so "connect my Google account" is a link to open, not an app
  password to make. Also the system keystores, and saving a credential from the web
  surface. See RFC 0012, "Not built".
- **The owner's profile.** The personal information the agent works from (who they are,
  addresses, preferences), as something structured the owner can see and correct, beside
  free-form notes.
- **Finish moving the web surface out.** The pages are built on the client API alone
  (RFC 0007) and run as `aurilis-web`, a program of their own; a test proves it against a
  real daemon. What is left is deployment: a service unit for `aurilis-web`, the installer
  running it and making the first sign-in link with it, then deleting `[http]`,
  `aurilis web link` and the Tailscale check from the daemon. Not done here because the
  installer's test runs only on Linux.
- **Who a client is.** Approval codes are shown or hidden for the whole control socket. A
  client should be able to be the one device that sees them (RFC 0007, "Not built"). Until
  then `aurilis-web` is shown codes only if every socket client is.
- **Records from extensions.** A module can offer what it keeps to every surface; an
  extension can't yet.
- **Extensions, further** (RFC 0011, "Not built"): evidence that counts as a live lookup,
  jobs and events from an extension, the protocol over HTTP.

## Acting for the owner

Each of these is an extension unless it turns out to need the engine's tables.

- Mail is built (`extensions/mail`: search, read, send with approval, over IMAP and SMTP)
  and tested against stand-ins for the servers and on one real mailbox. Still to do:
  drafts, attachments, folders other than by name, marking as read, and a copy in Sent
  for providers that don't keep one.
- **Standing instructions** (RFC 0015). "From now on, delete this shop's mail": said
  once, approved once, then done by code as mail arrives, with a record. Built: a sender
  match, one question a small model answers ("is this promotional?") with its rehearsal,
  telling the owner instead of acting, pausing and resuming. Still to do (RFC 0015, "Not
  built"): an instruction with no sender, conditions on a header or the subject, and
  alert levels. Mail is asked for what is new every 30 seconds whether or not any
  instruction is active; it should be asked only when one is.
- **Mail, further.** Triage: each new message sorted by a small model (RFC 0013), the
  important ones raised as an alert, the rest kept for the brief. Follow-ups: a list of
  replies the owner owes and replies they are waiting for, rebuilt from the inbox and the
  sent mail, where an item closes by itself when the thread moves on. Cleanup by archiving
  or deleting, with an undo for the batch; nothing is removed for good.
- **Calendar.** Read and write. An invitation that arrives by mail is shown with its
  conflicts and can be copied to the calendar without attendees, so nothing goes back to
  the organiser.
- **Scheduled tasks and alerts** (RFC 0016) are built: a task at a time of day or on an
  interval, for good or until an end it stops at by itself, approved once, each run a turn of its own that says nothing when there is
  nothing to say; three alert levels, quiet hours, and urgent messages that repeat until
  acknowledged. Still to do (RFC 0016, "Not built"): a task woken by something arriving,
  a cheaper first look before a full turn, a cost estimate in the approval, running only
  within set hours.
- **The daily brief.** Works today as a task the owner words themselves. What it should
  be is the answer to "what needs me today" built by code and only worded by the model:
  open approvals, mail that needs an action, follow-ups, the day's calendar, reminders,
  what was kept at info, and what yesterday cost.
- **The owner's phone.** The web pages as an installable app with push notifications,
  where an approval is a tap signed by the device's key instead of a code typed into a
  chat. It needs a client to have an identity (RFC 0007, "Not built"). A messaging
  channel (Signal, iMessage) is then an optional adapter that feeds `agent.Receive` and
  reads the outbox, with `show_codes` per channel.
- **Native apps on other devices** (RFC 0017, draft). The Mac app talks to a daemon on its
  own machine. Apps that run anywhere else need pairing, a key per device and permissions
  per device. Like the phone, this needs a client to have an identity. First to try: a
  rabbit r1, a dedicated device with a push-to-talk button, reaching a server over Causeway.
- **Voice.** A spoken message transcribed on the owner's machine. A transcript the
  recogniser was unsure of is marked, shown as such, and never acted on; it does not
  count as something the owner typed.
- **Documents.** Writing longer than a note: kept in the store with every version, shown
  and edited through the surfaces, exported to files by an extension. A reply too long
  for a chat becomes one, with a two-line summary in the conversation.

## Engine

- **Reading, then fetching.** The largest open hole in the handling of outside text
  (RFC 0003, "Not built"): after the conversation has read private data and a stranger's
  text, the provider's web fetch is still offered, and a fetch can carry what was read to
  someone else's server. Decide between withholding fetch in such a conversation, asking
  the owner for each address, and allowing only addresses the owner typed.
- **Two versions of one message.** Mail with a plain part and an HTML part that differ:
  read both and say when they disagree.
- **Hostile-text tests against a live model.** The tests prove the wrapper can't be closed
  and the marks are set. Whether a model obeys text inside a wrapper is a measurement: a
  fixed set of attack messages run against the configured model, with the rate reported.

- **Its own look at the world** (RFC 0014, draft). Search, fetch and a rendered page,
  run by the daemon instead of by the model provider, so that a fact that changes is
  checked the same way on any model, and so that "reading, then fetching" above is
  decided in the daemon's own code. High priority: an assistant that recommends a shop
  that closed months ago is worse than one that says it doesn't know.
- **More than one model provider** (RFC 0013, draft). Everything runs on one provider
  today, so its outage, rate limit or spending limit is the assistant's silence.
- **The state of things, said fresh.** The model trusts what the conversation said an
  hour ago over what is true now. The time already rides on each owner message
  (RFC 0001); a short block built by code should ride with it: open approvals, what is
  due next, what was replaced or cancelled. Nothing about state then depends on the
  transcript.
- **Where a fact came from.** A value taken out of outside text (a booking, a credit, an
  amount) is unverified until the owner confirms it, is shown as unverified, and is never
  the basis of an action. Each kind has a check in code for its shape, so a flight number
  can't be filed as a voucher code. This is the structured side of the owner's profile
  and of records from extensions, above.
- **Things that depend on other things.** A reminder or a calendar entry made for a
  booking should name it, so that when the booking is replaced or cancelled, code cancels
  or moves what hung from it and says so, instead of a reminder firing for a trip that
  isn't happening.
- **Asked for directly.** An approval rule beside `when_outside`: a tool runs without
  asking when the owner's own typed message asked for it and what it does stays with the
  owner (an entry on their own calendar, nobody invited), and asks when the request came
  from mail, an event or a task.
- **What follows an approval.** When approving one action makes another obvious (book the
  new one, cancel the old), the second belongs in the same batch, shown to the owner and
  run by code when the first succeeds. It should not depend on the model remembering.
- **A spending limit.** Usage shown as cost, a daily alert and a monthly limit. Near the
  limit, background work stops first and the owner's own conversation last, and the owner
  is told which.
- **What left the machine.** The daemon knows the purpose of every model call and which
  tools' results were in it. `aurilis` should be able to say, per day and per provider,
  what kinds of the owner's data were sent, exactly, instead of the assistant guessing.
- **How times are written** is the owner's configuration, applied by code to everything
  the daemon says, so no reply carries a bare or ambiguous time.
- Streaming replies, so a long answer appears as it is written.
- **A reply in parts, the rest of the way.** The transcript carries the reply, the
  daemon's notices and approval requests as separate lines; the answer to `say` is still
  one text (RFC 0007, "Not built"). And a surface that shows approvals as buttons shows
  no line for one that was answered or lapsed: an answered approval should leave a line
  of its own saying what it was and what became of it.
- **The command line's conversation** prints what it is sent and never reads the
  transcript, so it misses what was said on another surface while it was open.
- Direct tests for `guard`, `tool`, `control` and `sched`, which are covered only through
  the packages that use them.

## From the prototype, not planned

Things the earlier system did that are not assumed to belong here. Any of them can be
built on the engine; none shapes it. Travel and money; fleet health; published pages; a
hosting front door (RFC 0010, "Not built").

The assistant changing its own code is not planned in that form. An assistant that
rewrites and restarts the program it runs in races with itself, and its guards are in
that program. If it is wanted, the shape is an extension the assistant drafts: a separate
program, trusted only as far as the owner's configuration says (RFC 0011), which can't
touch the engine.
