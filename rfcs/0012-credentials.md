# RFC 0012: Credentials

Status: accepted

To act for its owner the agent needs what the owner signs in with: passwords, tokens, keys.
This says how the owner gives them, where they are kept, and who gets to hold one.

## Saving one

1. A credential is saved by the owner, outside the conversation: `aurilis secret set NAME`
   asks for it at a prompt that doesn't show what is typed, or reads it from a pipe. It
   goes over the control socket (RFC 0007), whose peers are the owner.
2. The value MUST NOT be accepted as a command-line argument, where the shell keeps it and
   other users of the machine can see it.
3. No tool saves, reads or lists credentials. The model can't be asked to keep one, and
   nothing it can call returns one.

## Keeping it

4. A credential is a file under `secrets/` in the daemon's home, readable by the daemon's
   user alone. It MUST NOT be written to the database, the log or the audit trail, which
   record only that a name was set or deleted.
5. Nothing sends a value back. `aurilis secret list` shows names, when each last changed,
   and which extensions are given it.

## Who holds one

6. An extension (RFC 0011) is given a credential only if the configuration names it under
   that extension's `secrets`. It finds each as a file, named as the credential is, in the
   directory `AURILIS_SECRETS` points to. The directory is its own.
7. That directory always matches what is saved and granted: a credential the owner
   changes is replaced there at once, and one that is deleted or no longer granted is
   removed. An extension SHOULD read the file each time it needs it, so it never holds a
   stale one and needs no restart.
8. An extension granted a credential that isn't saved yet starts anyway; `aurilis status`
   says which is missing and how to save it.

## Keeping it from the model

9. Before the model reads a tool's result or error, the outcome of an approved action, or
   a message from the owner, every saved credential found in it is replaced with its name.
   The same is done to what a standing instruction's question is asked about
   (RFC 0015), and to every line before it is written to the transcript, whoever said
   it. When one credential contains another, the longer is replaced first.
10. Rule 9 is a net, not the fence. The fence is rule 3 and RFC 0011: nothing is supposed
    to hand a credential over. The net catches the extension that prints one in an error
    and the owner who pastes one into the chat. It can't catch a credential that has been
    encoded or split, and values shorter than eight characters aren't looked for.

## What this is not

Credentials are protected from the model, from the log and from other users of the
machine. They are not protected from an extension's code: every extension runs as the
daemon's user (RFC 0011) and could read the whole store. Granting by name decides what an
honest extension is handed, not what a hostile one can take. They are not encrypted on
disk beyond what the machine does.

## Not built

- **Signing in with a provider (OAuth).** The daemon running the consent flow, keeping the
  refresh token, and handing extensions short-lived access tokens through the same files.
  It needs a client registered with each provider, which is a deployment's to bring.
- **The system's own stores.** The macOS Keychain, and systemd's encrypted credentials on
  a server, behind the same interface.
- **Saving one from the web surface or the Mac app.**
- **Separate users for extensions**, which would make rule 6 a fence.
- **Using a credential without holding it:** the daemon signing requests for an extension,
  or filling a card number into a page, so that not even the tool sees the value.
