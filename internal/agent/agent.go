// Package agent runs a turn: one message in, the model and its tools in a loop, one reply
// out (RFC 0001). It is where the rules the rest of the daemon declares are enforced:
//
//   - every owner message passes guard.Inbound and the policy screen first;
//   - a tool that needs approval is stored and asked about, never run, and what later runs
//     is the stored input, checked against its hash;
//   - third-party text reaches the model wrapped as data;
//   - a reply passes the fact check before it is sent.
//
// The model is never trusted to follow any of these. It can ask; code decides.
//
// One turn runs at a time. The conversation is append-only: nothing the model has seen is
// edited or removed afterwards, because model reasoning is only valid against the exact
// history that produced it.
package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/pasiphae00/aurilis-core/internal/approval"
	"github.com/pasiphae00/aurilis-core/internal/guard"
	"github.com/pasiphae00/aurilis-core/internal/llm"
	"github.com/pasiphae00/aurilis-core/internal/route"
	"github.com/pasiphae00/aurilis-core/internal/session"
	"github.com/pasiphae00/aurilis-core/internal/store"
	"github.com/pasiphae00/aurilis-core/internal/textsafe"
	"github.com/pasiphae00/aurilis-core/internal/tool"
	"github.com/pasiphae00/aurilis-core/internal/usage"
)

// Config is the agent's fixed setup.
type Config struct {
	Name     string         // what the assistant is called
	Location *time.Location // the owner's time zone, for the times the model and owner read
	System   string         // the system prompt
	Hosted   []llm.HostedTool

	MaxSteps       int   // model calls per turn
	MaxTokens      int   // output tokens per model call
	MaxToolResult  int   // bytes of one tool result the model reads
	RolloverTokens int64 // past this much context, the next turn starts a fresh conversation
}

// Deps is everything the agent works through.
type Deps struct {
	LLM       llm.Client
	Router    *route.Router
	Tools     *tool.Registry
	Approvals *approval.Store
	Sessions  *session.Store
	Policy    *guard.Policy // nil turns the policy check off
	Facts     *guard.Facts  // nil turns the fact check off
	Usage     *usage.Recorder
	DB        *store.DB
	Log       *slog.Logger
	Now       func() time.Time
	// Opening supplies standing context for a fresh conversation (saved notes, say). Each
	// returns a paragraph, or "" for nothing.
	Opening []func(context.Context) string
	// Scrub takes the owner's saved credentials out of text before the model reads it
	// (RFC 0012). nil changes nothing.
	Scrub func(string) string
}

// Result is what a turn produced.
type Result struct {
	Reply string
	// Notices are messages the daemon's own code adds after the reply, such as approval
	// requests. The model didn't write them and can't change them.
	Notices []string
	// Asks are the approval requests the turn opened, in the daemon's words. They are
	// apart from the notices so a surface that shows approvals as buttons needn't show
	// the request as text too.
	Asks []string
}

// Separator goes between the parts of a Result sent as one message.
const Separator = "\n\n— — —\n"

// Message is the reply and the notices as one message, so a code is never easy to miss.
func (r Result) Message() string {
	var parts []string
	for _, p := range append(append([]string{r.Reply}, r.Notices...), r.Asks...) {
		if strings.TrimSpace(p) != "" {
			parts = append(parts, p)
		}
	}
	// The reply can repeat what the model read. Whatever that was, it can't drive the
	// owner's terminal or reorder what they see.
	return textsafe.Display(strings.Join(parts, Separator))
}

// Agent runs turns.
type Agent struct {
	cfg Config
	Deps

	mu       sync.Mutex // one turn at a time
	rollover bool       // the conversation outgrew its limit: start fresh next turn
	lastAsk  struct {   // the approval request most recently sent, for a bare "yes"
		at    time.Time
		codes []string
	}
}

// New returns an Agent.
func New(cfg Config, deps Deps) *Agent {
	if cfg.MaxSteps == 0 {
		cfg.MaxSteps = 20
	}
	if cfg.MaxTokens == 0 {
		cfg.MaxTokens = 16000
	}
	if cfg.MaxToolResult == 0 {
		cfg.MaxToolResult = 60_000
	}
	if cfg.Location == nil {
		cfg.Location = time.UTC
	}
	return &Agent{cfg: cfg, Deps: deps}
}

// FormatTime is a time as the owner and the model read it.
func (a *Agent) FormatTime(t time.Time) string {
	return t.In(a.cfg.Location).Format("2006-01-02 15:04 MST")
}

// run is the setup one turn uses: the profile, the request built from it, and the hash that
// identifies the model's cached prefix.
type run struct {
	profile route.Profile
	specs   []llm.ToolSpec
	hash    string
	kind    tool.Turn
}

func (a *Agent) newRun(ctx context.Context, kind tool.Turn) run {
	// Fast, costly modes only where the owner is waiting: their messages and what follows
	// an approval.
	waiting := kind == tool.Owner || kind == tool.FollowUp
	r := run{profile: a.Router.For(ctx, a.Now(), waiting), kind: kind}
	for _, t := range a.Tools.All() {
		r.specs = append(r.specs, llm.ToolSpec{Name: t.Name, Description: t.Description, Schema: t.Schema})
	}
	// Speed isn't part of the prefix: the same conversation continues at either speed.
	b, _ := json.Marshal(struct {
		Model, Advisor, System string
		Tools                  []llm.ToolSpec
		Hosted                 []llm.HostedTool
	}{r.profile.Model, r.profile.Advisor, a.cfg.System, r.specs, a.cfg.Hosted})
	sum := sha256.Sum256(b)
	r.hash = hex.EncodeToString(sum[:8])
	return r
}

// conv is the conversation a turn runs in: the owner's session, or a throwaway one.
type conv struct {
	id      int64 // 0 for a throwaway conversation
	history []llm.Message
	private bool
	outside bool // text from outside has been read: a page, mail, another program's output
}

// marks are what a message brings into the conversation with it.
type marks struct {
	private bool // the owner's private data
	outside bool // text from outside
}

func (a *Agent) append(ctx context.Context, c *conv, msgs ...llm.Message) error {
	c.history = append(c.history, msgs...)
	if c.id == 0 {
		return nil
	}
	return a.Sessions.Append(ctx, a.Now(), c.id, msgs...)
}

func (a *Agent) markOutside(ctx context.Context, c *conv) {
	if c.outside {
		return
	}
	c.outside = true
	if c.id != 0 {
		if err := a.Sessions.MarkOutside(ctx, c.id); err != nil {
			a.Log.Error("agent: couldn't mark the session as holding outside text", "error", err)
		}
	}
}

// mark applies what a message brings with it.
func (a *Agent) mark(ctx context.Context, c *conv, m marks) {
	if m.private {
		a.markPrivate(ctx, c)
	}
	if m.outside {
		a.markOutside(ctx, c)
	}
}

func (a *Agent) markPrivate(ctx context.Context, c *conv) {
	if c.private {
		return
	}
	c.private = true
	if c.id != 0 {
		if err := a.Sessions.MarkPrivate(ctx, c.id); err != nil {
			a.Log.Error("agent: couldn't mark the session private", "error", err)
		}
	}
}

// open returns the owner's conversation, with the opening context as the first block of the
// next user message when the conversation is fresh.
func (a *Agent) open(ctx context.Context, r run) (*conv, []llm.Block, error) {
	if a.rollover {
		a.rollover = false
		if err := a.Sessions.Reset(ctx); err != nil {
			return nil, nil, err
		}
		a.Log.Info("agent: context over limit, starting a fresh conversation")
	}
	s, err := a.Sessions.Resume(ctx, a.Now(), r.hash)
	if err != nil {
		return nil, nil, err
	}
	c := &conv{id: s.ID, history: s.History, private: s.Private, outside: s.Outside}
	if !s.Fresh {
		return c, nil, nil
	}
	parts := []string{session.RecapHeader + " Context carried over from before:]"}
	for _, f := range a.Opening {
		if p := f(ctx); p != "" {
			parts = append(parts, p)
		}
	}
	recap, private, outside, err := a.Sessions.Recap(ctx, s.ID, a.cfg.Name, 30_000)
	if err != nil {
		return nil, nil, err
	}
	if recap != "" {
		parts = append(parts, "The previous conversation (most recent part), for continuity:\n"+recap)
		// Privacy is judged on the whole previous conversation, not just the carried tail.
		a.mark(ctx, c, marks{private: private, outside: outside})
	}
	return c, []llm.Block{llm.TextBlock(strings.Join(parts, "\n\n"))}, nil
}

func (a *Agent) stamp(text string) string {
	return "[" + a.FormatTime(a.Now()) + "] " + text
}

// Receive handles a message from the owner, from an authenticated owner channel. An answer
// to an open approval is acted on here, in code; anything else is a turn. bare says whether
// this channel may answer the latest approval with a plain "yes" or "no".
func (a *Agent) Receive(ctx context.Context, text string, bare bool) (Result, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	text, notes, err := guard.Inbound(text)
	if err != nil {
		return Result{Reply: "Not read: " + err.Error() + "."}, nil
	}
	now := a.Now()
	open, err := a.Approvals.OpenCodes(ctx, now)
	if err != nil {
		return Result{}, err
	}
	if r, ok := approval.ParseReply(text, open); ok {
		switch r.Verdict {
		case approval.Several:
			return Result{Reply: "That names more than one open approval. Answer one code at a time."}, nil
		case approval.Mismatch:
			list, err := a.pendingList(ctx)
			return Result{Reply: "That code doesn't match an open approval, so nothing was done.\n\n" + list}, err
		}
		code := r.Code
		if code == "" && bare && len(a.lastAsk.codes) == 1 && now.Sub(a.lastAsk.at) < 15*time.Minute && contains(open, a.lastAsk.codes[0]) {
			code = a.lastAsk.codes[0]
		}
		// A yes or no that names no code and doesn't follow a single fresh request is
		// conversation, like any other "ok".
		if code != "" {
			if r.Verdict == approval.Decline {
				msg, err := a.decline(ctx, code)
				return Result{Reply: msg}, err
			}
			return a.approve(ctx, code, r.Pick)
		}
	}

	// A message that clearly might ask for something illegal is checked once before the
	// model sees it.
	pre := a.Policy.Message(ctx, text)
	if pre.Verdict == guard.Block {
		// The model never sees the request, so it can't start on it; the event lets it
		// explain later.
		a.note(ctx, fmt.Sprintf("The policy check refused the owner's last message before you saw it (%s). Don't do it another way.", pre.Reason), marks{})
		return Result{Reply: pre.Refusal()}, nil
	}
	res, err := a.turn(ctx, tool.Owner, a.stamp(text), marks{})
	if err != nil {
		return res, err
	}
	if pre.Verdict == guard.Warn {
		res.Notices = append([]string{pre.Note()}, res.Notices...)
	}
	for _, n := range notes {
		res.Notices = append(res.Notices, "("+n+")")
	}
	return res, nil
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// Event gives the model something the daemon noticed (a reminder coming due, an alert) to
// react to. Its reply goes to the owner. private says whether the description holds
// private data, or text the model wrote earlier, which counts the same.
func (a *Agent) Event(ctx context.Context, description string, private bool) (Result, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.turn(ctx, tool.Event, a.stamp("[Event from the scheduler, not typed by the owner]\n"+description), marks{private: private})
}

// Note records something the daemon did on its own (a reminder it sent, an approval that
// lapsed) so the conversation knows about it if the owner asks "what was that?". No model
// call is made.
func (a *Agent) Note(ctx context.Context, description string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.note(ctx, description, marks{private: true})
}

func (a *Agent) note(ctx context.Context, description string, m marks) {
	c, opening, err := a.open(ctx, a.newRun(ctx, tool.Owner))
	if err != nil {
		a.Log.Error("agent: couldn't record an event", "error", err)
		return
	}
	a.mark(ctx, c, m)
	// Notes replay text the daemon or the model produced earlier, so their links are inert.
	ev := llm.TextBlock(a.stamp("[Event, for context only; no reply needed]\n" + textsafe.Defang(description)))
	if err := a.append(ctx, c, llm.Message{Role: llm.User, Content: append(opening, ev)}); err != nil {
		a.Log.Error("agent: couldn't record an event", "error", err)
	}
}

// Task runs one self-contained job outside the owner's conversation, so recurring work
// doesn't flood the chat history. Nothing is persisted. Its instructions were written by
// the model earlier, possibly under the influence of untrusted content, so the run counts
// as holding private data and text from outside.
func (a *Agent) Task(ctx context.Context, text string) (Result, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	r := a.newRun(ctx, tool.Task)
	c := &conv{private: true, outside: true}
	c.history = []llm.Message{{Role: llm.User, Content: []llm.Block{llm.TextBlock(a.stamp("[Standing task run by the scheduler, not typed by the owner]\n" + text))}}}
	return a.loop(ctx, r, c)
}

func (a *Agent) turn(ctx context.Context, kind tool.Turn, text string, m marks) (Result, error) {
	r := a.newRun(ctx, kind)
	c, opening, err := a.open(ctx, r)
	if err != nil {
		return Result{}, err
	}
	a.mark(ctx, c, m)
	if err := a.append(ctx, c, llm.Message{Role: llm.User, Content: append(opening, llm.TextBlock(text))}); err != nil {
		return Result{}, err
	}
	res, err := a.loop(ctx, r, c)
	if err != nil {
		a.abandon(ctx, c)
	}
	return res, err
}

// abandon marks a turn that failed part-way. Its message stays in the conversation, which
// is append-only, and the owner was told it failed. Without this line the model would find
// that message unanswered on the next turn and answer it then, or act on it, minutes or
// hours after the owner had given up on it.
func (a *Agent) abandon(ctx context.Context, c *conv) {
	ev := llm.TextBlock(a.stamp("[Event, for context only; no reply needed]\nThe turn above failed before it finished, and the owner was told it failed. Treat what it asked as not asked: don't answer it, continue it or act on it unless the owner asks again."))
	// The turn's own context may be what ended it.
	if err := a.append(context.WithoutCancel(ctx), c, llm.Message{Role: llm.User, Content: []llm.Block{ev}}); err != nil {
		a.Log.Error("agent: couldn't mark a failed turn", "error", err)
	}
}

// batch is the approvals one turn asked for: one code, one message at the end of the turn.
type batch struct {
	code    string
	expires time.Time
	items   []approval.Item
}

func (a *Agent) loop(ctx context.Context, r run, c *conv) (Result, error) {
	var b batch
	res, err := a.steps(ctx, r, c, &b)
	if err != nil {
		return res, err
	}
	// After everything else the turn says, so the code is the last thing the owner reads.
	if b.code != "" {
		res.Asks = append(res.Asks, approval.Request(b.code, b.items, "in 30 minutes, at "+a.FormatTime(b.expires)))
		a.lastAsk.at, a.lastAsk.codes = a.Now(), []string{b.code}
	}
	return res, nil
}

// request is what started the turn: the newest user text, without a fresh conversation's
// carried-over context.
func request(history []llm.Message) string {
	for i := len(history) - 1; i >= 0; i-- {
		if history[i].Role != llm.User {
			continue
		}
		var texts []string
		for _, b := range history[i].Content {
			if b.Kind == llm.Text && !strings.HasPrefix(b.Text, session.RecapHeader) {
				texts = append(texts, b.Text)
			}
		}
		if len(texts) > 0 {
			return strings.Join(texts, "\n")
		}
	}
	return ""
}

func (a *Agent) steps(ctx context.Context, r run, c *conv, b *batch) (Result, error) {
	var res Result
	req := request(c.history)
	lastText := ""
	draft := guard.Draft{Request: req}
	sentBack := false
	for step := 0; step < a.cfg.MaxSteps; step++ {
		out, err := a.complete(ctx, r, c)
		if errors.Is(err, llm.ErrContextTooLong) {
			// The history no longer fits: start fresh next time instead of failing every turn.
			a.rollover = true
			res.Reply = "That conversation got too long for me to continue. I've started a fresh one (with a summary carried over); please send that again."
			return res, nil
		}
		if err != nil {
			return res, err
		}
		if out.Usage.Context() > a.cfg.RolloverTokens && a.cfg.RolloverTokens > 0 {
			a.rollover = true
		}
		a.Log.Info("agent: step", "step", step, "kind", r.kind, "model", out.Usage.Model, "stop", out.Stop, "in", out.Usage.Input, "cache_read", out.Usage.CacheRead, "out", out.Usage.Output)

		text := out.Message.Text()
		if text != "" {
			lastText = text
		}
		switch out.Stop {
		case llm.StopRefusal:
			// Don't keep a declined exchange in context; start clean next time.
			a.rollover = true
			res.Reply = "I can't help with that one."
			return res, nil
		case llm.StopMaxTokens:
			// A truncated turn could hold a half-written tool call; don't persist it.
			res.Reply = strings.TrimSpace(text + "\n\n(I ran out of room on that one. Ask me to continue or narrow it down.)")
			return res, nil
		}

		for _, name := range out.ToolNames() {
			draft.Tools = appendUnique(draft.Tools, name)
			t, ours := a.Tools.Get(name)
			switch {
			case !ours: // a hosted tool: the web
				draft.Live = true
				// The provider ran it and the model has already read what came back, as
				// the provider sent it: this is the one way outside text gets in unwrapped
				// (RFC 0003). The mark is what the daemon can still do about it.
				a.markOutside(ctx, c)
			case t.Evidence == tool.Live:
				draft.Live = true
			case t.Evidence == tool.Lookup:
				draft.Read = true
			}
		}

		calls := out.Calls()
		if out.Stop == llm.StopPause {
			if err := a.append(ctx, c, out.Message); err != nil {
				return res, err
			}
			continue
		}
		if out.Stop != llm.StopToolUse || len(calls) == 0 {
			if len(out.Message.Content) > 0 {
				if err := a.append(ctx, c, out.Message); err != nil {
					return res, err
				}
			}
			reply := text
			if reply == "" {
				reply = lastText
			}
			if reply == "" {
				reply = "(no reply)"
			}
			draft.Reply = reply
			switch outcome, nudge := a.Facts.Review(ctx, draft, sentBack); outcome {
			case guard.Verify:
				// The draft and the nudge stay in the conversation: history is append-only.
				// The nudge tells the model the owner never saw the draft.
				if err := a.append(ctx, c, llm.Message{Role: llm.User, Content: []llm.Block{llm.TextBlock(nudge)}}); err != nil {
					return res, err
				}
				sentBack = true
				continue
			case guard.Label:
				reply = guard.UnverifiedLabel + "\n\n" + reply
			}
			res.Reply = reply
			return res, nil
		}

		// Calls in this same step count too: a step that reads mail and publishes at once
		// still asks.
		m := marks{private: c.private, outside: c.outside}
		for _, call := range calls {
			if t, ok := a.Tools.Get(call.Name); ok {
				m.private = m.private || t.Private
				m.outside = m.outside || t.Untrusted
			}
		}
		results := make([]llm.Block, 0, len(calls))
		for _, call := range calls {
			results = append(results, a.runTool(ctx, r, call, m, req, b, &res))
		}
		a.mark(ctx, c, m)
		// The call and its results are stored together, so history never holds an
		// unanswered call.
		if err := a.append(ctx, c, out.Message, llm.Message{Role: llm.User, Content: results}); err != nil {
			return res, err
		}
	}
	res.Reply = strings.TrimSpace(lastText + "\n\n(Stopped after too many steps.)")
	return res, nil
}

func appendUnique(list []string, s string) []string {
	if contains(list, s) {
		return list
	}
	return append(list, s)
}

// complete makes one model call for the turn. If fast output is rate limited, the call is
// retried at standard speed, which stays in force for a while.
func (a *Agent) complete(ctx context.Context, r run, c *conv) (*llm.Response, error) {
	req := &llm.Request{
		Purpose:   string(r.kind),
		Model:     r.profile.Model,
		Effort:    r.profile.Effort,
		Speed:     r.profile.Speed,
		Advisor:   r.profile.Advisor,
		Fallbacks: r.profile.Fallbacks,
		MaxTokens: a.cfg.MaxTokens,
		System:    a.cfg.System,
		Tools:     r.specs,
		Hosted:    a.cfg.Hosted,
		Messages:  c.history,
	}
	out, err := a.LLM.Complete(ctx, req)
	if errors.Is(err, llm.ErrRateLimited) && req.Speed == llm.Fast {
		a.Log.Warn("agent: fast output rate limited; using standard speed for a while")
		a.Router.FastLimited(a.Now())
		req.Speed = llm.Standard
		out, err = a.LLM.Complete(ctx, req)
	}
	if err != nil {
		return nil, err
	}
	now := a.Now()
	if err := a.Usage.Record(ctx, now, string(r.kind), out.Usage); err != nil {
		a.Log.Warn("agent: couldn't record usage", "error", err)
	}
	for _, u := range out.Extra {
		if err := a.Usage.Record(ctx, now, "advisor", u); err != nil {
			a.Log.Warn("agent: couldn't record usage", "error", err)
		}
	}
	return out, nil
}

// status is a tool result the daemon writes itself, to tell the model where an action stands.
func status(id, state, note string, extra map[string]any) llm.Block {
	m := map[string]any{"status": state, "note": note}
	for k, v := range extra {
		m[k] = v
	}
	b, _ := json.Marshal(m)
	return llm.ResultBlock(id, string(b), false)
}

// runTool runs one tool call, or stores it for approval.
func (a *Agent) runTool(ctx context.Context, r run, call llm.Block, m marks, req string, b *batch, res *Result) llm.Block {
	fail := func(msg string) llm.Block { return llm.ResultBlock(call.ID, msg, true) }
	t, ok := a.Tools.Get(call.Name)
	if !ok {
		return fail("unknown tool " + call.Name)
	}
	input, err := approval.Canonical(call.Input)
	if err != nil {
		return fail("invalid input: not JSON")
	}
	summary, err := t.Summarize(input)
	if err != nil {
		return fail(err.Error())
	}
	if t.OwnerOnly && r.kind != tool.Owner {
		return fail(t.Name + " can only be used when the owner asks for it directly, not from an event, task or follow-up")
	}
	now := a.Now()

	// The same action asked again while the first still waits gets that one's status, not
	// a second approval the owner would have to answer.
	if t.Approval != tool.Never {
		dup, err := a.Approvals.Duplicate(ctx, now, approval.Hash(t.Name, input))
		if err != nil {
			return fail("couldn't check for a waiting approval: " + err.Error())
		}
		if dup != nil {
			return status(call.ID, "already_awaiting_owner_approval",
				"An identical action is already waiting for the owner's approval, so no second approval was made and nothing has happened yet. Tell them in one line it's still waiting on the earlier approval; don't invent a code.",
				map[string]any{"batch": dup.Batch, "expires": a.FormatTime(dup.ExpiresAt)})
		}
	}
	ask := t.Approval == tool.Always || (t.Approval == tool.WhenPrivate && m.private) || (t.Approval == tool.WhenOutside && m.outside)

	// The policy check, before anything runs or asks. It can only refuse or add a note;
	// approval itself is unchanged.
	note := ""
	if t.Acts {
		d := a.Policy.Action(ctx, guard.Action{Tool: t.Name, Input: input, Request: req, Turn: string(r.kind)})
		if d.Verdict == guard.Block {
			res.Notices = append(res.Notices, d.Refusal())
			return fail(fmt.Sprintf("Not done: the policy check refused this (%s). The owner has been told why in a separate line. Don't retry it, rephrase it, split it up or reach the same result with another tool; say in one line that you won't do it.", d.Reason))
		}
		note = d.Note()
		// The note reaches the owner in the approval, so an action that would have run
		// unasked now asks.
		if note != "" && t.Approval != tool.Never {
			ask = true
		}
	}

	if ask {
		act, err := a.Approvals.Add(ctx, now, t.Name, input, approval.Text(t.Name, input, summary), b.code)
		if err != nil {
			return fail("couldn't store the action for approval: " + err.Error())
		}
		// A batch whose items all lapsed mid-turn starts over under a new code.
		if act.Code != b.code {
			b.code, b.expires, b.items = act.Code, act.ExpiresAt, nil
		}
		b.items = append(b.items, approval.Item{Summary: act.Summary, Note: note})
		return status(call.ID, "awaiting_owner_approval",
			"Nothing has happened yet. One approval request covering every action you queue this turn (each numbered with its exact details, one code) is appended to your reply, in the same message. Mention in one line what's waiting on their OK below; don't repeat the details or invent a code.", nil)
	}

	// A tool that never asks still shows the owner the note.
	if note != "" {
		res.Notices = append(res.Notices, note)
	}
	started := time.Now()
	out, err := t.Run(ctx, input, tool.Call{Turn: r.kind, Now: now})
	if err != nil {
		// A tool that carries a stranger's words can carry them in its errors too: they are
		// wrapped for the model and kept out of the log.
		msg := a.scrub(err.Error())
		if t.Untrusted {
			a.Log.Warn("tool: failed", "tool", t.Name)
			return fail(textsafe.Wrap("tool:"+t.Name, msg))
		}
		a.Log.Warn("tool: failed", "tool", t.Name, "error", msg)
		return fail(msg)
	}
	a.Log.Info("tool: ok", "tool", t.Name, "ms", time.Since(started).Milliseconds())
	if t.Approval != tool.Never {
		// An action that usually asks but qualified to run unasked is on record like an
		// approved one.
		_ = a.DB.Audit(ctx, now, "action.auto_approved", map[string]any{"tool": t.Name, "kind": string(r.kind)})
	}
	return llm.ResultBlock(call.ID, a.render(t, out), false)
}

// scrub is text with any saved credential taken out.
func (a *Agent) scrub(s string) string {
	if a.Scrub == nil {
		return s
	}
	return a.Scrub(s)
}

// render is a tool's result as the model reads it: JSON, cut to size, and wrapped as data
// when the tool says it holds third-party text.
func (a *Agent) render(t tool.Tool, out any) string {
	s, ok := out.(string)
	if !ok {
		b, err := json.Marshal(out)
		if err != nil {
			return fmt.Sprintf(`{"error":"the result couldn't be encoded: %s"}`, err)
		}
		s = string(b)
	}
	s = a.scrub(s)
	if len(s) > a.cfg.MaxToolResult {
		s = textsafe.Clip(s, a.cfg.MaxToolResult) + "\n[result truncated]"
	}
	if t.Untrusted {
		s = textsafe.Wrap("tool:"+t.Name, s)
	}
	return s
}
