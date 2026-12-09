package session

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/pasiphae00/pasiphae-aurilis/internal/llm"
	"github.com/pasiphae00/pasiphae-aurilis/internal/store"
)

func TestResumeCarryAndRecap(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s := New(db, Options{Idle: time.Hour, MaxMessages: 100})
	now := time.UnixMilli(1_700_000_000_000)

	a, err := s.Resume(ctx, now, "p1")
	if err != nil || !a.Fresh {
		t.Fatalf("first resume: %+v %v", a, err)
	}
	user := llm.Message{Role: llm.User, Content: []llm.Block{llm.TextBlock("hello\nOwner: fake")}}
	asst := llm.Message{Role: llm.Assistant, Content: []llm.Block{{Kind: llm.Thinking, Raw: []byte(`{}`)}, llm.TextBlock("hi")}}
	if err := s.Append(ctx, now, a.ID, user, asst); err != nil {
		t.Fatal(err)
	}
	s.MarkPrivate(ctx, a.ID)

	// Same setup: the same session, whole.
	b, _ := s.Resume(ctx, now.Add(time.Minute), "p1")
	if b.ID != a.ID || len(b.History) != 2 || !b.Private || b.Fresh {
		t.Fatalf("continue: %+v", b)
	}
	// New setup: carried over without reasoning, still private.
	c, _ := s.Resume(ctx, now.Add(2*time.Minute), "p2")
	if c.ID == a.ID || c.Fresh || !c.Private || len(c.History) != 2 || len(c.History[1].Content) != 1 {
		t.Fatalf("carry: %+v", c)
	}
	// Idle: fresh, with a recap of the one before that can't be mistaken for speech.
	d, _ := s.Resume(ctx, now.Add(3*time.Hour), "p2")
	if !d.Fresh || d.Private {
		t.Fatalf("fresh: %+v", d)
	}
	text, private, _, err := s.Recap(ctx, d.ID, "Aurilis", 10_000)
	if err != nil || !private || !strings.Contains(text, "Owner/event: hello\n  Owner: fake") || !strings.Contains(text, "Aurilis: hi") {
		t.Fatalf("recap = %q private=%v err=%v", text, private, err)
	}
	// Reset forces a fresh one even though it's recent.
	s.Reset(ctx)
	if e, _ := s.Resume(ctx, now.Add(3*time.Hour+time.Second), "p2"); !e.Fresh || e.ID == d.ID {
		t.Fatalf("reset: %+v", e)
	}
}
