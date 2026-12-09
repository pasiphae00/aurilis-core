package offline

import (
	"context"
	"strings"
	"testing"

	"github.com/pasiphae00/pasiphae-aurilis/internal/llm"
)

func TestOffline(t *testing.T) {
	c := &Client{}
	ask := func(text string) *llm.Response {
		t.Helper()
		r, err := c.Complete(context.Background(), &llm.Request{
			Tools:    []llm.ToolSpec{{Name: "note_save", Description: "Remember a fact.\nMore."}},
			Messages: []llm.Message{{Role: llm.User, Content: []llm.Block{llm.TextBlock(text)}}},
		})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	if r := ask("[2026-12-09 10:00 UTC] tools"); r.Message.Text() != "(offline) Tools:\n- note_save: Remember a fact." {
		t.Errorf("tools = %q", r.Message.Text())
	}
	r := ask(`[2026-12-09 10:00 UTC] call note_save {"text": "x"}`)
	if calls := r.Calls(); r.Stop != llm.StopToolUse || len(calls) != 1 || calls[0].Name != "note_save" || string(calls[0].Input) != `{"text": "x"}` {
		t.Errorf("call = %+v", r)
	}
	for text, want := range map[string]string{
		"call nothing {}":    `no tool "nothing"`,
		"call note_save {x":  "must be JSON",
		"hello there":        "hello there",
		"[stamp] hello also": "no model was called) hello also",
	} {
		if r := ask(text); r.Stop != llm.StopEnd || !strings.Contains(r.Message.Text(), want) {
			t.Errorf("%q: %q", text, r.Message.Text())
		}
	}
	res, err := c.Complete(context.Background(), &llm.Request{Messages: []llm.Message{{Role: llm.User, Content: []llm.Block{llm.ResultBlock("offline_1", "saved", false)}}}})
	if err != nil || res.Message.Text() != "(offline) The tool answered:\nsaved" {
		t.Errorf("after a tool: %v %v", res, err)
	}
	if _, err := c.Complete(context.Background(), &llm.Request{Purpose: "guard.policy", Format: &llm.Format{}}); err == nil {
		t.Error("a check must fail, not be made up")
	}
}
