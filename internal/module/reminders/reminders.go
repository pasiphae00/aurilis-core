// Package reminders sends the owner a message at a time they asked for. Reminders are
// fired by code on a timer; the model only creates and cancels them.
package reminders

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/pasiphae00/aurilis-core/internal/module"
	"github.com/pasiphae00/aurilis-core/internal/sched"
	"github.com/pasiphae00/aurilis-core/internal/store"
	"github.com/pasiphae00/aurilis-core/internal/tool"
)

var migrations = []string{
	`CREATE TABLE reminders (
  id INTEGER PRIMARY KEY,
  text TEXT NOT NULL,
  due_at INTEGER NOT NULL,
  created_at INTEGER NOT NULL,
  status TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','sent','cancelled'))
);
CREATE INDEX reminders_due ON reminders(status, due_at);`,
}

type createIn struct {
	Text string `json:"text" jsonschema:"description=What to remind the owner of\\, as they should read it."`
	At   string `json:"at" jsonschema:"description=When\\, as RFC 3339 with an offset: 2026-12-08T09:00:00-05:00. Work it out from the time on the owner's message."`
}

func (in *createIn) Validate() error {
	if strings.TrimSpace(in.Text) == "" || len(in.Text) > 1000 {
		return fmt.Errorf("text must be 1 to 1000 characters")
	}
	if _, err := time.Parse(time.RFC3339, in.At); err != nil {
		return fmt.Errorf("at must be RFC 3339 with an offset, like 2026-12-08T09:00:00-05:00")
	}
	return nil
}

type cancelIn struct {
	ID int64 `json:"id" jsonschema:"description=The reminder's id\\, from reminder_list."`
}

type listIn struct{}

// Reminder is one reminder as listed.
type Reminder struct {
	ID   int64  `json:"id"`
	Text string `json:"text"`
	Due  string `json:"due"`
}

// Deps is what the module needs from the daemon.
type Deps struct {
	DB *store.DB
	// Deliver sends a due reminder to the owner and records it in the conversation.
	Deliver func(ctx context.Context, text string) error
	Now     func() time.Time
	// Format shows a time as the owner reads it.
	Format func(time.Time) string
}

// New builds the module, creating its table if needed.
func New(ctx context.Context, d Deps) (module.Module, error) {
	if err := d.DB.Migrate(ctx, "reminders", migrations); err != nil {
		return module.Module{}, err
	}
	pending := func(ctx context.Context) ([]Reminder, error) {
		rows, err := d.DB.QueryContext(ctx, `SELECT id, text, due_at FROM reminders WHERE status = 'pending' ORDER BY due_at`)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		out := []Reminder{}
		for rows.Next() {
			var r Reminder
			var due int64
			if err := rows.Scan(&r.ID, &r.Text, &due); err != nil {
				return nil, err
			}
			r.Due = d.Format(store.Time(due))
			out = append(out, r)
		}
		return out, rows.Err()
	}
	// fire sends every reminder that has come due. A reminder is marked sent only after it
	// was delivered, so a failed send is tried again on the next tick rather than dropped.
	fire := func(ctx context.Context) error {
		rows, err := d.DB.QueryContext(ctx, `SELECT id, text FROM reminders WHERE status = 'pending' AND due_at <= ? ORDER BY due_at`, store.Millis(d.Now()))
		if err != nil {
			return err
		}
		type due struct {
			id   int64
			text string
		}
		var all []due
		for rows.Next() {
			var r due
			if err := rows.Scan(&r.id, &r.text); err != nil {
				rows.Close()
				return err
			}
			all = append(all, r)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for _, r := range all {
			if err := d.Deliver(ctx, "⏰ "+r.text); err != nil {
				return fmt.Errorf("reminder %d: %w", r.id, err)
			}
			if _, err := d.DB.ExecContext(ctx, `UPDATE reminders SET status = 'sent' WHERE id = ?`, r.id); err != nil {
				return err
			}
		}
		return nil
	}
	cancel := func(ctx context.Context, id int64) error {
		res, err := d.DB.ExecContext(ctx, `UPDATE reminders SET status = 'cancelled' WHERE id = ? AND status = 'pending'`, id)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return fmt.Errorf("no pending reminder %d", id)
		}
		return nil
	}
	return module.Module{
		Name: "reminders",
		Records: []module.Records{{
			Name:  "reminders",
			About: "Reminders that haven't come due yet.",
			List: func(ctx context.Context) ([]module.Record, error) {
				all, err := pending(ctx)
				out := make([]module.Record, len(all))
				for i, r := range all {
					out[i] = module.Record{ID: r.ID, Text: r.Text, Detail: r.Due}
				}
				return out, err
			},
			Delete: cancel,
		}},
		Tools: []tool.Tool{
			tool.Must(tool.Spec[createIn]{
				Name:        "reminder_create",
				Description: "Set a reminder: the owner gets the text as a message at the given time.",
				Evidence:    tool.State,
				// A reminder is said to the owner later, in the daemon's voice. One set
				// after reading a stranger's text could be the stranger's, so then it asks.
				Approval: tool.WhenOutside,
				Summary:  func(in createIn) string { return "Remind you at " + in.At + ": " + in.Text },
				Run: func(ctx context.Context, in createIn, c tool.Call) (any, error) {
					at, _ := time.Parse(time.RFC3339, in.At)
					if !at.After(c.Now) {
						return nil, fmt.Errorf("that time (%s) has already passed; it is now %s", d.Format(at), d.Format(c.Now))
					}
					res, err := d.DB.ExecContext(ctx, `INSERT INTO reminders(text, due_at, created_at) VALUES(?, ?, ?)`, strings.TrimSpace(in.Text), store.Millis(at), store.Millis(c.Now))
					if err != nil {
						return nil, err
					}
					id, err := res.LastInsertId()
					return map[string]any{"id": id, "due": d.Format(at)}, err
				},
			}),
			tool.Must(tool.Spec[listIn]{
				Name:        "reminder_list",
				Description: "List the reminders that haven't fired yet.",
				Run:         func(ctx context.Context, _ listIn, _ tool.Call) (any, error) { return pending(ctx) },
			}),
			tool.Must(tool.Spec[cancelIn]{
				Name:        "reminder_cancel",
				Description: "Cancel a pending reminder, by id.",
				Evidence:    tool.State,
				Run: func(ctx context.Context, in cancelIn, _ tool.Call) (any, error) {
					if err := cancel(ctx, in.ID); err != nil {
						return nil, err
					}
					return map[string]any{"cancelled": true}, nil
				},
			}),
		},
		Jobs: []sched.Job{{Name: "reminders", Every: 20 * time.Second, Run: fire}},
	}, nil
}
