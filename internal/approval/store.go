package approval

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"github.com/pasiphae00/pasiphae-aurilis/internal/store"
)

// TTL is how long an approval waits. A batch expires as one, at its first item's time.
const TTL = 30 * time.Minute

// Status is where an action is in its life.
type Status string

const (
	Pending  Status = "pending"
	Running  Status = "running" // claimed by an approval; exactly one claim can succeed
	Done     Status = "done"
	Failed   Status = "failed"
	Declined Status = "declined"
	Expired  Status = "expired"
)

// Action is one stored side effect waiting for, or past, the owner's answer.
type Action struct {
	ID        int64  // the row's key: internal, never shown
	Code      string // what the owner replies with; every item in a batch shares it
	Batch     int64  // the batch's number. Not the code, so the model may see it
	Item      int    // position in the batch, from 1, as numbered in the request
	Tool      string
	Input     json.RawMessage // canonical: exactly what runs
	Summary   string          // what the owner was shown (from Text)
	Hash      string          // Hash(Tool, Input) when it was asked for
	CreatedAt time.Time
	ExpiresAt time.Time
}

// Intact reports whether the action is still the one its approval showed.
func (a Action) Intact() bool { return a.Hash == Hash(a.Tool, a.Input) }

// Store keeps actions in the database.
type Store struct {
	db *store.DB
}

// NewStore returns a Store over db.
func NewStore(db *store.DB) *Store { return &Store{db: db} }

const columns = `id, code, batch, item, tool, input, summary, input_hash, created_at, expires_at`

func scan(rows *sql.Rows) ([]Action, error) {
	defer rows.Close()
	var out []Action
	for rows.Next() {
		var a Action
		var input string
		var created, expires int64
		if err := rows.Scan(&a.ID, &a.Code, &a.Batch, &a.Item, &a.Tool, &input, &a.Summary, &a.Hash, &created, &expires); err != nil {
			return nil, err
		}
		a.Input, a.CreatedAt, a.ExpiresAt = json.RawMessage(input), store.Time(created), store.Time(expires)
		out = append(out, a)
	}
	return out, rows.Err()
}

// Add stores an action to ask the owner about. canonical is from Canonical; summary is from
// Text. With batchCode (the code of a batch opened earlier in the same turn) it joins that
// batch if any of it is still pending; otherwise it opens a new batch under a new code.
func (s *Store) Add(ctx context.Context, now time.Time, tool string, canonical json.RawMessage, summary, batchCode string) (Action, error) {
	a := Action{Tool: tool, Input: canonical, Summary: summary, Hash: Hash(tool, canonical), CreatedAt: now}
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		if err := expire(ctx, tx, now); err != nil {
			return err
		}
		var batch, last, exp sql.NullInt64
		if batchCode != "" {
			err := tx.QueryRowContext(ctx, `SELECT MAX(batch), MAX(item), MIN(expires_at) FROM approvals WHERE code = ? AND status = 'pending'`, batchCode).Scan(&batch, &last, &exp)
			if err != nil {
				return err
			}
		}
		if batch.Valid {
			a.Code, a.Batch, a.Item, a.ExpiresAt = batchCode, batch.Int64, int(last.Int64)+1, store.Time(exp.Int64)
		} else {
			// A code is never reused, so an old message can't answer a new batch.
			for {
				a.Code = NewCode()
				var n int
				if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM approvals WHERE code = ?`, a.Code).Scan(&n); err != nil {
					return err
				}
				if n == 0 {
					break
				}
			}
			if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(batch), 0) + 1 FROM approvals`).Scan(&a.Batch); err != nil {
				return err
			}
			a.Item, a.ExpiresAt = 1, now.Add(TTL)
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO approvals(code, batch, item, tool, input, summary, input_hash, created_at, expires_at) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			a.Code, a.Batch, a.Item, a.Tool, string(a.Input), a.Summary, a.Hash, store.Millis(a.CreatedAt), store.Millis(a.ExpiresAt))
		if err != nil {
			return err
		}
		a.ID, err = res.LastInsertId()
		return err
	})
	if err != nil {
		return Action{}, fmt.Errorf("approval: add: %w", err)
	}
	_ = s.db.Audit(ctx, now, "approval.requested", map[string]any{"batch": a.Batch, "item": a.Item, "tool": tool})
	return a, nil
}

func expire(ctx context.Context, tx *sql.Tx, now time.Time) error {
	_, err := tx.ExecContext(ctx, `UPDATE approvals SET status = 'expired' WHERE status = 'pending' AND expires_at < ?`, store.Millis(now))
	return err
}

// Duplicate returns a pending action with the same hash, if there is one: the same action
// asked again gets that one's status, not a second approval for the owner to answer.
func (s *Store) Duplicate(ctx context.Context, now time.Time, hash string) (*Action, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+columns+` FROM approvals WHERE status = 'pending' AND expires_at >= ? AND input_hash = ? ORDER BY id LIMIT 1`, store.Millis(now), hash)
	if err != nil {
		return nil, err
	}
	out, err := scan(rows)
	if err != nil || len(out) == 0 {
		return nil, err
	}
	return &out[0], nil
}

// Pending lists every action still waiting, by batch then item.
func (s *Store) Pending(ctx context.Context, now time.Time) ([]Action, error) {
	if err := s.db.Tx(ctx, func(tx *sql.Tx) error { return expire(ctx, tx, now) }); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+columns+` FROM approvals WHERE status = 'pending' ORDER BY batch, item`)
	if err != nil {
		return nil, err
	}
	return scan(rows)
}

// Batch lists the pending items under one code, in order.
func (s *Store) Batch(ctx context.Context, now time.Time, code string) ([]Action, error) {
	all, err := s.Pending(ctx, now)
	if err != nil {
		return nil, err
	}
	var out []Action
	for _, a := range all {
		if a.Code == code {
			out = append(out, a)
		}
	}
	return out, nil
}

// OpenCodes lists the codes with anything pending.
func (s *Store) OpenCodes(ctx context.Context, now time.Time) ([]string, error) {
	all, err := s.Pending(ctx, now)
	if err != nil {
		return nil, err
	}
	var out []string
	seen := map[string]bool{}
	for _, a := range all {
		if !seen[a.Code] {
			seen[a.Code] = true
			out = append(out, a.Code)
		}
	}
	return out, nil
}

// Claim moves a pending action to Running (it is about to run) or Declined, atomically.
// Only one claim of an action can ever succeed, so it can't run twice.
func (s *Store) Claim(ctx context.Context, now time.Time, id int64, to Status) (bool, error) {
	if to != Running && to != Declined {
		return false, fmt.Errorf("approval: can't claim as %q", to)
	}
	res, err := s.db.ExecContext(ctx, `UPDATE approvals SET status = ? WHERE id = ? AND status = 'pending' AND expires_at >= ?`, string(to), id, store.Millis(now))
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if n == 1 {
		_ = s.db.Audit(ctx, now, "approval."+string(to), map[string]any{"id": id})
	}
	return n == 1, err
}

// Finish records how a Running action ended. detail is the error, or a short form of what
// the action returned.
func (s *Store) Finish(ctx context.Context, now time.Time, id int64, to Status, detail string) error {
	if to != Done && to != Failed {
		return fmt.Errorf("approval: can't finish as %q", to)
	}
	_, err := s.db.ExecContext(ctx, `UPDATE approvals SET status = ?, detail = ? WHERE id = ? AND status = 'running'`, string(to), detail, id)
	_ = s.db.Audit(ctx, now, "approval."+string(to), map[string]any{"id": id})
	return err
}

// TakeExpired returns the batches that lapsed unanswered and haven't been reported, each once.
func (s *Store) TakeExpired(ctx context.Context, now time.Time) ([][]Action, error) {
	var all []Action
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		if err := expire(ctx, tx, now); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT `+columns+` FROM approvals WHERE status = 'expired' AND expiry_told = 0 ORDER BY batch, item`)
		if err != nil {
			return err
		}
		if all, err = scan(rows); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE approvals SET expiry_told = 1 WHERE status = 'expired' AND expiry_told = 0`)
		return err
	})
	if err != nil {
		return nil, err
	}
	var out [][]Action
	for _, a := range all {
		if n := len(out); n > 0 && out[n-1][0].Batch == a.Batch {
			out[n-1] = append(out[n-1], a)
		} else {
			out = append(out, []Action{a})
		}
	}
	return out, nil
}

// Interrupted fails every action a previous run of the daemon claimed but never finished,
// and returns them. Whether such an action took effect is unknown, so it is never retried:
// the owner is told and decides.
func (s *Store) Interrupted(ctx context.Context, now time.Time) ([]Action, error) {
	var out []Action
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT `+columns+` FROM approvals WHERE status = 'running' ORDER BY batch, item`)
		if err != nil {
			return err
		}
		if out, err = scan(rows); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE approvals SET status = 'failed', detail = 'interrupted by a restart; it may or may not have taken effect' WHERE status = 'running'`)
		return err
	})
	return out, err
}
