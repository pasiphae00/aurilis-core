# RFC 0017: Clients on other devices

Status: draft

Nothing here is built. RFC 0007 describes the API as it is, and serves only programs on the
daemon's machine. When this is accepted, the rules listed under "What this changes" are
changed in the same commits as the code.

The daemon often belongs on a server and the owner is usually somewhere else. From another
device there is one way in today, the web pages (RFC 0008). This is how a native client on
another device connects: a phone, a laptop, or a small device that does nothing else.

## An example to design against

| Piece | In the example |
|---|---|
| Daemon | `aurilisd` on a bare-metal Linux server the owner owns, with no port open to the internet |
| Link | [Causeway](https://netcore.network/causeway), a peer-to-peer connection between the two |
| Device | A dedicated Linux device: a [rabbit r1](https://www.rabbit.tech/rabbit-r1), whose own system is built on Android, with a SIM of its own |

The r1 suits this well. It is made to do one thing, it has its own mobile connection, and it
has a push-to-talk button: hold it, say what you want, let go. The microphone has no reason to
be on at any other time.

It is also a useful example because it is awkward. The connection drops and changes address.
The link is somebody else's software. The device is easy to lose, and may have no screen lock.
A design that suits it suits a laptop on the same network too.

None of this has been tried yet. Causeway is published for Linux on arm64 but not for Android,
so whether it runs on the r1 is the first thing to find out. Nothing below depends on the
answer: another link or another device takes the same place.

## Two separate things

- **The link** carries bytes from the device to the daemon's machine: Causeway, WireGuard,
  Tailscale, an SSH forward, a local network.
- **The device's identity** says whose bytes they are.

1. The daemon MUST NOT depend on a particular link, or know which one is in use. All it needs
   is something that delivers a TCP connection to an address on its machine.
2. Arriving over a link MUST NOT count as being the owner. A link may check who its peers are;
   that is a second lock, and never the only one.
3. The link is not trusted with the conversation. What crosses it is encrypted between the
   device and the daemon, whatever the link itself does. So a link that is new, closed or
   run by someone else can be tried without trusting it with the owner's mail. It can still
   see when the two talk and how much, and can cut them off.

## Connecting

4. The daemon listens for devices only if `[devices] listen` is set. An address that isn't
   loopback or private is an error from `aurilisd check` unless the owner also says it is
   meant. In the example it is loopback, and the link brings it to the device:

       [devices]
       listen = "127.0.0.1:8790"
5. The connection is TLS 1.3 with a key at each end and no certificate authority. The device
   knows the daemon's public key from pairing, and the daemon knows the device's. Either side
   closes on any other key. A library does all of it; there is no cryptography of our own.
6. The daemon MUST NOT read a command before the handshake has proved a paired key; pairing
   itself (rule 11) is the one exception. Session resumption and early data are off, so
   every connection proves it again.
7. Inside, the protocol is RFC 0007's, unchanged: one JSON object per line, the daemon first.
   A device is one more client of the one API.
8. The daemon ends TLS itself. A separate program in front would have to be believed about
   which device is calling, and the daemon needs to know that for itself (rule 13).

## Pairing

9. A device is added with `aurilis device add NAME`, on the daemon's machine. It prints one
   line to give the device: the address, the daemon's public key, and a secret of 256 random
   bits that works once and expires after ten minutes, as a sign-in link does (RFC 0009).
   The browsers RFC 0009 calls devices are signed in to the web pages and are a separate
   list.
10. The device makes its own key and keeps it in the hardware store where there is one (the
    Android Keystore, the Secure Enclave). The private key MUST NOT leave the device.
11. While a secret is open, an unknown key may do one thing: present it. Every failure gets the
    same answer, and failures are limited as in RFC 0009, rule 8.
12. The daemon stores a device's name, public key, when it was added and last seen, and what
    it may do. The daemon's own private key is a file only it can read, never in the database
    (RFC 0012).

## What a device may do

A device that fits in a pocket will be left in a taxi. What it can do by then is decided when
it is paired, not when it is lost.

13. Each device has its own permissions, set by the owner on the daemon's machine and enforced
    by the daemon. With none, it can hold the conversation and see status and records.
14. `approve` lets it see approval codes and answer them. It is off unless the owner asks for
    it. Without it, codes are hidden as RFC 0007, rule 9e says, and an approval is refused
    whichever command carries it, `say` included.
15. Without `approve`, a device MUST NOT do through a record what an approval would otherwise
    guard: switching on a standing instruction, or resuming or running a task.
16. No device may save or delete a credential, add a device or a browser, or change another's
    permissions. Those stay on the daemon's machine.
17. `aurilis device remove NAME` takes effect at once: open connections are closed, not only
    the next one refused. `aurilis device list` shows every device and when it was last seen.
18. A client SHOULD NOT write the conversation to the device's storage. What was said is the
    daemon's to keep, and is asked for again.

## A connection that drops

19. A turn runs to its end whether or not the device is still there, as in RFC 0008, rule 11.
20. A client gives each `say` an id of its own choosing and sends the same id if it has to ask
    again. The daemon answers a repeat with the first one's result and MUST NOT run a second
    turn. Without this, a message sent from a tunnel can be acted on twice.
21. A message said unprompted has reached a device when the device says so, not when it was
    written to a connection. An urgent one that nobody received is still repeated (RFC 0016).
22. On connecting, a client asks for `history` and `approvals` again. It never assumes it saw
    everything.

## What this changes

- **RFC 0007.** Rule 4 (no lesser roles) gives way to rules 13 to 16 for devices; the control
  socket itself stays as it is. `say` gains an id, and a message an acknowledgement. "Future"
  proposed HTTP with each request signed and a table of nonces; TLS with a key at each end
  does the same work with less to get wrong.
- **RFC 0001, rule 1, and `PRINCIPLES.md`.** Native apps are Swift. An Android client would be
  Kotlin, and a third implementation of the protocol to keep in step and to check.
- **`config.example.toml`.** It says nothing listens on the network. That stays the default.

## In steps

Each is useful without the next.

1. **No new code in the engine.** `aurilis-web` on the server, a link that brings its port to
   the device, and a browser there. This tests the link and the mobile connection, and has
   only the link's own encryption:

       aurilis-web serve --url http://127.0.0.1:8788 --listen 127.0.0.1:8788
       aurilis-web link r1 --url http://127.0.0.1:8788      # a one-time sign-in link
2. **The device listener and pairing**, with `aurilis` as the first client: the command line
   on a laptop, talking to a daemon elsewhere. Every rule here can be tested without a phone.
3. **A client for the r1**: the conversation first, then push-to-talk, then approvals.

## Open questions

- **Approving with a key.** Should an approval from a device also carry a signature over the
  stored action's hash (RFC 0004), from a key the device uses only after a fingerprint or
  PIN? It would prove that a person approved, not only that the device was there. A device
  with no lock can't offer it.
- **Waking a sleeping device.** A dedicated device can stay connected, at some cost in
  battery. A phone needs the system's push service, which then learns when the assistant
  speaks. What may a push say?
- **Where an Android client lives**: in this repository, or in its own as proof that the API
  is enough.
- **Voice.** Push-to-talk is the natural way to use an r1. Where the speech becomes text, and
  what happens when the recogniser is unsure, is its own design (backlog, "Voice"). This RFC
  only has to carry the result, marked as spoken and not typed.
