// Package store is the daemon's one SQLite database (RFC 0006): opening it, migrating it,
// and the small tables every part of the daemon shares (key-value state, the audit log).
//
// Each owner of tables (the core, each module) keeps its own ordered list of migrations and
// applies them with Migrate. Times are unix milliseconds. One connection serves the whole
// process, so statements never race each other and there is no SQLITE_BUSY to handle.
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	_ "modernc.org/sqlite" // pure Go, so the daemon builds without CGo
)

// DB is the open database.
type DB struct {
	*sql.DB
}

// Open opens (creating if needed) the database at path and applies the core migrations.
// ":memory:" gives a private in-memory database for tests.
func Open(ctx context.Context, path string) (*DB, error) {
	dsn := "file:" + path + "?_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)&_pragma=synchronous(NORMAL)"
	if path == ":memory:" {
		dsn = "file::memory:?_pragma=foreign_keys(1)"
	}
	sqldb, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("store: open %s: %w", path, err)
	}
	sqldb.SetMaxOpenConns(1)
	db := &DB{sqldb}
	if err := db.Migrate(ctx, "core", coreMigrations); err != nil {
		sqldb.Close()
		return nil, err
	}
	return db, nil
}

// Migrate brings owner's tables up to date. steps is append-only: step N runs once, in its
// own transaction, and is never edited after it ships.
func (db *DB) Migrate(ctx context.Context, owner string, steps []string) error {
	if _, err := db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_versions (owner TEXT PRIMARY KEY, version INTEGER NOT NULL)`); err != nil {
		return fmt.Errorf("store: migrate %s: %w", owner, err)
	}
	var have int
	err := db.QueryRowContext(ctx, `SELECT version FROM schema_versions WHERE owner = ?`, owner).Scan(&have)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("store: migrate %s: %w", owner, err)
	}
	if have > len(steps) {
		return fmt.Errorf("store: %s is at schema version %d but this build knows %d: the database is from a newer build", owner, have, len(steps))
	}
	for v := have; v < len(steps); v++ {
		err := db.Tx(ctx, func(tx *sql.Tx) error {
			if _, err := tx.ExecContext(ctx, steps[v]); err != nil {
				return err
			}
			_, err := tx.ExecContext(ctx, `INSERT INTO schema_versions(owner, version) VALUES(?, ?) ON CONFLICT(owner) DO UPDATE SET version = excluded.version`, owner, v+1)
			return err
		})
		if err != nil {
			return fmt.Errorf("store: migrate %s to version %d: %w", owner, v+1, err)
		}
	}
	return nil
}

// Tx runs fn in a transaction, committing if it returns nil and rolling back otherwise.
func (db *DB) Tx(ctx context.Context, fn func(*sql.Tx) error) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

// Millis is t as stored: unix milliseconds.
func Millis(t time.Time) int64 { return t.UnixMilli() }

// Time is a stored time read back.
func Time(ms int64) time.Time { return time.UnixMilli(ms) }

// Get reads a key-value entry; ok is false when it isn't set.
func (db *DB) Get(ctx context.Context, key string) (value string, ok bool, err error) {
	err = db.QueryRowContext(ctx, `SELECT value FROM kv WHERE key = ?`, key).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return value, err == nil, err
}

// Set writes a key-value entry.
func (db *DB) Set(ctx context.Context, key, value string, now time.Time) error {
	_, err := db.ExecContext(ctx, `INSERT INTO kv(key, value, updated_at) VALUES(?, ?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`, key, value, Millis(now))
	return err
}

// Audit appends to the audit log: what happened, never secret values or approval codes.
// It is best-effort by design: a full disk must not turn a finished action into a failure,
// so the error is returned for logging and callers carry on.
func (db *DB) Audit(ctx context.Context, now time.Time, event string, detail map[string]any) error {
	b, err := json.Marshal(detail)
	if err != nil {
		return err
	}
	_, err = db.ExecContext(ctx, `INSERT INTO audit(at, event, detail) VALUES(?, ?, ?)`, Millis(now), event, string(b))
	return err
}

var coreMigrations = []string{
	`
CREATE TABLE kv (
  key TEXT PRIMARY KEY,
  value TEXT NOT NULL,
  updated_at INTEGER NOT NULL
);
CREATE TABLE audit (
  id INTEGER PRIMARY KEY,
  at INTEGER NOT NULL,
  event TEXT NOT NULL,
  detail TEXT NOT NULL DEFAULT '{}'
);
CREATE TABLE sessions (
  id INTEGER PRIMARY KEY,
  started_at INTEGER NOT NULL,
  last_active INTEGER NOT NULL,
  prefix_hash TEXT NOT NULL,
  private INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE messages (
  id INTEGER PRIMARY KEY,
  session_id INTEGER NOT NULL REFERENCES sessions(id),
  role TEXT NOT NULL CHECK (role IN ('user','assistant')),
  content TEXT NOT NULL,
  created_at INTEGER NOT NULL
);
CREATE INDEX messages_session ON messages(session_id, id);
CREATE TABLE approvals (
  id INTEGER PRIMARY KEY,
  code TEXT NOT NULL,
  batch INTEGER NOT NULL,
  item INTEGER NOT NULL,
  tool TEXT NOT NULL,
  input TEXT NOT NULL,
  summary TEXT NOT NULL,
  input_hash TEXT NOT NULL,
  status TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','running','done','failed','declined','expired')),
  detail TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL,
  expires_at INTEGER NOT NULL,
  expiry_told INTEGER NOT NULL DEFAULT 0,
  UNIQUE (batch, item)
);
CREATE INDEX approvals_status ON approvals(status, expires_at);
CREATE TABLE usage (
  id INTEGER PRIMARY KEY,
  at INTEGER NOT NULL,
  kind TEXT NOT NULL,
  model TEXT NOT NULL,
  input INTEGER NOT NULL,
  output INTEGER NOT NULL,
  cache_read INTEGER NOT NULL,
  cache_write INTEGER NOT NULL,
  speed TEXT NOT NULL DEFAULT ''
);
CREATE INDEX usage_at ON usage(at);
CREATE TABLE checks (
  id INTEGER PRIMARY KEY,
  at INTEGER NOT NULL,
  guard TEXT NOT NULL,
  subject TEXT NOT NULL,
  verdict TEXT NOT NULL,
  reason TEXT NOT NULL
);
CREATE TABLE outbox (
  id INTEGER PRIMARY KEY,
  at INTEGER NOT NULL,
  kind TEXT NOT NULL,
  text TEXT NOT NULL,
  delivered_at INTEGER
);
CREATE INDEX outbox_undelivered ON outbox(delivered_at) WHERE delivered_at IS NULL;
`,
	// Whether text from outside (a web page, mail, an extension's output) has entered the
	// conversation (RFC 0003).
	`ALTER TABLE sessions ADD COLUMN outside INTEGER NOT NULL DEFAULT 0`,
	// A message to the owner has a level (RFC 0016): one may wait for quiet hours to end,
	// and an urgent one is said again until it is acknowledged.
	`ALTER TABLE outbox ADD COLUMN level TEXT NOT NULL DEFAULT 'notify';
ALTER TABLE outbox ADD COLUMN held_until INTEGER;
ALTER TABLE outbox ADD COLUMN said INTEGER NOT NULL DEFAULT 0;
ALTER TABLE outbox ADD COLUMN said_at INTEGER;
ALTER TABLE outbox ADD COLUMN acked_at INTEGER;`,
}
