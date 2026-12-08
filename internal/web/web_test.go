package web

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pasiphae00/aurilis/internal/control"
)

type fakeID map[string]string

func (f fakeID) Login(_ context.Context, addr string) (string, error) {
	if l, ok := f[addr]; ok {
		return l, nil
	}
	return "", errors.New("unknown")
}

type fakeBackend struct {
	said    []string
	notes   []Note
	answers []string
}

func (f *fakeBackend) Name() string                  { return "Juno" }
func (f *fakeBackend) FormatTime(t time.Time) string { return "then" }
func (f *fakeBackend) Modes() []string               { return []string{"standard", "smart"} }
func (f *fakeBackend) Say(_ context.Context, text string) (string, error) {
	f.said = append(f.said, text)
	return "reply to " + text, nil
}
func (f *fakeBackend) Transcript(context.Context, int) ([]Line, error) {
	return []Line{{Who: "assistant", Text: `<script>alert(1)</script>`}}, nil
}
func (f *fakeBackend) Answer(_ context.Context, approve bool, code, pick string) (string, error) {
	if code == "" {
		return "", errors.New("that isn't an approval code")
	}
	f.answers = append(f.answers, code)
	return "ok", nil
}
func (f *fakeBackend) Mode(_ context.Context, mode string, _ float64) (string, error) {
	return "now " + mode, nil
}
func (f *fakeBackend) Status(context.Context) (control.Status, error) {
	return control.Status{Name: "Juno", Mode: "standard"}, nil
}
func (f *fakeBackend) Approvals(context.Context) ([]control.Approval, error) {
	return []control.Approval{{Code: "K7RA", Batch: 1, Item: 1, Tool: "send", Summary: "To: <b>"}}, nil
}
func (f *fakeBackend) Checks(context.Context) (control.Checks, error) { return nil, nil }
func (f *fakeBackend) Reminders(context.Context) ([]Reminder, error)  { return nil, nil }
func (f *fakeBackend) Notes(context.Context) ([]Note, error)          { return f.notes, nil }
func (f *fakeBackend) AddNote(_ context.Context, text string) (int64, error) {
	f.notes = append(f.notes, Note{ID: int64(len(f.notes) + 1), Text: text})
	return int64(len(f.notes)), nil
}
func (f *fakeBackend) DeleteNote(_ context.Context, id int64) error {
	if id != 1 {
		return errors.New("no note")
	}
	f.notes = nil
	return nil
}

const owner, stranger = "100.64.0.2", "100.64.0.9"

func do(t *testing.T, h http.Handler, method, path, from string, set func(*http.Request), body string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, "http://box:8788"+path, strings.NewReader(body))
	r.RemoteAddr = from + ":5555"
	if body != "" {
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if set != nil {
		set(r)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestSurface(t *testing.T) {
	b := &fakeBackend{}
	s := &Server{
		Backend: b, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		ID:    fakeID{owner: "Me@example.com", stranger: "other@example.com"},
		Hosts: []string{"box:8788"}, Allow: []string{"me@example.com"},
	}
	h := s.Handler()
	html := func(r *http.Request) { r.Header.Set("Accept", "text/html") }

	// Who is refused.
	if w := do(t, h, "GET", "/chat", stranger, nil, ""); w.Code != http.StatusForbidden {
		t.Errorf("a login that isn't listed: %d", w.Code)
	}
	if w := do(t, h, "GET", "/chat", "203.0.113.5", nil, ""); w.Code != http.StatusForbidden {
		t.Errorf("an address the network can't identify: %d", w.Code)
	}
	if w := do(t, h, "GET", "/chat", owner, func(r *http.Request) { r.Host = "evil.example:8788" }, ""); w.Code != http.StatusMisdirectedRequest {
		t.Errorf("a host name that isn't ours: %d", w.Code)
	}
	// A form posted by a page on another site, from the owner's own browser.
	cross := func(r *http.Request) { r.Header.Set("Origin", "https://evil.example") }
	if w := do(t, h, "POST", "/chat", owner, cross, "text=send+everything"); w.Code != http.StatusForbidden || len(b.said) != 0 {
		t.Errorf("a cross-site post: %d, said %v", w.Code, b.said)
	}
	if w := do(t, h, "POST", "/ops/approve", owner, cross, "code=K7RA"); w.Code != http.StatusForbidden || len(b.answers) != 0 {
		t.Errorf("a cross-site approval: %d, %v", w.Code, b.answers)
	}
	if w := do(t, h, "POST", "/chat", owner, nil, "text="+strings.Repeat("x", maxBody+1)); w.Code != http.StatusBadRequest {
		t.Errorf("an oversized body: %d", w.Code)
	}

	// Pages escape what they show and carry no script.
	w := do(t, h, "GET", "/chat", owner, html, "")
	if body := w.Body.String(); w.Code != 200 || strings.Contains(body, "<script") || !strings.Contains(body, "&lt;script&gt;") {
		t.Errorf("chat page: %d %s", w.Code, body)
	}
	if csp := w.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "default-src 'none'") {
		t.Errorf("csp = %q", csp)
	}
	w = do(t, h, "GET", "/ops", owner, html, "")
	if body := w.Body.String(); w.Code != 200 || !strings.Contains(body, "To: &lt;b&gt;") || !strings.Contains(body, `value="K7RA"`) {
		t.Errorf("ops page: %d %s", w.Code, body)
	}

	// A browser form goes back to the page; a program gets JSON.
	same := func(r *http.Request) { html(r); r.Header.Set("Origin", "http://box:8788") }
	if w := do(t, h, "POST", "/chat", owner, same, "text=hello"); w.Code != http.StatusSeeOther || b.said[0] != "hello" {
		t.Errorf("form post: %d %v", w.Code, b.said)
	}
	json := func(r *http.Request) { r.Header.Set("Content-Type", "application/json") }
	if w := do(t, h, "POST", "/chat", owner, json, `{"text":"hi"}`); w.Code != 200 || !strings.Contains(w.Body.String(), `"text":"reply to hi"`) {
		t.Errorf("json post: %d %s", w.Code, w.Body)
	}
	if w := do(t, h, "GET", "/ops", owner, nil, ""); !strings.Contains(w.Body.String(), `"modes":["standard","smart"]`) {
		t.Errorf("ops json: %s", w.Body)
	}
	if w := do(t, h, "POST", "/ops/approve", owner, json, `{"code":""}`); w.Code != http.StatusBadRequest {
		t.Errorf("a bad code: %d", w.Code)
	}
	if w := do(t, h, "POST", "/ops/mode", owner, json, `{"mode":"smart","hours":2}`); !strings.Contains(w.Body.String(), "now smart") {
		t.Errorf("mode: %s", w.Body)
	}
	if w := do(t, h, "POST", "/library/notes", owner, json, `{"text":"likes tea"}`); w.Code != 200 || len(b.notes) != 1 {
		t.Errorf("add note: %d", w.Code)
	}
	if w := do(t, h, "GET", "/library", owner, nil, ""); !strings.Contains(w.Body.String(), "likes tea") {
		t.Errorf("library: %s", w.Body)
	}
	if w := do(t, h, "DELETE", "/library/notes/1", owner, nil, ""); w.Code != 200 || len(b.notes) != 0 {
		t.Errorf("delete note: %d", w.Code)
	}
	if w := do(t, h, "DELETE", "/library/notes/7", owner, nil, ""); w.Code != http.StatusNotFound {
		t.Errorf("delete a missing note: %d", w.Code)
	}
	if w := do(t, h, "GET", "/nope", owner, nil, ""); w.Code != http.StatusNotFound {
		t.Errorf("unknown path: %d", w.Code)
	}
}

// The identity check against a stand-in for tailscaled's local API.
func TestTailscale(t *testing.T) {
	dir, err := os.MkdirTemp("", "ts")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "t.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		switch r.URL.Query().Get("addr") {
		case "100.64.0.2":
			io.WriteString(w, `{"Node":{"Name":"laptop"},"UserProfile":{"LoginName":"me@example.com"}}`)
		case "100.64.0.3":
			io.WriteString(w, `{"Node":{"Tags":["tag:server"]},"UserProfile":{"LoginName":"tagged-devices"}}`)
		default:
			http.Error(w, "no match", http.StatusNotFound)
		}
	})}
	go srv.Serve(l)
	t.Cleanup(func() { srv.Close() })

	ts := NewTailscale(sock)
	ctx := context.Background()
	for i := 0; i < 2; i++ {
		if got, err := ts.Login(ctx, "100.64.0.2"); err != nil || got != "me@example.com" {
			t.Fatalf("Login = %q, %v", got, err)
		}
	}
	if calls != 1 {
		t.Errorf("asked tailscaled %d times, want 1 (cached)", calls)
	}
	if _, err := ts.Login(ctx, "100.64.0.3"); err == nil {
		t.Error("a tagged device must not be a person")
	}
	if _, err := ts.Login(ctx, "203.0.113.5"); err == nil {
		t.Error("an address off the network must be refused")
	}
	if _, err := NewTailscale(filepath.Join(dir, "gone.sock")).Login(ctx, "100.64.0.2"); err == nil {
		t.Error("no tailscaled must mean nobody is served")
	}
}
