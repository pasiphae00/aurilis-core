# Disclaimer

Aurilis is provided "as is", without warranty of any kind. The terms that govern this are
sections 7 and 8 of the [license](LICENSE). This page says in plain words what they mean
for software of this kind. If the two ever differ, the license is what counts.

## What you are running

Aurilis is an agent that acts for you. Once you give it access, it can read your mail, send
messages in your name, and use the accounts and credentials you connect. It decides what to
do with the help of a language model, which can be wrong, and which can be misled by text
written by other people: an email, a web page, the output of a program.

Aurilis is built to limit that. Actions that reach the outside world wait for your
approval, other people's text is marked as data, and credentials are kept from the model.
These measures reduce risk. They do not remove it, and none of them is guaranteed to work.

## What that means

- **You are responsible for what it does.** An action you approve is your action. Read an
  approval request before you answer it.
- **You are responsible for what you connect.** Give it only the access you would accept
  losing control of. Prefer credentials you can revoke, such as app passwords.
- **Extensions are other people's code.** An extension runs as the same user as the daemon
  and can read what the daemon can. Install only those you trust.
- **Your data goes to the model provider.** Your conversation, and whatever the agent reads
  on your behalf, is sent to the provider whose key you configure, under your agreement
  with them.
- **You are responsible for the law where you are.** The policy check is an aid, not legal
  advice.
- **It is early software.** It can lose data, send something you didn't intend, or stop
  working. Parts of it have been tested only against stand-ins for the real services;
  `docs/backlog.md` says which.

The authors and contributors are not liable for any loss or damage that comes from using
it, to the extent the law allows.
