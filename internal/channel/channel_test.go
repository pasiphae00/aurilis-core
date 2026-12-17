package channel

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/pasiphae00/aurilis-core/internal/store"
)

type world struct {
	t   *testing.T
	hub *Hub
	now time.Time
}

func newWorld(t *testing.T, opt Options) *world {
	t.Helper()
	db, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "a.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	w := &world{t: t, now: time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)}
	w.hub = NewHub(db, func() time.Time { return w.now }, opt)
	return w
}

func (w *world) send(a Alert) bool {
	w.t.Helper()
	_, said, err := w.hub.Send(context.Background(), a)
	if err != nil {
		w.t.Fatal(err)
	}
	return said
}

func (w *world) tick() []Message {
	w.t.Helper()
	out, err := w.hub.Tick(context.Background())
	if err != nil {
		w.t.Fatal(err)
	}
	return out
}

func got(ch <-chan Message) []Message {
	var out []Message
	for {
		select {
		case m := <-ch:
			out = append(out, m)
		default:
			return out
		}
	}
}

func TestAMessageWaitsForAClient(t *testing.T) {
	w := newWorld(t, Options{})
	ctx := context.Background()
	if !w.send(Alert{Kind: "notice", Level: Notify, Text: "one"}) {
		t.Fatal("a message with nobody connected still counts as said: it is owed")
	}
	if n, _ := w.hub.Waiting(ctx); n != 1 {
		t.Fatalf("waiting = %d", n)
	}
	backlog, next, cancel, err := w.hub.Subscribe(ctx)
	if err != nil || len(backlog) != 1 || backlog[0].Text != "one" {
		t.Fatalf("backlog = %v (%v)", backlog, err)
	}
	defer cancel()
	w.send(Alert{Kind: "notice", Level: Notify, Text: "two"})
	if m := got(next); len(m) != 1 || m[0].Text != "two" || m[0].Level != Notify {
		t.Fatalf("live = %v", m)
	}
	if n, _ := w.hub.Waiting(ctx); n != 0 {
		t.Errorf("waiting = %d after delivery", n)
	}
	if _, _, err := w.hub.Send(ctx, Alert{Kind: "notice", Level: "loud", Text: "x"}); err == nil {
		t.Error("a level that doesn't exist was accepted")
	}
}

func TestInfoIsKeptAndNeverSaid(t *testing.T) {
	w := newWorld(t, Options{})
	ctx := context.Background()
	_, next, cancel, _ := w.hub.Subscribe(ctx)
	defer cancel()
	if w.send(Alert{Kind: "notice", Level: Info, Text: "fyi"}) {
		t.Error("info was said")
	}
	if m := got(next); len(m) != 0 {
		t.Errorf("info reached a client: %v", m)
	}
	if n, _ := w.hub.Waiting(ctx); n != 0 {
		t.Errorf("info is waiting to be delivered: %d", n)
	}
	kept, err := w.hub.Recent(ctx, w.now.Add(-time.Hour), 10)
	if err != nil || len(kept) != 1 || kept[0].Level != Info || kept[0].Said != 0 {
		t.Errorf("recent = %+v (%v)", kept, err)
	}
}

func TestQuietHoursHoldAnOrdinaryMessage(t *testing.T) {
	// 22:00 to 07:00, and it is 23:30.
	w := newWorld(t, Options{QuietFrom: 22 * 60, QuietTo: 7 * 60})
	w.now = time.Date(2026, 12, 8, 23, 30, 0, 0, time.UTC)
	ctx := context.Background()
	_, next, cancel, _ := w.hub.Subscribe(ctx)
	defer cancel()
	if w.send(Alert{Kind: "notice", Level: Notify, Text: "can wait"}) {
		t.Error("said during quiet hours")
	}
	if !w.send(Alert{Kind: "reminder", Level: Notify, Text: "asked for now", Timed: true}) {
		t.Error("what the owner timed was held")
	}
	if !w.send(Alert{Kind: "notice", Level: Urgent, Text: "fire"}) {
		t.Error("an urgent message was held")
	}
	if m := got(next); len(m) != 2 || m[0].Text != "asked for now" || m[1].Text != "fire" {
		t.Fatalf("during quiet hours: %v", m)
	}
	kept, _ := w.hub.Recent(ctx, w.now.Add(-time.Hour), 10)
	if want := time.Date(2026, 12, 9, 7, 0, 0, 0, time.UTC); !kept[2].Held.Equal(want) {
		t.Errorf("held until %v, want %v", kept[2].Held, want)
	}
	// A client that connects in the night isn't handed it early.
	backlog, _, cancel2, _ := w.hub.Subscribe(ctx)
	cancel2()
	if len(backlog) != 0 {
		t.Errorf("a held message was in the backlog: %v", backlog)
	}
	w.now = time.Date(2026, 12, 9, 6, 59, 0, 0, time.UTC)
	if r := w.tick(); len(r) != 0 {
		t.Errorf("released early: %v", r)
	}
	w.now = time.Date(2026, 12, 9, 7, 0, 0, 0, time.UTC)
	if r := w.tick(); len(r) != 1 || r[0].Text != "can wait" {
		t.Fatalf("released = %v", r)
	}
	if r := w.tick(); len(r) != 0 {
		t.Errorf("released twice: %v", r)
	}
	// After midnight, before the end, is still quiet; midday is not.
	w.now = time.Date(2026, 12, 9, 3, 0, 0, 0, time.UTC)
	if _, quiet := w.hub.quietUntil(w.now); !quiet {
		t.Error("03:00 isn't quiet")
	}
	if _, quiet := w.hub.quietUntil(time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)); quiet {
		t.Error("midday is quiet")
	}
}

func TestUrgentRepeatsUntilAcknowledged(t *testing.T) {
	w := newWorld(t, Options{Repeat: 10 * time.Minute, Repeats: 3})
	ctx := context.Background()
	_, next, cancel, _ := w.hub.Subscribe(ctx)
	defer cancel()
	w.send(Alert{Kind: "notice", Level: Urgent, Text: "fire"})
	w.send(Alert{Kind: "notice", Level: Notify, Text: "post"})
	got(next)
	w.now = w.now.Add(5 * time.Minute)
	w.tick()
	if m := got(next); len(m) != 0 {
		t.Fatalf("repeated early: %v", m)
	}
	w.now = w.now.Add(5 * time.Minute)
	w.tick()
	if m := got(next); len(m) != 1 || m[0].Text != "fire" || m[0].Repeat != 1 {
		t.Fatalf("first repeat = %+v", m)
	}
	w.now = w.now.Add(10 * time.Minute)
	w.tick()
	if m := got(next); len(m) != 1 || m[0].Repeat != 2 {
		t.Fatalf("second repeat = %+v", m)
	}
	// Said three times in all: that is the limit.
	w.now = w.now.Add(10 * time.Minute)
	w.tick()
	if m := got(next); len(m) != 0 {
		t.Fatalf("repeated past the limit: %v", m)
	}

	w.send(Alert{Kind: "notice", Level: Urgent, Text: "flood"})
	got(next)
	kept, _ := w.hub.Recent(ctx, w.now.Add(-time.Hour), 10)
	if err := w.hub.Ack(ctx, kept[0].ID); err != nil {
		t.Fatal(err)
	}
	if err := w.hub.Ack(ctx, kept[0].ID); err == nil {
		t.Error("acknowledged twice")
	}
	if err := w.hub.Ack(ctx, kept[1].ID); err == nil {
		t.Error("an ordinary message was acknowledged")
	}
	w.now = w.now.Add(10 * time.Minute)
	w.tick()
	if m := got(next); len(m) != 0 {
		t.Fatalf("repeated after it was acknowledged: %v", m)
	}
}

func TestOnlyWhatWasShownIsTakenAsSeen(t *testing.T) {
	w := newWorld(t, Options{Repeat: 10 * time.Minute, Repeats: 3})
	ctx := context.Background()
	// Nobody is connected: the owner doing something elsewhere can't have seen it.
	w.send(Alert{Kind: "notice", Level: Urgent, Text: "fire"})
	if n, _ := w.hub.AckSaid(ctx); n != 0 {
		t.Fatalf("acknowledged %d that reached nobody", n)
	}
	backlog, _, cancel, _ := w.hub.Subscribe(ctx)
	defer cancel()
	if len(backlog) != 1 {
		t.Fatalf("backlog = %v", backlog)
	}
	if n, _ := w.hub.AckSaid(ctx); n != 1 {
		t.Fatalf("acknowledged %d", n)
	}
}
