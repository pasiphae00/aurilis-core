// Package offline is a stand-in for the model, for developing extensions and surfaces
// without a key, a network or a bill. It is not a model: it does what it is told.
//
//	tools                       lists the tools it was offered
//	call NAME {"field": "x"}    calls one, exactly as a model would
//
// Anything else is said back. Everything around the model is real: tools run, approvals
// are asked for, untrusted text is wrapped. `aurilisd offline` runs the daemon on it.
package offline

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync/atomic"

	"github.com/pasiphae00/pasiphae-aurilis/internal/llm"
)

// Client is an llm.Client that calls nothing.
type Client struct {
	calls atomic.Int64
}

// Complete implements llm.Client.
func (c *Client) Complete(_ context.Context, req *llm.Request) (*llm.Response, error) {
	if req.Format != nil {
		return nil, fmt.Errorf("offline: the stand-in model can't run a check (%s)", req.Purpose)
	}
	if len(req.Messages) == 0 {
		return say("(offline) Nothing was said."), nil
	}
	last := req.Messages[len(req.Messages)-1]
	var results []string
	for _, b := range last.Content {
		if b.Kind == llm.ToolResult {
			results = append(results, b.Text)
		}
	}
	if len(results) > 0 {
		return say("(offline) The tool answered:\n" + strings.Join(results, "\n")), nil
	}
	text := last.Text()
	// An owner's message opens with the time, in brackets.
	if strings.HasPrefix(text, "[") {
		if _, rest, ok := strings.Cut(text, "] "); ok {
			text = rest
		}
	}
	text = strings.TrimSpace(text)
	names := make([]string, len(req.Tools))
	for i, t := range req.Tools {
		names[i] = t.Name
	}
	switch word, rest, _ := strings.Cut(text, " "); {
	case text == "tools":
		var b strings.Builder
		b.WriteString("(offline) Tools:")
		for _, t := range req.Tools {
			line, _, _ := strings.Cut(t.Description, "\n")
			fmt.Fprintf(&b, "\n- %s: %s", t.Name, line)
		}
		return say(b.String()), nil
	case word == "call":
		name, input, _ := strings.Cut(strings.TrimSpace(rest), " ")
		if input = strings.TrimSpace(input); input == "" {
			input = "{}"
		}
		known := false
		for _, n := range names {
			known = known || n == name
		}
		if !known {
			return say(fmt.Sprintf("(offline) There is no tool %q. Tools: %s", name, strings.Join(names, ", "))), nil
		}
		if !json.Valid([]byte(input)) {
			return say("(offline) The input must be JSON, like: call " + name + ` {"field": "value"}`), nil
		}
		id := fmt.Sprintf("offline_%d", c.calls.Add(1))
		return &llm.Response{Stop: llm.StopToolUse, Usage: llm.Usage{Model: "offline"}, Message: llm.Message{Role: llm.Assistant, Content: []llm.Block{
			{Kind: llm.ToolUse, ID: id, Name: name, Input: json.RawMessage(input)},
		}}}, nil
	}
	if r := []rune(text); len(r) > 400 {
		text = string(r[:400]) + "…"
	}
	return say("(offline: no model was called) " + text + "\n\nSay `tools` to list the tools, or `call NAME {...}` to call one."), nil
}

func say(text string) *llm.Response {
	return &llm.Response{Stop: llm.StopEnd, Usage: llm.Usage{Model: "offline"}, Message: llm.Message{Role: llm.Assistant, Content: []llm.Block{llm.TextBlock(text)}}}
}
