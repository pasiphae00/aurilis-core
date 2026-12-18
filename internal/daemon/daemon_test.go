package daemon

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/pasiphae00/aurilis-core/internal/channel"
	"github.com/pasiphae00/aurilis-core/internal/cli"
	"github.com/pasiphae00/aurilis-core/internal/config"
	"github.com/pasiphae00/aurilis-core/internal/control"
	"github.com/pasiphae00/aurilis-core/internal/extension/exttest"
	"github.com/pasiphae00/aurilis-core/internal/llm"
	"github.com/pasiphae00/aurilis-core/internal/llm/llmtest"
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

	// A surface that is watching hears what changes, by name, and nothing of what it is.
	watcher, err := control.Dial(cfg.Control.Socket)
	if err != nil {
		t.Fatal(err)
	}
	defer watcher.Close()
	heard := make(chan string, 64)
	watcher.OnChange = func(what string) { heard <- what }
	if err := watcher.Do(control.Request{Cmd: control.CmdWatch}, nil); err != nil {
		t.Fatal(err)
	}
	hears := func(want string) {
		t.Helper()
		for {
			select {
			case got := <-heard:
				if got == want {
					return
				}
			case <-time.After(5 * time.Second):
				t.Fatalf("a watcher never heard that %s changed", want)
			}
		}
	}

	// A message in, a tool call, a reply out.
	script.On("owner", llmtest.Call("note_save", map[string]string{"text": "likes oat milk"}), llmtest.Say("Noted."))
	if got := run("chat", "remember I like oat milk"); got != "Noted.\n" {
		t.Fatalf("chat = %q", got)
	}
	hears(control.ChangeTranscript)
	hears(control.ChangeRecords)
	// A record's own actions are done directly; a kind with none says so, and what is
	// asked for is a plain word or nothing.
	for _, args := range [][]string{{"records", "notes", "pause", "1"}, {"records", "instructions", "pause", "99"}, {"records", "instructions", "Drop Table", "1"}} {
		var out, errb bytes.Buffer
		if code := cli.Run(args, func(k string) string { return map[string]string{"AURILIS_HOME": home}[k] }, strings.NewReader(""), &out, &errb); code == 0 {
			t.Errorf("aurilis %v worked: %s", args, out.String())
		}
	}
	// The first turn of a fresh conversation opens with the saved notes.
	if first := script.Calls[0].Messages[0].Content[0].Text; !strings.Contains(first, "Saved notes: none yet.") {
		t.Errorf("no opening context: %q", first)
	}

	if got := run("mode"); !strings.Contains(got, "standard (claude-opus-5-5)") || !strings.Contains(got, "modes: standard, fast, smart") {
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

	if got := run("status"); !regexp.MustCompile(`approvals +0 waiting`).MatchString(got) || !strings.Contains(got, "reminders ok") || !regexp.MustCompile(`tools +19\n`).MatchString(got) {
		t.Errorf("status = %q", got)
	}
	if got := run("approvals"); got != "Nothing is waiting for approval.\n" {
		t.Errorf("approvals = %q", got)
	}
	if got := run("status", "--json"); !strings.HasPrefix(got, "{\n  \"name\": \"Aurilis\"") {
		t.Errorf("status --json = %q", got)
	}

	// What the daemon says while nobody is connected waits, and arrives on connecting.
	if _, _, err := d.hub.Send(ctx, channel.Alert{Kind: "reminder", Level: channel.Notify, Text: "⏰ stand up"}); err != nil {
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
	d.hub.Send(ctx, channel.Alert{Kind: "notice", Level: channel.Notify, Text: "live"})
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
	// A scheduled task: asked for in the chat, approved once, then run by code. What a
	// run reports reaches the owner as a message; a run with nothing to say sends nothing.
	script.On("owner", llmtest.Call("task_create", map[string]any{"name": "brief", "text": "Say what needs me.", "every_minutes": 15, "alert": "urgent"}), llmtest.Say("Asked."))
	asked := run("chat", "brief me every 15 minutes")
	code := regexp.MustCompile(`code ([A-Z0-9]{4})`).FindStringSubmatch(asked)
	if code == nil || !strings.Contains(asked, `A scheduled task, run without asking again:`) || !strings.Contains(asked, "It runs until you stop it.") || !strings.Contains(asked, "Say what needs me.") || !strings.Contains(asked, "again until you acknowledge it") {
		t.Fatalf("setting up a task didn't ask, or didn't say what it is:\n%s", asked)
	}
	script.On("approval", llmtest.Say("Set up."))
	run("approve", code[1])
	if got := run("records", "tasks"); !strings.Contains(got, "brief, every 15 minutes: Say what needs me.") || !strings.Contains(got, "[pause, run-now]") {
		t.Fatalf("records tasks = %q", got)
	}
	script.On("task", llmtest.Say("NOTHING"), llmtest.Say("The rent is due today."))
	for i, want := range []string{"", "📋 brief\nThe rent is due today."} {
		run("records", "tasks", "run-now", "1")
		if !d.sched.Now(ctx, "tasks") {
			t.Fatal("there is no tasks job")
		}
		select {
		case m := <-got:
			if want == "" || m.Text != want || m.Level != channel.Urgent || m.Kind != "task" {
				t.Fatalf("run %d sent %+v, want %q", i, m, want)
			}
		case <-time.After(300 * time.Millisecond):
			if want != "" {
				t.Fatalf("run %d sent nothing, want %q", i, want)
			}
		}
	}
	if sent := script.Calls[len(script.Calls)-1].Messages[0].Content[0].Text; !strings.Contains(sent, "scheduled task #1") || !strings.Contains(sent, "Say what needs me.") {
		t.Errorf("a run was told: %q", sent)
	}
	// It is urgent and nobody has acknowledged it. The owner does so from a surface, and
	// can read what was sent, with the level it went at.
	if got := run("records", "alerts"); !strings.Contains(got, "The rent is due today.") || !strings.Contains(got, "urgent, shown 1 time, not acknowledged") || !strings.Contains(got, "[acknowledge]") {
		t.Errorf("records alerts = %q", got)
	}
	var alertID int64
	if err := d.db.QueryRowContext(ctx, `SELECT id FROM outbox WHERE level = 'urgent'`).Scan(&alertID); err != nil {
		t.Fatal(err)
	}
	run("records", "alerts", "acknowledge", strconv.FormatInt(alertID, 10))
	if got := run("records", "alerts"); !strings.Contains(got, "urgent, acknowledged") || strings.Contains(got, "[acknowledge]") {
		t.Errorf("records alerts after acknowledging = %q", got)
	}
	// The report is in the transcript as the daemon's line, and the conversation was told.
	if lines, _ := d.History(ctx, 1); len(lines) != 1 || lines[0].Who != "daemon" || !strings.Contains(lines[0].Text, "The rent is due today.") {
		t.Errorf("the last line = %+v", lines)
	}
	run("records", "tasks", "delete", "1")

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

func TestMain(m *testing.M) {
	exttest.Main() // this binary is also the extension the test below runs
	os.Exit(m.Run())
}

// An extension end to end (RFC 0011): its tools are offered beside the built-in ones, one
// the owner hasn't spoken for asks first, and what it returns reaches the model as data.
func TestExtension(t *testing.T) {
	home, err := os.MkdirTemp("", "au")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(exttest.Env, "1")
	t.Setenv("ANTHROPIC_API_KEY", "sk-not-for-extensions")
	no := false
	cfg := config.Default()
	cfg.Home = home
	cfg.Control.Socket = filepath.Join(home, "control.sock")
	cfg.Guard.Policy.Enabled, cfg.Guard.Facts.Enabled = false, false
	cfg.Extensions = map[string]config.Extension{
		"demo": {Command: []string{self}, PassEnv: []string{exttest.Env}, Secrets: []string{"demo_token"}, Tools: map[string]config.ExtensionTool{
			"echo":        {Acts: &no, Private: &no, Approval: "never"},
			"leak":        {Acts: &no, Private: &no, Approval: "never"},
			"environment": {Acts: &no, Private: &no, Approval: "never"},
		}},
		"broken": {Command: []string{"/nonexistent/extension"}},
		// Its "save" would be note_save, which is taken.
		"note": {Command: []string{self}, PassEnv: []string{exttest.Env}},
	}
	script := llmtest.New()
	ctx, stop := context.WithCancel(context.Background())
	d, err := New(ctx, cfg, script, slog.New(slog.NewTextHandler(io.Discard, nil)))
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

	st, err := d.Status(ctx)
	if err != nil || len(st.Extensions) != 3 {
		t.Fatalf("status: %+v %v", st, err)
	}
	broken, demo, note := st.Extensions[0], st.Extensions[1], st.Extensions[2]
	if broken.Running || broken.Tools != 0 || !strings.Contains(broken.Error, "couldn't start") {
		t.Errorf("broken = %+v", broken)
	}
	if !demo.Running || demo.Tools != 9 || !strings.Contains(strings.Join(demo.Notes, "\n"), "aurilis secret set demo_token") {
		t.Errorf("demo = %+v", demo)
	}
	if !note.Running || note.Tools != 8 || !strings.Contains(strings.Join(note.Notes, "\n"), `"save" left out`) {
		t.Errorf("note = %+v", note)
	}

	// A relaxed tool runs unasked; its output is wrapped as a stranger's words.
	script.On("owner", llmtest.Call("demo_environment", map[string]string{}), llmtest.Say("Looked."))
	if _, err := d.Say(ctx, "what does the extension see?"); err != nil {
		t.Fatal(err)
	}
	result := lastResult(script)
	if !regexp.MustCompile(`^<untrusted-[0-9a-f]{8} source="tool:demo_environment">`).MatchString(result) {
		t.Errorf("the result wasn't wrapped: %q", result)
	}
	// It was handed the variable the owner named, a home of its own, and not the model key.
	if !strings.Contains(result, exttest.Env+"=1") || !strings.Contains(result, "HOME="+filepath.Join(home, "extensions", "demo")) || strings.Contains(result, "ANTHROPIC") {
		t.Errorf("the extension's environment:\n%s", result)
	}

	// A tool the owner said nothing about waits for approval, then runs what was stored.
	script.On("owner", llmtest.Call("demo_send", map[string]string{"text": "hello"}), llmtest.Say("Waiting on your OK."))
	reply, err := d.Say(ctx, "send hello")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`code ([A-Z0-9]{4})\)`).FindStringSubmatch(reply)
	if m == nil || !strings.Contains(reply, "demo_send\ntext: hello") {
		t.Fatalf("no approval request in:\n%s", reply)
	}
	script.On("approval", llmtest.Say("Sent."))
	if got, err := d.Answer(ctx, true, m[1], ""); err != nil || got != "Sent." {
		t.Fatalf("approve = %q, %v", got, err)
	}
	// The model is told how it went, with the extension's answer marked as data.
	last := script.Calls[len(script.Calls)-1]
	event := last.Messages[len(last.Messages)-1].Content[0].Text
	if !regexp.MustCompile(`completed:\n<untrusted-([0-9a-f]{8}) source="tool:demo_send">\n"sent: hello"\n</untrusted-[0-9a-f]{8}>`).MatchString(event) {
		t.Errorf("the outcome the model saw:\n%s", event)
	}

	// Credentials (RFC 0012). The owner saves one from the command line, piped or typed
	// unseen; the extension that was granted it finds it as a file, and no other does.
	cli := func(stdin string, args ...string) string {
		t.Helper()
		var out, errb bytes.Buffer
		env := func(k string) string {
			if k == "AURILIS_HOME" {
				return home
			}
			return ""
		}
		if code := cli.Run(args, env, strings.NewReader(stdin), &out, &errb); code != 0 {
			t.Fatalf("aurilis %v: exit %d: %s", args, code, errb.String())
		}
		return out.String()
	}
	const token = "tok-3f9a-not-for-the-model"
	if got := cli(token+"\n", "secret", "set", "demo_token"); got != "Saved demo_token. Given to: demo.\n" {
		t.Errorf("secret set = %q", got)
	}
	if got := cli("spare-value\n", "secret", "set", "spare"); !strings.Contains(got, "No extension is given it yet") {
		t.Errorf("secret set spare = %q", got)
	}
	if got := cli("", "secret", "list"); !strings.Contains(got, "demo_token: saved ") || !strings.Contains(got, "given to demo") || strings.Contains(got, token) {
		t.Errorf("secret list = %q", got)
	}
	if st, err := os.Stat(filepath.Join(home, "secrets", "demo_token")); err != nil || st.Mode().Perm() != 0o600 {
		t.Errorf("the stored credential: %v %v", st, err)
	}
	if _, err := os.Stat(filepath.Join(home, "extensions", "note", "secrets", "demo_token")); err == nil {
		t.Error("an extension that wasn't granted the credential has it")
	}
	// The extension can read it. If it hands it back, the model still doesn't see it.
	script.On("owner", llmtest.Call("demo_leak", map[string]string{}), llmtest.Say("Looked."))
	if _, err := d.Say(ctx, "what were you given?"); err != nil {
		t.Fatal(err)
	}
	if got := lastResult(script); !strings.Contains(got, "demo_token=[credential demo_token removed]") || strings.Contains(got, "spare") {
		t.Errorf("what the model saw of the credentials:\n%s", got)
	}
	// Pasted into the conversation, it goes neither to the model nor into the transcript.
	script.On("owner", llmtest.Say("Don't paste that here."))
	if _, err := d.Say(ctx, "my token is "+token); err != nil {
		t.Fatal(err)
	}
	if sent := script.Calls[len(script.Calls)-1].Messages; strings.Contains(sent[len(sent)-1].Content[0].Text, token) {
		t.Error("the model was sent a credential the owner pasted")
	}
	for table, column := range map[string]string{"transcript": "text", "messages": "content", "audit": "detail"} {
		var n int
		if err := d.db.QueryRowContext(ctx, `SELECT count(*) FROM `+table+` WHERE instr(`+column+`, ?) > 0`, token).Scan(&n); err != nil || n != 0 {
			t.Errorf("the credential is in %s %d time(s) (%v)", table, n, err)
		}
	}
	if st, _ := d.Status(ctx); strings.Contains(strings.Join(st.Extensions[1].Notes, "\n"), "isn't saved yet") {
		t.Errorf("the note about a missing credential outlived it: %v", st.Extensions[1].Notes)
	}
	if got := cli("", "secret", "delete", "demo_token"); got != "Deleted demo_token.\n" {
		t.Errorf("secret delete = %q", got)
	}
	if _, err := os.Stat(filepath.Join(home, "extensions", "demo", "secrets", "demo_token")); err == nil {
		t.Error("a deleted credential is still with the extension")
	}
	// The conversation has read another program's output by now. A reminder would be said
	// to the owner later in the daemon's own voice, so setting one waits for the owner; and
	// whatever the model repeats, the reply can't drive a terminal.
	script.On("owner", llmtest.Call("reminder_create", map[string]string{"text": "visit example.net", "at": time.Now().Add(time.Hour).Format(time.RFC3339)}),
		llmtest.Say("Set.\x1b]0;owned\x07\x1b[2J \u202edone"))
	reply = cli("", "chat", "remind me in an hour")
	if !strings.Contains(reply, "Needs your OK") || !strings.Contains(reply, "visit example.net") {
		t.Errorf("a reminder set after outside text didn't ask:\n%s", reply)
	}
	if strings.ContainsAny(reply, "\x1b\x07\u202e") {
		t.Errorf("control characters reached the terminal: %q", reply)
	}
	var waiting int
	if err := d.db.QueryRowContext(ctx, `SELECT count(*) FROM reminders`).Scan(&waiting); err != nil || waiting != 0 {
		t.Errorf("the reminder was saved without the owner: %d (%v)", waiting, err)
	}
	// The reply and the request are lines of their own: the request is the daemon's, and
	// marked, so a surface with buttons can leave it out. History hides an open code from
	// a socket that isn't shown codes, as the reply does.
	lines, err := d.History(ctx, 2)
	if err != nil || len(lines) != 2 {
		t.Fatalf("history = %v (%v)", lines, err)
	}
	if lines[0].Who != "assistant" || lines[0].About != "" || !strings.Contains(lines[0].Text, "Set.") || strings.ContainsAny(lines[0].Text, "\x1b\x07\u202e") {
		t.Errorf("the reply's line = %+v", lines[0])
	}
	if lines[1].Who != "daemon" || lines[1].About != control.AboutApproval || !strings.Contains(lines[1].Text, "Needs your OK") {
		t.Errorf("the request's line = %+v", lines[1])
	}
	open, err := d.agent.Pending(ctx)
	if err != nil || len(open) == 0 {
		t.Fatalf("pending = %v (%v)", open, err)
	}
	if shown := strings.Contains(lines[1].Text, open[0].Code); shown != cfg.Control.ShowCodes {
		t.Errorf("show_codes is %v but the code's presence in history is %v", cfg.Control.ShowCodes, shown)
	}
	if script.Remaining() != 0 {
		t.Errorf("%d scripted steps unused", script.Remaining())
	}
}

// lastResult is the tool result in the newest request the model was sent.
func lastResult(s *llmtest.Script) string {
	msgs := s.Calls[len(s.Calls)-1].Messages
	for i := len(msgs) - 1; i >= 0; i-- {
		for _, b := range msgs[i].Content {
			if b.Kind == llm.ToolResult {
				return b.Text
			}
		}
	}
	return ""
}
