package daemon

import (
	"context"
	"fmt"
	"time"

	"github.com/pasiphae00/aurilis-core/internal/channel"
	"github.com/pasiphae00/aurilis-core/internal/control"
	"github.com/pasiphae00/aurilis-core/internal/module"
	"github.com/pasiphae00/aurilis-core/internal/sched"
	"github.com/pasiphae00/aurilis-core/internal/textsafe"
	"github.com/pasiphae00/aurilis-core/internal/tool"
)

// alertsKept is how far back the owner is shown what was sent to them.
const alertsKept = 7 * 24 * time.Hour

// announce says something to the owner unprompted, once, on every channel.
func (d *Daemon) announce(ctx context.Context, kind, text string) error {
	return d.alert(ctx, channel.Alert{Kind: kind, Level: channel.Notify, Text: text})
}

// alert sends the owner a message at its level (RFC 0016). It joins the transcript when
// it is said, which for one held through quiet hours is later, and for one that is only
// kept is never.
func (d *Daemon) alert(ctx context.Context, a channel.Alert) error {
	a.Text = textsafe.Display(d.secrets.Scrub(a.Text))
	_, said, err := d.hub.Send(ctx, a)
	if err != nil {
		return err
	}
	if said {
		d.record(ctx, "daemon", a.Text)
	}
	d.changed.say(control.ChangeRecords, control.ChangeStatus)
	return nil
}

// seen is the owner doing something on a surface: whatever urgent message was shown to
// them needn't be said again.
func (d *Daemon) seen(ctx context.Context) {
	n, err := d.hub.AckSaid(context.WithoutCancel(ctx))
	if err != nil {
		d.log.Error("daemon: couldn't acknowledge alerts", "error", err)
	}
	if n > 0 {
		d.changed.say(control.ChangeRecords)
	}
}

// alertsJob says what time has made due: messages held for quiet hours, and urgent ones
// nobody has acknowledged.
func (d *Daemon) alertsJob() sched.Job {
	return sched.Job{Name: "alerts", Every: 20 * time.Second, Run: func(ctx context.Context) error {
		released, err := d.hub.Tick(ctx)
		for _, m := range released {
			d.record(ctx, "daemon", m.Text)
		}
		if len(released) > 0 {
			d.changed.say(control.ChangeRecords, control.ChangeStatus)
		}
		return err
	}}
}

// state is where a message stands, in a few words.
func (d *Daemon) alertState(k channel.Kept, format func(time.Time) string) string {
	switch {
	case k.Level == channel.Info:
		return "kept, not said"
	case !k.Held.IsZero():
		return "waiting for quiet hours to end, " + format(k.Held)
	case k.Level == channel.Urgent && k.Acked:
		return "urgent, acknowledged"
	case k.Level == channel.Urgent:
		times := "times"
		if k.Said == 1 {
			times = "time"
		}
		return fmt.Sprintf("urgent, shown %d %s, not acknowledged", k.Said, times)
	case k.Said == 0:
		return "waiting for a surface to connect"
	}
	return "said"
}

// alertRecords offers what was sent to the owner to every surface, with the one thing
// they can do to it: acknowledge an urgent message so it stops repeating.
func (d *Daemon) alertRecords(format func(time.Time) string) module.Records {
	return module.Records{
		Name:  "alerts",
		About: "What the assistant has told you unprompted in the last week, and what it kept without saying. An urgent one repeats until you acknowledge it.",
		List: func(ctx context.Context) ([]module.Record, error) {
			kept, err := d.hub.Recent(ctx, time.Now().Add(-alertsKept), 100)
			out := make([]module.Record, len(kept))
			for i, k := range kept {
				out[i] = module.Record{ID: k.ID, Text: k.Text, Detail: format(k.At) + " · " + d.alertState(k, format)}
				if k.Level == channel.Urgent && !k.Acked {
					out[i].Actions = []string{"acknowledge"}
				}
			}
			return out, err
		},
		Act: func(ctx context.Context, id int64, action string) error {
			if action != "acknowledge" {
				return fmt.Errorf("an alert can't be told to %q", action)
			}
			return d.hub.Ack(ctx, id)
		},
	}
}

type alertListIn struct {
	Hours int `json:"hours,omitempty" jsonschema:"description=How far back to look. Default 24\\, at most 168."`
}

// alertTool lets the conversation read what the owner was sent unprompted, and what was
// kept for later without being said: the raw material of a brief.
func (d *Daemon) alertTool(format func(time.Time) string) tool.Tool {
	type row struct {
		At    string `json:"at"`
		Level string `json:"level"`
		Kind  string `json:"kind"`
		State string `json:"state"`
		Text  string `json:"text"`
	}
	return tool.Must(tool.Spec[alertListIn]{
		Name:        "alert_list",
		Description: "List what the owner was told unprompted lately (reminders, notices, what tasks and standing instructions reported), newest first, including what was only kept for later (level info) and never said. Use it to put together a brief, or to answer what they missed.",
		// A message can repeat a stranger's words (a subject line), and is the owner's own.
		Private:   true,
		Untrusted: true,
		Run: func(ctx context.Context, in alertListIn, c tool.Call) (any, error) {
			hours := in.Hours
			if hours <= 0 {
				hours = 24
			}
			hours = min(hours, int(alertsKept/time.Hour))
			kept, err := d.hub.Recent(ctx, c.Now.Add(-time.Duration(hours)*time.Hour), 100)
			out := make([]row, len(kept))
			for i, k := range kept {
				out[i] = row{format(k.At), k.Level, k.Kind, d.alertState(k, format), k.Text}
			}
			return out, err
		},
	})
}

// report sends the owner what a scheduled task found, at the level they approved for it,
// and any approval the run asked for.
func (d *Daemon) report(ctx context.Context, level, text string, asks []string) error {
	if text != "" {
		if err := d.alert(ctx, channel.Alert{Kind: "task", Level: level, Text: text}); err != nil {
			return err
		}
		// A model wrote it, after reading whatever the task read: the conversation gets it
		// as data, so the owner can ask about it.
		d.agent.Note(ctx, "A scheduled task ran and this was sent to the owner:\n"+textsafe.Wrap("task", text))
	}
	for _, a := range asks {
		a = textsafe.Display(a)
		// A request lapses in half an hour, so it doesn't wait for quiet hours to end; and
		// its code goes only where codes are shown.
		if _, _, err := d.hub.Send(ctx, channel.Alert{Kind: "approval", Level: channel.Notify, Text: d.mask(ctx, a, d.cfg.Control.ShowCodes), Timed: true}); err != nil {
			return err
		}
		d.recordAbout(ctx, "daemon", a, control.AboutApproval)
	}
	if len(asks) > 0 {
		d.changed.say(control.ChangeApprovals)
	}
	return nil
}
