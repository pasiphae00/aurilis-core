// Package llm is the daemon's view of a language model (RFC 0002): a request, a response,
// and the conversation between them, with nothing about transport or vendor SDKs.
//
// The rest of the daemon depends only on this package. internal/llm/anthropic implements
// Client with the Anthropic SDK; internal/llm/llmtest implements it with a script, so the
// agent, the guards and the router are all tested without a network or a key.
package llm

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
)

// Role is who a message is from.
type Role string

const (
	User      Role = "user"
	Assistant Role = "assistant"
)

// Kind is what a content block is.
type Kind string

const (
	Text       Kind = "text"
	ToolUse    Kind = "tool_use"    // the model asks for one of our tools
	ToolResult Kind = "tool_result" // our answer to a ToolUse
	Thinking   Kind = "thinking"    // model reasoning: opaque, bound to the setup that produced it
	Opaque     Kind = "opaque"      // anything else the provider returned (hosted tool calls and results)
)

// Block is one piece of a message.
//
// Blocks that came from a model carry Raw, the provider's own encoding, and are replayed to
// that provider byte for byte: thinking and hosted-tool blocks are only valid unchanged. The
// typed fields are what the daemon itself reads.
type Block struct {
	Kind Kind   `json:"kind"`
	Text string `json:"text,omitempty"`

	// ToolUse.
	ID     string          `json:"id,omitempty"`
	Name   string          `json:"name,omitempty"`
	Input  json.RawMessage `json:"input,omitempty"`
	Hosted bool            `json:"hosted,omitempty"` // run by the provider, not by us

	// ToolResult. ID is the ToolUse it answers.
	IsError bool `json:"is_error,omitempty"`

	Raw json.RawMessage `json:"raw,omitempty"`
}

// TextBlock is a text block written by the daemon.
func TextBlock(s string) Block { return Block{Kind: Text, Text: s} }

// ResultBlock answers the tool call with the given id.
func ResultBlock(id, content string, isError bool) Block {
	return Block{Kind: ToolResult, ID: id, Text: content, IsError: isError}
}

// Message is one turn of a conversation.
type Message struct {
	Role    Role    `json:"role"`
	Content []Block `json:"content"`
}

// Text is the message's text blocks joined as written. Cited answers arrive as several text
// blocks that together form one passage, so they are not joined with newlines.
func (m Message) Text() string {
	var b strings.Builder
	for _, c := range m.Content {
		if c.Kind == Text {
			b.WriteString(c.Text)
		}
	}
	return strings.TrimSpace(b.String())
}

// ToolSpec describes one of our tools to the model.
type ToolSpec struct {
	Name        string
	Description string
	Schema      json.RawMessage // JSON Schema of the input object
}

// HostedTool is a tool the provider runs itself.
type HostedTool struct {
	Name    string // "web_search" or "web_fetch"
	MaxUses int
}

// Speed is an output-speed tier.
type Speed string

const (
	Standard Speed = "standard"
	Fast     Speed = "fast"
)

// Format asks for the reply as one JSON object matching Schema, instead of prose.
type Format struct {
	Schema json.RawMessage
}

// Request is one model call.
type Request struct {
	// Purpose labels the call in the usage record: "owner", "task", "guard.policy"...
	Purpose string

	Model     string
	Effort    string // "", "low", "medium", "high", "xhigh", "max"
	Speed     Speed
	Advisor   string // a stronger model the main one may consult mid-turn; "" for none
	Fallbacks bool   // let the provider re-serve a declined request on another model
	MaxTokens int

	System   string
	Tools    []ToolSpec
	Hosted   []HostedTool
	Messages []Message
	Format   *Format
}

// Stop is why the model stopped.
type Stop string

const (
	StopEnd       Stop = "end"        // finished its turn
	StopToolUse   Stop = "tool_use"   // waiting on our tools
	StopMaxTokens Stop = "max_tokens" // cut off: the content may hold a half-written tool call
	StopRefusal   Stop = "refusal"    // declined
	StopPause     Stop = "pause"      // a hosted tool is still running: send the turn back to continue
)

// Usage is what a call cost in tokens.
type Usage struct {
	Model      string
	Input      int64
	Output     int64
	CacheRead  int64
	CacheWrite int64
	Speed      Speed
}

// Context is the size of the conversation the call read.
func (u Usage) Context() int64 { return u.Input + u.CacheRead + u.CacheWrite }

// Response is the model's answer.
type Response struct {
	Message Message
	Stop    Stop
	Usage   Usage
	// Extra is usage billed apart from the main call (an advisor consultation), each with
	// its own model.
	Extra []Usage
}

// Calls is the response's requests for our tools, in order.
func (r *Response) Calls() []Block {
	var out []Block
	for _, b := range r.Message.Content {
		if b.Kind == ToolUse && !b.Hosted {
			out = append(out, b)
		}
	}
	return out
}

// ToolNames is every tool the response used, ours and hosted.
func (r *Response) ToolNames() []string {
	var out []string
	for _, b := range r.Message.Content {
		if b.Kind == ToolUse {
			out = append(out, b.Name)
		}
	}
	return out
}

// Client is a model provider.
type Client interface {
	Complete(ctx context.Context, req *Request) (*Response, error)
}

// Errors a Client wraps so callers can react without knowing the provider.
var (
	// ErrContextTooLong: the conversation no longer fits the model.
	ErrContextTooLong = errors.New("llm: conversation too long for the model")
	// ErrRateLimited: still rate limited after the client's own retries.
	ErrRateLimited = errors.New("llm: rate limited")
	// ErrAuth: the provider rejected the daemon's credentials.
	ErrAuth = errors.New("llm: the model provider rejected the daemon's credentials")
	// ErrUnavailable: the provider is overloaded or failing; worth trying another model.
	ErrUnavailable = errors.New("llm: provider unavailable")
)
