package anthropic

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/pasiphae00/pasiphae-aurilis/internal/llm"
)

// The request body is built partly from raw JSON (replayed blocks, tool schemas), so this
// checks what actually goes on the wire.
func TestRequestBody(t *testing.T) {
	thinking := json.RawMessage(`{"type":"thinking","thinking":"","signature":"sig"}`)
	req := &llm.Request{
		Model: "claude-sonnet-5-5", Effort: "medium", Advisor: "claude-opus-5-5", Fallbacks: true, MaxTokens: 16000,
		System: "be brief",
		Tools:  []llm.ToolSpec{{Name: "note_save", Description: "Save a note.", Schema: json.RawMessage(`{"type":"object","properties":{"text":{"type":"string"}},"required":["text"],"additionalProperties":false}`)}},
		Hosted: []llm.HostedTool{{Name: "web_search", MaxUses: 12}},
		Messages: []llm.Message{
			{Role: llm.User, Content: []llm.Block{llm.TextBlock("hi")}},
			{Role: llm.Assistant, Content: []llm.Block{{Kind: llm.Thinking, Raw: thinking}, {Kind: llm.ToolUse, ID: "tu_1", Name: "note_save", Input: json.RawMessage(`{"text":"x"}`)}}},
			{Role: llm.User, Content: []llm.Block{llm.ResultBlock("tu_1", "saved", false)}},
		},
	}
	p, err := (&Client{}).params(req)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"model":         "claude-sonnet-5-5",
		"max_tokens":    float64(16000),
		"system":        []any{map[string]any{"type": "text", "text": "be brief"}},
		"fallbacks":     "default",
		"cache_control": map[string]any{"type": "ephemeral"},
		"output_config": map[string]any{"effort": "medium"},
		"messages": []any{
			map[string]any{"role": "user", "content": []any{map[string]any{"type": "text", "text": "hi"}}},
			map[string]any{"role": "assistant", "content": []any{
				map[string]any{"type": "thinking", "thinking": "", "signature": "sig"},
				map[string]any{"type": "tool_use", "id": "tu_1", "name": "note_save", "input": map[string]any{"text": "x"}},
			}},
			map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": "tu_1", "content": "saved"}}},
		},
		"tools": []any{
			map[string]any{"name": "note_save", "description": "Save a note.", "input_schema": map[string]any{
				"type": "object", "properties": map[string]any{"text": map[string]any{"type": "string"}}, "required": []any{"text"}, "additionalProperties": false}},
			map[string]any{"type": "web_search_20260318", "name": "web_search", "max_uses": float64(12)},
			map[string]any{"type": "advisor_20260301", "name": "advisor", "model": "claude-opus-5-5", "max_uses": float64(3), "caching": map[string]any{"type": "ephemeral"}},
		},
	}
	for k, w := range want {
		if !reflect.DeepEqual(got[k], w) {
			g, _ := json.Marshal(got[k])
			e, _ := json.Marshal(w)
			t.Errorf("%s:\n got %s\nwant %s", k, g, e)
		}
	}
	if len(p.Betas) != 2 {
		t.Errorf("betas = %v", p.Betas)
	}

	// A structured-output check: a schema, no cache breakpoint, no betas.
	p, err = (&Client{}).params(&llm.Request{Model: "claude-haiku-5-5", MaxTokens: 1000, Format: &llm.Format{Schema: json.RawMessage(`{"type":"object"}`)},
		Messages: []llm.Message{{Role: llm.User, Content: []llm.Block{llm.TextBlock("judge")}}}})
	if err != nil {
		t.Fatal(err)
	}
	raw, _ = json.Marshal(p)
	got = nil
	json.Unmarshal(raw, &got)
	wantFmt := map[string]any{"format": map[string]any{"type": "json_schema", "schema": map[string]any{"type": "object"}}}
	if !reflect.DeepEqual(got["output_config"], wantFmt) || got["cache_control"] != nil || len(p.Betas) != 0 {
		t.Errorf("structured request = %s", raw)
	}
}

func TestDecodeKeepsRawAndClassifies(t *testing.T) {
	cases := map[string]llm.Kind{
		`{"type":"text","text":"hi"}`:                                          llm.Text,
		`{"type":"tool_use","id":"a","name":"n","input":{}}`:                   llm.ToolUse,
		`{"type":"server_tool_use","id":"a","name":"web_search","input":{}}`:   llm.ToolUse,
		`{"type":"redacted_thinking","data":"x"}`:                              llm.Thinking,
		`{"type":"web_search_tool_result","tool_use_id":"a","content":[]}`:     llm.Opaque,
		`{"type":"advisor_tool_result","tool_use_id":"a","content":{"x":"y"}}`: llm.Opaque,
	}
	for raw, kind := range cases {
		b, err := decode(json.RawMessage(raw))
		if err != nil || b.Kind != kind || string(b.Raw) != raw {
			t.Errorf("decode(%s) = %+v, %v", raw, b, err)
		}
		if back, _ := encode(b); string(back) != raw {
			t.Errorf("a block from the API must go back unchanged: %s", back)
		}
	}
	if b, _ := decode(json.RawMessage(`{"type":"server_tool_use","id":"a","name":"web_search","input":{}}`)); !b.Hosted {
		t.Error("a server tool call must be marked hosted")
	}
}
