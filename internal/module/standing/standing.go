// Package standing carries out standing instructions (RFC 0015): "from now on, when mail
// arrives from this sender, delete it". The owner approves an instruction once; after that
// code matches what an extension reports and makes one fixed tool call for each match. No
// model is called and no conversation is involved.
package standing

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/pasiphae00/aurilis-core/internal/module"
	"github.com/pasiphae00/aurilis-core/internal/store"
	"github.com/pasiphae00/aurilis-core/internal/textsafe"
	"github.com/pasiphae00/aurilis-core/internal/tool"
)

const (
	// maxPerHour is how often one instruction may act before it pauses itself. An
	// instruction that suddenly matches everything is a mistake or an attack.
	maxPerHour = 30
	maxItems   = 200     // items read from one poll
	maxPoll    = 1 << 20 // bytes of one poll's answer
	maxInput   = 4 << 10 // bytes of an instruction's fixed input
)

var migrations = []string{
	`CREATE TABLE standing (
  id INTEGER PRIMARY KEY,
  source TEXT NOT NULL,
  sender TEXT NOT NULL,
  tool TEXT NOT NULL,
  input TEXT NOT NULL,
  status TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('active','paused','deleted')),
  why TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL
);
CREATE TABLE standing_log (
  id INTEGER PRIMARY KEY,
  standing_id INTEGER NOT NULL REFERENCES standing(id),
  item TEXT NOT NULL,
  about TEXT NOT NULL,
  ok INTEGER NOT NULL,
  outcome TEXT NOT NULL,
  at INTEGER NOT NULL
);
CREATE INDEX standing_log_at ON standing_log(standing_id, at);`,
}

// Allowed is a tool the owner's configuration lets an instruction call, and the field of
// its input that names the item the instruction is acting on.
type Allowed struct {
	Tool  string // as the model knows it: "mail_move"
	Field string // "ids"
}

// Deps is what the module needs from the daemon.
type Deps struct {
	DB  *store.DB
	Now func() time.Time
	// Format shows a time as the owner reads it.
	Format func(time.Time) string
	// Tool finds a tool by name. It is asked when an instruction is made and each time one
	// acts, so it may be set after the module is built.
	Tool func(name string) (tool.Tool, bool)
	// Allowed lists the tools marked `standing` in the configuration, by source.
	Allowed func() map[string][]Allowed
	// Tell says something to the owner, unprompted.
	Tell func(ctx context.Context, text string) error
}

// Engine is the running part: the daemon gives it what each poll returned.
type Engine struct{ d Deps }

type createIn struct {
	Source string          `json:"source" jsonschema:"description=Where the items come from: the name of the extension that reports them\\, such as mail."`
	From   string          `json:"from" jsonschema:"description=The sender to match: a whole address (news@shop.example.com) or a domain (shop.example.com)\\, which also matches its subdomains."`
	Tool   string          `json:"tool" jsonschema:"description=The tool to call for each matching item. Only tools the owner's configuration allows for this are accepted."`
	Input  json.RawMessage `json:"input" jsonschema:"description=The tool's input\\, as an object\\, without the field that names the item: that is filled in for each match."`
}

type idIn struct {
	ID int64 `json:"id" jsonschema:"description=The instruction's id\\, from standing_list."`
}

type listIn struct{}

var (
	addressRe = regexp.MustCompile(`^[a-z0-9._%+-]+@[a-z0-9-]+(\.[a-z0-9-]+)+$`)
	domainRe  = regexp.MustCompile(`^[a-z0-9-]+(\.[a-z0-9-]+)+$`)
)

func (in *createIn) Validate() error {
	in.From = strings.ToLower(strings.TrimSpace(in.From))
	if !addressRe.MatchString(in.From) && !domainRe.MatchString(in.From) {
		return fmt.Errorf("from must be an address or a domain, like news@shop.example.com or shop.example.com")
	}
	var obj map[string]json.RawMessage
	if len(in.Input) > maxInput || json.Unmarshal(in.Input, &obj) != nil || obj == nil {
		return fmt.Errorf("input must be a JSON object of at most %d bytes", maxInput)
	}
	return nil
}

// matches reports whether mail from sender is covered by want, an address or a domain.
func matches(want, sender string) bool {
	sender = strings.ToLower(strings.TrimSpace(sender))
	if strings.Contains(want, "@") {
		return sender == want
	}
	_, domain, ok := strings.Cut(sender, "@")
	return ok && (domain == want || strings.HasSuffix(domain, "."+want))
}

// Instruction is one standing instruction as listed.
type Instruction struct {
	ID     int64  `json:"id"`
	Text   string `json:"text"`
	Status string `json:"status"`
	Acted  int64  `json:"acted"`
	Since  string `json:"since"`
}

// sentence is an instruction in the owner's words, built from its stored parts.
func sentence(source, sender, toolName string, input json.RawMessage) string {
	var obj map[string]json.RawMessage
	_ = json.Unmarshal(input, &obj)
	keys := make([]string, 0, len(obj))
	for k := range obj {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		v := string(obj[k])
		var s string
		if json.Unmarshal(obj[k], &s) == nil {
			v = s
		}
		parts = append(parts, k+": "+textsafe.OneLine(v))
	}
	with := ""
	if len(parts) > 0 {
		with = " with " + strings.Join(parts, ", ")
	}
	return fmt.Sprintf("When %s arrives from %s: %s%s", source, sender, toolName, with)
}

// New builds the module, creating its tables if needed.
func New(ctx context.Context, d Deps) (module.Module, *Engine, error) {
	if err := d.DB.Migrate(ctx, "standing", migrations); err != nil {
		return module.Module{}, nil, err
	}
	e := &Engine{d: d}
	list := func(ctx context.Context) ([]Instruction, error) {
		rows, err := d.DB.QueryContext(ctx, `SELECT s.id, s.source, s.sender, s.tool, s.input, s.status, s.why, s.created_at,
  (SELECT COUNT(*) FROM standing_log l WHERE l.standing_id = s.id AND l.ok = 1)
  FROM standing s WHERE s.status != 'deleted' ORDER BY s.id`)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		out := []Instruction{}
		for rows.Next() {
			var i Instruction
			var source, sender, toolName, input, why string
			var created int64
			if err := rows.Scan(&i.ID, &source, &sender, &toolName, &input, &i.Status, &why, &created, &i.Acted); err != nil {
				return nil, err
			}
			i.Text = sentence(source, sender, toolName, json.RawMessage(input))
			if why != "" {
				i.Status += ": " + why
			}
			i.Since = d.Format(store.Time(created))
			out = append(out, i)
		}
		return out, rows.Err()
	}
	stop := func(ctx context.Context, id int64) error {
		res, err := d.DB.ExecContext(ctx, `UPDATE standing SET status = 'deleted' WHERE id = ? AND status != 'deleted'`, id)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return fmt.Errorf("no standing instruction %d", id)
		}
		return nil
	}
	// check says whether an instruction may be made: the tool is one the owner allowed for
	// this source, and the input leaves the item's field for the daemon to fill.
	check := func(in createIn) (Allowed, error) {
		var names []string
		for _, a := range d.Allowed()[in.Source] {
			names = append(names, a.Tool)
			if a.Tool != in.Tool {
				continue
			}
			var obj map[string]json.RawMessage
			_ = json.Unmarshal(in.Input, &obj)
			if _, set := obj[a.Field]; set {
				return a, fmt.Errorf("leave %q out of input: it is filled in with each matching item", a.Field)
			}
			if _, ok := d.Tool(in.Tool); !ok {
				return a, fmt.Errorf("the tool %s isn't available", in.Tool)
			}
			return a, nil
		}
		if len(names) == 0 {
			return Allowed{}, fmt.Errorf("the owner's configuration allows no tool of %q to be used by a standing instruction (`standing` on the tool), or nothing reports new items from it (`poll` on the extension)", in.Source)
		}
		return Allowed{}, fmt.Errorf("a standing instruction for %q may only call: %s", in.Source, strings.Join(names, ", "))
	}
	return module.Module{
		Name: "standing",
		Records: []module.Records{{
			Name: "instructions",
			List: func(ctx context.Context) ([]module.Record, error) {
				all, err := list(ctx)
				out := make([]module.Record, len(all))
				for i, s := range all {
					out[i] = module.Record{ID: s.ID, Text: s.Text, Detail: fmt.Sprintf("%s · acted %d times · since %s", s.Status, s.Acted, s.Since)}
				}
				return out, err
			},
			Delete: stop,
		}, {
			Name: "actions",
			List: func(ctx context.Context) ([]module.Record, error) { return e.log(ctx, 50) },
		}},
		Opening: func(ctx context.Context) string {
			all, err := list(ctx)
			if err != nil || len(all) == 0 {
				return ""
			}
			var b strings.Builder
			b.WriteString("Standing instructions the owner approved. The daemon carries them out by itself as items arrive; you don't. standing_log shows what each has done:")
			for _, s := range all {
				fmt.Fprintf(&b, "\n- #%d (%s) %s", s.ID, s.Status, textsafe.Neutralize(s.Text))
			}
			return b.String()
		},
		Tools: []tool.Tool{
			tool.Must(tool.Spec[createIn]{
				Name:        "standing_create",
				Description: "Set up a standing instruction: from now on, for each new item from a sender, the daemon calls one tool with a fixed input, without asking again. Use it when the owner asks for something to happen every time, in future. It applies only to what arrives after it is approved.",
				// The owner approves the instruction itself, always, and only they can ask
				// for one: it will act later on a stranger's mail with nobody watching.
				Approval:  tool.Always,
				OwnerOnly: true,
				Acts:      true,
				Evidence:  tool.State,
				Summary: func(in createIn) string {
					s := "A standing instruction, carried out from now on without asking again:\n" + sentence(in.Source, in.From, in.Tool, in.Input) + "\nIt applies to what arrives after you approve. Stop it any time: aurilis records instructions"
					if _, err := check(in); err != nil {
						s += "\nThis can't be set up as asked: " + err.Error()
					}
					return s
				},
				Run: func(ctx context.Context, in createIn, c tool.Call) (any, error) {
					if _, err := check(in); err != nil {
						return nil, err
					}
					res, err := d.DB.ExecContext(ctx, `INSERT INTO standing(source, sender, tool, input, created_at) VALUES(?, ?, ?, ?, ?)`,
						in.Source, in.From, in.Tool, string(in.Input), store.Millis(c.Now))
					if err != nil {
						return nil, err
					}
					id, err := res.LastInsertId()
					return map[string]any{"id": id, "instruction": sentence(in.Source, in.From, in.Tool, in.Input), "applies_to": "what arrives from now on"}, err
				},
			}),
			tool.Must(tool.Spec[listIn]{
				Name:        "standing_list",
				Description: "List the standing instructions, with how often each has acted.",
				Run:         func(ctx context.Context, _ listIn, _ tool.Call) (any, error) { return list(ctx) },
			}),
			tool.Must(tool.Spec[listIn]{
				Name:        "standing_log",
				Description: "What the standing instructions have done lately: which instruction, which item, and how it went.",
				// The lines name senders and subjects of the owner's mail, in strangers' words.
				Private:   true,
				Untrusted: true,
				Run:       func(ctx context.Context, _ listIn, _ tool.Call) (any, error) { return e.log(ctx, 50) },
			}),
			tool.Must(tool.Spec[idIn]{
				Name:        "standing_stop",
				Description: "Stop a standing instruction for good, by id.",
				OwnerOnly:   true,
				Evidence:    tool.State,
				Run: func(ctx context.Context, in idIn, _ tool.Call) (any, error) {
					if err := stop(ctx, in.ID); err != nil {
						return nil, err
					}
					return map[string]any{"stopped": true}, nil
				},
			}),
		},
	}, e, nil
}

// log is the most recent actions, newest first.
func (e *Engine) log(ctx context.Context, max int) ([]module.Record, error) {
	rows, err := e.d.DB.QueryContext(ctx, `SELECT id, standing_id, about, ok, outcome, at FROM standing_log ORDER BY id DESC LIMIT ?`, max)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []module.Record{}
	for rows.Next() {
		var r module.Record
		var sid, at int64
		var ok bool
		var about, outcome string
		if err := rows.Scan(&r.ID, &sid, &about, &ok, &outcome, &at); err != nil {
			return nil, err
		}
		how := "done"
		if !ok {
			how = "failed"
		}
		r.Text = fmt.Sprintf("#%d %s: %s", sid, how, about)
		r.Detail = e.d.Format(store.Time(at)) + " · " + outcome
		out = append(out, r)
	}
	return out, rows.Err()
}

// item is one thing a poll reported. Everything in it is a stranger's or an extension's.
type item struct {
	ID      json.RawMessage `json:"id"`
	From    string          `json:"from"`
	Subject string          `json:"subject"`
}

type active struct {
	id     int64
	sender string
	tool   string
	input  string
}

// Poll asks a source what is new and carries out the instructions that match. poll calls
// the source's own tool with the cursor from last time; the cursor moves on only once every
// item has been dealt with, so a daemon stopped halfway looks at the same items again.
func (e *Engine) Poll(ctx context.Context, source string, poll func(ctx context.Context, cursor string) (string, error)) error {
	key := "standing.cursor." + source
	cursor, _, err := e.d.DB.Get(ctx, key)
	if err != nil {
		return err
	}
	text, err := poll(ctx, cursor)
	if err != nil {
		// What an extension says went wrong is its own text; it isn't repeated.
		return fmt.Errorf("couldn't ask %s what is new", source)
	}
	var got struct {
		Cursor string `json:"cursor"`
		Items  []item `json:"items"`
	}
	if len(text) > maxPoll || json.Unmarshal([]byte(text), &got) != nil || got.Cursor == "" || len(got.Cursor) > 200 {
		return fmt.Errorf("%s answered with something other than a cursor and items", source)
	}
	if len(got.Items) > maxItems {
		got.Items = got.Items[:maxItems]
	}
	// With no cursor yet the answer only says where "now" is: an instruction acts on what
	// arrives after it, never on what was already there.
	if cursor != "" && len(got.Items) > 0 {
		rules, err := e.active(ctx, source)
		if err != nil {
			return err
		}
		for _, it := range got.Items {
			for _, r := range rules {
				if matches(r.sender, it.From) {
					if err := e.act(ctx, source, r, it); err != nil {
						return err
					}
				}
			}
		}
	}
	return e.d.DB.Set(ctx, key, got.Cursor, e.d.Now())
}

func (e *Engine) active(ctx context.Context, source string) ([]active, error) {
	rows, err := e.d.DB.QueryContext(ctx, `SELECT id, sender, tool, input FROM standing WHERE source = ? AND status = 'active' ORDER BY id`, source)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []active
	for rows.Next() {
		var a active
		if err := rows.Scan(&a.id, &a.sender, &a.tool, &a.input); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// act makes the instruction's one call for one item and records it. An error returned is
// the daemon's own trouble; a call that fails is recorded and is not an error here.
func (e *Engine) act(ctx context.Context, source string, r active, it item) error {
	now := e.d.Now()
	id := strings.TrimSpace(string(it.ID))
	about := textsafe.Clip(textsafe.OneLine(fmt.Sprintf("from %s: %s", it.From, it.Subject)), 200)
	// The same item is never acted on twice by one instruction, whatever a poll repeats.
	var seen int
	err := e.d.DB.QueryRowContext(ctx, `SELECT 1 FROM standing_log WHERE standing_id = ? AND item = ? AND ok = 1`, r.id, id).Scan(&seen)
	if err == nil {
		return nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	var recent int
	if err := e.d.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM standing_log WHERE standing_id = ? AND at > ?`, r.id, store.Millis(now.Add(-time.Hour))).Scan(&recent); err != nil {
		return err
	}
	if recent >= maxPerHour {
		return e.pause(ctx, r.id, fmt.Sprintf("it acted %d times in an hour", recent))
	}
	outcome, ok := e.call(ctx, source, r, it.ID)
	_, err = e.d.DB.ExecContext(ctx, `INSERT INTO standing_log(standing_id, item, about, ok, outcome, at) VALUES(?, ?, ?, ?, ?, ?)`,
		r.id, id, about, ok, textsafe.Clip(textsafe.OneLine(outcome), 300), store.Millis(now))
	return err
}

// call fills the item into the instruction's input and runs the tool. The tool and its
// field are looked up again each time: an instruction whose tool the owner no longer
// allows is paused, never run on something else.
func (e *Engine) call(ctx context.Context, source string, r active, itemID json.RawMessage) (string, bool) {
	var field string
	for _, a := range e.d.Allowed()[source] {
		if a.Tool == r.tool {
			field = a.Field
		}
	}
	t, found := e.d.Tool(r.tool)
	if field == "" || !found {
		_ = e.pause(ctx, r.id, fmt.Sprintf("the configuration no longer allows %s for standing instructions", r.tool))
		return "not done: the tool is no longer allowed", false
	}
	var input map[string]json.RawMessage
	if json.Unmarshal([]byte(r.input), &input) != nil || !json.Valid(itemID) {
		return "not done: the stored input or the item's id wasn't understood", false
	}
	input[field] = fill(t.Schema, field, itemID)
	raw, _ := json.Marshal(input)
	out, err := t.Run(ctx, raw, tool.Call{Turn: tool.Task, Now: e.d.Now()})
	if err != nil {
		return "failed: " + err.Error(), false
	}
	return fmt.Sprint(out), true
}

// fill is the item's id as the tool's schema wants that field: in a list if it takes one.
func fill(schema json.RawMessage, field string, id json.RawMessage) json.RawMessage {
	var s struct {
		Properties map[string]struct {
			Type string `json:"type"`
		} `json:"properties"`
	}
	if json.Unmarshal(schema, &s) == nil && s.Properties[field].Type == "array" {
		return json.RawMessage("[" + string(id) + "]")
	}
	return id
}

// pause stops an instruction until the owner looks, and tells them why.
func (e *Engine) pause(ctx context.Context, id int64, why string) error {
	res, err := e.d.DB.ExecContext(ctx, `UPDATE standing SET status = 'paused', why = ? WHERE id = ? AND status = 'active'`, why, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil
	}
	return e.d.Tell(ctx, fmt.Sprintf("⏸ Standing instruction #%d is paused: %s. See it with `aurilis records instructions`; what it did is in `aurilis records actions`.", id, why))
}
