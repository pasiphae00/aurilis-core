// Package extension runs tools that live outside the daemon (RFC 0011).
//
// An extension is a program the owner chose to install. The daemon starts it, speaks the
// Model Context Protocol to it over its standard input and output, and offers its tools to
// the model beside the built-in ones. The extension is not trusted to say what its tools
// are: every one is treated as acting on the world with private, third-party output, and
// asks before it runs, unless the owner's configuration says otherwise for that tool.
package extension

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os/exec"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pasiphae00/pasiphae-aurilis/internal/textsafe"
	"github.com/pasiphae00/pasiphae-aurilis/internal/tool"
)

const (
	protocolVersion = "2025-06-18"
	maxTools        = 200
	maxDescription  = 1024     // characters of a tool's description the model is shown
	maxSchema       = 64 << 10 // bytes of one tool's input schema
	maxSchemaProse  = 500      // characters of one description inside a schema
	maxSchemaDepth  = 32       // levels of nesting in a schema
	startTimeout    = 15 * time.Second
	// A stopped extension is started again when a tool of its is next called, but not more
	// often than this: one that dies on start must not be spun in a loop.
	restartEvery = 5 * time.Second
)

// Trust is what the owner says about one tool. The extension has no say.
type Trust struct {
	Acts      bool
	Private   bool
	OwnerOnly bool
	Approval  tool.Approval
}

// Strict is the trust of a tool the owner has said nothing about: it reaches the world, it
// reads private data, and it always asks.
var Strict = Trust{Acts: true, Private: true, Approval: tool.Always}

// Config is one extension.
type Config struct {
	Name    string            // a short lower-case word; its tools are offered as NAME_tool
	Command []string          // the program and its arguments
	Env     []string          // the whole environment of the process, as KEY=value
	Dir     string            // its working directory
	Timeout time.Duration     // how long one call may take
	Tools   map[string]Trust  // the owner's word on a tool, by the extension's name for it
	Taken   func(string) bool // reports a tool name that is already in use
}

// State is how an extension is doing, for the status report. Its text is the daemon's own.
type State struct {
	Name    string   `json:"name"`
	Running bool     `json:"running"`
	Tools   int      `json:"tools"`
	Error   string   `json:"error,omitempty"`
	Notes   []string `json:"notes,omitempty"` // tools left out, settings that matched nothing
}

// Host is one running extension.
type Host struct {
	cfg Config
	log *slog.Logger

	mu        sync.Mutex // one call at a time; guards lastStart
	lastStart time.Time
	cur       atomic.Pointer[proc]
	closed    atomic.Bool

	smu   sync.Mutex // guards the fields below
	err   string
	tools int
	notes []string
}

var nameRe = regexp.MustCompile(`^[a-z][a-z0-9]{0,19}$`)

// Start runs the extension and asks it for its tools. The tool list is read once: it is
// part of the model's cached prefix, so it stays as it was at start even if the extension
// later says it changed.
//
// A Host is always returned, so that a failure shows in the status report; with an error it
// has no tools.
func Start(ctx context.Context, cfg Config, log *slog.Logger) (*Host, []tool.Tool, error) {
	h := &Host{cfg: cfg, log: log}
	if !nameRe.MatchString(cfg.Name) || len(cfg.Command) == 0 {
		err := fmt.Errorf("extension %q: needs a short lower-case name and a command", cfg.Name)
		h.setErr(err.Error())
		return h, nil, err
	}
	if h.cfg.Timeout <= 0 {
		h.cfg.Timeout = time.Minute
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, startTimeout)
	defer cancel()
	p, err := h.start(ctx)
	if err != nil {
		return h, nil, err
	}
	listed, err := list(ctx, p)
	if err != nil {
		p.kill()
		err = fmt.Errorf("extension %s: couldn't list its tools: %w", cfg.Name, plain(err))
		h.setErr(err.Error())
		return h, nil, err
	}
	var tools []tool.Tool
	seen := map[string]bool{}
	for _, l := range listed {
		seen[l.Name] = true
		t, err := h.build(l)
		if err == nil && (cfg.Taken != nil && cfg.Taken(t.Name) || has(tools, t.Name)) {
			err = errors.New("another tool already has that name")
		}
		if err != nil {
			h.note(fmt.Sprintf("tool %s left out: %v", label(l.Name), err))
			continue
		}
		tools = append(tools, t)
	}
	var unknown []string
	for name := range cfg.Tools {
		if !seen[name] {
			unknown = append(unknown, label(name))
		}
	}
	sort.Strings(unknown)
	for _, name := range unknown {
		h.note(fmt.Sprintf("the configuration names a tool %s that the extension doesn't offer", name))
	}
	h.smu.Lock()
	h.tools = len(tools)
	h.smu.Unlock()
	return h, tools, nil
}

func has(tools []tool.Tool, name string) bool {
	for _, t := range tools {
		if t.Name == name {
			return true
		}
	}
	return false
}

// label is a name from the extension, made safe to show in the daemon's own words.
func label(name string) string {
	name = textsafe.OneLine(textsafe.StripInvisible(name))
	if r := []rune(name); len(r) > 40 {
		name = string(r[:40]) + "…"
	}
	return fmt.Sprintf("%q", name)
}

// plain is an error with any text the extension wrote taken out: what is left is safe for
// the status report and the log.
func plain(err error) error {
	var re *rpcError
	if errors.As(err, &re) {
		return fmt.Errorf("it answered with error %d", re.Code)
	}
	return err
}

func (h *Host) setErr(s string) {
	h.smu.Lock()
	h.err = s
	h.smu.Unlock()
}

func (h *Host) note(s string) {
	h.log.Warn("extension: "+s, "extension", h.cfg.Name)
	h.smu.Lock()
	h.notes = append(h.notes, s)
	h.smu.Unlock()
}

// State reports how the extension is doing. It never waits for a call in progress.
func (h *Host) State() State {
	h.smu.Lock()
	defer h.smu.Unlock()
	s := State{Name: h.cfg.Name, Tools: h.tools, Error: h.err, Notes: append([]string(nil), h.notes...)}
	if p := h.cur.Load(); p != nil && !p.stopped() {
		s.Running = true
	} else if s.Error == "" {
		s.Error = "it stopped; it is started again when one of its tools is next used"
	}
	return s
}

// Close stops the extension: it is asked to leave by closing its input, and killed if it
// doesn't.
func (h *Host) Close() {
	h.closed.Store(true)
	p := h.cur.Load()
	if p == nil {
		return
	}
	p.in.Close()
	select {
	case <-p.done:
	case <-time.After(2 * time.Second):
		p.kill()
		<-p.done
	}
}

// start runs the process and completes the protocol's opening exchange. h.mu is held.
func (h *Host) start(ctx context.Context) (*proc, error) {
	h.lastStart = time.Now()
	cmd := exec.Command(h.cfg.Command[0], h.cfg.Command[1:]...)
	cmd.Env = append([]string{}, h.cfg.Env...)
	cmd.Dir = h.cfg.Dir
	// What the extension writes to its standard error may hold anything, so it is kept out
	// of the ordinary log: it shows only at debug level.
	cmd.Stderr = &stderr{log: h.log, name: h.cfg.Name}
	p, err := run(cmd)
	if err != nil {
		err = fmt.Errorf("extension %s: couldn't start: %w", h.cfg.Name, err)
		h.setErr(err.Error())
		return nil, err
	}
	h.cur.Store(p)
	init := map[string]any{
		"protocolVersion": protocolVersion,
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]string{"name": "aurilis", "version": "1"},
	}
	if _, err := p.call(ctx, "initialize", init); err != nil {
		p.kill()
		err = fmt.Errorf("extension %s: didn't complete the opening exchange: %w", h.cfg.Name, plain(err))
		h.setErr(err.Error())
		return nil, err
	}
	if err := p.notify("notifications/initialized"); err != nil {
		p.kill()
		err = fmt.Errorf("extension %s: stopped during the opening exchange", h.cfg.Name)
		h.setErr(err.Error())
		return nil, err
	}
	h.setErr("")
	return p, nil
}

type listed struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"inputSchema"`
}

func list(ctx context.Context, p *proc) ([]listed, error) {
	var all []listed
	cursor := ""
	for {
		params := map[string]any{}
		if cursor != "" {
			params["cursor"] = cursor
		}
		raw, err := p.call(ctx, "tools/list", params)
		if err != nil {
			return nil, err
		}
		var page struct {
			Tools      []listed `json:"tools"`
			NextCursor string   `json:"nextCursor"`
		}
		if err := json.Unmarshal(raw, &page); err != nil {
			return nil, errors.New("its tool list wasn't understood")
		}
		all = append(all, page.Tools...)
		if len(all) > maxTools {
			return nil, fmt.Errorf("it offers more than %d tools", maxTools)
		}
		if page.NextCursor == "" || len(page.Tools) == 0 {
			return all, nil
		}
		cursor = page.NextCursor
	}
}

var notWord = regexp.MustCompile(`[^a-z0-9]+`)

// build makes the tool the model is offered from what the extension listed and what the
// owner said about it.
func (h *Host) build(l listed) (tool.Tool, error) {
	local := strings.Trim(notWord.ReplaceAllString(strings.ToLower(l.Name), "_"), "_")
	if local == "" {
		return tool.Tool{}, errors.New("its name has no letters or digits")
	}
	if len(l.InputSchema) > maxSchema {
		return tool.Tool{}, errors.New("its input schema is too large")
	}
	trust, ok := h.cfg.Tools[l.Name]
	if !ok {
		trust = Strict
	}
	// The description is the extension's words in the model's prompt. It is cut, cleaned of
	// anything that could pass for the daemon's own markers, and labelled with its source.
	desc := []rune(strings.TrimSpace(l.Description))
	if len(desc) > maxDescription {
		desc = desc[:maxDescription]
	}
	evidence := tool.Lookup
	if trust.Acts {
		evidence = tool.State
	}
	// The schema is in the model's prompt too, and its descriptions are free text.
	schema, err := cleanSchema(l.InputSchema)
	if err != nil {
		return tool.Tool{}, err
	}
	theirs := l.Name
	return tool.NewRaw(tool.Raw{
		Name:        h.cfg.Name + "_" + local,
		Description: fmt.Sprintf("[from the %s extension] %s", h.cfg.Name, textsafe.Neutralize(string(desc))),
		Schema:      schema,
		Private:     trust.Private,
		OwnerOnly:   trust.OwnerOnly,
		Acts:        trust.Acts,
		Approval:    trust.Approval,
		Evidence:    evidence,
		// Never the owner's to relax: what another program returns is always wrapped as data.
		Untrusted: true,
		Run: func(ctx context.Context, input json.RawMessage, _ tool.Call) (any, error) {
			return h.call(ctx, theirs, input)
		},
	})
}

// cleanSchema is an extension's input schema as the model is shown it. A schema is mostly
// structure, but its descriptions, titles and examples are the extension's own words, placed
// in the prompt outside any wrapper. So they are cut and neutralised like its tool
// description, and nothing anywhere in the schema carries a hidden character.
func cleanSchema(raw json.RawMessage) (json.RawMessage, error) {
	if len(raw) == 0 {
		return raw, nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, errors.New("its input schema isn't valid JSON")
	}
	v, err := cleanSchemaValue(v, "", 0)
	if err != nil {
		return nil, err
	}
	return json.Marshal(v)
}

// prose is the schema keywords whose value is text for a reader, not structure.
var prose = map[string]bool{"description": true, "title": true, "$comment": true, "markdownDescription": true}

func cleanSchemaValue(v any, key string, depth int) (any, error) {
	if depth > maxSchemaDepth {
		return nil, errors.New("its input schema is nested too deeply")
	}
	switch x := v.(type) {
	case string:
		if !prose[key] {
			return textsafe.StripInvisible(x), nil
		}
		if r := []rune(x); len(r) > maxSchemaProse {
			x = string(r[:maxSchemaProse])
		}
		return textsafe.Neutralize(x), nil
	case []any:
		for i := range x {
			c, err := cleanSchemaValue(x[i], key, depth+1)
			if err != nil {
				return nil, err
			}
			x[i] = c
		}
		return x, nil
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, c := range x {
			// Under "properties" the keys are parameter names, not keywords.
			child := k
			if key == "properties" || key == "$defs" || key == "definitions" || key == "patternProperties" {
				child = ""
			}
			c, err := cleanSchemaValue(c, child, depth+1)
			if err != nil {
				return nil, err
			}
			out[textsafe.StripInvisible(k)] = c
		}
		return out, nil
	}
	return v, nil
}

// call runs one tool. If the extension has stopped it is started again first.
func (h *Host) call(ctx context.Context, name string, input json.RawMessage) (string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed.Load() {
		return "", fmt.Errorf("the %s extension is shut down", h.cfg.Name)
	}
	p := h.cur.Load()
	if p == nil || p.stopped() {
		if time.Since(h.lastStart) < restartEvery {
			return "", fmt.Errorf("the %s extension isn't running; nothing was done. It will be started again shortly", h.cfg.Name)
		}
		sctx, cancel := context.WithTimeout(ctx, startTimeout)
		np, err := h.start(sctx)
		cancel()
		if err != nil {
			return "", fmt.Errorf("the %s extension isn't running and couldn't be started; nothing was done", h.cfg.Name)
		}
		h.log.Info("extension: started again", "extension", h.cfg.Name)
		p = np
	}
	ctx, cancel := context.WithTimeout(ctx, h.cfg.Timeout)
	defer cancel()
	raw, err := p.call(ctx, "tools/call", map[string]any{"name": name, "arguments": input})
	var re *rpcError
	switch {
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		// Its state is unknown now, so it is stopped rather than asked again.
		return "", fmt.Errorf("the %s extension didn't answer within %s and was stopped. Whatever it was doing may or may not have happened", h.cfg.Name, h.cfg.Timeout)
	case errors.As(err, &re):
		return "", fmt.Errorf("the %s extension refused the call: %s", h.cfg.Name, re.Message)
	case err != nil:
		return "", fmt.Errorf("the %s extension stopped during the call. Whatever it was doing may or may not have happened", h.cfg.Name)
	}
	var res struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		Structured json.RawMessage `json:"structuredContent"`
		IsError    bool            `json:"isError"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return "", fmt.Errorf("the %s extension's answer wasn't understood", h.cfg.Name)
	}
	var parts []string
	for _, c := range res.Content {
		if c.Type == "text" {
			parts = append(parts, c.Text)
		} else {
			parts = append(parts, fmt.Sprintf("[%s content left out: only text is read]", textsafe.OneLine(c.Type)))
		}
	}
	text := strings.Join(parts, "\n")
	if text == "" && len(res.Structured) > 0 {
		text = string(res.Structured)
	}
	if res.IsError {
		return "", errors.New(text)
	}
	return text, nil
}

// stderr sends what an extension writes to its standard error to the debug log.
type stderr struct {
	log  *slog.Logger
	name string
}

func (s *stderr) Write(b []byte) (int, error) {
	line := strings.TrimSpace(string(b))
	if len(line) > 500 {
		line = line[:500]
	}
	if line != "" {
		s.log.Debug("extension: stderr", "extension", s.name, "text", line)
	}
	return len(b), nil
}
