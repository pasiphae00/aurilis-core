#!/usr/bin/env python3
"""Mail for Aurilis: an extension (RFC 0011) that reads and tidies a mailbox over IMAP and
sends over SMTP. It needs Python 3.9 or later and nothing else.

It works with any provider that offers IMAP and SMTP with a password; for most (Gmail,
iCloud, Fastmail) that is an "app password" made in the account's security settings.

    aurilis secret set mail_password        # typed unseen; see RFC 0012

    [extensions.mail]
    command = ["/usr/bin/python3", "/path/to/mail.py",
               "--imap", "imap.example.com", "--smtp", "smtp.example.com",
               "--user", "you@example.com"]
    secrets = ["mail_password"]

    [extensions.mail.tools.search]   # looking needs no approval; what it returns is
    acts = false                     # still private, and still a stranger's words
    approval = "never"

    [extensions.mail.tools.read]
    acts = false
    approval = "never"

`send` and `move` are left out on purpose: a tool the configuration doesn't mention always
asks first. `move` archives messages, puts them back in the inbox, or deletes them. What
delete means is the owner's choice, `--delete-means archive` (the default) or
`--delete-means trash`. Nothing here removes a message for good.

Proton Mail has no IMAP of its own: Proton Mail Bridge, a program from Proton for macOS,
Linux and Windows, offers it on this machine. `--proton-bridge` is its usual addresses:

    command = ["/usr/bin/python3", "/path/to/mail.py", "--proton-bridge",
               "--tls-cert", "/path/to/cert.pem", "--user", "you@proton.me"]

The password is the one Bridge shows for the mailbox, not the Proton account's. Bridge
makes its own certificate, which no authority vouches for, so `--tls-cert` names a copy
of it and only a server holding that certificate is trusted. Save the copy once, with
Bridge running:

    python3 mail.py --proton-bridge --tls-cert /path/to/cert.pem --fetch-cert

The check is not skipped for a local address: any program on the machine can listen on
Bridge's port, and the sign-in would hand it the password.

The password is read from the file the daemon hands over, each time it is needed. It is
never printed, and it is the only thing here that is secret.
"""
import argparse
import datetime
import email
import email.policy
import email.utils
import hashlib
import html.parser
import imaplib
import json
import os
import re
import smtplib
import ssl
import sys
from email.message import EmailMessage

TIMEOUT = 30  # seconds, for each connection
MAX_FETCH = 1 << 20  # bytes of one message that are downloaded
MAX_BODY = 20000  # characters of a message's text that are returned
MAX_RESULTS = 50
NEW_FETCH = 32 << 10  # bytes of a newly arrived message that are downloaded
NEW_TEXT = 1500  # characters of its text that are reported: how it opens
MAX_MOVE = 100  # messages in one move
# Where a message can be moved, and the role a server gives that folder. A mailbox with no
# archive of its own keeps everything in "all mail".
PLACES = {"trash": ["\\trash"], "archive": ["\\archive", "\\all"], "inbox": []}

TOOLS = [
    {
        "name": "search",
        "description": "Search the owner's mailbox. Returns matching messages, newest first, one per line with an id for `read`. With no fields, lists recent mail.",
        "inputSchema": {
            "type": "object",
            "properties": {
                "text": {"type": "string", "description": "Words to find anywhere in a message."},
                "from": {"type": "string", "description": "A sender's name or address, or part of one."},
                "unread": {"type": "boolean", "description": "Only unread messages."},
                "days": {"type": "integer", "description": "How many days back to look. Default 30, at most 365."},
                "folder": {"type": "string", "description": "The folder to search. Default INBOX."},
                "limit": {"type": "integer", "description": "How many to return. Default 20, at most 50."},
            },
        },
    },
    {
        "name": "read",
        "description": "Read one message by the id `search` gave. Returns its headers, its text and the names of its attachments. Does not mark it as read.",
        "inputSchema": {
            "type": "object",
            "properties": {
                "id": {"type": "integer", "description": "The message's id, from search."},
                "folder": {"type": "string", "description": "The folder it is in. Default INBOX."},
            },
            "required": ["id"],
        },
    },
    {
        "name": "send",
        "description": "Send an email from the owner's address. To answer a message, give its id as reply_to so the reply joins the same thread.",
        "inputSchema": {
            "type": "object",
            "properties": {
                "to": {"type": "array", "items": {"type": "string"}, "minItems": 1, "description": "Recipients' addresses."},
                "cc": {"type": "array", "items": {"type": "string"}, "description": "Addresses to copy."},
                "subject": {"type": "string"},
                "body": {"type": "string", "description": "The message, as plain text."},
                "reply_to": {"type": "integer", "description": "The id of the message this answers, from search."},
                "folder": {"type": "string", "description": "The folder reply_to is in. Default INBOX."},
            },
            "required": ["to", "subject", "body"],
        },
    },
    {
        "name": "move",
        "description": "Move messages out of the way or back: archive them, delete them, or put them back in the inbox. Where a deleted message goes is the owner's setting (the archive, or the mail provider's trash); the answer says which. Nothing is ever removed for good. Returns what was moved and the ids to give to undo it.",
        "inputSchema": {
            "type": "object",
            "properties": {
                "ids": {"type": "array", "items": {"type": "integer"}, "minItems": 1, "maxItems": 100, "description": "The messages' ids, from search."},
                "to": {"type": "string", "enum": ["archive", "delete", "inbox"], "description": "What to do with them. Use delete when the owner says delete, remove or get rid of."},
                "folder": {"type": "string", "description": "The folder they are in now. Default INBOX."},
            },
            "required": ["ids", "to"],
        },
    },
    {
        "name": "new",
        "description": "For the daemon, not the conversation: what has arrived in the inbox since a cursor. Answers with a JSON object, {\"cursor\": ..., \"items\": [{\"id\", \"from\", \"subject\", \"date\", \"text\"}]}, where text is how the message opens. With no cursor it answers with the cursor for now and no items.",
        "inputSchema": {
            "type": "object",
            "properties": {
                "cursor": {"type": "string", "description": "The cursor the last answer gave. Empty the first time."},
            },
        },
    },
]


class Refused(Exception):
    """A call that can't be done, with words fit to show."""


ADDRESS = re.compile(r"^[^@\s<>,;\"']+@[^@\s<>,;\"']+\.[^@\s<>,;\"']+$")


# Where Proton Mail Bridge listens unless its settings were changed.
BRIDGE_IMAP, BRIDGE_SMTP = "127.0.0.1:1143", "127.0.0.1:1025"


def host_port(value, default):
    host, _, port = value.partition(":")
    return host, int(port) if port else default


def one_line(value):
    return " ".join(str(value or "").split())


def quoted(value):
    """A string as an IMAP quoted string. Line ends would start a new command, so they go."""
    value = one_line(value)
    try:
        value.encode("ascii")
    except UnicodeEncodeError:
        raise Refused("that search field has to be plain ASCII; put other text in `text`")
    return '"' + value.replace("\\", "\\\\").replace('"', '\\"') + '"'


VOID = {"area", "base", "br", "col", "embed", "hr", "img", "input", "link", "meta", "source", "track", "wbr"}
UNSEEN = {"script", "style", "head", "title", "template", "noscript", "object", "svg", "math"}
# Styles that keep text off the screen. A message can say one thing to the person who
# opens it and another to a program that reads its markup; this is how.
HIDING = re.compile(
    r"display\s*:\s*none|visibility\s*:\s*(?:hidden|collapse)|opacity\s*:\s*0(?:\.0+)?\s*(?:;|$|!)|"
    r"font-size\s*:\s*0*[01](?:\.\d+)?\s*(?:px|pt|em|rem|%)?\s*(?:;|$|!)|(?:max-)?(?:height|width)\s*:\s*0+(?:px|pt|em|%)?\s*(?:;|$|!)|"
    r"mso-hide\s*:\s*all|text-indent\s*:\s*-\d{3,}|(?:left|top)\s*:\s*-\d{3,}|clip\s*:\s*rect\(\s*0",
    re.I,
)


def same_colour(style):
    """Text set in its own background's colour."""
    found = dict((k.lower(), v.strip().lower()) for k, v in re.findall(r"(?:^|;)\s*(color|background(?:-color)?)\s*:\s*([^;]+)", style, re.I))
    back = found.get("background-color") or found.get("background")
    return bool(back) and found.get("color") == back


class Stripper(html.parser.HTMLParser):
    """The text of an HTML message as a person opening it would see it: what the markup
    hides is left out, and the reader is told that some was."""

    def __init__(self):
        super().__init__()
        self.parts, self.open, self.hidden, self.left_out = [], [], 0, False

    def unseen(self, tag, attrs):
        if tag in UNSEEN:
            return True
        attrs = dict((k, v or "") for k, v in attrs)
        if "hidden" in attrs or attrs.get("aria-hidden", "").strip().lower() == "true":
            return True
        style = attrs.get("style", "")
        return bool(HIDING.search(style)) or same_colour(style)

    def handle_starttag(self, tag, attrs):
        hide = self.unseen(tag, attrs)
        if tag in VOID:
            if tag == "br" and not self.hidden:
                self.parts.append("\n")
            return
        self.open.append((tag, hide))
        if hide:
            self.hidden += 1
        elif tag in ("p", "div", "tr", "li") and not self.hidden:
            self.parts.append("\n")

    def handle_endtag(self, tag):
        # Close back to the nearest open tag of this name, so one that was never closed
        # doesn't keep the rest of the message hidden.
        for i in range(len(self.open) - 1, -1, -1):
            if self.open[i][0] == tag:
                self.hidden -= sum(1 for _, hide in self.open[i:] if hide)
                del self.open[i:]
                return

    def handle_data(self, data):
        if not self.hidden:
            self.parts.append(data)
        elif data.strip() and not any(tag in UNSEEN for tag, _ in self.open):
            self.left_out = True


def text_of(msg):
    part = msg.get_body(preferencelist=("plain", "html"))
    if part is None:
        return "(no text in this message)"
    try:
        content = part.get_content()
    except (LookupError, UnicodeError):
        content = part.get_payload(decode=True).decode("utf-8", "replace")
    note = ""
    if part.get_content_subtype() == "html":
        s = Stripper()
        s.feed(content)
        s.close()
        content = "".join(s.parts)
        if s.left_out:
            note = "\n[this message holds text its sender hid from view; it was left out]"
    content = re.sub(r"\n\s*\n\s*", "\n\n", content.replace("\r", "")).strip()
    if len(content) > MAX_BODY:
        content = content[:MAX_BODY] + "\n[the rest of this message was left out: it is long]"
    return content + note


def sender(msg):
    """The From line, with the address it really came from made plain. The name beside an
    address is whatever the sender typed, and a name that is itself an address ("ceo@firm.com"
    <someone@elsewhere.net>) is the oldest trick there is."""
    raw = one_line(header(msg, "From"))
    name, address = email.utils.parseaddr(raw)
    claimed = re.findall(r"[^\s<>()\"',;]+@[^\s<>()\"',;]+", name)
    if address and any(c.lower() != address.lower() for c in claimed):
        return "%s [sent from %s; the name shown claims another address]" % (raw, address)
    return raw


class Mail:
    def __init__(self, opts):
        self.imap = host_port(opts.imap, 993)
        self.smtp = host_port(opts.smtp, 465)
        self.cert = opts.tls_cert
        self.delete_means = opts.delete_means
        self.user = opts.user
        self.sender = opts.sender or opts.user
        self.name = opts.name
        self.secret = opts.secret

    def password(self):
        path = os.path.join(os.environ.get("AURILIS_SECRETS", ""), self.secret)
        try:
            with open(path, encoding="utf-8") as f:
                return f.read()
        except OSError:
            raise Refused(
                "the mail password isn't saved. The owner saves it with `aurilis secret set %s`, "
                "and the extension is given it with `secrets = [\"%s\"]` in the configuration" % (self.secret, self.secret)
            )

    def tls(self):
        """How a server is trusted: by the usual authorities, or, with --tls-cert, only if it
        holds that one certificate. The name isn't checked then: the certificate is the
        identity, and one a program made for itself often names nothing useful."""
        if not self.cert:
            return ssl.create_default_context()
        try:
            context = ssl.create_default_context(cafile=self.cert)
        except (OSError, ssl.SSLError):
            raise Refused("the certificate named by --tls-cert can't be read as a PEM file")
        context.check_hostname = False
        return context

    def mailbox(self, folder, change=False):
        """An IMAP connection with folder open: read-only, unless change is set."""
        password = self.password()
        host, port = self.imap
        # As for SMTP below: the port for TLS from the first byte, or STARTTLS on any other.
        # Either way nothing is sent before the connection is encrypted.
        if port == 993:
            conn = imaplib.IMAP4_SSL(host, port, ssl_context=self.tls(), timeout=TIMEOUT)
        else:
            conn = imaplib.IMAP4(host, port, timeout=TIMEOUT)
        try:
            if port != 993:
                conn.starttls(ssl_context=self.tls())
            conn.login(self.user, password)
            status, _ = conn.select(quoted(folder or "INBOX"), readonly=not change)
            if status != "OK":
                raise Refused("there is no folder %s" % one_line(folder))
        except BaseException:
            try:
                conn.logout()
            except Exception:
                pass
            raise
        return conn

    def search(self, args):
        days = min(max(int(args.get("days") or 30), 1), 365)
        limit = min(max(int(args.get("limit") or 20), 1), MAX_RESULTS)
        since = datetime.date.today() - datetime.timedelta(days=days)
        months = ["Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"]
        criteria = ["SINCE", "%d-%s-%d" % (since.day, months[since.month - 1], since.year)]
        if args.get("unread"):
            criteria.append("UNSEEN")
        if args.get("from"):
            criteria += ["FROM", quoted(args["from"])]
        conn = self.mailbox(args.get("folder"))
        try:
            text = one_line(args.get("text"))
            if text and text.isascii():
                status, data = conn.uid("SEARCH", *(criteria + ["TEXT", quoted(text)]))
            elif text:
                # Other alphabets go as a literal, with the character set named.
                conn.literal = text.encode("utf-8")
                status, data = conn.uid("SEARCH", "CHARSET", "UTF-8", *(criteria + ["TEXT"]))
            else:
                status, data = conn.uid("SEARCH", *criteria)
            if status != "OK":
                raise Refused("the mail server wouldn't run that search")
            ids = [int(i) for i in (data[0] or b"").split()]
            total = len(ids)
            ids = newest(conn, ids)[:limit]
            if not ids:
                return "No messages match."
            status, data = conn.uid("FETCH", ",".join(str(i) for i in ids), "(FLAGS BODY.PEEK[HEADER.FIELDS (FROM SUBJECT DATE)])")
            if status != "OK":
                raise Refused("the mail server wouldn't list those messages")
            found = {}
            for meta, raw in fetched(data):
                uid = re.search(rb"UID (\d+)", meta)
                if not uid:
                    continue
                msg = email.message_from_bytes(raw, policy=email.policy.default)
                flags = re.search(rb"FLAGS \(([^)]*)\)", meta)
                unread = "" if flags and b"\\Seen" in flags.group(1) else " | unread"
                found[int(uid.group(1))] = "id %s | %s%s | From: %s | Subject: %s" % (
                    uid.group(1).decode(), day(msg), unread, sender(msg), one_line(header(msg, "Subject")) or "(none)",
                )
            lines = [found[i] for i in ids if i in found]
            if total > len(lines):
                lines.append("(%d more match; narrow the search or raise the limit)" % (total - len(lines)))
            return "\n".join(lines)
        finally:
            close(conn)

    def move(self, args):
        ids = args.get("ids")
        if not isinstance(ids, list) or not ids or len(ids) > MAX_MOVE:
            raise Refused("give between 1 and %d message ids" % MAX_MOVE)
        ids = sorted({int(i) for i in ids})
        to = args.get("to")
        if to not in ("archive", "delete", "inbox"):
            raise Refused("`to` is one of: archive, delete, inbox")
        # What "delete" means is the owner's setting, not the caller's choice.
        place = self.delete_means if to == "delete" else to
        source = args.get("folder") or "INBOX"
        conn = self.mailbox(source, change=True)
        try:
            target = "INBOX" if place == "inbox" else special_folder(conn, place)
            if target.lower() == source.lower():
                raise Refused("those messages are already in %s" % one_line(target))
            # The server's own MOVE does it in one step. Without it a move is a copy and a
            # delete, and the delete would have to remove for good, which this never does.
            # Asked now, not remembered: a server says more of what it can do after sign-in.
            status, said = conn.capability()
            if status != "OK" or b"MOVE" not in (said[0] or b"").upper().split():
                raise Refused("this mail server can't move a message in one step, so nothing was moved")
            status, data = conn.uid("FETCH", ",".join(str(i) for i in ids), "(FLAGS BODY.PEEK[HEADER.FIELDS (FROM SUBJECT DATE)])")
            lines, present = [], []
            for meta, raw in fetched(data) if status == "OK" else []:
                uid = re.search(rb"UID (\d+)", meta)
                if not uid:
                    continue
                msg = email.message_from_bytes(raw, policy=email.policy.default)
                present.append(int(uid.group(1)))
                lines.append("%s | From: %s | Subject: %s" % (day(msg), sender(msg), one_line(header(msg, "Subject")) or "(none)"))
            if not present:
                raise Refused("none of those ids is a message in %s" % one_line(source))
            status, _ = conn.uid("MOVE", ",".join(str(i) for i in present), quoted(target))
            if status != "OK":
                raise Refused("the mail server wouldn't move those messages; nothing was moved")
            # Where the server says what the messages are numbered now, undoing is exact.
            _, moved = conn.response("COPYUID")
            new = re.search(rb"\d+ \S+ (\S+)", moved[-1]) if moved and moved[-1] else None
            out = ["Moved %d to %s%s:" % (len(present), one_line(target), " (where deleted mail is set to go)" if to == "delete" else "")] + lines
            # Back where they came from, in the words this tool takes.
            back = "inbox" if source.upper() == "INBOX" else "archive" if folder_is(conn, "archive", source) else "delete" if folder_is(conn, self.delete_means, source) else None
            if new and back:
                out.append("To undo: move ids [%s] with folder %s and to %s." % (uid_list(new.group(1).decode()), quoted(target), back))
            elif back:
                out.append("To undo, search folder %s for them and move them to %s." % (quoted(target), back))
            else:
                out.append("They came from %s, which this tool can't move a message back to." % one_line(source))
            if len(present) < len(ids):
                out.append("(%d of the ids weren't found and were left alone)" % (len(ids) - len(present)))
            return "\n".join(out)
        finally:
            close(conn)

    def new(self, args):
        """What arrived since the cursor, as JSON for the daemon (RFC 0015).

        The cursor is the mailbox's own count of what it has numbered so far. A server
        numbers each arrival higher than the last, whatever order it numbered old mail in,
        so "numbered since then" is "arrived since then"."""
        conn = self.mailbox("INBOX")
        try:
            status, data = conn.status(quoted("INBOX"), "(UIDNEXT UIDVALIDITY)")
            said = data[0] if status == "OK" and data and isinstance(data[0], bytes) else b""
            nxt, validity = re.search(rb"UIDNEXT (\d+)", said), re.search(rb"UIDVALIDITY (\d+)", said)
            if not nxt or not validity:
                raise Refused("the mail server didn't say where the inbox is up to")
            validity, nxt = validity.group(1).decode(), int(nxt.group(1))
            seen = re.match(r"^(\d+):(\d+)$", str(args.get("cursor") or ""))
            # No cursor, or one from a mailbox the server has since renumbered: start from
            # now. Nothing that was already there is reported as new.
            if not seen or seen.group(1) != validity:
                return json.dumps({"cursor": "%s:%d" % (validity, nxt), "items": []})
            since = int(seen.group(2))
            if nxt <= since:
                return json.dumps({"cursor": "%s:%d" % (validity, since), "items": []})
            status, data = conn.uid("SEARCH", "UID", "%d:%d" % (since, nxt))
            ids = sorted(i for i in (int(x) for x in (data[0] or b"").split()) if i >= since) if status == "OK" else []
            more = len(ids) > MAX_RESULTS
            ids = ids[:MAX_RESULTS]
            items = []
            if ids:
                # The start of each message, without marking it read: enough for its
                # headers and how its text opens.
                status, data = conn.uid("FETCH", ",".join(str(i) for i in ids), "(BODY.PEEK[]<0.%d>)" % NEW_FETCH)
                found = {}
                for meta, raw in fetched(data) if status == "OK" else []:
                    uid = re.search(rb"UID (\d+)", meta)
                    if not uid:
                        continue
                    msg = email.message_from_bytes(raw, policy=email.policy.default)
                    _, address = email.utils.parseaddr(one_line(header(msg, "From")))
                    try:
                        text = text_of(msg)[:NEW_TEXT]
                    except Exception:  # a message cut off mid-part may not decode
                        text = ""
                    found[int(uid.group(1))] = {
                        "id": int(uid.group(1)), "from": address.lower(),
                        "subject": one_line(header(msg, "Subject"))[:200], "date": day(msg), "text": text,
                    }
                items = [found[i] for i in ids if i in found]
            # When there was more than one answer holds, the next one carries on from here.
            return json.dumps({"cursor": "%s:%d" % (validity, ids[-1] + 1 if more else nxt), "items": items})
        finally:
            close(conn)

    def fetch(self, conn, uid):
        status, data = conn.uid("FETCH", str(int(uid)), "(BODY.PEEK[]<0.%d>)" % MAX_FETCH)
        parts = fetched(data) if status == "OK" else []
        if not parts:
            raise Refused("there is no message with id %d in that folder" % int(uid))
        return email.message_from_bytes(parts[0][1], policy=email.policy.default)

    def read(self, args):
        conn = self.mailbox(args.get("folder"))
        try:
            msg = self.fetch(conn, args.get("id") or 0)
        finally:
            close(conn)
        lines = ["%s: %s" % (h, sender(msg) if h == "From" else one_line(header(msg, h))) for h in ("From", "To", "Cc", "Date", "Subject") if msg.get(h)]
        names = [one_line(p.get_filename()) for p in msg.iter_attachments() if p.get_filename()]
        if names:
            lines.append("Attachments (not read): " + ", ".join(names))
        return "\n".join(lines) + "\n\n" + text_of(msg)

    def send(self, args):
        to, cc = addresses(args.get("to"), "to"), addresses(args.get("cc") or [], "cc")
        if not to:
            raise Refused("to needs at least one address")
        subject, body = str(args.get("subject") or ""), str(args.get("body") or "")
        if "\n" in subject or "\r" in subject:
            raise Refused("the subject must be one line")
        if not body.strip():
            raise Refused("the message is empty")
        password = self.password()
        msg = EmailMessage()
        msg["From"] = email.utils.formataddr((self.name or "", self.sender))
        msg["To"] = ", ".join(to)
        if cc:
            msg["Cc"] = ", ".join(cc)
        msg["Subject"] = subject
        msg["Date"] = email.utils.formatdate(localtime=True)
        msg["Message-ID"] = email.utils.make_msgid(domain=self.sender.rpartition("@")[2])
        if args.get("reply_to"):
            conn = self.mailbox(args.get("folder"))
            try:
                original = self.fetch(conn, args["reply_to"])
            finally:
                close(conn)
            their_id = one_line(original.get("Message-ID"))
            if their_id:
                msg["In-Reply-To"] = their_id
                msg["References"] = (one_line(original.get("References")) + " " + their_id).strip()
        msg.set_content(body)
        host, port = self.smtp
        context = self.tls()
        if port == 465:
            server = smtplib.SMTP_SSL(host, port, context=context, timeout=TIMEOUT)
        else:
            server = smtplib.SMTP(host, port, timeout=TIMEOUT)
            server.starttls(context=context)
        try:
            server.login(self.user, password)
            server.send_message(msg, from_addr=self.sender, to_addrs=to + cc)
        finally:
            try:
                server.quit()
            except Exception:
                pass
        return "Sent to %s." % ", ".join(to + cc)


def addresses(value, field):
    if isinstance(value, str):
        value = [value]
    if not isinstance(value, list):
        raise Refused("%s must be a list of addresses" % field)
    out = []
    for a in value:
        a = str(a).strip()
        if not ADDRESS.match(a):
            raise Refused("%s holds something that isn't a plain address: %s" % (field, one_line(a)[:80]))
        out.append(a)
    return out


def header(msg, name):
    try:
        return str(msg.get(name) or "")
    except Exception:  # a header too broken to decode
        return "(unreadable)"


def day(msg):
    try:
        return email.utils.parsedate_to_datetime(str(msg["Date"])).strftime("%Y-%m-%d %H:%M")
    except Exception:
        return "date unknown"


def special_folder(conn, place):
    """The server's own folder for the trash or the archive, by the role the server gives
    it (RFC 6154), since its name differs from provider to provider and by language."""
    status, data = conn.list()
    names = {}
    for item in data if status == "OK" else []:
        found = re.match(rb'\((?P<flags>[^)]*)\) (?:"[^"]*"|NIL) (?P<name>.+)$', item if isinstance(item, bytes) else b"")
        if not found:
            continue
        name = found.group("name").decode("utf-8", "replace").strip()
        if name.startswith('"') and name.endswith('"'):
            name = name[1:-1].replace('\\"', '"').replace("\\\\", "\\")
        for flag in found.group("flags").decode("ascii", "replace").split():
            names.setdefault(flag.lower(), name)
    for flag in PLACES[place]:
        if flag in names:
            return names[flag]
    raise Refused("this mail server doesn't say which folder is its %s, so nothing was moved" % place)


def folder_is(conn, place, name):
    try:
        return special_folder(conn, place).lower() == name.lower()
    except Refused:
        return False


def uid_list(spec):
    """A server's "4,7:9" as "4, 7, 8, 9"."""
    out = []
    for part in spec.split(","):
        first, _, last = part.partition(":")
        out += range(int(first), int(last or first) + 1)
    return ", ".join(str(i) for i in out[:MAX_MOVE])


def newest(conn, ids):
    """ids with the newest message first, by when the server received each.

    The numbers a server gives messages say nothing reliable about their age: one that
    copies a mailbox in from elsewhere numbers them in the order it copied them. Where the
    server gives no date for a message, its number decides, as the best guess left."""
    when = {}
    for at in range(0, len(ids), 500):
        status, data = conn.uid("FETCH", ",".join(str(i) for i in ids[at:at + 500]), "(INTERNALDATE)")
        if status != "OK":
            continue
        for item in data or []:
            meta = item[0] if isinstance(item, tuple) else item
            if not isinstance(meta, bytes):
                continue
            uid, date = re.search(rb"UID (\d+)", meta), re.search(rb'INTERNALDATE "([^"]+)"', meta)
            if not uid or not date:
                continue
            try:
                when[int(uid.group(1))] = datetime.datetime.strptime(date.group(1).decode().strip(), "%d-%b-%Y %H:%M:%S %z").timestamp()
            except ValueError:
                pass
    return sorted(ids, key=lambda i: (when.get(i, 0), i), reverse=True)


def fetched(data):
    """An IMAP FETCH answer as (what the server said about it, the bytes) pairs. A server may
    name the message before its bytes or after them, so both sides are kept together."""
    out = []
    for i, item in enumerate(data or []):
        if isinstance(item, tuple) and len(item) == 2:
            after = data[i + 1] if i + 1 < len(data) and isinstance(data[i + 1], bytes) else b""
            out.append((item[0] + b" " + after, item[1]))
    return out


def close(conn):
    try:
        conn.logout()
    except Exception:
        pass


def call(mail, name, args):
    """Returns (text, is_error). Nothing a server or a library says is passed on: it could
    hold anything. The words here are this program's own."""
    try:
        if name == "search":
            return mail.search(args), False
        if name == "read":
            return mail.read(args), False
        if name == "send":
            return mail.send(args), False
        if name == "move":
            return mail.move(args), False
        if name == "new":
            return mail.new(args), False
        return "no such tool", True
    except Refused as e:
        return str(e), True
    except (imaplib.IMAP4.error, smtplib.SMTPAuthenticationError):
        return "the mail server refused the sign-in or the request. If the password changed, save the new one with `aurilis secret set %s`" % mail.secret, True
    except smtplib.SMTPRecipientsRefused:
        return "the mail server refused the recipients; nothing was sent", True
    except smtplib.SMTPException:
        return "the mail server refused the message; it may not have been sent", True
    except (OSError, ssl.SSLError):
        return "the mail server couldn't be reached", True
    except (ValueError, TypeError):
        return "the input wasn't understood: check the field types", True
    except Exception:  # a message or an answer too broken for the code above
        # Said plainly, and the program carries on: stopping here would look to the
        # daemon like a call cut off halfway.
        if name in ("send", "move"):
            return "something went wrong inside the mail extension; whether the %s happened isn't known" % name, True
        return "something went wrong inside the mail extension; nothing was changed", True


def serve(mail, lines, out):
    for line in lines:
        try:
            msg = json.loads(line)
        except ValueError:
            continue
        if not isinstance(msg, dict) or "id" not in msg or "method" not in msg:
            continue
        reply = {"jsonrpc": "2.0", "id": msg["id"]}
        method, params = msg["method"], msg.get("params") or {}
        if method == "initialize":
            reply["result"] = {
                "protocolVersion": params.get("protocolVersion", "2025-06-18"),
                "capabilities": {"tools": {}},
                "serverInfo": {"name": "aurilis-mail", "version": "1"},
            }
        elif method == "tools/list":
            reply["result"] = {"tools": TOOLS}
        elif method == "tools/call":
            text, is_error = call(mail, params.get("name"), params.get("arguments") or {})
            reply["result"] = {"content": [{"type": "text", "text": text}], "isError": is_error}
        elif method == "ping":
            reply["result"] = {}
        else:
            reply["error"] = {"code": -32601, "message": "not supported"}
        out.write(json.dumps(reply) + "\n")
        out.flush()


def options(argv):
    p = argparse.ArgumentParser(description="Mail for Aurilis, over IMAP and SMTP.")
    p.add_argument("--imap", help="the IMAP server, HOST or HOST:PORT (993 for TLS, any other for STARTTLS; default 993)")
    p.add_argument("--smtp", help="the SMTP server, HOST or HOST:PORT (465 for TLS, any other for STARTTLS; default 465)")
    p.add_argument("--proton-bridge", action="store_true", help="Proton Mail Bridge on this machine: 127.0.0.1:1143 and 127.0.0.1:1025. Needs --tls-cert")
    p.add_argument("--fetch-cert", action="store_true", help="save the certificate the IMAP server shows now to the --tls-cert file, print its fingerprint, and stop")
    p.add_argument("--tls-cert", help="trust only a server holding this certificate (a PEM file), for one no authority vouches for")
    p.add_argument("--user", required=True, help="the name to sign in with, usually the address")
    p.add_argument("--from", dest="sender", help="the address mail is sent from; default: --user")
    p.add_argument("--name", help="the name shown beside that address")
    p.add_argument("--delete-means", choices=["archive", "trash"], default="archive", help="where a deleted message goes: the archive (default), or the mail provider's trash, which the provider empties on its own schedule")
    p.add_argument("--secret", default="mail_password", help="the saved credential that holds the password")
    opts = p.parse_args(argv)
    if opts.proton_bridge:
        if not opts.tls_cert:
            p.error("--proton-bridge needs --tls-cert: Bridge's certificate, saved once with --fetch-cert or exported from its settings")
        opts.imap, opts.smtp = opts.imap or BRIDGE_IMAP, opts.smtp or BRIDGE_SMTP
    if not opts.imap or not opts.smtp:
        p.error("name the servers with --imap and --smtp, or use --proton-bridge")
    return opts


def fetch_cert(opts, out):
    """Saves the certificate the IMAP server shows, for --tls-cert to trust from then on.

    This is the one moment the server is taken at its word, so it is a step the owner runs
    by hand, once, and it signs in to nothing. The fingerprint is printed to compare with
    what the server's own program shows, where it shows one."""
    host, port = host_port(opts.imap, 993)
    anyone = ssl.create_default_context()
    anyone.check_hostname, anyone.verify_mode = False, ssl.CERT_NONE
    if port == 993:
        conn = imaplib.IMAP4_SSL(host, port, ssl_context=anyone, timeout=TIMEOUT)
    else:
        conn = imaplib.IMAP4(host, port, timeout=TIMEOUT)
        conn.starttls(ssl_context=anyone)
    try:
        der = conn.sock.getpeercert(binary_form=True)
    finally:
        close(conn)
    fd = os.open(opts.tls_cert, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
    with os.fdopen(fd, "w") as f:
        f.write(ssl.DER_cert_to_PEM_cert(der))
    print("Saved the certificate %s:%d shows to %s" % (host, port, opts.tls_cert), file=out)
    print("SHA-256 fingerprint: %s" % hashlib.sha256(der).hexdigest(), file=out)


if __name__ == "__main__":
    opts = options(sys.argv[1:])
    if opts.fetch_cert:
        if not opts.tls_cert:
            sys.exit("--fetch-cert needs --tls-cert: the file to save to")
        try:
            fetch_cert(opts, sys.stdout)
        except FileExistsError:
            sys.exit("%s is already there; delete it first if the server's certificate really changed" % opts.tls_cert)
        except (OSError, ssl.SSLError, imaplib.IMAP4.error):
            sys.exit("the mail server couldn't be reached")
        sys.exit(0)
    serve(Mail(opts), sys.stdin, sys.stdout)
