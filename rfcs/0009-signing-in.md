# RFC 0009: Signing in

Status: accepted

The web surface (RFC 0008) has to know a request is the owner's without assuming anything
about the network, and without a password to guess, reuse or phish.

## Devices

1. The daemon keeps a list of **devices**: browsers the owner has signed in. A request is
   the owner's if it carries a signed-in device's cookie.
2. A device is added only by opening a **sign-in link**. A link can be made in two places:
   - on the server, by a user the control socket serves: `aurilis web link [NAME]`;
   - from a device that is already signed in: Ops, "Add a device".
   Both are things only the owner can do. There is no other way in, and no account
   recovery: an owner with no signed-in device uses the server's shell.
3. A link holds 256 random bits, works once, and expires after ten minutes.
4. Opening a link MUST NOT use it up. It shows a page naming the device, and only the
   button on that page signs in. Programs that preview links fetch them.
5. The device's cookie holds a different 256 random bits, generated when the link is used.
   It is `HttpOnly`, `SameSite=Lax`, and when the surface is HTTPS, `Secure` with the
   `__Host-` prefix.
6. Only SHA-256 hashes of links and device tokens are stored. Reading the database, or a
   backup of it, signs nobody in.
7. Every reason a link fails gives the same answer.
8. More than 20 failed sign-ins in a minute, from anyone, pauses sign-in for the rest of
   that minute. This limits noise; the tokens are too long to guess.
9. A device unused for 90 days is signed out. The owner can sign any device out from Ops,
   and it takes effect on that device's next request.
10. Links and tokens MUST NOT be logged.

## Hosted instances

11. For an instance run for someone else (RFC 0010), the operator makes the first link and
    gives it to the owner over a channel they already trust. After that the owner adds
    their own devices.

## Not built

Passkeys, as a way to sign in a new device without a link. Tokens for programs (today a
program uses a device's cookie). A log of sign-ins shown to the owner.
