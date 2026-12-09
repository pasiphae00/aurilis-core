// Package channel carries messages from the daemon to the owner (RFC 0007).
//
// Everything the daemon says unprompted (a reminder, an approval that lapsed) goes through
// the Hub. A message is stored before it is sent, so one sent while no client is connected
// waits in the outbox and is delivered when the owner next connects, not lost.
package channel

import (
	"context"
	"sync"
	"time"

	"github.com/pasiphae00/pasiphae-aurilis/internal/store"
)

// Message is one thing said to the owner.
type Message struct {
	ID   int64     `json:"id"`
	At   time.Time `json:"at"`
	Kind string    `json:"kind"` // "reminder", "notice"...
	Text string    `json:"text"`
}

// Hub stores outbound messages and hands them to connected clients.
type Hub struct {
	db  *store.DB
	now func() time.Time

	mu   sync.Mutex
	subs map[int]chan Message
	next int
}

// NewHub returns a Hub over db.
func NewHub(db *store.DB, now func() time.Time) *Hub {
	return &Hub{db: db, now: now, subs: map[int]chan Message{}}
}

// Send says something to the owner: now, to every connected client, or on their next
// connection if there is none.
func (h *Hub) Send(ctx context.Context, kind, text string) error {
	now := h.now()
	res, err := h.db.ExecContext(ctx, `INSERT INTO outbox(at, kind, text) VALUES(?, ?, ?)`, store.Millis(now), kind, text)
	if err != nil {
		return err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return err
	}
	m := Message{ID: id, At: now, Kind: kind, Text: text}
	h.mu.Lock()
	defer h.mu.Unlock()
	delivered := false
	for _, ch := range h.subs {
		select {
		case ch <- m:
			delivered = true
		default: // a client too slow to keep up gets it from the outbox when it reconnects
		}
	}
	if delivered {
		_, err = h.db.ExecContext(ctx, `UPDATE outbox SET delivered_at = ? WHERE id = ?`, store.Millis(now), id)
	}
	return err
}

// Subscribe connects a client. It returns what was waiting in the outbox, a channel of
// what comes next, and a function to disconnect.
func (h *Hub) Subscribe(ctx context.Context) (backlog []Message, next <-chan Message, cancel func(), err error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	rows, err := h.db.QueryContext(ctx, `SELECT id, at, kind, text FROM outbox WHERE delivered_at IS NULL ORDER BY id`)
	if err != nil {
		return nil, nil, nil, err
	}
	for rows.Next() {
		var m Message
		var at int64
		if err := rows.Scan(&m.ID, &at, &m.Kind, &m.Text); err != nil {
			rows.Close()
			return nil, nil, nil, err
		}
		m.At = store.Time(at)
		backlog = append(backlog, m)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, nil, nil, err
	}
	if _, err := h.db.ExecContext(ctx, `UPDATE outbox SET delivered_at = ? WHERE delivered_at IS NULL`, store.Millis(h.now())); err != nil {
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
	err = h.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM outbox WHERE delivered_at IS NULL`).Scan(&n)
	return n, err
}
