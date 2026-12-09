// Package usage records what every model call cost, by purpose and model.
package usage

import (
	"context"
	"time"

	"github.com/pasiphae00/pasiphae-aurilis/internal/llm"
	"github.com/pasiphae00/pasiphae-aurilis/internal/store"
)

// Recorder writes usage rows.
type Recorder struct {
	db *store.DB
}

// New returns a Recorder over db.
func New(db *store.DB) *Recorder { return &Recorder{db: db} }

// Record stores one call's usage under kind ("owner", "task", "guard.facts"...).
func (r *Recorder) Record(ctx context.Context, now time.Time, kind string, u llm.Usage) error {
	_, err := r.db.ExecContext(ctx, `INSERT INTO usage(at, kind, model, input, output, cache_read, cache_write, speed) VALUES(?, ?, ?, ?, ?, ?, ?, ?)`,
		store.Millis(now), kind, u.Model, u.Input, u.Output, u.CacheRead, u.CacheWrite, string(u.Speed))
	return err
}

// Total is the tokens one model used over a period.
type Total struct {
	Model      string `json:"model"`
	Calls      int64  `json:"calls"`
	Input      int64  `json:"input"`
	Output     int64  `json:"output"`
	CacheRead  int64  `json:"cache_read"`
	CacheWrite int64  `json:"cache_write"`
}

// Since totals usage per model from since onward.
func (r *Recorder) Since(ctx context.Context, since time.Time) ([]Total, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT model, COUNT(*), SUM(input), SUM(output), SUM(cache_read), SUM(cache_write) FROM usage WHERE at >= ? GROUP BY model ORDER BY model`, store.Millis(since))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Total
	for rows.Next() {
		var t Total
		if err := rows.Scan(&t.Model, &t.Calls, &t.Input, &t.Output, &t.CacheRead, &t.CacheWrite); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}
