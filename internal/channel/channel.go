// Package channel carries messages from the daemon to the owner (RFC 0007, RFC 0016).
//
// Everything the daemon says unprompted (a reminder, an approval that lapsed, what a task
// found) goes through the Hub. A message is stored before it is sent, so one sent while no
// client is connected waits in the outbox and is delivered when the owner next connects,
// not lost.
//
// A message has a level, which decides when it is said and is set by code, never by a
// model: info is kept and not said, notify is said once and waits out the owner's quiet
// hours, urgent is said at once and again until the owner acknowledges it.
package channel

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/pasiphae00/aurilis-core/internal/store"
)

// The levels of a message.
const (
	Info   = "info"   // kept for the owner to read later; never said
	Notify = "notify" // said once; waits for the end of quiet hours
	Urgent = "urgent" // said now, and again until acknowledged
)

// ValidLevel reports whether s names a level.
func ValidLevel(s string) bool { return s == Info || s == Notify || s == Urgent }

// Message is one thing said to the owner.
type Message struct {
	ID    int64     `json:"id"`
	At    time.Time `json:"at"`
	Kind  string    `json:"kind"` // "reminder", "notice", "task"...
	Level string    `json:"level,omitempty"`
	Text  string    `json:"text"`
	// Repeat is how many times it was said before this, for an urgent message said again.
	Repeat int `json:"repeat,omitempty"`
}

// Alert is a message to send.
type Alert struct {
	Kind, Level, Text string
	// Timed is set for a message the owner asked for at this moment (a reminder). It is
	// said now even in quiet hours.
	Timed bool
}

// Kept is a message as the outbox holds it, for showing what was sent and what waits.
type Kept struct {
	Message
	Held  time.Time // when it will be said, for one waiting out quiet hours; else zero
	Said  int       // how many times it reached a connected client
	Acked bool      // an urgent one the owner has acknowledged
}

// Options are the owner's settings for when messages are said.
type Options struct {
	Location *time.Location
	// Quiet hours run from QuietFrom to QuietTo, in minutes after midnight in Location,
	// and may cross midnight. Equal means there are none.
	QuietFrom, QuietTo int
	Repeat             time.Duration // how often an urgent message is said again
	Repeats            int           // how many times it is said in all
}

// Hub stores outbound messages and hands them to connected clients.
type Hub struct {
	db  *store.DB
	now func() time.Time
	opt Options

	mu   sync.Mutex
	subs map[int]chan Message
	next int
}

// NewHub returns a Hub over db.
func NewHub(db *store.DB, now func() time.Time, opt Options) *Hub {
	if opt.Location == nil {
		opt.Location = time.UTC
	}
	if opt.Repeat <= 0 {
		opt.Repeat = 10 * time.Minute
	}
	if opt.Repeats <= 0 {
		opt.Repeats = 6
	}
	return &Hub{db: db, now: now, opt: opt, subs: map[int]chan Message{}}
}

// quietUntil is when the quiet hours that hold at t end, if t is in them.
func (h *Hub) quietUntil(t time.Time) (time.Time, bool) {
	from, to := h.opt.QuietFrom, h.opt.QuietTo
	if from == to {
		return time.Time{}, false
	}
	t = t.In(h.opt.Location)
	m := t.Hour()*60 + t.Minute()
	day := 0
	switch {
	case from < to && m >= from && m < to:
	case from > to && m >= from:
		day = 1 // they end tomorrow morning
	case from > to && m < to:
	default:
		return time.Time{}, false
	}
	return time.Date(t.Year(), t.Month(), t.Day()+day, to/60, to%60, 0, 0, h.opt.Location), true
}

// Send says something to the owner according to its level. said reports whether it was
// said now: to every connected client, or left for their next connection if there is none.
// A message that is only kept, or is waiting for quiet hours to end, was not.
func (h *Hub) Send(ctx context.Context, a Alert) (m Message, said bool, err error) {
	if !ValidLevel(a.Level) {
		return m, false, fmt.Errorf("channel: no level %q", a.Level)
	}
	now := h.now()
	var delivered, held any
	switch a.Level {
	case Info:
		delivered = store.Millis(now) // nothing waits to be delivered
	case Notify:
		if until, quiet := h.quietUntil(now); quiet && !a.Timed {
			held = store.Millis(until)
		}
	}
	res, err := h.db.ExecContext(ctx, `INSERT INTO outbox(at, kind, level, text, delivered_at, held_until) VALUES(?, ?, ?, ?, ?, ?)`,
		store.Millis(now), a.Kind, a.Level, a.Text, delivered, held)
	if err != nil {
		return m, false, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return m, false, err
	}
	m = Message{ID: id, At: now, Kind: a.Kind, Level: a.Level, Text: a.Text}
	if a.Level == Info || held != nil {
		return m, false, nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return m, true, h.push(ctx, m)
}

// push hands m to every connected client and records that it did. h.mu is held.
func (h *Hub) push(ctx context.Context, m Message) error {
	now := store.Millis(h.now())
	delivered := false
	for _, ch := range h.subs {
		select {
		case ch <- m:
			delivered = true
		default: // a client too slow to keep up gets it from the outbox when it reconnects
		}
	}
	if !delivered {
		_, err := h.db.ExecContext(ctx, `UPDATE outbox SET said_at = ? WHERE id = ?`, now, m.ID)
		return err
	}
	_, err := h.db.ExecContext(ctx, `UPDATE outbox SET said = said + 1, said_at = ?, delivered_at = COALESCE(delivered_at, ?) WHERE id = ?`, now, now, m.ID)
	return err
}

// Tick does what time brings: messages held for quiet hours are said when those end, and
// urgent ones nobody has acknowledged are said again. It returns the ones said for the
// first time, so the caller can add them to the record of what the owner was told.
func (h *Hub) Tick(ctx context.Context) (released []Message, err error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	now := h.now()
	due, err := h.query(ctx, `SELECT id, at, kind, level, text, said FROM outbox WHERE held_until IS NOT NULL AND held_until <= ? ORDER BY id`, store.Millis(now))
	if err != nil {
		return nil, err
	}
	for _, m := range due {
		m.Repeat = 0
		if _, err := h.db.ExecContext(ctx, `UPDATE outbox SET held_until = NULL WHERE id = ?`, m.ID); err != nil {
			return released, err
		}
		if err := h.push(ctx, m); err != nil {
			return released, err
		}
		released = append(released, m)
	}
	again, err := h.query(ctx, `SELECT id, at, kind, level, text, said FROM outbox
WHERE level = 'urgent' AND acked_at IS NULL AND said < ? AND said_at IS NOT NULL AND said_at <= ? ORDER BY id`,
		h.opt.Repeats, store.Millis(now.Add(-h.opt.Repeat)))
	if err != nil {
		return released, err
	}
	for _, m := range again {
		if err := h.push(ctx, m); err != nil {
			return released, err
		}
	}
	return released, nil
}

// query reads messages; the last column is how many times each was said.
func (h *Hub) query(ctx context.Context, q string, args ...any) ([]Message, error) {
	rows, err := h.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Message
	for rows.Next() {
		var m Message
		var at int64
		if err := rows.Scan(&m.ID, &at, &m.Kind, &m.Level, &m.Text, &m.Repeat); err != nil {
			return nil, err
		}
		m.At = store.Time(at)
		out = append(out, m)
	}
	return out, rows.Err()
}

// waiting is what a client that connects now is owed: said, or due to be, and not yet
// delivered to anyone.
const waiting = `delivered_at IS NULL AND held_until IS NULL`

// Subscribe connects a client. It returns what was waiting in the outbox, a channel of
// what comes next, and a function to disconnect.
func (h *Hub) Subscribe(ctx context.Context) (backlog []Message, next <-chan Message, cancel func(), err error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if backlog, err = h.query(ctx, `SELECT id, at, kind, level, text, said FROM outbox WHERE `+waiting+` ORDER BY id`); err != nil {
		return nil, nil, nil, err
	}
	now := store.Millis(h.now())
	if _, err := h.db.ExecContext(ctx, `UPDATE outbox SET delivered_at = ?, said = said + 1, said_at = ? WHERE `+waiting, now, now); err != nil {
		return nil, nil, nil, err
	}
	ch := make(chan Message, 64)
	id := h.next
	h.next++
	h.subs[id] = ch
	return backlog, ch, func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		delete(h.subs, id)
	}, nil
}

// Waiting is how many messages are in the outbox, undelivered.
func (h *Hub) Waiting(ctx context.Context) (n int, err error) {
	err = h.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM outbox WHERE `+waiting).Scan(&n)
	return n, err
}

// Ack records that the owner has seen an urgent message, so it isn't said again.
func (h *Hub) Ack(ctx context.Context, id int64) error {
	res, err := h.db.ExecContext(ctx, `UPDATE outbox SET acked_at = ? WHERE id = ? AND level = 'urgent' AND acked_at IS NULL`, store.Millis(h.now()), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errors.New("there is no urgent message with that number waiting to be acknowledged")
	}
	return nil
}

// AckSaid acknowledges every urgent message that has reached a client. The owner doing
// anything on a surface after one was shown there is taken as having seen it.
func (h *Hub) AckSaid(ctx context.Context) (int64, error) {
	res, err := h.db.ExecContext(ctx, `UPDATE outbox SET acked_at = ? WHERE level = 'urgent' AND acked_at IS NULL AND said > 0`, store.Millis(h.now()))
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// Recent is what was sent since a time, newest first, at most max.
func (h *Hub) Recent(ctx context.Context, since time.Time, max int) ([]Kept, error) {
	rows, err := h.db.QueryContext(ctx, `SELECT id, at, kind, level, text, said, held_until, acked_at FROM outbox WHERE at >= ? ORDER BY id DESC LIMIT ?`, store.Millis(since), max)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Kept{}
	for rows.Next() {
		var k Kept
		var at int64
		var held, acked *int64
		if err := rows.Scan(&k.ID, &at, &k.Kind, &k.Level, &k.Text, &k.Said, &held, &acked); err != nil {
			return nil, err
		}
		k.At, k.Acked = store.Time(at), acked != nil
		if held != nil {
			k.Held = store.Time(*held)
		}
		out = append(out, k)
	}
	return out, rows.Err()
}
