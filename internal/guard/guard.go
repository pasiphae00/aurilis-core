// Package guard checks what goes into a turn and what comes out of it (RFC 0003).
//
// There are three gates, and each is enforced by the agent's code, not asked of the model:
//
//   - Inbound cleans an owner message before anything else sees it. Pure code.
//   - Policy judges an owner message or an action about to be taken against a rubric
//     (by default: is this clearly legal?). It can refuse or attach a warning; it can never
//     approve anything.
//   - Facts judges a finished reply: does it state changeable facts about the world that
//     nothing in the turn looked up?
//
// Policy and Facts are each their own model call, apart from the conversation: no tools, a
// fixed JSON reply, and everything they read wrapped as data. Text in an email can at worst
// talk a check into "allow", which is where things would stand without the check. A check
// that fails or times out never loses a reply: it is recorded and the turn carries on, with
// a note where the action moves money or reaches the public.
package guard

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/pasiphae00/pasiphae-aurilis/internal/llm"
	"github.com/pasiphae00/pasiphae-aurilis/internal/store"
	"github.com/pasiphae00/pasiphae-aurilis/internal/textsafe"
	"github.com/pasiphae00/pasiphae-aurilis/internal/usage"
)

// MaxInbound is the longest owner message accepted, in bytes.
const MaxInbound = 64 << 10

// Inbound cleans an owner message: invisible and bidi-control characters are removed, and
// anything that is a payment card number is cut to its last four digits, so neither reaches
// the model or the database. notes says what was changed, for the owner.
func Inbound(text string) (clean string, notes []string, err error) {
	if len(text) > MaxInbound {
		return "", nil, fmt.Errorf("that message is too long (%d bytes; the limit is %d)", len(text), MaxInbound)
	}
	clean = text
	if n := textsafe.CountInvisible(clean); n > 0 {
		clean = textsafe.StripInvisible(clean)
		notes = append(notes, fmt.Sprintf("removed %d invisible character%s from your message", n, plural(n)))
	}
	if c, n := textsafe.RedactCards(clean); n > 0 {
		clean = c
		notes = append(notes, fmt.Sprintf("cut %d card number%s to the last 4 digits; send full card details through the secret store instead", n, plural(n)))
	}
	return clean, notes, nil
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

// Verdict is a gate's answer.
type Verdict string

const (
	Allow     Verdict = "allow"
	Warn      Verdict = "warn"      // go on, but show the owner the reason
	Block     Verdict = "block"     // don't
	Unchecked Verdict = "unchecked" // the check couldn't answer
)

// Decision is a verdict and the one-line reason for it.
type Decision struct {
	Verdict Verdict
	Reason  string
}

// Check is the plumbing Policy and Facts share: one model, one time limit, usage and
// results recorded.
type Check struct {
	Name    string // "policy" or "facts": the usage purpose is "guard."+Name
	Client  llm.Client
	Model   string
	Effort  string
	Timeout time.Duration
	DB      *store.DB
	Usage   *usage.Recorder
	Log     *slog.Logger
	Now     func() time.Time
}

// ask makes the check's one model call and decodes its JSON reply into out. One try inside
// the time limit: a slow check lets the turn go on rather than hold it.
func (c *Check) ask(ctx context.Context, system, prompt string, schema json.RawMessage, out any) error {
	ctx, cancel := context.WithTimeout(ctx, c.Timeout)
	defer cancel()
	res, err := c.Client.Complete(ctx, &llm.Request{
		Purpose:   "guard." + c.Name,
		Model:     c.Model,
		Effort:    c.Effort,
		MaxTokens: 1000,
		System:    system,
		Messages:  []llm.Message{{Role: llm.User, Content: []llm.Block{llm.TextBlock(prompt)}}},
		Format:    &llm.Format{Schema: schema},
	})
	if err != nil {
		return fmt.Errorf("%s check: %w", c.Name, err)
	}
	if err := c.Usage.Record(ctx, c.Now(), "guard."+c.Name, res.Usage); err != nil {
		c.Log.Warn("guard: couldn't record usage", "check", c.Name, "error", err)
	}
	if res.Stop != llm.StopEnd {
		return fmt.Errorf("%s check: no answer (stopped: %s)", c.Name, res.Stop)
	}
	if err := json.Unmarshal([]byte(res.Message.Text()), out); err != nil {
		return fmt.Errorf("%s check: unreadable answer: %w", c.Name, err)
	}
	return nil
}

// record keeps a result that wasn't a plain pass, so the owner can see what was screened
// and why (the status page and `aurilis checks` read this table).
func (c *Check) record(ctx context.Context, subject string, verdict Verdict, reason string) {
	if len(reason) > 500 {
		reason = reason[:500]
	}
	if _, err := c.DB.ExecContext(ctx, `INSERT INTO checks(at, guard, subject, verdict, reason) VALUES(?, ?, ?, ?, ?)`, store.Millis(c.Now()), c.Name, subject, string(verdict), reason); err != nil {
		c.Log.Warn("guard: couldn't record a result", "check", c.Name, "error", err)
	}
}

// Recorded is one stored check result.
type Recorded struct {
	At      time.Time `json:"at"`
	Guard   string    `json:"guard"`
	Subject string    `json:"subject"`
	Verdict string    `json:"verdict"`
	Reason  string    `json:"reason"`
}

// Recent lists the latest recorded check results, newest first.
func Recent(ctx context.Context, db *store.DB, max int) ([]Recorded, error) {
	rows, err := db.QueryContext(ctx, `SELECT at, guard, subject, verdict, reason FROM checks ORDER BY id DESC LIMIT ?`, max)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Recorded
	for rows.Next() {
		var r Recorded
		var at int64
		if err := rows.Scan(&at, &r.Guard, &r.Subject, &r.Verdict, &r.Reason); err != nil {
			return nil, err
		}
		r.At = store.Time(at)
		out = append(out, r)
	}
	return out, rows.Err()
}

// oneLine squeezes a model-written reason onto one short line.
func oneLine(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 240 {
		s = s[:240]
	}
	return s
}

// clip cuts s to max bytes, saying how much was left out.
func clip(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return fmt.Sprintf("%s\n[… %d more characters]", s[:max], len(s)-max)
}
