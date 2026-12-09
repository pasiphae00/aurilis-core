// Package llmtest is a scripted llm.Client for tests.
package llmtest

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"

	"github.com/pasiphae00/pasiphae-aurilis/internal/llm"
)

// Step answers one call: either a fixed response or an error.
type Step struct {
	Response *llm.Response
	Err      error
}

// Script is an llm.Client that answers calls from a queue per purpose, and records every
// request it saw. A call with no step left fails the test loudly instead of guessing.
type Script struct {
	mu    sync.Mutex
	steps map[string][]Step
	Calls []*llm.Request
}

// New returns an empty script.
func New() *Script { return &Script{steps: map[string][]Step{}} }

// On queues steps for calls whose Purpose is purpose.
func (s *Script) On(purpose string, steps ...Step) *Script {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.steps[purpose] = append(s.steps[purpose], steps...)
	return s
}

// Complete implements llm.Client.
func (s *Script) Complete(_ context.Context, req *llm.Request) (*llm.Response, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	// Keep a copy: the caller goes on appending to its history.
	cp := *req
	cp.Messages = append([]llm.Message(nil), req.Messages...)
	s.Calls = append(s.Calls, &cp)
	q := s.steps[req.Purpose]
	if len(q) == 0 {
		return nil, fmt.Errorf("llmtest: unscripted call (purpose %q, call %d)", req.Purpose, len(s.Calls))
	}
	s.steps[req.Purpose] = q[1:]
	if q[0].Err != nil {
		return nil, q[0].Err
	}
	r := *q[0].Response
	if r.Usage.Model == "" {
		r.Usage.Model = req.Model
	}
	return &r, nil
}

// Remaining is how many scripted steps were never used.
func (s *Script) Remaining() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, q := range s.steps {
		n += len(q)
	}
	return n
}

// Say is a response that ends the turn with text.
func Say(text string) Step {
	return Step{Response: &llm.Response{Stop: llm.StopEnd, Message: llm.Message{Role: llm.Assistant, Content: []llm.Block{llm.TextBlock(text)}}}}
}

// Call is a response that asks for tools. Each call is name, then its input as a value to
// marshal: Call("note_save", map[string]any{"text": "x"}).
func Call(nameAndInput ...any) Step {
	var blocks []llm.Block
	for i := 0; i+1 < len(nameAndInput); i += 2 {
		in, err := json.Marshal(nameAndInput[i+1])
		if err != nil {
			panic(err)
		}
		blocks = append(blocks, llm.Block{Kind: llm.ToolUse, ID: fmt.Sprintf("call_%d_%d", len(blocks), i), Name: nameAndInput[i].(string), Input: in})
	}
	return Step{Response: &llm.Response{Stop: llm.StopToolUse, Message: llm.Message{Role: llm.Assistant, Content: blocks}}}
}

// JSON is a structured-output response holding v.
func JSON(v any) Step {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return Say(string(b))
}

// Fail is a call that returns err.
func Fail(err error) Step { return Step{Err: err} }
