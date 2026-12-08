# RFC 0006: Store and sessions

Status: accepted

## Store

1. All state is one SQLite file, `aurilis.db`, in the home directory (`$AURILIS_HOME`,
   default `~/.aurilis`). The directory is mode 0700 and the daemon runs with umask 077.
2. SQLite is the pure-Go driver, WAL mode, one connection. No cgo.
3. Each owner of tables (the core, each module) has its own ordered list of migrations.
   Migrations are append-only: a shipped step is never edited.
4. Times are stored as integer milliseconds since the epoch, UTC.
5. Secrets MUST NOT be stored in the database. Credentials come from the environment or
   from files the deployment protects.

## Sessions

A session is one stretch of conversation.

6. Messages are append-only. Nothing is edited or deleted in a live session, including a
   draft the fact guard rejected.
7. A session ends when it has been idle too long, has too many messages, or the last call's
   context passed the rollover size. The next turn starts a new one.
8. A new session opens with: each module's opening context, and a short recap of the tail
   of the previous session, marked as a recap.
9. If the provider says the context is too long, the session rolls over and the turn is
   retried once.
10. When the cached prefix (system prompt, tools, model) changes mid-session, thinking
    blocks are stripped from the replayed history, since they are bound to the conversation
    that produced them.
11. The private-data mark belongs to the session and does not carry into the next one,
    except that the recap of a private session is itself private.

## Outbox

12. Anything the daemon says unprompted is stored before it is sent. If no client is
    connected it waits and is delivered on the next connection.
