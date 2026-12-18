package tasks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pasiphae00/aurilis-core/internal/module"
	"github.com/pasiphae00/aurilis-core/internal/store"
	"github.com/pasiphae00/aurilis-core/internal/tool"
)

type sent struct {
	level, text string
	asks        []string
}

type world struct {
	t     *testing.T
	now   time.Time
	loc   *time.Location
	mod   module.Module
	tools map[string]tool.Tool
	ran   []string // the instructions each run was given
	sent  []sent
	told  []string
	// reply is the stand-in model.
	reply func() (Outcome, error)
}

func newWorld(t *testing.T) *world {
	t.Helper()
	ctx := context.Background()
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	// A Tuesday, 06:00 in New York.
	w := &world{t: t, loc: loc, tools: map[string]tool.Tool{}, now: time.Date(2026, 12, 8, 6, 0, 0, 0, loc)}
	w.reply = func() (Outcome, error) { return Outcome{Reply: "Two things need you."}, nil }
	w.mod, err = New(ctx, Deps{
		DB: db, Now: func() time.Time { return w.now }, Location: loc,
		Format: func(t time.Time) string { return t.In(loc).Format("Mon 2006-01-02 15:04") },
		Run: func(_ context.Context, instructions string) (Outcome, error) {
			w.ran = append(w.ran, instructions)
			return w.reply()
		},
		Report: func(_ context.Context, level, text string, asks []string) error {
			w.sent = append(w.sent, sent{level, text, asks})
			return nil
		},
		Tell: func(_ context.Context, s string) error { w.told = append(w.told, s); return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, tl := range w.mod.Tools {
		w.tools[tl.Name] = tl
	}
	return w
}

func (w *world) run(name, input string) (any, error) {
	w.t.Helper()
	return w.tools[name].Run(context.Background(), json.RawMessage(input), tool.Call{Turn: tool.Owner, Now: w.now})
}

func (w *world) tick() {
	w.t.Helper()
	if err := w.mod.Jobs[0].Run(context.Background()); err != nil {
		w.t.Fatal(err)
	}
}

func (w *world) records() string {
	w.t.Helper()
	list, err := w.mod.Records[0].List(context.Background())
	if err != nil {
		w.t.Fatal(err)
	}
	var b strings.Builder
	for _, r := range list {
		fmt.Fprintf(&b, "#%d %s | %s | %s\n", r.ID, r.Text, r.Detail, strings.Join(r.Actions, ","))
	}
	return b.String()
}

const brief = `{"name":"morning brief","text":"List what needs me today.","at":"07:30"}`

func TestATaskRunsWhenItsTimeComes(t *testing.T) {
	w := newWorld(t)
	said, err := w.tools["task_create"].Summarize(json.RawMessage(brief))
	if err != nil || !strings.Contains(said, `"morning brief", every day at 07:30:`) || !strings.Contains(said, "List what needs me today.") || !strings.Contains(said, "without asking again") {
		t.Fatalf("summary = %q (%v)", said, err)
	}
	if _, err := w.run("task_create", brief); err != nil {
		t.Fatal(err)
	}
	if got := w.records(); !strings.Contains(got, "next Tue 2026-12-08 07:30") || !strings.Contains(got, "pause,run_now") {
		t.Fatalf("records = %q", got)
	}
	w.tick()
	if len(w.ran) != 0 {
		t.Fatal("ran before its time")
	}
	w.now = time.Date(2026, 12, 8, 7, 30, 20, 0, w.loc)
	w.tick()
	if len(w.ran) != 1 || !strings.Contains(w.ran[0], "List what needs me today.") || !strings.Contains(w.ran[0], "exactly NOTHING") {
		t.Fatalf("ran = %q", w.ran)
	}
	if len(w.sent) != 1 || w.sent[0].level != "notify" || w.sent[0].text != "📋 morning brief\nTwo things need you." {
		t.Fatalf("sent = %+v", w.sent)
	}
	// Once for that time, however often the scheduler looks.
	w.tick()
	if len(w.ran) != 1 {
		t.Fatalf("ran %d times for one morning", len(w.ran))
	}
	if got := w.records(); !strings.Contains(got, "next Wed 2026-12-09 07:30") || !strings.Contains(got, "last run: reported") {
		t.Errorf("records = %q", got)
	}
}

func TestARunWithNothingToReportSaysNothing(t *testing.T) {
	w := newWorld(t)
	if _, err := w.run("task_create", `{"name":"watch","text":"Check the thing.","every_minutes":60,"alert":"urgent"}`); err != nil {
		t.Fatal(err)
	}
	for _, quiet := range []string{"NOTHING", " nothing.\n", "", "Current time is outside the window.\n\nNOTHING", "NOTHING\n\n(No new mail.)"} {
		w.reply = func() (Outcome, error) { return Outcome{Reply: quiet}, nil }
		w.now = w.now.Add(time.Hour)
		w.tick()
	}
	if len(w.ran) != 5 || len(w.sent) != 0 {
		t.Fatalf("ran %d, sent %+v", len(w.ran), w.sent)
	}
	if got := w.records(); !strings.Contains(got, "last run: nothing to report") {
		t.Errorf("records = %q", got)
	}
	// News goes at the level the owner approved; an approval the run asked for goes too,
	// even when the model had nothing to say.
	w.reply = func() (Outcome, error) { return Outcome{Reply: "It changed."}, nil }
	w.now = w.now.Add(time.Hour)
	w.tick()
	w.reply = func() (Outcome, error) { return Outcome{Reply: "NOTHING", Asks: []string{"Needs your OK"}}, nil }
	w.now = w.now.Add(time.Hour)
	w.tick()
	if len(w.sent) != 2 || w.sent[0].level != "urgent" || w.sent[1].text != "" || len(w.sent[1].asks) != 1 {
		t.Fatalf("sent = %+v", w.sent)
	}
}

func TestMissedRunsHappenOnceAndLate(t *testing.T) {
	w := newWorld(t)
	if _, err := w.run("task_create", brief); err != nil {
		t.Fatal(err)
	}
	// The machine was off for three days.
	w.now = time.Date(2026, 12, 11, 9, 0, 0, 0, w.loc)
	w.tick()
	w.tick()
	if len(w.ran) != 1 {
		t.Fatalf("ran %d times after three missed mornings", len(w.ran))
	}
	if got := w.records(); !strings.Contains(got, "next Sat 2026-12-12 07:30") {
		t.Errorf("records = %q", got)
	}
}

func TestSchedules(t *testing.T) {
	ny, _ := time.LoadLocation("America/New_York")
	tue := time.Date(2026, 12, 8, 6, 0, 0, 0, ny)
	for _, c := range []struct {
		at, days string
		every    int
		from     time.Time
		want     string
	}{
		{"07:30", "", 0, tue, "Tue 2026-12-08 07:30"},
		{"05:00", "", 0, tue, "Wed 2026-12-09 05:00"},
		{"07:30", "sat,sun", 0, tue, "Sat 2026-12-12 07:30"},
		{"07:30", "mon", 0, tue, "Mon 2026-12-14 07:30"},
		{"", "", 90, tue, "Tue 2026-12-08 07:30"},
		// Across the change to summer time the hour on the clock is kept.
		{"07:30", "", 0, time.Date(2027, 3, 13, 8, 0, 0, 0, ny), "Sun 2027-03-14 07:30"},
	} {
		if got := next(c.from, ny, c.at, c.days, c.every).In(ny).Format("Mon 2006-01-02 15:04"); got != c.want {
			t.Errorf("next(%q, %q, %d) = %s, want %s", c.at, c.days, c.every, got, c.want)
		}
	}
	for in, want := range map[string]string{
		`{"name":"x","text":"y"}`:                                     "say when it runs",
		`{"name":"x","text":"y","at":"7:30"}`:                         "HH:MM",
		`{"name":"x","text":"y","at":"07:30","every_minutes":60}`:     "not both",
		`{"name":"x","text":"y","every_minutes":5}`:                   "say when it stops",
		`{"name":"x","text":"y","every_minutes":1,"for_minutes":90}`:  "at most 60 runs",
		`{"name":"x","text":"y","every_minutes":30,"for_minutes":10}`: "never run",
		`{"name":"x","text":"y","at":"07:30","days":["funday"]}`:      "mon tue wed",
		`{"name":"x","text":"y","every_minutes":60,"days":["mon"]}`:   "days goes with at",
		`{"name":"x","text":"y","at":"07:30","alert":"loud"}`:         "info, notify, urgent",
		`{"name":"","text":"y","at":"07:30"}`:                         "name must be",
	} {
		w := newWorld(t)
		if _, err := w.run("task_create", in); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", in, err)
		}
	}
	w := newWorld(t)
	said, _ := w.tools["task_create"].Summarize(json.RawMessage(`{"name":"x","text":"y","at":"09:00","days":["fri","mon","tue","wed","thu"],"alert":"info"}`))
	if !strings.Contains(said, "every weekday at 09:00") || !strings.Contains(said, "kept for you to read later") {
		t.Errorf("summary = %q", said)
	}
}

func TestATaskThatKeepsFailingPausesItself(t *testing.T) {
	w := newWorld(t)
	if _, err := w.run("task_create", `{"name":"watch","text":"Check.","every_minutes":15}`); err != nil {
		t.Fatal(err)
	}
	w.reply = func() (Outcome, error) { return Outcome{}, errors.New("provider said: secret things") }
	for i := 0; i < 5; i++ {
		w.now = w.now.Add(15 * time.Minute)
		w.tick()
	}
	if len(w.ran) != 3 {
		t.Fatalf("ran %d times; it should have paused after 3 failures", len(w.ran))
	}
	if len(w.told) != 1 || !strings.Contains(w.told[0], "paused: it failed 3 times in a row") || strings.Contains(w.told[0], "secret") {
		t.Fatalf("told = %q", w.told)
	}
	if got := w.records(); !strings.Contains(got, "paused: it failed 3 times") || !strings.Contains(got, "| resume") || strings.Contains(got, "secret") {
		t.Errorf("records = %q", got)
	}
	// The owner resumes it from a surface: it runs at its next time, not at once.
	ctx := context.Background()
	if err := w.mod.Records[0].Act(ctx, 1, "resume"); err != nil {
		t.Fatal(err)
	}
	w.reply = func() (Outcome, error) { return Outcome{Reply: "ok"}, nil }
	w.tick()
	if len(w.ran) != 3 {
		t.Fatal("ran at once on resuming")
	}
	if err := w.mod.Records[0].Act(ctx, 1, "run_now"); err != nil {
		t.Fatal(err)
	}
	w.tick()
	if len(w.ran) != 4 {
		t.Fatal("run_now didn't run it")
	}
	if err := w.mod.Records[0].Act(ctx, 1, "pause"); err != nil {
		t.Fatal(err)
	}
	if err := w.mod.Records[0].Act(ctx, 1, "run_now"); err == nil {
		t.Error("a paused task was run")
	}
	if err := w.mod.Records[0].Delete(ctx, 1); err != nil {
		t.Fatal(err)
	}
	if got := w.records(); got != "" {
		t.Errorf("records after delete = %q", got)
	}
	if err := w.mod.Records[0].Act(ctx, 1, "resume"); err == nil {
		t.Error("a deleted task was resumed")
	}
}

func TestOnlyTheOwnerSetsOneUp(t *testing.T) {
	w := newWorld(t)
	for _, name := range []string{"task_create", "task_resume"} {
		tl := w.tools[name]
		if !tl.OwnerOnly || tl.Approval != tool.Always || !tl.Acts {
			t.Errorf("%s: owner only %v, approval %v, acts %v", name, tl.OwnerOnly, tl.Approval, tl.Acts)
		}
	}
	if !w.tools["task_pause"].OwnerOnly {
		t.Error("task_pause can be called outside the owner's turn")
	}
}

// "For the next 30 minutes, every minute": the task stops by itself, and nobody has to
// remember to pause it.
func TestATaskGivenAnEndStopsByItself(t *testing.T) {
	w := newWorld(t)
	in := `{"name":"price","text":"Say the price.","every_minutes":1,"for_minutes":3}`
	said, _ := w.tools["task_create"].Summarize(json.RawMessage(in))
	if !strings.Contains(said, "every minute:") || !strings.Contains(said, "It stops by itself 3 minutes after you approve it.") {
		t.Fatalf("summary = %q", said)
	}
	if _, err := w.run("task_create", in); err != nil {
		t.Fatal(err)
	}
	if got := w.records(); !strings.Contains(got, "stops at Tue 2026-12-08 06:03") {
		t.Fatalf("records = %q", got)
	}
	start := w.now
	// The scheduler looks every 30 seconds, and a little late each time.
	for s := 20; s <= 600; s += 30 {
		w.now = start.Add(time.Duration(s) * time.Second)
		w.tick()
	}
	if len(w.ran) != 3 || len(w.sent) != 3 {
		t.Fatalf("ran %d times and sent %d, want 3 of each", len(w.ran), len(w.sent))
	}
	if strings.Contains(w.sent[1].text, "last run") || !strings.HasSuffix(w.sent[2].text, "That was this task's last run. It has stopped.") {
		t.Errorf("sent = %+v", w.sent)
	}
	if got := w.records(); got != "" {
		t.Errorf("a finished task is still listed: %q", got)
	}

	// After a number of runs.
	w = newWorld(t)
	if _, err := w.run("task_create", `{"name":"brief","text":"x","at":"07:30","runs":2}`); err != nil {
		t.Fatal(err)
	}
	if got := w.records(); !strings.Contains(got, "stops after 2 runs more") {
		t.Fatalf("records = %q", got)
	}
	for d := 0; d < 5; d++ {
		w.now = time.Date(2026, 12, 8+d, 7, 31, 0, 0, w.loc)
		w.tick()
	}
	if len(w.ran) != 2 {
		t.Fatalf("ran %d times, want 2", len(w.ran))
	}

	// Its end passed while the machine was off: it goes without a stale run.
	w = newWorld(t)
	if _, err := w.run("task_create", `{"name":"p","text":"x","every_minutes":15,"for_minutes":60}`); err != nil {
		t.Fatal(err)
	}
	w.now = w.now.Add(9 * time.Hour)
	w.tick()
	if len(w.ran) != 0 || w.records() != "" {
		t.Fatalf("ran %d times after its end; records %q", len(w.ran), w.records())
	}
}
