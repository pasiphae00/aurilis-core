# RFC 0015: Standing instructions

Status: accepted

Built: polling; instructions that match a sender, optionally put one question to a small
model, and then make one call or tell the owner; rehearsal; pausing and resuming
(`internal/module/standing`). "Not built" lists the rest.

"From now on, put promotional mail from this shop in the trash." The owner says it once
and expects it to keep happening, without being asked each time and without being there.
That is what a personal agent is for, and nothing in the engine does it today: every
action waits for an approval (RFC 0004), and nothing but the owner or a module's timer can
start work (RFC 0011, "Not built").

It is also the most dangerous thing the engine will do. A standing instruction acts on a
stranger's text, later, with nobody watching. Everything below exists to make that safe
enough to be worth having.

## What one is

A standing instruction is a record the owner approved, with three parts:

- **When**: something an extension reports. New mail is the first.
- **Which**: conditions on what was reported. Some are checked by code (the sender's
  address or domain, a header). At most one is a question for a model ("is this
  promotional?"), answered yes or no.
- **Then**: one tool call with its input fixed when the instruction was made, except
  for the one field that names what was reported (the message's id).

1. An instruction is made only in a turn the owner started, from what the owner typed.
   Text from mail, a web page, an event or a task can't make, change or remove one
   (as RFC 0002, rule 4).
2. Making or changing one always asks for approval, whatever the session holds. The
   request is built by code (RFC 0004, rule 4) and reads as a sentence: when, which,
   then. The owner approves the instruction, and by that every action it will take.
3. Instructions are listed, paused and deleted from any surface, without the model.

## What it may do

4. The action MUST be one the owner's configuration marks as safe to repeat unattended:
   `standing` on the tool, naming the input field that takes the item. An extension
   can't say this of itself (RFC 0011).
5. A tool that reaches other people (sends, replies, forwards, pays, publishes) MUST NOT
   be given `standing`. The daemon can't tell what an extension's tool does, so this
   rests on the owner's configuration: the shipped example gives it to `move` alone and
   says why. An instruction that wants to reply to someone ends in an ordinary approval
   instead.
6. A tool marked `standing` SHOULD be one whose effect can be undone. The shipped mail
   extension has no way to remove a message for good, so no instruction can. What
   "delete" does is the owner's setting in the extension, not a choice the instruction
   or a model makes: the archive by default, the provider's trash if the owner chose it.
6a. The policy check (RFC 0003) judges an instruction once, when it is made, as it does
    any action. It doesn't judge each call the instruction later makes: the input of
    those calls was fixed and approved then.
7. An instruction never calls the conversation's model with the conversation's tools.
   There is no turn. Code matches, at most one small-tier model call answers the
   question (RFC 0013), and code makes the one fixed call.

## The question a model answers

The model that answers "is this promotional?" reads a stranger's message. It will
sometimes be wrong, and sometimes be lied to.

8. It is given the one item (who it is from, its subject and how it opens), wrapped as
   untrusted (RFC 0003), and the owner's question. It has no tools. Its reply is yes or
   no, parsed strictly; anything else is "no" and is recorded as such. A model that
   can't be reached is not a "no": the item is asked about again at the next poll.
9. So the most a hostile message can do is get the wrong answer about itself: be kept
   when it should have gone, or go when it should have been kept. It can't change the
   action, name another message, or reach the conversation. This is why rule 6 matters:
   the worst case has to be one the owner can put right.
10. Conditions checked by code are checked first, and the model is asked only about
    items that passed them. A sender is matched on the address the mail came from, not
    on the name shown beside it: the whole address, a domain and its subdomains, or the
    start of an address at one domain. The last is for a sender whose mail comes through
    a relay that gives it a different address each time.

## Hearing about things

11. An extension reports events by being asked: the configuration names one of its tools
    as the thing to poll and how often. The daemon calls it with a cursor it keeps, and
    the extension answers with what is new since then and the next cursor. An extension
    still can't call the daemon.
12. What a poll returns is untrusted, and private if the tool is. It doesn't enter the
    conversation by being polled.
13. A poll that fails is a failed job: visible in `aurilis status`, retried next time,
    and never a reason to act (RFC 0001, rule 11).
14. On first use the cursor starts at now. An instruction acts on what arrives after it
    was approved, never on the backlog. Clearing a backlog is an ordinary request with
    an ordinary approval.

## Rehearsal

19. An instruction whose "which" asks a model starts as a rehearsal: it records what it
    would have done, and what it would have left alone, and does nothing. The owner
    looks at the record and switches it on, which is an approval like the first; or it
    acts from the start if they said so, and the approval they are shown says which. A
    model's judgement is the part most likely to be wrong, and this is the cheap way to
    find out before mail has moved.
20. An instruction with conditions checked only by code acts from the start.
22. A rehearsal doesn't end by itself. After its first few judgements the owner is told,
    in counts, that there is a record to look at. Acting unattended starts with the
    owner saying so, never with a timer.

## Telling instead of acting

21. An instruction's "then" MAY be to tell the owner, at an alert level, instead of a
    tool call: "tell me at once when mail from this person arrives". It reaches nobody
    but the owner, so it needs no `standing` tool, and it never rehearses. What the
    owner is shown is the sender and subject on one line. It goes to the owner's screen
    and not into the conversation (rule 12).

## What the owner sees

15. Every action an instruction takes is recorded: which instruction, which item, what
    was done, and how to undo it. `aurilis` lists them, and so does the daily brief.
16. An instruction that came up more than a set number of times in an hour (acting,
    telling, or asking its question) pauses itself and tells the owner. A rule that suddenly matches everything is a mistake or an
    attack, and either way it should stop.
17. An instruction whose tool or extension is gone, or whose `standing` mark was
    removed, is paused and shown as such. It is never quietly dropped and never runs on
    something else.
18. The conversation's model is told, in the opening context, which instructions exist,
    so it can answer "what did you do with that mail?" from the record of rule 15.

## Not built

1. Alert levels for telling (rule 21): every notice is shown the same way today.
2. An instruction with no sender: every instruction names an address or a domain, so
   the question is only ever asked about that sender's mail. "Any promotional mail,
   whoever it is from" asks a model about every message and wants a spending limit
   first.
3. Other conditions checked by code: a header, the subject.
4. Pausing and resuming from a surface without the model (rule 3). A surface lists and
   stops instructions; pausing, resuming and switching a rehearsal on are asked of the
   assistant, and the last two are approved.
5. The brief (rule 15); the record itself is kept and shown.

## Open

- Scheduled tasks ("every morning, check this") are the same "when" with a clock. They
  run a model with tools, which rule 7 forbids here, so they stay their own design.

Settled: a rehearsal lasts until the owner ends it (rule 22).
