package daemon

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/pasiphae00/aurilis-core/internal/agent"
	"github.com/pasiphae00/aurilis-core/internal/control"
	"github.com/pasiphae00/aurilis-core/internal/module"
	"github.com/pasiphae00/aurilis-core/internal/store"
	"github.com/pasiphae00/aurilis-core/internal/textsafe"
)

// The transcript is what the owner was shown, on any channel: their messages, the replies
// with the notices the daemon added, and what the daemon said unprompted. It is not the
// model's history (RFC 0006): that holds tool calls and thinking, and no notices.
var transcriptMigrations = []string{
	`CREATE TABLE transcript (
  id INTEGER PRIMARY KEY,
  at INTEGER NOT NULL,
  who TEXT NOT NULL CHECK (who IN ('owner','assistant','daemon')),
  text TEXT NOT NULL
)`,
	// What a line is about, when a surface might show it another way: 'approval' for a
	// request it can show as buttons.
	`ALTER TABLE transcript ADD COLUMN about TEXT NOT NULL DEFAULT ''`,
}

// record adds a line to the transcript. A failure is logged, never fatal: the turn itself
// already happened.
func (d *Daemon) record(ctx context.Context, who, text string) { d.recordAbout(ctx, who, text, "") }

func (d *Daemon) recordAbout(ctx context.Context, who, text, about string) {
	// A credential's value is never in the database (RFC 0012, rule 4), whoever said it.
	text = textsafe.Display(d.secrets.Scrub(text))
	if _, err := d.db.ExecContext(context.WithoutCancel(ctx), `INSERT INTO transcript(at, who, text, about) VALUES(?, ?, ?, ?)`, store.Millis(time.Now()), who, text, about); err != nil {
		d.log.Error("daemon: transcript", "error", err)
	}
	d.changed.say(control.ChangeTranscript)
}

// announce says something to the owner unprompted, on every channel.
func (d *Daemon) announce(ctx context.Context, kind, text string) error {
	text = textsafe.Display(text)
	d.record(ctx, "daemon", text)
	return d.hub.Send(ctx, kind, text)
}

// maxHistory is the most transcript lines one call returns.
const maxHistory = 1000

// said records what a turn produced, each part as its own line: the reply as the
// assistant's, and what the daemon's code added as the daemon's, so no surface shows the
// model as the author of an approval request.
func (d *Daemon) said(ctx context.Context, res agent.Result) {
	if strings.TrimSpace(res.Reply) != "" {
		d.record(ctx, "assistant", res.Reply)
	}
	for _, n := range res.Notices {
		if strings.TrimSpace(n) != "" {
			d.record(ctx, "daemon", n)
		}
	}
	for _, a := range res.Asks {
		d.recordAbout(ctx, "daemon", a, control.AboutApproval)
	}
}

// History implements control.Backend: the last max lines of the transcript, oldest first.
// On a socket that isn't shown approval codes, an open approval's code is hidden here as
// it is in a reply.
func (d *Daemon) History(ctx context.Context, max int) ([]control.Line, error) {
	if max <= 0 || max > maxHistory {
		max = maxHistory
	}
	rows, err := d.db.QueryContext(ctx, `SELECT at, who, text, about FROM (SELECT id, at, who, text, about FROM transcript ORDER BY id DESC LIMIT ?) ORDER BY id`, max)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []control.Line{}
	for rows.Next() {
		var l control.Line
		var at int64
		if err := rows.Scan(&at, &l.Who, &l.Text, &l.About); err != nil {
			return nil, err
		}
		l.At = store.Time(at)
		out = append(out, l)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if !d.cfg.Control.ShowCodes {
		pending, err := d.agent.Pending(ctx)
		if err != nil {
			return nil, err
		}
		for i := range out {
			for _, a := range pending {
				out[i].Text = strings.ReplaceAll(out[i].Text, a.Code, hidden)
			}
		}
	}
	return out, nil
}

func (d *Daemon) kind(name string) (module.Records, error) {
	r, ok := d.records[name]
	if !ok {
		return r, fmt.Errorf("nothing is kept under %q; `status` lists what is", name)
	}
	return r, nil
}

// Records implements control.Backend: one kind of thing a module keeps.
func (d *Daemon) Records(ctx context.Context, kind string) ([]control.Record, error) {
	r, err := d.kind(kind)
	if err != nil {
		return nil, err
	}
	out, err := r.List(ctx)
	if out == nil {
		out = []control.Record{}
	}
	// A record can hold a stranger's words (a subject line in what an instruction did, a
	// note taken from a page). Like the transcript, it can't drive a terminal or reorder
	// what the owner sees, on any surface.
	for i := range out {
		out[i].Text, out[i].Detail = textsafe.Display(out[i].Text), textsafe.Display(out[i].Detail)
	}
	return out, err
}

// AddRecord implements control.Backend. The owner does this directly, from a surface, so
// it asks for no approval: there is no model in between.
func (d *Daemon) AddRecord(ctx context.Context, kind, text string) (int64, error) {
	r, err := d.kind(kind)
	if err != nil {
		return 0, err
	}
	if r.Add == nil {
		return 0, errors.New(kind + " can't be added from here")
	}
	defer d.changed.say(control.ChangeRecords)
	// A credential pasted into a note is kept out of it, as out of the conversation.
	return r.Add(ctx, d.secrets.Scrub(text))
}

// DeleteRecord implements control.Backend.
func (d *Daemon) DeleteRecord(ctx context.Context, kind string, id int64) error {
	r, err := d.kind(kind)
	if err != nil {
		return err
	}
	if r.Delete == nil {
		return errors.New(kind + " can't be deleted from here")
	}
	defer d.changed.say(control.ChangeRecords)
	return r.Delete(ctx, id)
}

// actionRe is the words a record action may be: nothing else reaches a module.
var actionRe = regexp.MustCompile(`^[a-z][a-z_]{0,30}$`)

// ActRecord implements control.Backend: one of a record's own actions, done by the owner
// directly. Like adding and deleting it asks for no approval (RFC 0007, rule 9).
func (d *Daemon) ActRecord(ctx context.Context, kind string, id int64, action string) error {
	r, err := d.kind(kind)
	if err != nil {
		return err
	}
	if r.Act == nil || !actionRe.MatchString(action) {
		return fmt.Errorf("that can't be done to %s from here", kind)
	}
	defer d.changed.say(control.ChangeRecords)
	if err := r.Act(ctx, id, action); err != nil {
		return err
	}
	_ = d.db.Audit(ctx, time.Now(), "record.act", map[string]any{"kind": kind, "id": id, "action": action})
	return nil
}

// webBackend is the client API as the web surface hosted in this process gets it. It is
// the same API the control socket serves, with one difference of policy: the web is an
// owner channel that is shown approval codes whatever the socket is shown.
type webBackend struct{ *Daemon }

func (b webBackend) Say(ctx context.Context, text string) (string, error) {
	return b.say(ctx, text, true)
}

func (b webBackend) Answer(ctx context.Context, approve bool, code, pick string) (string, error) {
	return b.answer(ctx, approve, code, pick, true)
}

func (b webBackend) Approvals(ctx context.Context) ([]control.Approval, error) {
	return b.approvals(ctx, true)
}
