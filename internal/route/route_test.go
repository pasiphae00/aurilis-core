package route

import (
	"context"
	"testing"
	"time"

	"github.com/pasiphae00/pasiphae-aurilis/internal/llm"
	"github.com/pasiphae00/pasiphae-aurilis/internal/store"
)

func TestModesLapseAndFastBackoff(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	r, err := New(db, []Profile{
		{Name: "standard", Model: "s", Advisor: "o"},
		{Name: "fast", Model: "o", Speed: llm.Fast, Lapse: 24 * time.Hour},
	}, "standard")
	if err != nil {
		t.Fatal(err)
	}
	now := time.UnixMilli(1_700_000_000_000)
	if _, p := r.Current(ctx, now); p.Name != "standard" {
		t.Fatalf("default = %+v", p)
	}
	if _, _, err := r.Set(ctx, now, "nope", 0); err == nil {
		t.Fatal("an unknown mode must be refused")
	}
	s, _, err := r.Set(ctx, now, "fast", 0)
	if err != nil || !s.Until.Equal(now.Add(24*time.Hour)) {
		t.Fatalf("set: %+v %v", s, err)
	}
	if p := r.For(ctx, now, true); p.Model != "o" || p.Speed != llm.Fast {
		t.Fatalf("owner turn = %+v", p)
	}
	// Work nobody waits on never runs in a costly mode.
	if p := r.For(ctx, now, false); p.Name != "standard" || p.Speed != llm.Standard {
		t.Fatalf("task turn = %+v", p)
	}
	r.FastLimited(now)
	if p := r.For(ctx, now.Add(time.Minute), true); p.Speed != llm.Standard || p.Model != "o" {
		t.Fatalf("rate limited fast = %+v", p)
	}
	if p := r.For(ctx, now.Add(fastBackoff+time.Minute), true); p.Speed != llm.Fast {
		t.Fatalf("fast didn't come back: %+v", p)
	}
	if _, p := r.Current(ctx, now.Add(25*time.Hour)); p.Name != "standard" {
		t.Fatalf("mode didn't lapse: %+v", p)
	}
	if _, err := New(db, []Profile{{Name: "a", Model: "m", Lapse: time.Hour}}, "a"); err == nil {
		t.Fatal("a default that lapses must be refused")
	}
}
