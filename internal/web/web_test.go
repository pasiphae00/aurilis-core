package web

import (
	"context"
	"errors"
	"go/parser"
	"go/token"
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

	"github.com/pasiphae00/aurilis-core/internal/control"
	"github.com/pasiphae00/aurilis-core/internal/store"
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
	acted   []string
	changes chan string
}

func (f *fakeBackend) ActRecord(_ context.Context, kind string, id int64, action string) error {
	if kind != "instructions" || action != "pause" {
		return errors.New("that can't be done to " + kind + " from here")
	}
	f.acted = append(f.acted, action)
	return nil
}
func (f *fakeBackend) Watch(context.Context) (<-chan string, func()) {
	if f.changes == nil {
		f.changes = make(chan string, 8)
	}
	return f.changes, func() {}
}

func (f *fakeBackend) Say(_ context.Context, text string) (string, error) {
	f.said = append(f.said, text)
	return "reply to " + text, nil
}
func (f *fakeBackend) History(context.Context, int) ([]Line, error) {
	return []Line{{Who: "assistant", Text: `<script>alert(1)</script>`}, {Who: "daemon", Text: "Reply yes K7RA to go ahead", About: control.AboutApproval}}, nil
}
func (f *fakeBackend) Answer(_ context.Context, approve bool, code, pick string) (string, error) {
	if code == "" {
		return "", errors.New("that isn't an approval code")
	}
	f.answers = append(f.answers, strings.TrimSpace(code+" "+pick))
	return "ok", nil
}
func (f *fakeBackend) Mode(_ context.Context, mode string, _ float64) (string, error) {
	return "now " + mode, nil
}
func (f *fakeBackend) Status(context.Context) (control.Status, error) {
	return control.Status{Name: "Juno", Mode: "standard", Modes: []string{"standard", "smart"}, Records: []string{"instructions", "notes"},
		Kinds: []control.Kind{{Name: "instructions", About: "What it does by itself.", Delete: true}, {Name: "notes", Add: true, Delete: true}}}, nil
}
func (f *fakeBackend) Approvals(context.Context) ([]control.Approval, error) {
	return []control.Approval{
		{Code: "K7RA", Batch: 1, Item: 1, Tool: "send", Summary: "To: <b>", ExpiresAt: time.Date(2026, 12, 17, 9, 30, 0, 0, time.UTC)},
		{Code: "K7RA", Batch: 1, Item: 2, Tool: "send", Summary: "To: ann"},
		{Code: "K7RA", Batch: 1, Item: 3, Tool: "send", Summary: "To: bob"},
	}, nil
}
func (f *fakeBackend) Checks(context.Context) (control.Checks, error) { return nil, nil }
func (f *fakeBackend) Records(_ context.Context, kind string) ([]control.Record, error) {
	if kind == "instructions" {
		return []control.Record{{ID: 3, Text: "When mail arrives from <shop>: tell you", Detail: "active", Actions: []string{"pause", "switch_on"}}}, nil
	}
	if kind != "notes" {
		return nil, errors.New("nothing is kept under " + kind)
	}
	out := make([]control.Record, len(f.notes))
	for i, n := range f.notes {
		out[i] = control.Record{ID: n.ID, Text: n.Text}
	}
	return out, nil
}
func (f *fakeBackend) AddRecord(_ context.Context, _, text string) (int64, error) {
	f.notes = append(f.notes, Note{ID: int64(len(f.notes) + 1), Text: text})
	return int64(len(f.notes)), nil
}
func (f *fakeBackend) DeleteRecord(_ context.Context, _ string, id int64) error {
	if id != 1 {
		return errors.New("no note")
	}
	f.notes = nil
	return nil
}

const owner, stranger = "100.64.0.2", "100.64.0.9"

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

func newServer(t *testing.T, b Backend) *Server {
	t.Helper()
	db, err := store.Open(context.Background(), ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	devices, err := NewDevices(context.Background(), db, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	return &Server{Backend: b, Name: "Juno", Devices: devices, Log: quiet, URL: "https://box.example.com", Hosts: []string{"box.example.com"}}
}

// signIn adds a device the way the owner does, and returns its cookie.
func signIn(t *testing.T, s *Server, h http.Handler) *http.Cookie {
	t.Helper()
	link, err := s.Devices.NewLink(context.Background(), "test laptop")
	if err != nil {
		t.Fatal(err)
	}
	w := do(t, h, "POST", "/signin", nil, func(r *http.Request) { r.Header.Set("Accept", "text/html") }, "t="+link)
	if w.Code != http.StatusSeeOther || len(w.Result().Cookies()) != 1 {
		t.Fatalf("sign-in: %d %s", w.Code, w.Body)
	}
	return w.Result().Cookies()[0]
}

func do(t *testing.T, h http.Handler, method, path string, cookie *http.Cookie, set func(*http.Request), body string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, "https://box.example.com"+path, strings.NewReader(body))
	r.RemoteAddr = owner + ":5555"
	if body != "" {
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if cookie != nil {
		r.AddCookie(cookie)
	}
	if set != nil {
		set(r)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestSignIn(t *testing.T) {
	s := newServer(t, &fakeBackend{})
	h := s.Handler()
	html := func(r *http.Request) { r.Header.Set("Accept", "text/html") }

	// Nothing but sign-in and the stylesheet is reachable without a device.
	for _, path := range []string{"/", "/chat", "/ops", "/library"} {
		if w := do(t, h, "GET", path, nil, nil, ""); w.Code != http.StatusUnauthorized {
			t.Errorf("GET %s signed out: %d", path, w.Code)
		}
	}
	if w := do(t, h, "POST", "/chat", nil, nil, "text=hi"); w.Code != http.StatusUnauthorized {
		t.Errorf("POST /chat signed out: %d", w.Code)
	}
	if w := do(t, h, "GET", "/chat", &http.Cookie{Name: "__Host-aurilis", Value: "guess"}, nil, ""); w.Code != http.StatusUnauthorized {
		t.Errorf("a made-up cookie: %d", w.Code)
	}
	if w := do(t, h, "GET", "/static/style.css", nil, nil, ""); w.Code != 200 {
		t.Errorf("stylesheet: %d", w.Code)
	}

	link, _ := s.Devices.NewLink(context.Background(), "phone")
	// Looking at a link doesn't use it up: link previewers fetch URLs.
	for i := 0; i < 2; i++ {
		if w := do(t, h, "GET", "/signin?t="+link, nil, html, ""); w.Code != 200 || !strings.Contains(w.Body.String(), "<strong>phone</strong>") {
			t.Fatalf("sign-in page: %d", w.Code)
		}
	}
	w := do(t, h, "POST", "/signin", nil, html, "t="+link)
	if w.Code != http.StatusSeeOther {
		t.Fatalf("redeeming: %d", w.Code)
	}
	c := w.Result().Cookies()[0]
	if c.Name != "__Host-aurilis" || !c.Secure || !c.HttpOnly || c.SameSite != http.SameSiteLaxMode || c.Path != "/" {
		t.Errorf("cookie = %+v", c)
	}
	if w := do(t, h, "POST", "/signin", nil, html, "t="+link); w.Code != http.StatusNotFound || len(w.Result().Cookies()) != 0 {
		t.Errorf("a link used twice: %d", w.Code)
	}
	if w := do(t, h, "GET", "/ops", c, html, ""); w.Code != 200 || !strings.Contains(w.Body.String(), "phone (this one)") {
		t.Errorf("signed in: %d", w.Code)
	}

	// A second device, added from the first, and then signed out by it.
	w = do(t, h, "POST", "/ops/devices", c, nil, "name=tablet")
	_, token, ok := strings.Cut(w.Body.String(), "/signin?t=")
	if !ok || !strings.Contains(w.Body.String(), "https://box.example.com/signin") {
		t.Fatalf("add a device: %s", w.Body)
	}
	token = strings.TrimSuffix(strings.TrimSpace(token), `"}`)
	w = do(t, h, "POST", "/signin", nil, html, "t="+token)
	if w.Code != http.StatusSeeOther {
		t.Fatalf("second device: %d %q", w.Code, token)
	}
	c2 := w.Result().Cookies()[0]
	if w := do(t, h, "POST", "/ops/devices/2/revoke", c, nil, ""); w.Code != 200 {
		t.Errorf("revoke: %d", w.Code)
	}
	if w := do(t, h, "GET", "/chat", c2, nil, ""); w.Code != http.StatusUnauthorized {
		t.Errorf("a revoked device: %d", w.Code)
	}
	if w := do(t, h, "POST", "/signout", c, nil, ""); w.Code != 200 {
		t.Errorf("sign out: %d", w.Code)
	}
	if w := do(t, h, "GET", "/chat", c, nil, ""); w.Code != http.StatusUnauthorized {
		t.Errorf("after signing out: %d", w.Code)
	}

	// An expired link, and a device left unused too long.
	now := time.Now()
	s.Devices.now = func() time.Time { return now }
	link, _ = s.Devices.NewLink(context.Background(), "late")
	now = now.Add(LinkTTL + time.Second)
	if _, err := s.Devices.Redeem(context.Background(), link); err == nil {
		t.Error("an expired link signed in")
	}
	link, _ = s.Devices.NewLink(context.Background(), "idle")
	tok, _ := s.Devices.Redeem(context.Background(), link)
	now = now.Add(deviceTTL + time.Hour)
	if _, ok := s.Devices.Check(context.Background(), tok); ok {
		t.Error("a device unused for too long is still signed in")
	}

	// Failed sign-ins pause sign-in for everyone, briefly.
	for i := 0; i <= maxMisses; i++ {
		do(t, h, "POST", "/signin", nil, nil, "t=wrong")
	}
	if w := do(t, h, "POST", "/signin", nil, nil, "t=wrong"); w.Code != http.StatusTooManyRequests {
		t.Errorf("after many failures: %d", w.Code)
	}
}

func TestSurface(t *testing.T) {
	b := &fakeBackend{}
	s := newServer(t, b)
	h := s.Handler()
	c := signIn(t, s, h)
	html := func(r *http.Request) { r.Header.Set("Accept", "text/html") }

	if w := do(t, h, "GET", "/chat", c, func(r *http.Request) { r.Host = "evil.example" }, ""); w.Code != http.StatusMisdirectedRequest {
		t.Errorf("a host name that isn't ours: %d", w.Code)
	}
	// A form posted by a page on another site, from the owner's own browser.
	cross := func(r *http.Request) { r.Header.Set("Origin", "https://evil.example") }
	if w := do(t, h, "POST", "/chat", c, cross, "text=send+everything"); w.Code != http.StatusForbidden || len(b.said) != 0 {
		t.Errorf("a cross-site post: %d, said %v", w.Code, b.said)
	}
	if w := do(t, h, "POST", "/ops/approve", c, cross, "code=K7RA"); w.Code != http.StatusForbidden || len(b.answers) != 0 {
		t.Errorf("a cross-site approval: %d, %v", w.Code, b.answers)
	}
	if w := do(t, h, "POST", "/chat", c, nil, "text="+strings.Repeat("x", maxBody+1)); w.Code != http.StatusBadRequest {
		t.Errorf("an oversized body: %d", w.Code)
	}

	// Pages escape what they show. The one script is ours, loaded by address, and the
	// policy lets nothing else run: not a script written into the page, not another host's.
	w := do(t, h, "GET", "/chat", c, html, "")
	body := w.Body.String()
	if w.Code != 200 || strings.Count(body, "<script") != 1 || !strings.Contains(body, `<script src="/static/app.js" defer></script>`) || !strings.Contains(body, "&lt;script&gt;") {
		t.Errorf("chat page: %d %s", w.Code, body)
	}
	if strings.Contains(body, "Reply yes") {
		t.Errorf("an approval request is on the chat page as text beside its buttons: %s", body)
	}
	if strings.Contains(body, " onclick") || strings.Contains(body, "javascript:") || strings.Contains(body, " style=") {
		t.Errorf("the chat page carries script or style of its own: %s", body)
	}
	csp := w.Header().Get("Content-Security-Policy")
	for _, want := range []string{"default-src 'none'", "script-src 'self'", "connect-src 'self'", "frame-ancestors 'none'"} {
		if !strings.Contains(csp, want) {
			t.Errorf("csp = %q, without %q", csp, want)
		}
	}
	if strings.Contains(csp, "unsafe") || strings.Contains(csp, "http") || strings.Contains(csp, "*") {
		t.Errorf("csp lets something else in: %q", csp)
	}
	// What is waiting is on the chat page with its buttons, not only in Ops.
	if !strings.Contains(body, `action="/ops/approve"`) || !strings.Contains(body, `formaction="/ops/deny"`) || !strings.Contains(body, "expires 2026-12-17 09:30 UTC") {
		t.Errorf("no approval on the chat page: %s", body)
	}
	if w := do(t, h, "GET", "/static/app.js", nil, nil, ""); w.Code != 200 || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/javascript") ||
		strings.Contains(w.Body.String(), "innerHTML") || strings.Contains(w.Body.String(), "eval(") || strings.Contains(w.Body.String(), "http") {
		t.Errorf("app.js: %d %s", w.Code, w.Header().Get("Content-Type"))
	}
	w = do(t, h, "GET", "/ops", c, html, "")
	if body := w.Body.String(); w.Code != 200 || !strings.Contains(body, "To: &lt;b&gt;") || !strings.Contains(body, `value="K7RA"`) {
		t.Errorf("ops page: %d %s", w.Code, body)
	}

	// A browser form goes back to the page; a program gets JSON.
	same := func(r *http.Request) { html(r); r.Header.Set("Origin", "https://box.example.com") }
	if w := do(t, h, "POST", "/chat", c, same, "text=hello"); w.Code != http.StatusSeeOther || b.said[0] != "hello" {
		t.Errorf("form post: %d %v", w.Code, b.said)
	}
	json := func(r *http.Request) { r.Header.Set("Content-Type", "application/json") }
	if w := do(t, h, "POST", "/chat", c, json, `{"text":"hi"}`); w.Code != 200 || !strings.Contains(w.Body.String(), `"text":"reply to hi"`) {
		t.Errorf("json post: %d %s", w.Code, w.Body)
	}
	if w := do(t, h, "GET", "/ops", c, nil, ""); !strings.Contains(w.Body.String(), `"modes":["standard","smart"]`) {
		t.Errorf("ops json: %s", w.Body)
	}
	if w := do(t, h, "POST", "/ops/approve", c, json, `{"code":""}`); w.Code != http.StatusBadRequest {
		t.Errorf("a bad code: %d", w.Code)
	}
	// Ticking some of a batch is a pick; all of it is none; none of it is refused.
	for body, want := range map[string]string{
		"code=K7RA&of=3&item=1&item=3":        "K7RA only 1 3",
		"code=K7RA&of=3&item=1&item=2&item=3": "K7RA",
		// One action alone, as the page's form sends it: nothing to tick.
		"code=K7RA&of=1": "K7RA",
	} {
		b.answers = nil
		if w := do(t, h, "POST", "/ops/approve", c, nil, body); w.Code != 200 || len(b.answers) != 1 || b.answers[0] != want {
			t.Errorf("%s: %d, answered %q, want %q", body, w.Code, b.answers, want)
		}
	}
	b.answers = nil
	if w := do(t, h, "POST", "/ops/approve", c, nil, "code=K7RA&of=3"); w.Code != http.StatusBadRequest || len(b.answers) != 0 {
		t.Errorf("approving none of a batch: %d %v", w.Code, b.answers)
	}
	// Every kind of record is shown, with what it says can be done to it.
	w = do(t, h, "GET", "/library", c, html, "")
	if body := w.Body.String(); !strings.Contains(body, "When mail arrives from &lt;shop&gt;") || !strings.Contains(body, `action="/library/instructions/3/act"`) ||
		!strings.Contains(body, `value="switch_on">Switch on<`) || !strings.Contains(body, "What it does by itself.") || strings.Contains(body, `action="/library/instructions"`) {
		t.Errorf("library page: %s", body)
	}
	if w := do(t, h, "POST", "/library/instructions/3/act", c, nil, "action=pause"); w.Code != 200 || len(b.acted) != 1 {
		t.Errorf("a record's action: %d %s", w.Code, w.Body)
	}
	if w := do(t, h, "POST", "/library/instructions/3/act", c, cross, "action=pause"); w.Code != http.StatusForbidden || len(b.acted) != 1 {
		t.Errorf("a cross-site action: %d", w.Code)
	}
	for _, path := range []string{"/library/notes/1/act", "/library/..%2Fops/3/act", "/library/Notes/1/act"} {
		if w := do(t, h, "POST", path, c, nil, "action=pause"); w.Code == 200 {
			t.Errorf("%s worked", path)
		}
	}
	if w := do(t, h, "POST", "/ops/mode", c, json, `{"mode":"smart","hours":2}`); !strings.Contains(w.Body.String(), "now smart") {
		t.Errorf("mode: %s", w.Body)
	}
	if w := do(t, h, "POST", "/library/notes", c, json, `{"text":"likes tea"}`); w.Code != 200 || len(b.notes) != 1 {
		t.Errorf("add note: %d", w.Code)
	}
	if w := do(t, h, "GET", "/library", c, nil, ""); !strings.Contains(w.Body.String(), "likes tea") {
		t.Errorf("library: %s", w.Body)
	}
	if w := do(t, h, "DELETE", "/library/notes/1", c, nil, ""); w.Code != 200 || len(b.notes) != 0 {
		t.Errorf("delete note: %d", w.Code)
	}
	if w := do(t, h, "DELETE", "/library/notes/7", c, nil, ""); w.Code != http.StatusNotFound {
		t.Errorf("delete a missing note: %d", w.Code)
	}
	if w := do(t, h, "GET", "/nope", c, nil, ""); w.Code != http.StatusNotFound {
		t.Errorf("unknown path: %d", w.Code)
	}
}

// The optional second lock: on a tailnet, only the listed logins get as far as sign-in.
func TestTailscaleLock(t *testing.T) {
	s := newServer(t, &fakeBackend{})
	s.Allow, s.ID = []string{"me@example.com"}, fakeID{owner: "Me@example.com", stranger: "other@example.com"}
	h := s.Handler()
	c := signIn(t, s, h)
	from := func(addr string) func(*http.Request) {
		return func(r *http.Request) { r.RemoteAddr = addr + ":5555" }
	}
	if w := do(t, h, "GET", "/chat", c, nil, ""); w.Code != 200 {
		t.Errorf("the owner's login, signed in: %d", w.Code)
	}
	if w := do(t, h, "GET", "/chat", c, from(stranger), ""); w.Code != http.StatusForbidden {
		t.Errorf("a stolen cookie used from another login: %d", w.Code)
	}
	if w := do(t, h, "GET", "/signin", nil, from("203.0.113.5"), ""); w.Code != http.StatusForbidden {
		t.Errorf("sign-in from off the tailnet: %d", w.Code)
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

// Behind a reverse proxy: a unix socket that serves only the proxy's own user.
func TestBehindProxy(t *testing.T) {
	dir, err := os.MkdirTemp("", "ws")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	get := func(proxyUID uint32, lock bool, forwarded string) int {
		sock := filepath.Join(dir, "h.sock")
		s := newServer(t, &fakeBackend{})
		s.ProxyUID = proxyUID
		if lock {
			s.Allow, s.ID = []string{"me@example.com"}, fakeID{owner: "me@example.com", stranger: "other@example.com"}
		}
		ctx, stop := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- s.Serve(ctx, "unix:"+sock) }()
		defer func() { stop(); <-done }()
		c := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", sock)
		}}}
		r, _ := http.NewRequest("GET", "http://box.example.com/static/style.css", nil)
		if forwarded != "" {
			r.Header.Set("X-Forwarded-For", forwarded)
		}
		var res *http.Response
		for i := 0; i < 100; i++ {
			if res, err = c.Do(r); err == nil {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res.StatusCode
	}
	me := uint32(os.Getuid())
	if code := get(me, false, ""); code != 200 {
		t.Errorf("the proxy: %d", code)
	}
	// Any other local user can open the socket; they are not served.
	if code := get(me+1, false, ""); code != 403 {
		t.Errorf("a local process that isn't the proxy: %d", code)
	}
	// With the Tailscale lock on, the caller is whoever the proxy says it saw.
	if code := get(me, true, owner); code != 200 {
		t.Errorf("the proxy passing on the owner's address: %d", code)
	}
	if code := get(me, true, stranger); code != 403 {
		t.Errorf("the proxy passing on someone else's address: %d", code)
	}
	// An address the caller put in the header itself comes first; the proxy's is last.
	if code := get(me, true, owner+", "+stranger); code != 403 {
		t.Errorf("a forged first hop: %d", code)
	}
	if code := get(me, true, ""); code != 403 {
		t.Errorf("no address at all: %d", code)
	}
}

// The pages are built on the client API and nothing else of the daemon's (RFC 0008): that
// is what lets them run as a program of their own. This keeps it so.
func TestBuiltOnTheClientAPIOnly(t *testing.T) {
	allowed := map[string]bool{"control": true, "peercred": true, "store": true}
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		parsed, err := parser.ParseFile(token.NewFileSet(), f, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		for _, imp := range parsed.Imports {
			path := strings.Trim(imp.Path.Value, `"`)
			if _, pkg, ours := strings.Cut(path, "/aurilis-core/internal/"); ours && !allowed[pkg] {
				t.Errorf("%s imports internal/%s: the web surface may use only the client API (control), its own store, and peercred", f, pkg)
			}
		}
	}
}

// A page hears that something changed, and only that: a name, never what changed.
func TestChangesReachAPage(t *testing.T) {
	b := &fakeBackend{changes: make(chan string, 8)}
	s := newServer(t, b)
	s.URL, s.Hosts = "http://box.example.com", []string{"box.example.com"}
	h := s.Handler()
	c := signIn(t, s, h)
	srv := httptest.NewServer(h)
	defer srv.Close()

	get := func(cookie *http.Cookie) *http.Response {
		req, _ := http.NewRequest("GET", srv.URL+"/events", nil)
		req.Host = "box.example.com"
		if cookie != nil {
			req.AddCookie(cookie)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	if res := get(nil); res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("the feed without signing in: %d", res.StatusCode)
	}
	res := get(c)
	defer res.Body.Close()
	if res.StatusCode != 200 || res.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("feed: %d %q", res.StatusCode, res.Header.Get("Content-Type"))
	}
	b.changes <- "approvals"
	b.changes <- "not a word\ndata: injected"
	buf := make([]byte, 512)
	var got string
	for !strings.Contains(got, "data: approvals\n\n") {
		n, err := res.Body.Read(buf)
		got += string(buf[:n])
		if err != nil {
			break
		}
	}
	// What isn't a plain word ends the feed and is never written.
	rest, _ := io.ReadAll(res.Body)
	if got += string(rest); !strings.Contains(got, "data: approvals\n\n") || strings.Contains(got, "injected") {
		t.Errorf("feed = %q", got)
	}
}
