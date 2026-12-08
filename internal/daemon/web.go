package daemon

import (
	"context"
	"time"

	"github.com/pasiphae00/aurilis/internal/control"
	"github.com/pasiphae00/aurilis/internal/module/notes"
	"github.com/pasiphae00/aurilis/internal/module/reminders"
	"github.com/pasiphae00/aurilis/internal/store"
	"github.com/pasiphae00/aurilis/internal/web"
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
}

// record adds a line to the transcript. A failure is logged, never fatal: the turn itself
// already happened.
func (d *Daemon) record(ctx context.Context, who, text string) {
	if _, err := d.db.ExecContext(context.WithoutCancel(ctx), `INSERT INTO transcript(at, who, text) VALUES(?, ?, ?)`, store.Millis(time.Now()), who, text); err != nil {
		d.log.Error("daemon: transcript", "error", err)
	}
}

// announce says something to the owner unprompted, on every channel.
func (d *Daemon) announce(ctx context.Context, kind, text string) error {
	d.record(ctx, "daemon", text)
	return d.hub.Send(ctx, kind, text)
}

// webBackend is the daemon as the web surface sees it. The web is an owner channel that is
// shown approval codes: its users are identified by the network, one by one.
type webBackend struct{ *Daemon }

func (b webBackend) Name() string { return b.cfg.Assistant.Name }

func (b webBackend) FormatTime(t time.Time) string { return b.format(t) }

func (b webBackend) Modes() []string { return b.router.Modes() }

func (b webBackend) Say(ctx context.Context, text string) (string, error) {
	return b.say(ctx, text, true)
}

func (b webBackend) Answer(ctx context.Context, approve bool, code, pick string) (string, error) {
	return b.answer(ctx, approve, code, pick, true)
}

func (b webBackend) Approvals(ctx context.Context) ([]control.Approval, error) {
	return b.approvals(ctx, true)
}

func (b webBackend) Transcript(ctx context.Context, max int) ([]web.Line, error) {
	rows, err := b.db.QueryContext(ctx, `SELECT at, who, text FROM (SELECT id, at, who, text FROM transcript ORDER BY id DESC LIMIT ?) ORDER BY id`, max)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []web.Line{}
	for rows.Next() {
		var l web.Line
		var at int64
		if err := rows.Scan(&at, &l.Who, &l.Text); err != nil {
			return nil, err
		}
		l.At = store.Time(at)
		out = append(out, l)
	}
	return out, rows.Err()
}

func (b webBackend) Reminders(ctx context.Context) ([]web.Reminder, error) {
	list, err := reminders.Pending(ctx, b.db, b.format)
	out := make([]web.Reminder, len(list))
	for i, r := range list {
		out[i] = web.Reminder{ID: r.ID, Text: r.Text, Due: r.Due}
	}
	return out, err
}

func (b webBackend) Notes(ctx context.Context) ([]web.Note, error) {
	list, err := notes.List(ctx, b.db)
	out := make([]web.Note, len(list))
	for i, n := range list {
		out[i] = web.Note{ID: n.ID, Text: n.Text}
	}
	return out, err
}

func (b webBackend) AddNote(ctx context.Context, text string) (int64, error) {
	return notes.Add(ctx, b.db, time.Now(), text)
}

func (b webBackend) DeleteNote(ctx context.Context, id int64) error {
	return notes.Delete(ctx, b.db, id)
}
