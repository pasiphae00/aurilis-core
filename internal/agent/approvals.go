package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/pasiphae00/pasiphae-aurilis/internal/approval"
	"github.com/pasiphae00/pasiphae-aurilis/internal/textsafe"
	"github.com/pasiphae00/pasiphae-aurilis/internal/tool"
)

// brief is an item's one-line description: the first line of what the owner was shown.
func brief(a approval.Action, max int) string {
	s, _, _ := strings.Cut(a.Summary, "\n")
	s = a.Tool + ": " + s
	if r := []rune(s); len(r) > max {
		s = string(r[:max-1]) + "…"
	}
	return s
}

type itemOutcome struct {
	a       approval.Action
	outcome string // completed, failed, denied, skipped
	detail  string
	ran     bool
	wrap    bool   // the detail is an untrusted tool's words
	message string // for the owner, when the batch is this one item
}

// outcomeLines is one line per item for the model's event: number, tool, summary, outcome.
// Never the code.
func outcomeLines(results []itemOutcome) string {
	sort.Slice(results, func(i, j int) bool { return results[i].a.Item < results[j].a.Item })
	var lines []string
	for _, r := range results {
		l := fmt.Sprintf("%d. %s: %s", r.a.Item, brief(r.a, 100), r.outcome)
		switch {
		case r.detail != "" && r.wrap:
			l += ":\n" + textsafe.Wrap("tool:"+r.a.Tool, r.detail)
		case r.detail != "":
			l += ": " + r.detail
		}
		lines = append(lines, l)
	}
	return strings.Join(lines, "\n")
}

// Approve runs an approved batch, or the part of it the owner picked. Call it only for an
// answer that came from an authenticated owner channel.
func (a *Agent) Approve(ctx context.Context, code string, pick *approval.Selection) (Result, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.approve(ctx, strings.ToUpper(code), pick)
}

// Decline cancels every item still pending under a code.
func (a *Agent) Decline(ctx context.Context, code string) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.decline(ctx, strings.ToUpper(code))
}

// approve runs the batch, then gives the model a turn to carry on: its plan often continues
// after the approval ("once that's sent, I'll cancel the old one"), and an event recorded
// for context only would leave that next step waiting until the owner prodded.
func (a *Agent) approve(ctx context.Context, code string, pick *approval.Selection) (Result, error) {
	now := a.Now()
	items, err := a.Approvals.Batch(ctx, now, code)
	if err != nil {
		return Result{}, err
	}
	if len(items) == 0 {
		return Result{Reply: fmt.Sprintf("No pending action %s.", code)}, nil
	}
	chosen, skipped, err := approval.Select(items, pick)
	if err != nil {
		return Result{Reply: err.Error()}, nil
	}
	var results []itemOutcome
	var m marks
	for _, it := range skipped {
		if ok, err := a.Approvals.Claim(ctx, now, it.ID, approval.Declined); err != nil {
			return Result{}, err
		} else if ok {
			results = append(results, itemOutcome{a: it, outcome: "skipped", message: "skipped"})
		}
	}
	// Each item is claimed and run on its own, in order.
	for _, it := range chosen {
		r, ok, err := a.runItem(ctx, it, code)
		if err != nil {
			return Result{}, err
		}
		if ok {
			results = append(results, r)
			// What the action returned goes into the conversation with its outcome.
			if t, known := a.Tools.Get(it.Tool); known {
				m.private = m.private || t.Private
				m.outside = m.outside || t.Untrusted
			}
		}
	}
	if len(results) == 0 {
		return Result{Reply: fmt.Sprintf("Action %s was already handled.", code)}, nil
	}
	ran := false
	for _, r := range results {
		ran = ran || r.ran
	}
	n := len(items)
	event := fmt.Sprintf("The owner answered an approval (batch %d, %d action%s):\n%s", items[0].Batch, n, plural(n), outcomeLines(results))
	message := results[0].message
	if n > 1 {
		var lines []string
		for _, r := range results {
			l := fmt.Sprintf("%d. %s: %s", r.a.Item, brief(r.a, 80), strings.Replace(r.outcome, "completed", "done", 1))
			if r.outcome == "failed" && r.detail != "" {
				l += " (" + r.detail + ")"
			}
			lines = append(lines, l)
		}
		message = code + ":\n" + strings.Join(lines, "\n")
	}
	if !ran {
		a.note(ctx, event, m)
		return Result{Reply: message}, nil
	}
	follow, err := a.turn(ctx, tool.FollowUp, a.stamp("[Event from the scheduler, not typed by the owner]\n"+event+
		"\nIf your earlier messages said you'd do something once this was approved, or it's the obvious next step of what the owner asked for, do it now. Otherwise reply with one short line saying what's now done."), m)
	if err != nil {
		// The actions ran; a failed follow-up must not hide that.
		a.Log.Error("agent: follow-up after approval failed", "batch", items[0].Batch, "error", err)
		return Result{Reply: message}, nil
	}
	if follow.Reply == "" {
		follow.Reply = message
	}
	return follow, nil
}

// runItem claims one approved item and runs exactly what was stored. ok is false when
// something else already claimed it.
func (a *Agent) runItem(ctx context.Context, it approval.Action, code string) (itemOutcome, bool, error) {
	now := a.Now()
	claimed, err := a.Approvals.Claim(ctx, now, it.ID, approval.Running)
	if err != nil || !claimed {
		return itemOutcome{}, false, err
	}
	fail := func(detail string, ran bool, message string) (itemOutcome, bool, error) {
		if err := a.Approvals.Finish(ctx, a.Now(), it.ID, approval.Failed, detail); err != nil {
			a.Log.Error("approval: couldn't record a failure", "id", it.ID, "error", err)
		}
		return itemOutcome{a: it, outcome: "failed", detail: detail, ran: ran, message: message}, true, nil
	}
	if !it.Intact() {
		return fail("the stored action doesn't match the one approved", false, fmt.Sprintf("Couldn't run %s: the stored action doesn't match the one you were shown.", code))
	}
	t, ok := a.Tools.Get(it.Tool)
	if !ok {
		return fail("the tool no longer exists", false, fmt.Sprintf("Couldn't run %s: the stored action is invalid.", code))
	}
	if _, err := t.Summarize(it.Input); err != nil {
		return fail("the stored action is invalid", false, fmt.Sprintf("Couldn't run %s: the stored action is invalid.", code))
	}
	out, err := t.Run(ctx, it.Input, tool.Call{Turn: tool.FollowUp, Now: now})
	if err != nil {
		msg := a.scrub(err.Error())
		o, claimed, ferr := fail(msg, true, fmt.Sprintf("That failed (%s): %s", code, msg))
		o.wrap = t.Untrusted
		return o, claimed, ferr
	}
	detail, _ := json.Marshal(out)
	detail = []byte(a.scrub(string(detail)))
	if len(detail) > 500 {
		detail = detail[:500]
	}
	// The action has run. A fault recording that must not turn it into a reported failure.
	if err := a.Approvals.Finish(ctx, a.Now(), it.ID, approval.Done, string(detail)); err != nil {
		a.Log.Error("approval: couldn't record a completion", "id", it.ID, "error", err)
	}
	return itemOutcome{a: it, outcome: "completed", detail: string(detail), ran: true, wrap: t.Untrusted, message: fmt.Sprintf("Done (%s).", code)}, true, nil
}

func (a *Agent) decline(ctx context.Context, code string) (string, error) {
	now := a.Now()
	items, err := a.Approvals.Batch(ctx, now, code)
	if err != nil {
		return "", err
	}
	var denied []itemOutcome
	for _, it := range items {
		if ok, err := a.Approvals.Claim(ctx, now, it.ID, approval.Declined); err != nil {
			return "", err
		} else if ok {
			denied = append(denied, itemOutcome{a: it, outcome: "denied"})
		}
	}
	if len(denied) == 0 {
		return fmt.Sprintf("Action %s was already handled.", code), nil
	}
	a.note(ctx, fmt.Sprintf("The owner declined an approval (batch %d); nothing in it was carried out:\n%s", denied[0].a.Batch, outcomeLines(denied)), marks{})
	if len(denied) == 1 {
		return fmt.Sprintf("Cancelled (%s).", code), nil
	}
	return fmt.Sprintf("Cancelled all %d (%s).", len(denied), code), nil
}

// Pending lists what is waiting for the owner.
func (a *Agent) Pending(ctx context.Context) ([]approval.Action, error) {
	return a.Approvals.Pending(ctx, a.Now())
}

// pendingList is the open approvals for the owner, by code, each item numbered.
func (a *Agent) pendingList(ctx context.Context) (string, error) {
	all, err := a.Approvals.Pending(ctx, a.Now())
	if err != nil {
		return "", err
	}
	if len(all) == 0 {
		return "Nothing is waiting for approval (approvals expire after 30 minutes).", nil
	}
	var b strings.Builder
	last := ""
	for _, it := range all {
		if it.Code != last {
			if last != "" {
				b.WriteString("\n")
			}
			fmt.Fprintf(&b, "%s, expires %s:\n", it.Code, a.FormatTime(it.ExpiresAt))
			last = it.Code
		}
		fmt.Fprintf(&b, "%d. %s\n", it.Item, brief(it, 100))
	}
	return strings.TrimRight(b.String(), "\n"), nil
}

// Expired reports the batches that lapsed unanswered since the last call, each once: a
// short line for the owner, and an event in the conversation so neither side has to guess
// what's still open.
func (a *Agent) Expired(ctx context.Context) ([]string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	batches, err := a.Approvals.TakeExpired(ctx, a.Now())
	if err != nil {
		return nil, err
	}
	var notices []string
	for _, items := range batches {
		var briefs, lines []string
		for _, it := range items {
			briefs = append(briefs, brief(it, 80))
			lines = append(lines, fmt.Sprintf("%d. %s", it.Item, brief(it, 100)))
		}
		at := a.FormatTime(items[0].ExpiresAt)
		it := "them"
		if len(items) == 1 {
			it = "it"
		}
		notices = append(notices, fmt.Sprintf("Expired %s: %s. Ask again if you still want %s.", at, strings.Join(briefs, "; "), it))
		a.note(ctx, fmt.Sprintf("An approval expired unanswered at %s (batch %d); nothing in it was carried out, and the owner was told to ask again if they still want it:\n%s", at, items[0].Batch, strings.Join(lines, "\n")), marks{})
	}
	return notices, nil
}

// Interrupted fails the actions a previous run of the daemon was in the middle of, and
// returns a line for the owner about each. Whether one took effect is unknown, so none is
// retried.
func (a *Agent) Interrupted(ctx context.Context) ([]string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	lost, err := a.Approvals.Interrupted(ctx, a.Now())
	if err != nil {
		return nil, err
	}
	var notices []string
	for _, it := range lost {
		notices = append(notices, fmt.Sprintf("I restarted while running an approved action, so I can't tell whether it took effect: %s. Check before asking again.", brief(it, 120)))
	}
	if len(lost) > 0 {
		a.note(ctx, "The daemon restarted while approved actions were running. Whether they took effect is unknown; the owner was told to check:\n"+strings.Join(notices, "\n"), marks{})
	}
	return notices, nil
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}
