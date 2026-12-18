package webcmd

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/pasiphae00/aurilis-core/internal/config"
	"github.com/pasiphae00/aurilis-core/internal/daemon"
	"github.com/pasiphae00/aurilis-core/internal/llm/llmtest"
)

// The web pages as a program of their own: a real daemon with no web surface configured,
// and aurilis-web reaching it over the control socket and nothing else. This is the proof
// that a surface can be built on the client API (RFC 0007) without touching the daemon.
func TestPagesOverTheSocket(t *testing.T) {
	home, err := os.MkdirTemp("", "au")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	cfg := config.Default()
	cfg.Home = home
	cfg.Assistant.Name, cfg.Assistant.Timezone = "Juno", "America/New_York"
	cfg.Control.Socket = filepath.Join(home, "control.sock")
	cfg.Guard.Policy.Enabled, cfg.Guard.Facts.Enabled = false, false
	script := llmtest.New()
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	ctx, stop := context.WithCancel(context.Background())
	d, err := daemon.New(ctx, cfg, script, quiet)
	if err != nil {
		t.Fatal(err)
	}
	daemonDone := make(chan error, 1)
	go func() { daemonDone <- d.Run(ctx) }()

	env := func(k string) string {
		if k == "AURILIS_HOME" {
			return home
		}
		return ""
	}
	sock := filepath.Join(home, "http.sock")
	args := []string{"--url", "https://box.example.com", "--listen", "unix:" + sock, "--proxy-uid", fmt.Sprint(os.Getuid())}
	o, err := parse(append([]string{"serve"}, args...), env)
	if err == nil {
		err = o.check(true)
	}
	if err != nil {
		t.Fatal(err)
	}
	webDone := make(chan error, 1)
	go func() { webDone <- Serve(ctx, o, quiet) }()
	t.Cleanup(func() {
		stop()
		if err := <-webDone; err != nil {
			t.Errorf("Serve: %v", err)
		}
		if err := <-daemonDone; err != nil {
			t.Errorf("Run: %v", err)
		}
	})
	for i := 0; ; i++ {
		if _, err := os.Stat(sock); err == nil {
			break
		}
		if i > 500 {
			t.Fatal("the pages never came up")
		}
		time.Sleep(10 * time.Millisecond)
	}

	// The owner makes a sign-in link with the same program, against the same state.
	var out, errb bytes.Buffer
	if code := Run(append([]string{"link", "phone"}, args...), env, strings.NewReader(""), &out, &errb); code != 0 {
		t.Fatalf("link: exit %d: %s", code, errb.String())
	}
	m := regexp.MustCompile(`https://box\.example\.com/signin\?t=(\S+)`).FindStringSubmatch(out.String())
	if m == nil {
		t.Fatalf("no link in %q", out.String())
	}

	// A browser, by way of a reverse proxy on the same machine.
	client := &http.Client{
		Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", sock)
		}},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	cookie := ""
	call := func(method, path, body string, into any) int {
		t.Helper()
		r, err := http.NewRequest(method, "http://box.example.com"+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		r.Header.Set("X-Forwarded-For", "203.0.113.7")
		if body != "" {
			r.Header.Set("Content-Type", "application/json")
		}
		if cookie != "" {
			r.Header.Set("Cookie", cookie)
		}
		res, err := client.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		if c := res.Cookies(); len(c) > 0 {
			cookie = c[0].Name + "=" + c[0].Value
		}
		b, _ := io.ReadAll(res.Body)
		if into != nil {
			if err := json.Unmarshal(b, into); err != nil {
				t.Fatalf("%s %s: %d %s", method, path, res.StatusCode, b)
			}
		}
		return res.StatusCode
	}
	if code := call("GET", "/ops", "", nil); code != http.StatusUnauthorized {
		t.Fatalf("before signing in: %d", code)
	}
	if code := call("POST", "/signin", `{"t":"`+m[1]+`"}`, nil); code != http.StatusOK || cookie == "" {
		t.Fatalf("sign-in: %d, cookie %q", code, cookie)
	}

	var ops struct {
		Status struct {
			Name    string   `json:"name"`
			Records []string `json:"records"`
		} `json:"status"`
		Modes     []string `json:"modes"`
		Reminders []any    `json:"reminders"`
	}
	if code := call("GET", "/ops", "", &ops); code != http.StatusOK || ops.Status.Name != "Juno" || strings.Join(ops.Modes, ",") != "standard,fast,smart" || strings.Join(ops.Status.Records, ",") != "actions,alerts,instructions,notes,reminders,tasks" || ops.Reminders == nil {
		t.Fatalf("/ops: %d %+v", code, ops)
	}

	// A note saved from the page is the daemon's note: the next conversation opens with it.
	var added struct {
		ID int64 `json:"id"`
	}
	if code := call("POST", "/library/notes", `{"text":"likes oat milk"}`, &added); code != http.StatusOK || added.ID == 0 {
		t.Fatalf("add a note: %d %+v", code, added)
	}
	script.On("owner", llmtest.Say("Hello from the daemon."))
	var said struct {
		Reply string `json:"text"`
	}
	if code := call("POST", "/chat", `{"text":"hello"}`, &said); code != http.StatusOK || said.Reply != "Hello from the daemon." {
		t.Fatalf("/chat: %d %+v", code, said)
	}
	if first := script.Calls[0].Messages[0].Content[0].Text; !strings.Contains(first, "likes oat milk") {
		t.Errorf("the note didn't reach the conversation: %q", first)
	}
	var chat struct {
		Lines []struct{ Who, Text string } `json:"lines"`
	}
	if code := call("GET", "/chat", "", &chat); code != http.StatusOK || len(chat.Lines) != 2 || chat.Lines[0].Text != "hello" || chat.Lines[1].Who != "assistant" {
		t.Fatalf("/chat history: %d %+v", code, chat)
	}
	if code := call("DELETE", fmt.Sprintf("/library/notes/%d", added.ID), "", nil); code != http.StatusOK {
		t.Fatalf("delete a note: %d", code)
	}
	var lib struct {
		Notes []any `json:"notes"`
	}
	if code := call("GET", "/library", "", &lib); code != http.StatusOK || len(lib.Notes) != 0 {
		t.Fatalf("/library: %d %+v", code, lib)
	}
}

func TestOptions(t *testing.T) {
	env := func(string) string { return "" }
	for _, c := range []struct {
		args string
		want string
	}{
		{"serve --listen 127.0.0.1:8788", "--url must be"},
		{"serve --url https://a.example.com/x --listen 127.0.0.1:8788", "--url must be"},
		{"serve --url https://a.example.com --listen nowhere", "--listen must be"},
		{"serve --url https://a.example.com --listen unix:/run/x.sock", "--proxy-uid"},
	} {
		o, err := parse(strings.Fields(c.args), env)
		if err == nil {
			err = o.check(true)
		}
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%q: %v, want %q", c.args, err, c.want)
		}
	}
	var out, errb bytes.Buffer
	if code := Run([]string{"serve", "--nope"}, env, nil, &out, &errb); code != 2 || !strings.Contains(errb.String(), "unknown option --nope") {
		t.Errorf("an unknown option: %d %q", code, errb.String())
	}
}
