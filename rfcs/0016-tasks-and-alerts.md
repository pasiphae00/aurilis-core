# RFC 0016: Scheduled tasks and alerts

Status: accepted

Built: alert levels, quiet hours, acknowledging (`internal/channel`); tasks on a time of
day or an interval (`internal/module/tasks`); system notifications in the Mac app. "Not
built" lists the rest.

A personal agent does things without being asked each time, and speaks without being
spoken to. Standing instructions (RFC 0015) are the first half of that for what arrives.
This is the other half: work on a clock, and a rule for when the assistant may interrupt.

The two are designed together because one makes the other necessary. A task that checks
something every hour is only bearable if "nothing changed" is silent, "this can wait" is
held until morning, and "this can't" gets through.

## Alerts

Everything the daemon says to the owner unprompted is a message with a level.

1. There are three levels:
   - **info** is kept and never said. The owner reads it when they look, and it is what a
     brief is made from.
   - **notify** is said once. During the owner's quiet hours it waits, and is said when
     they end.
   - **urgent** is said at once, quiet hours or not, and again at a fixed interval until
     the owner acknowledges it or a fixed number of times is reached.
2. A level is set by code, or by something the owner approved with the level in the
   approval's own words (a task, a standing instruction that tells). A model MUST NOT
   choose a level in the moment: text from a stranger would then be able to wake the
   owner.
3. A message the owner timed themselves (a reminder) is said at that time, quiet hours or
   not. An approval request is too: it lapses in half an hour, so holding it is the same
   as refusing it.
4. A message joins the transcript when it is said. One held for quiet hours joins when it
   is released; one that is only kept never does. All three are listed for the owner as
   a kind of record (`alerts`, RFC 0007), with what became of each.
5. An urgent message is acknowledged by the owner, with no model in between: by the
   record's `acknowledge` action from any surface, or by doing anything on a surface (a
   message, an answer to an approval) after it reached one. One that reached no surface
   can't have been seen and is not acknowledged that way.
6. A repeat is the same message sent again, marked with how many times it was shown. It
   is not a new line in the transcript.
7. Quiet hours are the owner's configuration, in their timezone. There are none unless
   the owner sets them.
8. A surface is told a message's level, and decides how to show it: the Mac app posts a
   system notification, and marks an urgent one as time-sensitive.

## Scheduled tasks

A task is a record the owner approved: a name, instructions in plain words, when it runs,
and the level its reports go at.

9. A task is made only in a turn the owner started, and always asks for approval. The
   approval shows the instructions word for word, the schedule, and where its reports go.
   Resuming a paused task asks again. Pausing, deleting and running one now are the
   owner's own acts from a surface and ask for nothing (RFC 0007, rule 9a).
10. Code decides when a task runs. It runs at a time of day in the owner's timezone, on
    every day or on named days of the week, or on an interval of at least 15 minutes.
10a. A task MAY be given an end when it is made: a length of time counted from the
    approval, a number of runs, or both, in which case the first to come ends it. The
    approval says when it stops, or that it runs until the owner stops it. Code ends it:
    after the last run its end allows, or without a run if its end passed while the
    daemon wasn't running. The last report says it was the last. Nobody has to pause a
    task that was asked for "for the next hour", and nothing is set up to stop it.
10b. A task with an end MAY run more often than rule 10 allows, as often as every
    minute, if it can make no more than 60 runs in all.
10c. A task's next run is counted from when this one was due, not from when it
    happened, so a task on an interval keeps its pace.
11. A run is a turn of its own (`agent.Task`), outside the owner's conversation and with
    no memory of it. It counts as holding private data and text from outside, so every
    tool that asks under those marks asks: a task can look, and can't act without the
    owner. It can't make a task or a standing instruction (rule 9), so tasks don't breed.
12. What a run is told is built by code: the task's number and name, that nobody is there
    to answer a question, the instructions, and how its reply is used.
13. A run's reply is sent to the owner at the task's level, under the task's name. A run
    that replies with the one word that means "nothing to report" sends nothing, and so
    does one whose reply begins or ends with a line that is only that word. That is
    the default, and what makes a frequent task bearable.
14. An approval a run asks for is sent to the owner as a request like any other, whatever
    the task's level.
15. What a run sent is noted in the owner's conversation as data (RFC 0003), so "tell me
    more about the second one" works. The run's own tool calls and reading are not.
16. A run that was missed because the daemon wasn't running happens once, when it next
    can, and the runs missed before it are not made up. A task never runs twice for one
    time.
17. A run has a time limit. A task that fails three times in a row pauses itself and
    tells the owner. Why it failed is in the daemon's log, never in a message: a
    provider's error can say anything.
18. There is a limit on how many tasks exist at once.
19. Every run is recorded: when, whether it worked, and in a few of the daemon's words
    what came of it. The owner sees the latest beside the task.

## What this costs

Each run is a model turn with the full set of tools. A task on a 15-minute interval is 96
turns a day whether or not anything changed. A task that runs more often has an end and a
ceiling on its runs (rule 10b). The approval says a run costs what a turn
costs; it doesn't yet say how much (see "Not built").

## Not built

- **The brief as its own thing.** A morning brief works today as a task whose
  instructions say what to gather, using `alert_list` for what was kept at `info` and the
  other tools for the rest. What it should be is a block built by code (open approvals,
  what is due, what standing instructions did, yesterday's cost) that the model only
  words.
- **Cost.** A task's approval should carry an estimate, and tasks should be the first
  thing a spending limit stops (backlog, "A spending limit").
- **Woken by something arriving.** "When mail from this sender arrives, run this task" is
  a standing instruction whose "then" is a task. RFC 0015, rule 7 forbids a model with
  tools there; the join needs its own rules.
- **Only within set hours**, for a task on an interval.
- **A cheaper first look.** A small model, or plain code, deciding whether anything
  changed before the full turn is spent.
- **Notifications off the machine.** The Mac app notifies; a phone needs the web pages
  as an installable app with push (backlog, "The owner's phone").
- **Acknowledging from the notification itself**, and quiet hours that differ by day.
- **A message expiring.** An urgent message that is no longer true is still repeated
  until acknowledged or its count runs out.
