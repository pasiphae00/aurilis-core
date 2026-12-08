package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestOpenMigrateAndKV(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "a.db")
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	now := time.UnixMilli(1_700_000_000_000)
	if err := db.Set(ctx, "k", "v", now); err != nil {
		t.Fatal(err)
	}
	steps := []string{`CREATE TABLE m (x INTEGER)`}
	if err := db.Migrate(ctx, "mod", steps); err != nil {
		t.Fatal(err)
	}
	db.Close()

	// Reopening applies nothing twice and keeps the data.
	db, err = Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.Migrate(ctx, "mod", append(steps, `ALTER TABLE m ADD COLUMN y INTEGER`)); err != nil {
		t.Fatal(err)
	}
	if v, ok, err := db.Get(ctx, "k"); err != nil || !ok || v != "v" {
		t.Fatalf("Get = %q %v %v", v, ok, err)
	}
	if _, ok, _ := db.Get(ctx, "missing"); ok {
		t.Fatal("missing key reported present")
	}
	if err := db.Migrate(ctx, "mod", steps); err == nil {
		t.Fatal("a database newer than the build must be refused")
	}
	if err := db.Audit(ctx, now, "test.event", map[string]any{"n": 1}); err != nil {
		t.Fatal(err)
	}
}
