// Package session keeps the owner's conversation with the model (RFC 0006).
//
// A session is one append-only conversation. Sessions roll over after a quiet period, past
// a size limit, or when the setup (model, system prompt, tools) changes. A fresh session
// starts with a plain-text recap of the last one, so continuity survives without replaying
// old model reasoning.
//
// A session also carries one bit the agent's approval rules depend on: whether private data
// has entered it. That bit is a column set by code, never a marker in the text, so nothing
// the model or a third party writes can set or clear it.
package session

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/pasiphae00/pasiphae-aurilis/internal/llm"
	"github.com/pasiphae00/pasiphae-aurilis/internal/store"
)

// Options are the rollover limits.
type Options struct {
	Idle        time.Duration // a session quiet for longer starts fresh
	MaxMessages int           // a session longer than this starts fresh
}

// Store keeps sessions in the database.
type Store struct {
	db   *store.DB
	opts Options
}

// New returns a Store over db.
func New(db *store.DB, opts Options) *Store { return &Store{db: db, opts: opts} }

// Session is the conversation a turn belongs to.
type Session struct {
	ID      int64
	History []llm.Message
	Private bool // private data has entered this conversation
	Outside bool // text from outside (a page, mail, another program) has entered it
	// Fresh: nothing was carried in, so the caller opens it with a recap (see Recap).
	Fresh bool
}

// Resume returns the conversation the next message belongs to. prefix identifies the setup
// the turn runs with.
//
//   - Same setup, recent, not too long: continue it.
//   - Setup changed but otherwise live: carry the whole conversation into a new session
//     with model reasoning removed. Reasoning is bound to the setup that produced it;
//     removing all of it keeps the replay valid. Context survives restarts this way.
//   - Idle or too long: start fresh.
func (s *Store) Resume(ctx context.Context, now time.Time, prefix string) (*Session, error) {
	var id, last int64
	var hash string
	var private, outside bool
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT s.id, s.last_active, s.prefix_hash, s.private, s.outside, (SELECT COUNT(*) FROM messages WHERE session_id = s.id) FROM sessions s ORDER BY s.id DESC LIMIT 1`).
		Scan(&id, &last, &hash, &private, &outside, &n)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("session: resume: %w", err)
	}
	live := err == nil && now.Sub(store.Time(last)) <= s.opts.Idle && n < s.opts.MaxMessages
	if !live {
		nid, err := s.create(ctx, now, prefix, false, false)
		return &Session{ID: nid, Fresh: true}, err
	}
	history, err := s.Load(ctx, id)
	if err != nil {
		return nil, err
	}
	if hash == prefix {
		return &Session{ID: id, History: history, Private: private, Outside: outside}, nil
	}
	carried := StripThinking(history)
	nid, err := s.create(ctx, now, prefix, private, outside)
	if err != nil {
		return nil, err
	}
	if err := s.Append(ctx, now, nid, carried...); err != nil {
		return nil, err
	}
	return &Session{ID: nid, History: carried, Private: private, Outside: outside, Fresh: len(carried) == 0}, nil
}

func (s *Store) create(ctx context.Context, now time.Time, prefix string, private, outside bool) (int64, error) {
	res, err := s.db.ExecContext(ctx, `INSERT INTO sessions(started_at, last_active, prefix_hash, private, outside) VALUES(?, ?, ?, ?, ?)`, store.Millis(now), store.Millis(now), prefix, private, outside)
	if err != nil {
		return 0, fmt.Errorf("session: create: %w", err)
	}
	return res.LastInsertId()
}

// Load reads a session's messages in order.
func (s *Store) Load(ctx context.Context, id int64) ([]llm.Message, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT role, content FROM messages WHERE session_id = ? ORDER BY id`, id)
	if err != nil {
		return nil, fmt.Errorf("session: load: %w", err)
	}
	defer rows.Close()
	var out []llm.Message
	for rows.Next() {
		var role, content string
		if err := rows.Scan(&role, &content); err != nil {
			return nil, err
		}
		m := llm.Message{Role: llm.Role(role)}
		if err := json.Unmarshal([]byte(content), &m.Content); err != nil {
			return nil, fmt.Errorf("session: stored message is unreadable: %w", err)
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// Append adds messages to a session, all or none. A tool call and its results are always
// appended together, so stored history never holds an unanswered call.
func (s *Store) Append(ctx context.Context, now time.Time, id int64, msgs ...llm.Message) error {
	if len(msgs) == 0 {
		return nil
	}
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		for _, m := range msgs {
			b, err := json.Marshal(m.Content)
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO messages(session_id, role, content, created_at) VALUES(?, ?, ?, ?)`, id, string(m.Role), string(b), store.Millis(now)); err != nil {
				return err
			}
		}
		_, err := tx.ExecContext(ctx, `UPDATE sessions SET last_active = ? WHERE id = ?`, store.Millis(now), id)
		return err
	})
}

// MarkPrivate records that private data has entered the session. It is never unset.
func (s *Store) MarkPrivate(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE sessions SET private = 1 WHERE id = ?`, id)
	return err
}

// MarkOutside records that text from outside has entered the session. It is never unset.
func (s *Store) MarkOutside(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE sessions SET outside = 1 WHERE id = ?`, id)
	return err
}

// Reset makes the next turn start a fresh session.
func (s *Store) Reset(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `UPDATE sessions SET last_active = 0 WHERE id = (SELECT MAX(id) FROM sessions)`)
	return err
}

// Recap is a readable transcript of the session before id (its most recent part, at most
// max bytes), and whether that session held private data or text from outside. The
// recap repeats what the assistant said then, so both marks pass to the conversation it seeds. It seeds a fresh conversation so
// it knows what was going on. name is what the assistant is called in it.
func (s *Store) Recap(ctx context.Context, id int64, name string, max int) (text string, private, outside bool, err error) {
	var prev int64
	err = s.db.QueryRowContext(ctx, `SELECT id, private, outside FROM sessions WHERE id < ? ORDER BY id DESC LIMIT 1`, id).Scan(&prev, &private, &outside)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, false, nil
	}
	if err != nil {
		return "", false, false, err
	}
	msgs, err := s.Load(ctx, prev)
	if err != nil {
		return "", false, false, err
	}
	var lines []string
	for _, m := range msgs {
		who := "Owner/event"
		if m.Role == llm.Assistant {
			who = name
		}
		for _, b := range m.Content {
			switch {
			case b.Kind == llm.Text && strings.TrimSpace(b.Text) != "":
				// The previous session's own recap isn't worth repeating.
				if strings.HasPrefix(b.Text, RecapHeader) {
					continue
				}
				// Continuation lines are indented, so text quoted in a message can't start
				// a line that passes for a speaker label.
				lines = append(lines, who+": "+strings.ReplaceAll(strings.TrimSpace(b.Text), "\n", "\n  "))
			case b.Kind == llm.ToolUse:
				in := string(b.Input)
				if len(in) > 160 {
					in = in[:160]
				}
				lines = append(lines, fmt.Sprintf("  (%s used %s %s)", name, b.Name, in))
			}
		}
	}
	// Keep the tail that fits.
	size, from := 0, len(lines)
	for from > 0 && size+len(lines[from-1])+1 <= max {
		from--
		size += len(lines[from]) + 1
	}
	return strings.Join(lines[from:], "\n"), private, outside, nil
}

// RecapHeader starts the text block that opens a fresh session.
const RecapHeader = "[New conversation."

// StripThinking removes every block of model reasoning, and any message left empty.
func StripThinking(msgs []llm.Message) []llm.Message {
	var out []llm.Message
	for _, m := range msgs {
		var keep []llm.Block
		for _, b := range m.Content {
			if b.Kind != llm.Thinking {
				keep = append(keep, b)
			}
		}
		if len(keep) > 0 {
			out = append(out, llm.Message{Role: m.Role, Content: keep})
		}
	}
	return out
}
