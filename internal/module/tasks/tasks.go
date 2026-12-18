// Package tasks runs work the owner asked for on a schedule (RFC 0016): "every morning at
// 7:30, tell me what needs me today".
//
// A task is set up in the conversation and approved once. After that code decides when it
// runs; each run is a turn of its own, outside the owner's conversation, and what it
// reports is sent to the owner at the level they approved. A run that has nothing to
// report says nothing.
package tasks

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/pasiphae00/aurilis-core/internal/module"
	"github.com/pasiphae00/aurilis-core/internal/sched"
	"github.com/pasiphae00/aurilis-core/internal/store"
	"github.com/pasiphae00/aurilis-core/internal/textsafe"
	"github.com/pasiphae00/aurilis-core/internal/tool"
)

const (
	maxTasks    = 20
	maxText     = 2000
	maxName     = 60
	minEvery    = 15              // minutes between runs of a task with no end
	minBounded  = 1               // minutes between runs of a task that ends by itself
	maxShort    = 60              // runs a task may make in all at less than minEvery apart
	maxFor      = 366 * 24 * 60   // minutes a task may be told to last
	maxRuns     = 1000            // runs a task may be told to stop after
	endGrace    = 2 * time.Minute // how late past its end a task's last run may start
	maxEvery    = 7 * 24 * 60     // minutes
	maxFailures = 3               // runs that fail in a row before a task pauses itself
	runTime     = 5 * time.Minute // how long one run may take
	// Nothing is the whole of a run's reply when there is nothing the owner needs to hear.
	Nothing = "NOTHING"
)

var migrations = []string{
	`CREATE TABLE tasks (
  id INTEGER PRIMARY KEY,
  name TEXT NOT NULL,
  text TEXT NOT NULL,
  at TEXT NOT NULL DEFAULT '',
  days TEXT NOT NULL DEFAULT '',
  every INTEGER NOT NULL DEFAULT 0,
  alert TEXT NOT NULL DEFAULT 'notify',
  status TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('active','paused','deleted')),
  why TEXT NOT NULL DEFAULT '',
  failures INTEGER NOT NULL DEFAULT 0,
  next_at INTEGER NOT NULL,
  created_at INTEGER NOT NULL
);
CREATE TABLE task_runs (
  id INTEGER PRIMARY KEY,
  task_id INTEGER NOT NULL REFERENCES tasks(id),
  at INTEGER NOT NULL,
  ok INTEGER NOT NULL,
  outcome TEXT NOT NULL
);
CREATE INDEX task_runs_task ON task_runs(task_id, id);`,
	// A task may end by itself: at a time, after a number of runs, or whichever is first.
	// One that has ended is kept as deleted, with why it went.
	`ALTER TABLE tasks ADD COLUMN ends_at INTEGER NOT NULL DEFAULT 0;
ALTER TABLE tasks ADD COLUMN max_runs INTEGER NOT NULL DEFAULT 0;
ALTER TABLE tasks ADD COLUMN ran INTEGER NOT NULL DEFAULT 0;`,
}

// Outcome is what one run produced.
type Outcome struct {
	Reply   string   // what the model wrote for the owner
	Notices []string // what the daemon's code added
	Asks    []string // approval requests the run opened
}

// Deps is what the module needs from the daemon.
type Deps struct {
	DB       *store.DB
	Now      func() time.Time
	Location *time.Location
	Format   func(time.Time) string
	// Run carries out a task's instructions as a turn of its own.
	Run func(ctx context.Context, instructions string) (Outcome, error)
	// Report sends the owner what a run found, at a level, and its approval requests.
	Report func(ctx context.Context, level, text string, asks []string) error
	// Tell says something about a task itself (it paused) to the owner.
	Tell    func(ctx context.Context, text string) error
	Changed func()
}

type createIn struct {
	Name         string   `json:"name" jsonschema:"description=A few words the owner will know it by: morning brief."`
	Text         string   `json:"text" jsonschema:"description=What to do on each run\\, written as instructions to yourself\\, complete enough to follow with no memory of this conversation: what to look at\\, with which tools\\, and what to report. The owner reads this exact text before approving."`
	At           string   `json:"at,omitempty" jsonschema:"description=A time of day in the owner's timezone\\, as HH:MM (07:30)\\, for a task that runs once on each day it runs. Give this or every_minutes\\, not both."`
	Days         []string `json:"days,omitempty" jsonschema:"description=With at: the days it runs\\, from mon tue wed thu fri sat sun. Leave out for every day."`
	EveryMinutes int      `json:"every_minutes,omitempty" jsonschema:"description=For a task that runs on an interval: how many minutes between runs. At least 15 for a task with no end; a task that ends by itself (for_minutes or runs) may run as often as every minute\\, for at most 60 runs in all. Each run costs a model turn\\, so prefer the longest interval that does the job."`
	ForMinutes   int      `json:"for_minutes,omitempty" jsonschema:"description=For a task that should stop by itself after a while (for the next hour\\, for the rest of today): how many minutes it lasts\\, counted from when the owner approves it. It stops with no one having to pause it."`
	Runs         int      `json:"runs,omitempty" jsonschema:"description=For a task that should stop by itself after a number of runs (the next three mornings): how many. With for_minutes too\\, it stops at whichever comes first."`
	Alert        string   `json:"alert,omitempty" jsonschema:"description=How the owner is sent what a run reports. notify (the default): once\\, after their quiet hours if it lands in them. info: not said\\, kept for them to read later. urgent: at once and again until acknowledged; only if the owner asked to be interrupted."`
}

var (
	atRe   = regexp.MustCompile(`^([01]\d|2[0-3]):([0-5]\d)$`)
	dayIdx = map[string]time.Weekday{"sun": time.Sunday, "mon": time.Monday, "tue": time.Tuesday, "wed": time.Wednesday, "thu": time.Thursday, "fri": time.Friday, "sat": time.Saturday}
	week   = []string{"mon", "tue", "wed", "thu", "fri", "sat", "sun"}
)

func (in *createIn) Validate() error {
	in.Name = strings.TrimSpace(textsafe.OneLine(in.Name))
	in.Text = strings.TrimSpace(in.Text)
	if in.Name == "" || len(in.Name) > maxName {
		return fmt.Errorf("name must be 1 to %d characters", maxName)
	}
	if in.Text == "" || len(in.Text) > maxText {
		return fmt.Errorf("text must be 1 to %d characters", maxText)
	}
	switch {
	case in.At != "" && in.EveryMinutes != 0:
		return errors.New("give at or every_minutes, not both")
	case in.At != "":
		if !atRe.MatchString(in.At) {
			return errors.New("at is a time of day as HH:MM, like 07:30")
		}
	case in.EveryMinutes != 0:
		if in.EveryMinutes < minBounded || in.EveryMinutes > maxEvery {
			return fmt.Errorf("every_minutes must be between %d and %d", minBounded, maxEvery)
		}
		if in.EveryMinutes < minEvery {
			// Often is allowed only for a while: the task says when it stops, and the
			// runs it can make in all are few.
			n := in.Runs
			if byTime := in.ForMinutes / in.EveryMinutes; in.ForMinutes > 0 && (n == 0 || byTime < n) {
				n = byTime
			}
			if n == 0 {
				return fmt.Errorf("a task with no end runs at most every %d minutes; to run more often, say when it stops with for_minutes or runs", minEvery)
			}
			if n > maxShort {
				return fmt.Errorf("a task that runs more often than every %d minutes makes at most %d runs in all; this one would make %d", minEvery, maxShort, n)
			}
		}
		if len(in.Days) > 0 {
			return errors.New("days goes with at")
		}
	default:
		return errors.New("say when it runs: at (a time of day) or every_minutes")
	}
	if in.ForMinutes < 0 || in.ForMinutes > maxFor {
		return fmt.Errorf("for_minutes must be between 1 and %d", maxFor)
	}
	if in.Runs < 0 || in.Runs > maxRuns {
		return fmt.Errorf("runs must be between 1 and %d", maxRuns)
	}
	if in.EveryMinutes > 0 && in.ForMinutes > 0 && in.ForMinutes < in.EveryMinutes {
		return errors.New("for_minutes is shorter than every_minutes: it would never run")
	}
	// Days are kept in the order of the week, each once.
	seen := map[string]bool{}
	for _, d := range in.Days {
		d = strings.ToLower(strings.TrimSpace(d))
		if _, ok := dayIdx[d]; !ok {
			return errors.New("days are from: mon tue wed thu fri sat sun")
		}
		seen[d] = true
	}
	in.Days = in.Days[:0]
	for _, d := range week {
		if seen[d] {
			in.Days = append(in.Days, d)
		}
	}
	if len(in.Days) == 7 {
		in.Days = nil
	}
	if in.Alert == "" {
		in.Alert = "notify"
	}
	if in.Alert != "info" && in.Alert != "notify" && in.Alert != "urgent" {
		return errors.New("alert is one of: info, notify, urgent")
	}
	return nil
}

type idIn struct {
	ID int64 `json:"id" jsonschema:"description=The task's id\\, from task_list."`
}

type listIn struct{}

// when is a schedule in words.
func when(at, days string, every int) string {
	if every > 0 {
		switch {
		case every%1440 == 0 && every > 1440:
			return fmt.Sprintf("every %d days", every/1440)
		case every == 1440:
			return "every 24 hours"
		case every%60 == 0 && every > 60:
			return fmt.Sprintf("every %d hours", every/60)
		case every == 60:
			return "every hour"
		case every == 1:
			return "every minute"
		}
		return fmt.Sprintf("every %d minutes", every)
	}
	switch days {
	case "":
		return "every day at " + at
	case "mon,tue,wed,thu,fri":
		return "every weekday at " + at
	case "sat,sun":
		return "at weekends at " + at
	}
	return "every " + strings.ReplaceAll(days, ",", ", ") + " at " + at
}

// span is a length of time in words.
func span(minutes int) string {
	switch {
	case minutes%1440 == 0:
		return plural(minutes/1440, "day")
	case minutes%60 == 0:
		return plural(minutes/60, "hour")
	}
	return plural(minutes, "minute")
}

func plural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return fmt.Sprintf("%d %ss", n, word)
}

// stops is when a task being set up will end by itself, as the owner reads it.
func stops(forMinutes, runs int) string {
	switch {
	case forMinutes > 0 && runs > 0:
		return fmt.Sprintf("It stops by itself %s after you approve it or after %s, whichever is first.", span(forMinutes), plural(runs, "run"))
	case forMinutes > 0:
		return fmt.Sprintf("It stops by itself %s after you approve it.", span(forMinutes))
	case runs > 0:
		return fmt.Sprintf("It stops by itself after %s.", plural(runs, "run"))
	}
	return "It runs until you stop it."
}

// how is where a run's report goes, in words.
func how(alert string) string {
	switch alert {
	case "info":
		return "What it reports is kept for you to read later, and not said."
	case "urgent":
		return "What it reports is said at once, even in quiet hours, and again until you acknowledge it."
	}
	return "What it reports is sent to you as a message."
}

// next is the first run after a time. A task on an interval runs that long after; one at
// a time of day runs at the next such time on a day it runs, in the owner's timezone.
func next(after time.Time, loc *time.Location, at, days string, every int) time.Time {
	if every > 0 {
		return after.Add(time.Duration(every) * time.Minute)
	}
	h, _ := strconv.Atoi(at[:2])
	m, _ := strconv.Atoi(at[3:])
	local := after.In(loc)
	for d := 0; d <= 7; d++ {
		// time.Date settles a time that a clock change skips or repeats.
		t := time.Date(local.Year(), local.Month(), local.Day()+d, h, m, 0, 0, loc)
		if !t.After(after) {
			continue
		}
		if days == "" || strings.Contains(days, strings.ToLower(t.Weekday().String()[:3])) {
			return t
		}
	}
	return after.Add(24 * time.Hour) // not reached: some day of the week always matches
}

// Task is one task as listed.
type Task struct {
	ID      int64  `json:"id"`
	Name    string `json:"name"`
	When    string `json:"when"`
	Text    string `json:"text"`
	Alert   string `json:"alert"`
	Status  string `json:"status"`
	Next    string `json:"next,omitempty"`
	Last    string `json:"last,omitempty"` // how the latest run went
	Paused  string `json:"paused_because,omitempty"`
	Ends    string `json:"ends,omitempty"`      // when it stops by itself
	Left    int    `json:"runs_left,omitempty"` // runs before it stops by itself
	endsAt  time.Time
	maxRuns int
	ran     int
	last    bool // this run is the one it stops after
	nextAt  time.Time
	at      string
	days    string
	every   int
	failure int
}

type engine struct{ d Deps }

// New builds the module, creating its tables if needed.
func New(ctx context.Context, d Deps) (module.Module, error) {
	if err := d.DB.Migrate(ctx, "tasks", migrations); err != nil {
		return module.Module{}, err
	}
	if d.Location == nil {
		d.Location = time.UTC
	}
	e := &engine{d: d}
	return module.Module{
		Name: "tasks",
		Records: []module.Records{{
			Name:  "tasks",
			About: "Work the assistant does on a schedule, without being asked each time. What a run reports is under alerts.",
			List: func(ctx context.Context) ([]module.Record, error) {
				all, err := e.list(ctx)
				out := make([]module.Record, len(all))
				for i, t := range all {
					r := module.Record{ID: t.ID, Text: fmt.Sprintf("%s, %s: %s", t.Name, t.When, t.Text)}
					var detail []string
					if t.Status == "paused" {
						detail = append(detail, "paused"+ifSet(": ", t.Paused))
						r.Actions = []string{"resume"}
					} else {
						detail = append(detail, "next "+t.Next)
						r.Actions = []string{"pause", "run_now"}
					}
					if end := t.end(); end != "" {
						detail = append(detail, "stops "+end)
					}
					if t.Last != "" {
						detail = append(detail, "last run: "+t.Last)
					}
					r.Detail = strings.Join(detail, " · ")
					out[i] = r
				}
				return out, err
			},
			Delete: func(ctx context.Context, id int64) error {
				return e.set(ctx, id, "status != 'deleted'", "status = 'deleted'", "no task %d")
			},
			Act: func(ctx context.Context, id int64, action string) error {
				switch action {
				case "pause":
					return e.pause(ctx, id, "")
				case "resume":
					return e.resume(ctx, id)
				case "run_now":
					return e.set(ctx, id, "status = 'active'", fmt.Sprintf("next_at = %d", store.Millis(d.Now())), "no active task %d")
				}
				return fmt.Errorf("a task can't be told to %q", action)
			},
		}},
		Tools: []tool.Tool{
			tool.Must(tool.Spec[createIn]{
				Name:        "task_create",
				Description: "Set up a task that runs on a schedule from now on: at a time of day, or on an interval. Each run is a fresh turn with your tools and no memory of this conversation, and its reply is sent to the owner; a run with nothing to report sends nothing. Use it when the owner asks for something regularly (a morning brief, a daily check of something), for good or for a while: a task given for_minutes or runs stops by itself, so never set a reminder to stop one. Not for a one-off at a set time: that is a reminder.",
				// The owner approves the task itself, always, and only they can ask for one:
				// it will run later, with tools, and nobody watching.
				Approval:  tool.Always,
				OwnerOnly: true,
				Acts:      true,
				Evidence:  tool.State,
				Summary: func(in createIn) string {
					return fmt.Sprintf("A scheduled task, run without asking again:\n%q, %s:\n%s\n\n%s %s Each run is a turn of the model with your tools and costs what a turn costs. Anything it wants to do that needs your OK still asks you. Stop it any time: aurilis records tasks",
						in.Name, when(in.At, strings.Join(in.Days, ","), in.EveryMinutes), in.Text, stops(in.ForMinutes, in.Runs), how(in.Alert))
				},
				Run: func(ctx context.Context, in createIn, c tool.Call) (any, error) {
					var n int
					if err := d.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM tasks WHERE status != 'deleted'`).Scan(&n); err != nil {
						return nil, err
					}
					if n >= maxTasks {
						return nil, fmt.Errorf("there are already %d tasks; delete one first", n)
					}
					days := strings.Join(in.Days, ",")
					first := next(c.Now, d.Location, in.At, days, in.EveryMinutes)
					var ends int64
					out := map[string]any{"runs": when(in.At, days, in.EveryMinutes), "first_run": d.Format(first)}
					if in.ForMinutes > 0 {
						end := c.Now.Add(time.Duration(in.ForMinutes) * time.Minute)
						if first.After(end) {
							return nil, fmt.Errorf("it would stop at %s, before its first run at %s", d.Format(end), d.Format(first))
						}
						ends, out["stops_by_itself"] = store.Millis(end), d.Format(end)
					}
					if in.Runs > 0 {
						out["stops_after_runs"] = in.Runs
					}
					res, err := d.DB.ExecContext(ctx, `INSERT INTO tasks(name, text, at, days, every, alert, next_at, created_at, ends_at, max_runs) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
						in.Name, in.Text, in.At, days, in.EveryMinutes, in.Alert, store.Millis(first), store.Millis(c.Now), ends, in.Runs)
					if err != nil {
						return nil, err
					}
					id, err := res.LastInsertId()
					out["id"] = id
					e.changed()
					return out, err
				},
			}),
			tool.Must(tool.Spec[listIn]{
				Name:        "task_list",
				Description: "List the scheduled tasks: what each does, when it runs next, and how its last run went.",
				Run:         func(ctx context.Context, _ listIn, _ tool.Call) (any, error) { return e.list(ctx) },
			}),
			tool.Must(tool.Spec[idIn]{
				Name:        "task_pause",
				Description: "Pause a scheduled task, by id. It doesn't run until the owner resumes it.",
				OwnerOnly:   true,
				Evidence:    tool.State,
				Run: func(ctx context.Context, in idIn, _ tool.Call) (any, error) {
					if err := e.pause(ctx, in.ID, ""); err != nil {
						return nil, err
					}
					return map[string]any{"paused": true}, nil
				},
			}),
			tool.Must(tool.Spec[idIn]{
				Name:        "task_resume",
				Description: "Resume a paused scheduled task, by id.",
				// Starting something that runs unattended is the owner's to approve.
				Approval:  tool.Always,
				OwnerOnly: true,
				Acts:      true,
				Evidence:  tool.State,
				Summary: func(in idIn) string {
					return fmt.Sprintf("Resume scheduled task #%d: it runs again on its schedule, without asking.", in.ID)
				},
				Run: func(ctx context.Context, in idIn, _ tool.Call) (any, error) {
					if err := e.resume(ctx, in.ID); err != nil {
						return nil, err
					}
					return map[string]any{"resumed": true}, nil
				},
			}),
		},
		Jobs: []sched.Job{{Name: "tasks", Every: 30 * time.Second, Run: e.due}},
	}, nil
}

func ifSet(prefix, s string) string {
	if s == "" {
		return ""
	}
	return prefix + s
}

func (e *engine) changed() {
	if e.d.Changed != nil {
		e.d.Changed()
	}
}

// set changes one task that matches a condition, or says there is none.
func (e *engine) set(ctx context.Context, id int64, where, change, none string) error {
	res, err := e.d.DB.ExecContext(ctx, `UPDATE tasks SET `+change+` WHERE id = ? AND `+where, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf(none, id)
	}
	e.changed()
	return nil
}

func (e *engine) pause(ctx context.Context, id int64, why string) error {
	res, err := e.d.DB.ExecContext(ctx, `UPDATE tasks SET status = 'paused', why = ? WHERE id = ? AND status = 'active'`, why, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("no active task %d", id)
	}
	e.changed()
	return nil
}

// resume starts a paused task again. Its next run is the next one its schedule gives from
// now: runs missed while it was paused are not made up.
func (e *engine) resume(ctx context.Context, id int64) error {
	var at, days string
	var every int
	err := e.d.DB.QueryRowContext(ctx, `SELECT at, days, every FROM tasks WHERE id = ? AND status = 'paused'`, id).Scan(&at, &days, &every)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("no paused task %d", id)
	}
	if err != nil {
		return err
	}
	return e.set(ctx, id, "status = 'paused'",
		fmt.Sprintf("status = 'active', why = '', failures = 0, next_at = %d", store.Millis(next(e.d.Now(), e.d.Location, at, days, every))), "no paused task %d")
}

func (e *engine) list(ctx context.Context) ([]Task, error) {
	rows, err := e.d.DB.QueryContext(ctx, `SELECT t.id, t.name, t.text, t.at, t.days, t.every, t.alert, t.status, t.why, t.failures, t.next_at, t.ends_at, t.max_runs, t.ran,
  COALESCE((SELECT r.outcome FROM task_runs r WHERE r.task_id = t.id ORDER BY r.id DESC LIMIT 1), ''),
  COALESCE((SELECT r.at FROM task_runs r WHERE r.task_id = t.id ORDER BY r.id DESC LIMIT 1), 0)
  FROM tasks t WHERE t.status != 'deleted' ORDER BY t.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Task{}
	for rows.Next() {
		var t Task
		var nextAt, endsAt, lastAt int64
		var last string
		if err := rows.Scan(&t.ID, &t.Name, &t.Text, &t.at, &t.days, &t.every, &t.Alert, &t.Status, &t.Paused, &t.failure, &nextAt, &endsAt, &t.maxRuns, &t.ran, &last, &lastAt); err != nil {
			return nil, err
		}
		if endsAt != 0 {
			t.endsAt = store.Time(endsAt)
			t.Ends = e.d.Format(t.endsAt)
		}
		if t.maxRuns > 0 {
			t.Left = max(t.maxRuns-t.ran, 0)
		}
		t.When, t.nextAt = when(t.at, t.days, t.every), store.Time(nextAt)
		if t.Status == "active" {
			t.Next = e.d.Format(t.nextAt)
		}
		if last != "" {
			t.Last = last + ", " + e.d.Format(store.Time(lastAt))
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// end is when a task stops by itself, in words, or "" for one that doesn't.
func (t Task) end() string {
	switch {
	case t.Ends != "" && t.maxRuns > 0:
		return fmt.Sprintf("at %s or after %s more, whichever is first", t.Ends, plural(t.Left, "run"))
	case t.Ends != "":
		return "at " + t.Ends
	case t.maxRuns > 0:
		return fmt.Sprintf("after %s more", plural(t.Left, "run"))
	}
	return ""
}

// finish ends a task that has done what it was set up to do. It is kept, as deleted.
func (e *engine) finish(ctx context.Context, id int64) error {
	_, err := e.d.DB.ExecContext(ctx, `UPDATE tasks SET status = 'deleted', why = 'finished' WHERE id = ? AND status != 'deleted'`, id)
	e.changed()
	return err
}

// due runs every task whose time has come, one after another. A task's next run is set
// before it runs, counted from when this one was due, so that a task on an interval keeps
// its pace. A run that was missed (the machine was off) happens once, late, and the ones
// missed before it are not made up. A task with an end stops by itself: after the last run
// its end allows, or without running if its end passed while nothing was looking.
func (e *engine) due(ctx context.Context) error {
	all, err := e.list(ctx)
	if err != nil {
		return err
	}
	for _, t := range all {
		now := e.d.Now()
		if t.Status != "active" || t.nextAt.After(now) {
			continue
		}
		if ctx.Err() != nil {
			return nil
		}
		over := t.maxRuns > 0 && t.ran >= t.maxRuns
		if !t.endsAt.IsZero() && (t.nextAt.After(t.endsAt) || now.After(t.endsAt.Add(endGrace))) {
			over = true
		}
		if over {
			if err := e.finish(ctx, t.ID); err != nil {
				return err
			}
			continue
		}
		following := next(t.nextAt, e.d.Location, t.at, t.days, t.every)
		if !following.After(now) {
			following = next(now, e.d.Location, t.at, t.days, t.every)
		}
		// Moved on first, and only if nothing else did: a task never runs twice for one time.
		res, err := e.d.DB.ExecContext(ctx, `UPDATE tasks SET next_at = ?, ran = ran + 1 WHERE id = ? AND status = 'active' AND next_at = ?`,
			store.Millis(following), t.ID, store.Millis(t.nextAt))
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			continue
		}
		t.last = (t.maxRuns > 0 && t.ran+1 >= t.maxRuns) || (!t.endsAt.IsZero() && following.After(t.endsAt))
		if err := e.run(ctx, t); err != nil {
			return err
		}
		if t.last && ctx.Err() == nil {
			if err := e.finish(ctx, t.ID); err != nil {
				return err
			}
		}
	}
	return nil
}

// Prompt is what a run is told: the owner's task, and how its reply is used.
func Prompt(t Task) string {
	return fmt.Sprintf(`This is scheduled task #%d, %q, which the owner set up and approved. It runs %s. The owner isn't here now: nobody will answer a question, so don't ask one.

The task:
%s

Your reply is sent to the owner as a message, so write it to be read at a glance: what matters first, no preamble, no sign-off. If there is nothing the owner needs to hear from this run, reply with exactly %s and nothing else; nothing is sent then.`, t.ID, t.Name, t.When+ifSet(", and stops by itself ", t.end()), t.Text, Nothing)
}

// run carries out one task once and records how it went. An error returned is the
// daemon's own trouble. A run that fails is recorded, and is not an error here.
func (e *engine) run(ctx context.Context, t Task) error {
	rctx, cancel := context.WithTimeout(ctx, runTime)
	out, err := e.d.Run(rctx, Prompt(t))
	cancel()
	if ctx.Err() != nil {
		return nil // the daemon is stopping; the run is neither a success nor a failure
	}
	record := func(ok bool, outcome string) error {
		_, err := e.d.DB.ExecContext(ctx, `INSERT INTO task_runs(task_id, at, ok, outcome) VALUES(?, ?, ?, ?)`, t.ID, store.Millis(e.d.Now()), ok, outcome)
		e.changed()
		return err
	}
	if err != nil {
		// Why it failed stays in the daemon's log: a provider's words don't go further.
		if err := record(false, "failed"); err != nil {
			return err
		}
		if t.failure+1 >= maxFailures {
			why := fmt.Sprintf("it failed %d times in a row", t.failure+1)
			if err := e.pause(ctx, t.ID, why); err != nil {
				return err
			}
			return e.d.Tell(ctx, fmt.Sprintf("⏸ Scheduled task #%d (%s) is paused: %s. The daemon's log says why. Resume it with `aurilis records tasks resume %d`.", t.ID, t.Name, why, t.ID))
		}
		_, err := e.d.DB.ExecContext(ctx, `UPDATE tasks SET failures = failures + 1 WHERE id = ?`, t.ID)
		return err
	}
	if _, err := e.d.DB.ExecContext(ctx, `UPDATE tasks SET failures = 0 WHERE id = ?`, t.ID); err != nil {
		return err
	}
	reply := strings.TrimSpace(out.Reply)
	// A model sometimes says why before the word. A reply that ends on the word alone
	// is still nothing to report: the reasons were for itself.
	lines := strings.Split(reply, "\n")
	quiet := reply == "" || strings.EqualFold(strings.Trim(lines[len(lines)-1], ".!\"'*` "), Nothing) ||
		strings.EqualFold(strings.Trim(lines[0], ".!\"'*` "), Nothing)
	parts := out.Notices
	if !quiet {
		parts = append([]string{reply}, parts...)
	}
	if len(parts) == 0 && len(out.Asks) == 0 {
		return record(true, "nothing to report")
	}
	text := ""
	if len(parts) > 0 {
		text = fmt.Sprintf("📋 %s\n%s", t.Name, strings.Join(parts, "\n\n"))
		if t.last {
			text += "\n\nThat was this task's last run. It has stopped."
		}
	}
	if err := e.d.Report(ctx, t.Alert, text, out.Asks); err != nil {
		return errors.Join(err, record(false, "couldn't be sent to you"))
	}
	switch {
	case len(out.Asks) > 0:
		return record(true, "asked for your OK")
	case t.Alert == "info":
		return record(true, "reported, kept for later")
	}
	return record(true, "reported")
}
