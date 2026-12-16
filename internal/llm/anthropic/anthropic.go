// Package anthropic implements llm.Client with the Anthropic SDK.
//
// It is the only package that imports the SDK. Conversation blocks cross this boundary in
// the API's own wire form: what the model returned is kept as raw JSON and sent back
// unchanged, because model reasoning and hosted-tool blocks are only valid byte for byte.
package anthropic

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	sdk "github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/option"
	"github.com/anthropics/anthropic-sdk-go/v2/packages/param"

	"github.com/pasiphae00/aurilis-core/internal/llm"
)

// Client talks to the Claude API.
type Client struct {
	sdk sdk.Client
}

// New returns a Client. With no options the SDK finds credentials itself: the
// ANTHROPIC_API_KEY environment variable, or a profile from `ant auth login`.
func New(opts ...option.RequestOption) *Client {
	return &Client{sdk: sdk.NewClient(opts...)}
}

// wire types: the parts of the Messages API this adapter reads and writes itself.
type wireMessage struct {
	Role    string            `json:"role"`
	Content []json.RawMessage `json:"content"`
}

type wireUsage struct {
	Type          string `json:"type"`
	Model         string `json:"model"`
	Input         int64  `json:"input_tokens"`
	Output        int64  `json:"output_tokens"`
	CacheRead     int64  `json:"cache_read_input_tokens"`
	CacheCreation int64  `json:"cache_creation_input_tokens"`
	Speed         string `json:"speed"`
}

type wireResponse struct {
	Model      string            `json:"model"`
	StopReason string            `json:"stop_reason"`
	Content    []json.RawMessage `json:"content"`
	Usage      struct {
		wireUsage
		Iterations []wireUsage `json:"iterations"`
	} `json:"usage"`
}

// encode turns a block into the API's JSON. A block that came from the API goes back as it
// came.
func encode(b llm.Block) (json.RawMessage, error) {
	if len(b.Raw) > 0 {
		return b.Raw, nil
	}
	switch b.Kind {
	case llm.Text:
		return json.Marshal(map[string]any{"type": "text", "text": b.Text})
	case llm.ToolResult:
		m := map[string]any{"type": "tool_result", "tool_use_id": b.ID, "content": b.Text}
		if b.IsError {
			m["is_error"] = true
		}
		return json.Marshal(m)
	case llm.ToolUse:
		in := b.Input
		if len(in) == 0 {
			in = json.RawMessage(`{}`)
		}
		return json.Marshal(map[string]any{"type": "tool_use", "id": b.ID, "name": b.Name, "input": in})
	}
	return nil, fmt.Errorf("anthropic: a %s block has no wire form", b.Kind)
}

// decode reads one block of a response, keeping its raw form for replay.
func decode(raw json.RawMessage) (llm.Block, error) {
	var head struct {
		Type  string          `json:"type"`
		Text  string          `json:"text"`
		ID    string          `json:"id"`
		Name  string          `json:"name"`
		Input json.RawMessage `json:"input"`
	}
	if err := json.Unmarshal(raw, &head); err != nil {
		return llm.Block{}, fmt.Errorf("anthropic: unreadable content block: %w", err)
	}
	b := llm.Block{Raw: raw}
	switch head.Type {
	case "text":
		b.Kind, b.Text = llm.Text, head.Text
	case "tool_use":
		b.Kind, b.ID, b.Name, b.Input = llm.ToolUse, head.ID, head.Name, head.Input
	case "server_tool_use":
		b.Kind, b.ID, b.Name, b.Input, b.Hosted = llm.ToolUse, head.ID, head.Name, head.Input, true
	case "thinking", "redacted_thinking":
		b.Kind = llm.Thinking
	default:
		b.Kind = llm.Opaque
	}
	return b, nil
}

func (c *Client) params(req *llm.Request) (sdk.BetaMessageNewParams, error) {
	p := sdk.BetaMessageNewParams{
		Model:     req.Model,
		MaxTokens: int64(req.MaxTokens),
	}
	if req.System != "" {
		p.System = []sdk.BetaTextBlockParam{{Text: req.System}}
	}
	for _, m := range req.Messages {
		w := wireMessage{Role: string(m.Role)}
		for _, b := range m.Content {
			raw, err := encode(b)
			if err != nil {
				return p, err
			}
			w.Content = append(w.Content, raw)
		}
		raw, err := json.Marshal(w)
		if err != nil {
			return p, err
		}
		p.Messages = append(p.Messages, param.Override[sdk.BetaMessageParam](json.RawMessage(raw)))
	}
	// Tool order is fixed by the caller so the cached prefix is stable: our tools, then the
	// hosted ones, then the advisor.
	for _, t := range req.Tools {
		raw, err := json.Marshal(map[string]any{"name": t.Name, "description": t.Description, "input_schema": t.Schema})
		if err != nil {
			return p, err
		}
		tp := param.Override[sdk.BetaToolParam](json.RawMessage(raw))
		p.Tools = append(p.Tools, sdk.BetaToolUnionParam{OfTool: &tp})
	}
	for _, h := range req.Hosted {
		var uses param.Opt[int64]
		if h.MaxUses > 0 {
			uses = sdk.Int(int64(h.MaxUses))
		}
		switch h.Name {
		case "web_search":
			p.Tools = append(p.Tools, sdk.BetaToolUnionParam{OfWebSearchTool20260318: &sdk.BetaWebSearchTool20260318Param{MaxUses: uses}})
		case "web_fetch":
			p.Tools = append(p.Tools, sdk.BetaToolUnionParam{OfWebFetchTool20260318: &sdk.BetaWebFetchTool20260318Param{MaxUses: uses}})
		default:
			return p, fmt.Errorf("anthropic: no hosted tool %q", h.Name)
		}
	}
	if req.Advisor != "" && req.Advisor != req.Model {
		p.Tools = append(p.Tools, sdk.BetaToolUnionParam{OfAdvisorTool20260301: &sdk.BetaAdvisorTool20260301Param{
			Model:   req.Advisor,
			MaxUses: sdk.Int(3),
			Caching: sdk.NewBetaCacheControlEphemeralParam(),
		}})
		p.Betas = append(p.Betas, sdk.AnthropicBetaAdvisorTool2026_03_01)
	}
	if req.Fallbacks {
		p.Fallbacks = sdk.BetaFallbacksParamOfDefault()
		p.Betas = append(p.Betas, sdk.AnthropicBetaServerSideFallback2026_07_01)
	}
	if req.Effort != "" {
		p.OutputConfig.Effort = sdk.BetaOutputConfigEffort(req.Effort)
	}
	if req.Format != nil {
		var schema map[string]any
		if err := json.Unmarshal(req.Format.Schema, &schema); err != nil {
			return p, fmt.Errorf("anthropic: output schema: %w", err)
		}
		p.OutputConfig.Format = sdk.BetaJSONOutputFormatParam{Schema: schema}
	} else {
		// A conversation's prefix (tools, system, earlier turns) is cached; a one-shot
		// check has nothing worth caching.
		p.CacheControl = sdk.NewBetaCacheControlEphemeralParam()
	}
	if req.Speed == llm.Fast {
		p.Speed = sdk.BetaMessageNewParamsSpeedFast
	}
	return p, nil
}

// Complete implements llm.Client.
func (c *Client) Complete(ctx context.Context, req *llm.Request) (*llm.Response, error) {
	p, err := c.params(req)
	if err != nil {
		return nil, err
	}
	msg, err := c.sdk.Beta.Messages.New(ctx, p)
	if err != nil {
		return nil, classify(err)
	}
	var w wireResponse
	if err := json.Unmarshal([]byte(msg.RawJSON()), &w); err != nil {
		return nil, fmt.Errorf("anthropic: unreadable response: %w", err)
	}
	out := &llm.Response{Message: llm.Message{Role: llm.Assistant}}
	for _, raw := range w.Content {
		b, err := decode(raw)
		if err != nil {
			return nil, err
		}
		out.Message.Content = append(out.Message.Content, b)
	}
	switch w.StopReason {
	case "end_turn", "stop_sequence":
		out.Stop = llm.StopEnd
	case "tool_use":
		out.Stop = llm.StopToolUse
	case "max_tokens":
		out.Stop = llm.StopMaxTokens
	case "refusal":
		out.Stop = llm.StopRefusal
	case "pause_turn":
		out.Stop = llm.StopPause
	case "model_context_window_exceeded":
		return nil, llm.ErrContextTooLong
	default:
		return nil, fmt.Errorf("anthropic: unknown stop reason %q", w.StopReason)
	}
	out.Usage = usage(w.Usage.wireUsage, w.Model)
	// Advisor consultations are their own inferences, billed at the advisor model's rates.
	for _, it := range w.Usage.Iterations {
		if it.Type == "advisor_message" {
			out.Extra = append(out.Extra, usage(it, it.Model))
		}
	}
	return out, nil
}

func usage(u wireUsage, model string) llm.Usage {
	speed := llm.Standard
	if u.Speed == "fast" {
		speed = llm.Fast
	}
	return llm.Usage{Model: model, Input: u.Input, Output: u.Output, CacheRead: u.CacheRead, CacheWrite: u.CacheCreation, Speed: speed}
}

// classify maps an SDK error onto the errors the daemon reacts to. The SDK has already
// retried what retrying can fix.
func classify(err error) error {
	var api *sdk.Error
	if !errors.As(err, &api) {
		return fmt.Errorf("anthropic: %w", err) // transport: the network, a timeout
	}
	switch {
	case api.StatusCode == http.StatusUnauthorized, api.StatusCode == http.StatusForbidden:
		return fmt.Errorf("%w (set ANTHROPIC_API_KEY in the daemon's environment or in a .env where it starts, or run `ant auth login` as its user): %w", llm.ErrAuth, err)
	case api.StatusCode == http.StatusTooManyRequests:
		return fmt.Errorf("%w: %w", llm.ErrRateLimited, err)
	case api.StatusCode == http.StatusRequestEntityTooLarge,
		api.StatusCode == http.StatusBadRequest && tooLong(api.Error()):
		return fmt.Errorf("%w: %w", llm.ErrContextTooLong, err)
	case api.StatusCode >= 500:
		return fmt.Errorf("%w: %w", llm.ErrUnavailable, err)
	}
	return err // the SDK's message already names the API, the status and the request id
}

// tooLong recognises the 400 the API returns when a prompt exceeds the context window.
// There is no dedicated error code for it, so this reads the message.
func tooLong(msg string) bool {
	msg = strings.ToLower(msg)
	return strings.Contains(msg, "prompt is too long") || strings.Contains(msg, "context window")
}
