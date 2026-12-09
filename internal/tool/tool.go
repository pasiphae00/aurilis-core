// Package tool defines what a tool is and how tools are registered (RFC 0005).
//
// A tool declares, as data, everything the agent needs to gate it: whether its results are
// private, whether it changes the world, when it needs the owner's approval, and what kind
// of evidence its results are. The agent enforces those declarations in code; a tool never
// decides for itself that it may run.
package tool

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"time"

	"github.com/invopop/jsonschema"
)

// Turn is what started the turn a tool is called in.
type Turn string

const (
	Owner    Turn = "owner"    // the owner's own message
	Event    Turn = "event"    // something the daemon noticed (a reminder, an alert)
	Task     Turn = "task"     // a standing task's scheduled run
	FollowUp Turn = "approval" // carrying on after the owner approved something
)

// Approval is when a tool needs the owner's yes before it runs.
type Approval int

const (
	// Never: the tool only reads, or only changes the daemon's own state.
	Never Approval = iota
	// Always: the tool reaches the world (sends, publishes, pays, deletes).
	Always
	// WhenPrivate: the tool publishes something, which is harmless unless private data is
	// in the conversation to leak. It runs unasked only while none is.
	WhenPrivate
	// WhenOutside: the tool leaves something that outlasts the conversation (a saved note
	// that every later conversation opens with). It runs unasked only while no text from
	// outside is in the conversation to have put it up to it.
	WhenOutside
)

// Evidence is what a tool's results are worth to the fact check on a reply.
type Evidence int

const (
	// Lookup: the tool reads something (a note, a mailbox), so its results support the reply.
	Lookup Evidence = iota
	// State: the tool only records or changes the daemon's own state, so it sources no facts.
	State
	// Live: the tool looks the outside world up now (the web, a booking API).
	Live
)

// Call is the context a tool runs in.
type Call struct {
	Turn Turn
	Now  time.Time
}

// Tool is one capability the model can ask for.
type Tool struct {
	Name        string
	Description string
	Schema      json.RawMessage // JSON Schema of the input object

	// Private: reading this tool's results puts private data into the conversation.
	Private bool
	// OwnerOnly: callable only in a turn the owner's own message started.
	OwnerOnly bool
	// Acts: the tool acts in the world, so the policy guard judges each call first.
	Acts bool
	// Untrusted: the results hold third-party text (mail, web pages, file contents), so the
	// agent wraps them as data before the model reads them.
	Untrusted bool
	Approval  Approval
	Evidence  Evidence

	// Summarize validates the input and says in plain words exactly what will happen, for
	// the approval request. The text is empty for a tool that never asks.
	Summarize func(input json.RawMessage) (string, error)
	// Run does it. input has already been validated against the tool's input type.
	Run func(ctx context.Context, input json.RawMessage, c Call) (any, error)
}

// Spec is a Tool written against a typed input.
type Spec[In any] struct {
	Name        string
	Description string
	Private     bool
	OwnerOnly   bool
	Acts        bool
	Untrusted   bool
	Approval    Approval
	Evidence    Evidence
	Summary     func(In) string
	Run         func(ctx context.Context, in In, c Call) (any, error)
}

// Validator is implemented by input types with rules a schema can't express.
type Validator interface {
	Validate() error
}

var nameRe = regexp.MustCompile(`^[a-z][a-z0-9_]{1,62}$`)

// New builds a Tool from a Spec. The JSON Schema comes from In's struct tags
// (`json:"..."` and `jsonschema:"description=..."`); a field without omitempty is required.
// Input is decoded strictly: an unknown field is an error, not something to ignore.
func New[In any](s Spec[In]) (Tool, error) {
	if !nameRe.MatchString(s.Name) {
		return Tool{}, fmt.Errorf("tool: bad name %q", s.Name)
	}
	if s.Run == nil || s.Description == "" {
		return Tool{}, fmt.Errorf("tool %s: needs a description and a Run", s.Name)
	}
	if s.Approval != Never && s.Summary == nil {
		return Tool{}, fmt.Errorf("tool %s: a tool that needs approval needs a Summary", s.Name)
	}
	r := jsonschema.Reflector{DoNotReference: true, ExpandedStruct: true}
	schema := r.Reflect(new(In))
	schema.Version, schema.ID = "", ""
	raw, err := json.Marshal(schema)
	if err != nil {
		return Tool{}, fmt.Errorf("tool %s: schema: %w", s.Name, err)
	}
	// A tool that acts on the world can never run unasked (RFC 0005).
	if s.Acts && s.Approval == Never {
		return Tool{}, fmt.Errorf("tool %s: a tool that acts needs an approval rule", s.Name)
	}
	decode := func(input json.RawMessage) (In, error) {
		var in In
		dec := json.NewDecoder(bytes.NewReader(input))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&in); err != nil {
			return in, fmt.Errorf("invalid input: %w", err)
		}
		if v, ok := any(&in).(Validator); ok {
			if err := v.Validate(); err != nil {
				return in, fmt.Errorf("invalid input: %w", err)
			}
		}
		return in, nil
	}
	t := Tool{
		Name: s.Name, Description: s.Description, Schema: raw,
		Private: s.Private, OwnerOnly: s.OwnerOnly, Acts: s.Acts, Untrusted: s.Untrusted, Approval: s.Approval, Evidence: s.Evidence,
		Run: func(ctx context.Context, input json.RawMessage, c Call) (any, error) {
			in, err := decode(input)
			if err != nil {
				return nil, err
			}
			return s.Run(ctx, in, c)
		},
	}
	// Summarize also validates: the agent calls it before anything else, so a malformed
	// action is never run and never shown to the owner.
	t.Summarize = func(input json.RawMessage) (string, error) {
		in, err := decode(input)
		if err != nil {
			return "", err
		}
		if s.Summary == nil {
			return "", nil
		}
		return s.Summary(in), nil
	}
	return t, nil
}

// Raw describes a tool whose input schema is given, not reflected from a Go type: one that
// lives outside this program (RFC 0011).
type Raw struct {
	Name        string
	Description string
	Schema      json.RawMessage // a JSON Schema whose type is "object"
	Private     bool
	OwnerOnly   bool
	Acts        bool
	Untrusted   bool
	Approval    Approval
	Evidence    Evidence
	Run         func(ctx context.Context, input json.RawMessage, c Call) (any, error)
}

// NewRaw builds a Tool from a Raw, under the same rules as New. The input can't be decoded
// into a type here, so it is only checked to be a JSON object; the summary the owner reads
// is the input itself, one field to a line, which is all that can be said without trusting
// whoever wrote the tool.
func NewRaw(r Raw) (Tool, error) {
	if !nameRe.MatchString(r.Name) {
		return Tool{}, fmt.Errorf("tool: bad name %q", r.Name)
	}
	if r.Run == nil || r.Description == "" {
		return Tool{}, fmt.Errorf("tool %s: needs a description and a Run", r.Name)
	}
	if r.Acts && r.Approval == Never {
		return Tool{}, fmt.Errorf("tool %s: a tool that acts needs an approval rule", r.Name)
	}
	var schema struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(r.Schema, &schema); err != nil || schema.Type != "object" {
		return Tool{}, fmt.Errorf("tool %s: the input schema must be a JSON Schema of type object", r.Name)
	}
	object := func(input json.RawMessage) (map[string]json.RawMessage, error) {
		var m map[string]json.RawMessage
		if err := json.Unmarshal(input, &m); err != nil || m == nil {
			return nil, fmt.Errorf("invalid input: it must be a JSON object")
		}
		return m, nil
	}
	return Tool{
		Name: r.Name, Description: r.Description, Schema: r.Schema,
		Private: r.Private, OwnerOnly: r.OwnerOnly, Acts: r.Acts, Untrusted: r.Untrusted, Approval: r.Approval, Evidence: r.Evidence,
		Summarize: func(input json.RawMessage) (string, error) {
			m, err := object(input)
			if err != nil || r.Approval == Never {
				return "", err
			}
			keys := make([]string, 0, len(m))
			for k := range m {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			var b bytes.Buffer
			b.WriteString(r.Name)
			for _, k := range keys {
				v := string(m[k])
				var s string
				if json.Unmarshal(m[k], &s) == nil {
					v = s
				}
				fmt.Fprintf(&b, "\n%s: %s", k, v)
			}
			return b.String(), nil
		},
		Run: func(ctx context.Context, input json.RawMessage, c Call) (any, error) {
			if _, err := object(input); err != nil {
				return nil, err
			}
			return r.Run(ctx, input, c)
		},
	}, nil
}

// Must is New for tools defined at start-up, where a bad definition is a programming error.
func Must[In any](s Spec[In]) Tool {
	t, err := New(s)
	if err != nil {
		panic(err)
	}
	return t
}

// Registry is the set of tools the agent offers. Its order is fixed (by name), because the
// tool list is part of the model's cached prefix and must not shuffle between calls.
type Registry struct {
	tools map[string]Tool
}

// NewRegistry returns a registry of tools; two tools with one name is an error.
func NewRegistry(tools ...Tool) (*Registry, error) {
	r := &Registry{tools: map[string]Tool{}}
	for _, t := range tools {
		if _, dup := r.tools[t.Name]; dup {
			return nil, fmt.Errorf("tool: %s is registered twice", t.Name)
		}
		r.tools[t.Name] = t
	}
	return r, nil
}

// Get finds a tool by name.
func (r *Registry) Get(name string) (Tool, bool) {
	t, ok := r.tools[name]
	return t, ok
}

// All lists the tools in their fixed order.
func (r *Registry) All() []Tool {
	out := make([]Tool, 0, len(r.tools))
	for _, t := range r.tools {
		out = append(out, t)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}
