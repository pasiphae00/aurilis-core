package daemon

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pasiphae00/aurilis/internal/channel"
	"github.com/pasiphae00/aurilis/internal/cli"
	"github.com/pasiphae00/aurilis/internal/config"
	"github.com/pasiphae00/aurilis/internal/control"
	"github.com/pasiphae00/aurilis/internal/llm/llmtest"
)

// The whole service, end to end, with a scripted model: the real database, the real socket
// and peer-credential check, and the real CLI.
func TestEndToEnd(t *testing.T) {
	// A unix socket path is limited to about 100 bytes, which t.TempDir can exceed.
	home, err := os.MkdirTemp("", "au")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	cfg := config.Default()
	cfg.Home = home
	cfg.Control.Socket = filepath.Join(home, "control.sock")
	cfg.Guard.Policy.Enabled, cfg.Guard.Facts.Enabled = false, false
	cfg.Modes["smart"] = config.Mode{Model: "big", Lapse: config.Duration(time.Hour)}

	script := llmtest.New()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	ctx, stop := context.WithCancel(context.Background())
	d, err := New(ctx, cfg, script, log)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- d.Run(ctx) }()
	t.Cleanup(func() {
		stop()
		if err := <-done; err != nil {
			t.Errorf("Run: %v", err)
		}
	})
	for i := 0; ; i++ {
		if _, err := os.Stat(cfg.Control.Socket); err == nil {
			break
		}
		if i > 200 {
			t.Fatal("the daemon never opened its socket")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if st, _ := os.Stat(cfg.Control.Socket); st.Mode().Perm() != 0o600 {
		t.Errorf("socket mode = %v, want 0600", st.Mode().Perm())
	}
	if st, _ := os.Stat(home); st.Mode().Perm() != 0o700 {
		t.Errorf("home mode = %v, want 0700", st.Mode().Perm())
	}

	run := func(args ...string) string {
		t.Helper()
		var out, errb bytes.Buffer
		env := func(k string) string {
			if k == "AURILIS_HOME" {
				return home
			}
			return ""
		}
		if code := cli.Run(args, env, strings.NewReader(""), &out, &errb); code != 0 {
			t.Fatalf("aurilis %v: exit %d: %s", args, code, errb.String())
		}
		return out.String()
	}

	// A message in, a tool call, a reply out.
	script.On("owner", llmtest.Call("note_save", map[string]string{"text": "likes oat milk"}), llmtest.Say("Noted."))
	if got := run("chat", "remember I like oat milk"); got != "Noted.\n" {
		t.Fatalf("chat = %q", got)
	}
	// The first turn of a fresh conversation opens with the saved notes.
	if first := script.Calls[0].Messages[0].Content[0].Text; !strings.Contains(first, "Saved notes: none yet.") {
		t.Errorf("no opening context: %q", first)
	}

	if got := run("mode"); !strings.Contains(got, "standard (claude-opus-5-5)") || !strings.Contains(got, "modes: standard, smart") {
		t.Errorf("mode = %q", got)
	}
	if got := run("mode", "smart", "--hours", "2"); !strings.Contains(got, "smart (big) until ") {
		t.Errorf("mode smart = %q", got)
	}
	// The next turn runs on the new model, in a conversation carried over from the old one.
	script.On("owner", llmtest.Say("Still here."))
	run("chat", "hello again")
	last := script.Calls[len(script.Calls)-1]
	if last.Model != "big" || len(last.Messages) < 4 {
		t.Errorf("after the switch: model %q, %d messages carried", last.Model, len(last.Messages))
	}

	if got := run("status"); !strings.Contains(got, "approvals waiting: 0") || !strings.Contains(got, "job reminders: ok") || !strings.Contains(got, "tools: 8") {
		t.Errorf("status = %q", got)
	}
	if got := run("approvals"); got != "Nothing is waiting for approval.\n" {
		t.Errorf("approvals = %q", got)
	}
	if got := run("status", "--json"); !strings.HasPrefix(got, "{\n  \"name\": \"Aurilis\"") {
		t.Errorf("status --json = %q", got)
	}

	// What the daemon says while nobody is connected waits, and arrives on connecting.
	if err := d.hub.Send(ctx, "reminder", "⏰ stand up"); err != nil {
		t.Fatal(err)
	}
	c, err := control.Dial(cfg.Control.Socket)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	got := make(chan channel.Message, 4)
	c.OnMessage = func(m channel.Message) { got <- m }
	if err := c.Do(control.Request{Cmd: control.CmdListen}, nil); err != nil {
		t.Fatal(err)
	}
	d.hub.Send(ctx, "notice", "live")
	for _, want := range []string{"⏰ stand up", "live"} {
		select {
		case m := <-got:
			if m.Text != want {
				t.Errorf("message = %q, want %q", m.Text, want)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("never received %q", want)
		}
	}
	if err := c.Do(control.Request{Cmd: "nonsense"}, nil); err == nil || !strings.Contains(err.Error(), "unknown command") {
		t.Errorf("unknown command: %v", err)
	}
	if err := c.Do(control.Request{Cmd: control.CmdApprove, Code: "yes; rm"}, nil); err == nil {
		t.Error("a malformed code must be refused")
	}
	// approve and deny only ever answer an approval: a code that isn't open is told so,
	// and never becomes a message to the model (the script has no step left for one).
	var txt control.Text
	if err := c.Do(control.Request{Cmd: control.CmdApprove, Code: "nope"}, &txt); err != nil || txt.Text != "No pending action NOPE." {
		t.Errorf("approve of an unknown code: %q %v", txt.Text, err)
	}
	if err := c.Do(control.Request{Cmd: control.CmdDeny, Code: "K7RA"}, &txt); err != nil || !strings.Contains(txt.Text, "already handled") {
		t.Errorf("deny of an unknown code: %q %v", txt.Text, err)
	}
	if st, _ := os.Stat(filepath.Join(home, "aurilis.db")); st.Mode().Perm() != 0o600 {
		t.Errorf("database mode = %v, want 0600", st.Mode().Perm())
	}
}
