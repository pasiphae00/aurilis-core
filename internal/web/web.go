// Package web is the daemon's HTTP surface (RFC 0008): three areas, each a plain page for a
// browser and JSON for a program.
//
//	/chat      the conversation
//	/ops       status, approvals, mode, reminders, jobs, usage, guard results
//	/library   what the assistant keeps: notes today
//
// It listens only on the private network and serves only the people the configuration
// names, identified by the network itself rather than by anything a request carries.
// Everyone served is the owner.
package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pasiphae00/aurilis-core/internal/control"
	"github.com/pasiphae00/aurilis-core/internal/peercred"
)

// Line is one thing said in the conversation, as the owner saw it.
type Line = control.Line

// Note is one saved fact.
type Note struct {
	ID   int64  `json:"id"`
	Text string `json:"text"`
}

// Reminder is one reminder that hasn't fired.
type Reminder struct {
	ID   int64  `json:"id"`
	Text string `json:"text"`
	Due  string `json:"due"`
}

// Backend is the daemon's client API (RFC 0007), or as much of it as these pages use. The
// surface is built on this and nothing else of the daemon's, so it runs the same inside
// the daemon and as a program of its own (cmd/aurilis-web, over the control socket).
type Backend interface {
	Say(ctx context.Context, text string) (string, error)
	History(ctx context.Context, max int) ([]control.Line, error)
	Answer(ctx context.Context, approve bool, code, pick string) (string, error)
	Mode(ctx context.Context, mode string, hours float64) (string, error)
	Status(ctx context.Context) (control.Status, error)
	Approvals(ctx context.Context) ([]control.Approval, error)
	Checks(ctx context.Context) (control.Checks, error)
	Records(ctx context.Context, kind string) ([]control.Record, error)
	AddRecord(ctx context.Context, kind, text string) (int64, error)
	DeleteRecord(ctx context.Context, kind string, id int64) error
	ActRecord(ctx context.Context, kind string, id int64, action string) error
	Watch(ctx context.Context) (changes <-chan string, cancel func())
}

// Server serves the surface.
type Server struct {
	Backend Backend
	// Name is what the assistant is called, and Location the owner's time zone: both
	// from the daemon's greeting.
	Name     string
	Location *time.Location
	Devices  *Devices
	Log      *slog.Logger
	// URL is how the owner reaches the surface, "https://aurilis.example.com". Sign-in
	// links are built from it, and cookies are HTTPS-only when it is.
	URL string
	// Hosts are the Host values a request may carry. Anything else is refused: a hostile
	// DNS name pointed at this address would otherwise make a browser treat the daemon as
	// that site's own origin.
	Hosts []string
	// ProxyUID is the local user the reverse proxy runs as, when serving on a unix socket.
	ProxyUID uint32
	// Allow, if not empty, also requires the caller to be one of these Tailscale logins:
	// a second lock for a server that is on a tailnet. ID answers who a caller is.
	Allow []string
	ID    Identifier

	mu     sync.Mutex
	misses []time.Time // recent failed sign-ins
	feeds  int         // open /events connections
}

const (
	maxBody  = 256 << 10
	turnTime = 10 * time.Minute
	shown    = 100 // transcript lines on the chat page
	// maxMisses failed sign-ins a minute, from anyone, before sign-in pauses. A link is
	// 256 random bits, so this is about noise, not about guessing.
	maxMisses = 20
	// maxFeeds is how many pages may be listening for changes at once. Each holds a
	// connection open; the owner has a handful of tabs, not hundreds.
	maxFeeds = 32
	// policy is the Content-Security-Policy of every answer. Nothing loads from anywhere
	// else, and the only script that runs is the one this server serves: no inline script,
	// so text that got onto a page as markup still couldn't run.
	policy = "default-src 'none'; style-src 'self'; script-src 'self'; connect-src 'self'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'"
)

type deviceKey struct{}

// peer is who is on the other end of a unix-socket connection.
type peer struct {
	uid uint32
	ok  bool
}

type peerKey struct{}

// network applies the checks that come before sign-in: that a unix-socket connection is
// really the reverse proxy, and, if configured, that the caller is an allowed login.
func (s *Server) network(r *http.Request, allow map[string]bool) (from string, err error) {
	from, _, _ = net.SplitHostPort(r.RemoteAddr)
	if p, unix := r.Context().Value(peerKey{}).(peer); unix {
		// Any local user can open the socket. Only the proxy's own user, by the
		// kernel's word, is served, and only it is believed about the caller's address.
		if !p.ok || p.uid != s.ProxyUID {
			return "local", errors.New("web: the connection isn't from the reverse proxy")
		}
		// The proxy replaces whatever the caller sent with the address it saw. If it
		// were ever configured to append instead, the last entry is still its own.
		hops := strings.Split(r.Header.Get("X-Forwarded-For"), ",")
		from = strings.TrimSpace(hops[len(hops)-1])
	}
	if len(allow) == 0 {
		return from, nil
	}
	if net.ParseIP(from) == nil {
		return "proxy", errors.New("web: no caller address to identify")
	}
	login, err := s.ID.Login(r.Context(), from)
	if err == nil && !allow[strings.ToLower(login)] {
		err = errors.New("web: the caller's login isn't allowed")
	}
	return from, err
}

// when is a time as the owner reads it.
func (s *Server) when(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	loc := s.Location
	if loc == nil {
		loc = time.UTC
	}
	return t.In(loc).Format("2006-01-02 15:04 MST")
}

// kept lists one kind of record, or nothing if this daemon doesn't keep that kind.
func (s *Server) kept(ctx context.Context, st control.Status, kind string) ([]control.Record, error) {
	for _, k := range st.Records {
		if k == kind {
			return s.Backend.Records(ctx, kind)
		}
	}
	return nil, nil
}

func (s *Server) cookieName() string {
	if s.secure() {
		return "__Host-aurilis" // the prefix makes browsers refuse it over plain HTTP
	}
	return "aurilis"
}

func (s *Server) secure() bool { return strings.HasPrefix(s.URL, "https://") }

func (s *Server) setCookie(w http.ResponseWriter, token string, age time.Duration) {
	http.SetCookie(w, &http.Cookie{
		Name: s.cookieName(), Value: token, Path: "/", MaxAge: int(age.Seconds()),
		HttpOnly: true, Secure: s.secure(), SameSite: http.SameSiteLaxMode,
	})
}

// Handler is the whole surface, checks included.
func (s *Server) Handler() http.Handler {
	open := http.NewServeMux() // reachable without being signed in
	open.HandleFunc("GET /static/style.css", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
		w.Header().Set("Cache-Control", "max-age=300")
		fmt.Fprint(w, stylesheet)
	})
	open.HandleFunc("GET /static/app.js", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		w.Header().Set("Cache-Control", "max-age=300")
		fmt.Fprint(w, script)
	})
	open.HandleFunc("GET /signin", s.signinPage)
	open.HandleFunc("POST /signin", s.signin)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/chat", http.StatusSeeOther) })
	mux.HandleFunc("GET /chat", s.chat)
	mux.HandleFunc("POST /chat", s.say)
	mux.HandleFunc("GET /ops", s.ops)
	mux.HandleFunc("POST /ops/approve", s.answer(true))
	mux.HandleFunc("POST /ops/deny", s.answer(false))
	mux.HandleFunc("POST /ops/mode", s.mode)
	mux.HandleFunc("POST /ops/devices", s.addDevice)
	mux.HandleFunc("POST /ops/devices/{id}/revoke", s.revokeDevice)
	mux.HandleFunc("POST /signout", s.signout)
	mux.HandleFunc("GET /library", s.library)
	mux.HandleFunc("POST /library/{kind}", s.addRecord)
	mux.HandleFunc("POST /library/{kind}/{id}/delete", s.deleteRecord)
	mux.HandleFunc("DELETE /library/{kind}/{id}", s.deleteRecord)
	mux.HandleFunc("POST /library/{kind}/{id}/act", s.actRecord)
	mux.HandleFunc("GET /events", s.events)

	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, pattern := open.Handler(r); pattern != "" {
			open.ServeHTTP(w, r)
			return
		}
		var token string
		if c, err := r.Cookie(s.cookieName()); err == nil {
			token = c.Value
		}
		dev, ok := s.Devices.Check(r.Context(), token)
		if !ok {
			if wantsHTML(r) {
				s.render(w, http.StatusUnauthorized, "signedout", s.head(r, "Sign in", ""))
				return
			}
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "this device isn't signed in"})
			return
		}
		mux.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), deviceKey{}, dev)))
	})
	// A page on another site can make the owner's browser send a request here, carrying
	// the owner's cookie. Browsers say where a request came from; refuse the ones that
	// didn't come from these pages.
	guarded := http.NewCrossOriginProtection().Handler(inner)

	hosts, allow := map[string]bool{}, map[string]bool{}
	for _, h := range s.Hosts {
		hosts[strings.ToLower(h)] = true
	}
	for _, a := range s.Allow {
		allow[strings.ToLower(a)] = true
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", policy)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cache-Control", "no-store")
		if s.secure() {
			h.Set("Strict-Transport-Security", "max-age=31536000")
		}
		if !hosts[strings.ToLower(r.Host)] {
			http.Error(w, "this server isn't known by that name", http.StatusMisdirectedRequest)
			return
		}
		if from, err := s.network(r, allow); err != nil {
			s.Log.Warn("web: refused a request", "from", from, "error", err)
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxBody)
		guarded.ServeHTTP(w, r)
	})
}

// --- signing in

// missed records a failed sign-in and reports whether sign-in should pause.
func (s *Server) missed(record bool) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	cut := time.Now().Add(-time.Minute)
	for len(s.misses) > 0 && s.misses[0].Before(cut) {
		s.misses = s.misses[1:]
	}
	if record {
		s.misses = append(s.misses, time.Now())
	}
	return len(s.misses) > maxMisses
}

// signinPage shows what a link will do. Opening the link changes nothing: programs that
// preview links (mail scanners, chat apps) fetch them, and must not use one up.
func (s *Server) signinPage(w http.ResponseWriter, r *http.Request) {
	token := r.URL.Query().Get("t")
	name, ok := s.Devices.LinkName(r.Context(), token)
	if s.missed(!ok) || !ok {
		s.render(w, http.StatusNotFound, "signedout", s.head(r, "Sign in", errBadLink.Error()))
		return
	}
	s.render(w, http.StatusOK, "signin", struct {
		head
		Device, Token string
	}{s.head(r, "Sign in", ""), name, token})
}

func (s *Server) signin(w http.ResponseWriter, r *http.Request) {
	if s.missed(false) {
		http.Error(w, "too many failed sign-ins; wait a minute", http.StatusTooManyRequests)
		return
	}
	in, err := input(r)
	var token string
	if err == nil {
		token, err = s.Devices.Redeem(r.Context(), in["t"])
	}
	if err != nil {
		s.missed(true)
		s.fail(w, r, http.StatusNotFound, errBadLink, func(w http.ResponseWriter, r *http.Request, status int, problem string) {
			s.render(w, status, "signedout", s.head(r, "Sign in", problem))
		})
		return
	}
	s.Log.Info("web: a device signed in")
	s.setCookie(w, token, deviceTTL)
	done(w, r, "/chat", map[string]bool{"signed_in": true})
}

func (s *Server) signout(w http.ResponseWriter, r *http.Request) {
	dev, _ := r.Context().Value(deviceKey{}).(Device)
	if err := s.Devices.Revoke(r.Context(), dev.ID); err != nil {
		s.fail(w, r, http.StatusInternalServerError, err, nil)
		return
	}
	s.setCookie(w, "", -time.Second)
	done(w, r, "/signin", map[string]bool{"signed_out": true})
}

// addDevice makes a sign-in link for another device and shows it, once.
func (s *Server) addDevice(w http.ResponseWriter, r *http.Request) {
	in, err := input(r)
	var token string
	if err == nil {
		token, err = s.Devices.NewLink(r.Context(), in["name"])
	}
	if err != nil {
		s.fail(w, r, http.StatusBadRequest, err, s.opsPage)
		return
	}
	link := s.Link(token)
	if !wantsHTML(r) {
		writeJSON(w, http.StatusOK, map[string]string{"link": link})
		return
	}
	s.render(w, http.StatusOK, "link", struct {
		head
		Link string
	}{s.head(r, "Ops", ""), link})
}

// Link is the URL that redeems a sign-in token.
func (s *Server) Link(token string) string {
	return strings.TrimRight(s.URL, "/") + "/signin?t=" + token
}

func (s *Server) revokeDevice(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err == nil {
		err = s.Devices.Revoke(r.Context(), id)
	}
	if err != nil {
		s.fail(w, r, http.StatusNotFound, errors.New("no such device"), s.opsPage)
		return
	}
	done(w, r, "/ops", map[string]bool{"revoked": true})
}

// Serve listens on addr, "host:port" or "unix:/path", until ctx ends.
func (s *Server) Serve(ctx context.Context, addr string) error {
	var l net.Listener
	var err error
	if path, unix := strings.CutPrefix(addr, "unix:"); unix {
		// Left behind by a run that died; a live daemon holds the control socket, and
		// would have refused to start before reaching here.
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("web: %w", err)
		}
		if l, err = net.Listen("unix", path); err == nil {
			// Open to connect, because the proxy is another user; who is believed is
			// decided per connection, by the kernel's word on the peer.
			err = os.Chmod(path, 0o666)
		}
	} else {
		l, err = net.Listen("tcp", addr)
	}
	if err != nil {
		return fmt.Errorf("web: %w", err)
	}
	srv := &http.Server{
		Handler:           s.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      turnTime + time.Minute, // a turn can take minutes
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    32 << 10,
		ConnContext: func(ctx context.Context, c net.Conn) context.Context {
			u, ok := c.(*net.UnixConn)
			if !ok {
				return ctx
			}
			uid, err := peercred.UID(u)
			return context.WithValue(ctx, peerKey{}, peer{uid, err == nil})
		},
	}
	go func() {
		<-ctx.Done()
		stop, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		srv.Shutdown(stop)
	}()
	if err := srv.Serve(l); !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("web: %w", err)
	}
	return nil
}

func wantsHTML(r *http.Request) bool { return strings.Contains(r.Header.Get("Accept"), "text/html") }

// input reads a request's fields from JSON or a form into a flat map.
func input(r *http.Request) (map[string]string, error) {
	out := map[string]string{}
	ct, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if ct == "application/json" {
		var raw map[string]any
		if err := json.NewDecoder(r.Body).Decode(&raw); err != nil {
			return nil, errors.New("the body isn't a JSON object")
		}
		for k, v := range raw {
			switch v := v.(type) {
			case string:
				out[k] = v
			case float64:
				out[k] = strconv.FormatFloat(v, 'f', -1, 64)
			}
		}
		return out, nil
	}
	if err := r.ParseForm(); err != nil {
		return nil, errors.New("the form couldn't be read")
	}
	for k := range r.PostForm {
		out[k] = r.PostForm.Get(k)
	}
	return out, nil
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

// fail reports an error: as JSON, or on the page the request came from.
func (s *Server) fail(w http.ResponseWriter, r *http.Request, status int, err error, page func(http.ResponseWriter, *http.Request, int, string)) {
	if wantsHTML(r) && page != nil {
		page(w, r, status, err.Error())
		return
	}
	writeJSON(w, status, map[string]string{"error": err.Error()})
}

// done answers a change that worked: back to the page, or the result as JSON.
func done(w http.ResponseWriter, r *http.Request, to string, v any) {
	if wantsHTML(r) {
		http.Redirect(w, r, to, http.StatusSeeOther)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

type head struct {
	Title, Name, Device, Error string
	SignedIn                   bool
}

func (s *Server) head(r *http.Request, title, problem string) head {
	dev, ok := r.Context().Value(deviceKey{}).(Device)
	return head{Title: title, Name: s.Name, Device: dev.Name, SignedIn: ok, Error: problem}
}

func (s *Server) render(w http.ResponseWriter, status int, name string, data any) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	if err := pages.ExecuteTemplate(w, name, data); err != nil {
		s.Log.Error("web: page failed", "page", name, "error", err)
	}
}

// --- /chat

func (s *Server) chat(w http.ResponseWriter, r *http.Request) { s.chatPage(w, r, http.StatusOK, "") }

func (s *Server) chatPage(w http.ResponseWriter, r *http.Request, status int, problem string) {
	lines, err := s.Backend.History(r.Context(), shown)
	if err != nil {
		status, problem = http.StatusInternalServerError, err.Error()
	}
	if !wantsHTML(r) {
		if problem != "" {
			writeJSON(w, status, map[string]string{"error": problem})
			return
		}
		writeJSON(w, status, map[string]any{"lines": lines})
		return
	}
	approvals, _ := s.Backend.Approvals(r.Context())
	type row struct{ Who, When, Text string }
	rows := make([]row, 0, len(lines))
	for _, l := range lines {
		// A request for an approval is on the page as buttons while it is open, and its
		// words ("reply yes ...") are for a surface that has none.
		if l.About == control.AboutApproval {
			continue
		}
		who := l.Who
		if who == "assistant" {
			who = s.Name
		}
		rows = append(rows, row{who, s.when(l.At), l.Text})
	}
	s.render(w, status, "chat", struct {
		head
		Lines   []row
		Batches []batch
	}{s.head(r, "Chat", problem), rows, s.batches(approvals)})
}

func (s *Server) say(w http.ResponseWriter, r *http.Request) {
	in, err := input(r)
	if err != nil || strings.TrimSpace(in["text"]) == "" {
		s.fail(w, r, http.StatusBadRequest, errors.New("nothing to say"), s.chatPage)
		return
	}
	// A turn isn't abandoned because the browser went away: it may be halfway through.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), turnTime)
	defer cancel()
	reply, err := s.Backend.Say(ctx, in["text"])
	if err != nil {
		s.fail(w, r, http.StatusBadGateway, err, s.chatPage)
		return
	}
	done(w, r, "/chat#say", map[string]string{"text": reply})
}

// --- /ops

type deviceRow struct {
	ID       int64
	Name     string
	LastSeen string
	This     bool
}

type batch struct {
	Code, Expires string
	Items         []control.Approval
	batch         int64
}

// batches groups open approvals by the code that answers them.
func (s *Server) batches(approvals []control.Approval) []batch {
	var out []batch
	for _, a := range approvals {
		if n := len(out); n == 0 || out[n-1].batch != a.Batch {
			when := a.Expires
			if !a.ExpiresAt.IsZero() {
				when = s.when(a.ExpiresAt)
			}
			out = append(out, batch{Code: a.Code, Expires: when, batch: a.Batch})
		}
		out[len(out)-1].Items = append(out[len(out)-1].Items, a)
	}
	return out
}

func (s *Server) ops(w http.ResponseWriter, r *http.Request) { s.opsPage(w, r, http.StatusOK, "") }

func (s *Server) opsPage(w http.ResponseWriter, r *http.Request, status int, problem string) {
	ctx := r.Context()
	st, err := s.Backend.Status(ctx)
	approvals, err2 := s.Backend.Approvals(ctx)
	checks, err3 := s.Backend.Checks(ctx)
	due, err4 := s.kept(ctx, st, "reminders")
	reminders := make([]Reminder, len(due))
	for i, r := range due {
		reminders[i] = Reminder{ID: r.ID, Text: r.Text, Due: r.Detail}
	}
	devices, err5 := s.Devices.List(ctx)
	if err := errors.Join(err, err2, err3, err4, err5); err != nil {
		status, problem = http.StatusInternalServerError, err.Error()
	}
	if !wantsHTML(r) {
		if problem != "" {
			writeJSON(w, status, map[string]string{"error": problem})
			return
		}
		writeJSON(w, status, map[string]any{
			"status": st, "approvals": approvals, "checks": checks, "reminders": reminders, "modes": st.Modes, "devices": devices,
		})
		return
	}
	me, _ := r.Context().Value(deviceKey{}).(Device)
	rows := make([]deviceRow, len(devices))
	for i, d := range devices {
		rows[i] = deviceRow{d.ID, d.Name, s.when(d.LastSeen), d.ID == me.ID}
	}
	type check struct{ When, Guard, Subject, Verdict, Reason string }
	flagged := make([]check, len(checks))
	for i, c := range checks {
		flagged[i] = check{s.when(c.At), c.Guard, c.Subject, string(c.Verdict), c.Reason}
	}
	s.render(w, status, "ops", struct {
		head
		Status    control.Status
		Started   string
		Batches   []batch
		Modes     []string
		Reminders []Reminder
		Checks    []check
		Devices   []deviceRow
	}{s.head(r, "Ops", problem), st, s.when(st.Started), s.batches(approvals), st.Modes, reminders, flagged, rows})
}

func (s *Server) answer(approve bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		in, err := input(r)
		if err != nil {
			s.fail(w, r, http.StatusBadRequest, err, s.opsPage)
			return
		}
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), turnTime)
		defer cancel()
		// The page's form ticks items; fewer than all of them is a pick. One action
		// alone has nothing to tick: its form sends the count and no items.
		pick := in["pick"]
		if items := r.PostForm["item"]; approve && pick == "" && in["of"] != "" && in["of"] != "1" {
			if len(items) == 0 {
				s.fail(w, r, http.StatusBadRequest, errors.New("tick at least one, or decline"), s.opsPage)
				return
			}
			if strconv.Itoa(len(items)) != in["of"] {
				pick = "only " + strings.Join(items, " ")
			}
		}
		text, err := s.Backend.Answer(ctx, approve, in["code"], pick)
		if err != nil {
			s.fail(w, r, http.StatusBadRequest, err, s.opsPage)
			return
		}
		// What became of the action is in the conversation.
		done(w, r, "/chat#say", map[string]string{"text": text})
	}
}

func (s *Server) mode(w http.ResponseWriter, r *http.Request) {
	in, err := input(r)
	if err != nil || in["mode"] == "" {
		s.fail(w, r, http.StatusBadRequest, errors.New("which mode?"), s.opsPage)
		return
	}
	var hours float64
	if h := in["hours"]; h != "" {
		if hours, err = strconv.ParseFloat(h, 64); err != nil {
			s.fail(w, r, http.StatusBadRequest, errors.New("hours must be a number"), s.opsPage)
			return
		}
	}
	text, err := s.Backend.Mode(r.Context(), in["mode"], hours)
	if err != nil {
		s.fail(w, r, http.StatusBadRequest, err, s.opsPage)
		return
	}
	done(w, r, "/ops", map[string]string{"text": text})
}

// --- /library

// kindRows is one kind of record and what is kept under it.
type kindRows struct {
	control.Kind
	Records []control.Record `json:"records"`
	Problem string           `json:"problem,omitempty"`
}

func (s *Server) library(w http.ResponseWriter, r *http.Request) {
	s.libraryPage(w, r, http.StatusOK, "")
}

func (s *Server) libraryPage(w http.ResponseWriter, r *http.Request, status int, problem string) {
	ctx := r.Context()
	st, err := s.Backend.Status(ctx)
	if err != nil {
		status, problem = http.StatusInternalServerError, err.Error()
	}
	kinds := st.Kinds
	if len(kinds) == 0 { // a daemon from before `kinds`: assume what was true then
		for _, name := range st.Records {
			kinds = append(kinds, control.Kind{Name: name, Add: name == "notes", Delete: true})
		}
	}
	rows := make([]kindRows, len(kinds))
	notes := []Note{}
	for i, k := range kinds {
		rows[i].Kind = k
		list, err := s.Backend.Records(ctx, k.Name)
		if err != nil {
			rows[i].Problem = err.Error()
		}
		if rows[i].Records = list; list == nil {
			rows[i].Records = []control.Record{}
		}
		if k.Name == "notes" {
			for _, n := range list {
				notes = append(notes, Note{ID: n.ID, Text: n.Text})
			}
		}
	}
	if !wantsHTML(r) {
		if problem != "" {
			writeJSON(w, status, map[string]string{"error": problem})
			return
		}
		writeJSON(w, status, map[string]any{"kinds": rows, "notes": notes})
		return
	}
	s.render(w, status, "library", struct {
		head
		Kinds []kindRows
	}{s.head(r, "Library", problem), rows})
}

// kindOf is the kind of record a path names. The daemon decides which exist; this only
// keeps anything that isn't a plain word out of a path.
func kindOf(r *http.Request) (string, bool) {
	kind := r.PathValue("kind")
	for _, c := range kind {
		if c < 'a' || c > 'z' {
			return "", false
		}
	}
	return kind, kind != "" && len(kind) <= 40
}

func (s *Server) addRecord(w http.ResponseWriter, r *http.Request) {
	kind, ok := kindOf(r)
	in, err := input(r)
	if err != nil || !ok {
		s.fail(w, r, http.StatusBadRequest, errors.New("that couldn't be read"), s.libraryPage)
		return
	}
	id, err := s.Backend.AddRecord(r.Context(), kind, in["text"])
	if err != nil {
		s.fail(w, r, http.StatusBadRequest, err, s.libraryPage)
		return
	}
	done(w, r, "/library#"+kind, map[string]int64{"id": id})
}

func (s *Server) deleteRecord(w http.ResponseWriter, r *http.Request) {
	kind, ok := kindOf(r)
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err == nil && ok {
		err = s.Backend.DeleteRecord(r.Context(), kind, id)
	}
	if err != nil || !ok {
		s.fail(w, r, http.StatusNotFound, errors.New("there is no such thing to delete"), s.libraryPage)
		return
	}
	done(w, r, "/library#"+kind, map[string]bool{"deleted": true})
}

// actRecord does one of a record's own actions: the owner pressing its button.
func (s *Server) actRecord(w http.ResponseWriter, r *http.Request) {
	kind, ok := kindOf(r)
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	in, ierr := input(r)
	if err != nil || ierr != nil || !ok {
		s.fail(w, r, http.StatusBadRequest, errors.New("that couldn't be read"), s.libraryPage)
		return
	}
	if err := s.Backend.ActRecord(r.Context(), kind, id, in["action"]); err != nil {
		s.fail(w, r, http.StatusBadRequest, err, s.libraryPage)
		return
	}
	done(w, r, "/library#"+kind, map[string]bool{"done": true})
}

// --- /events

// events tells a page that something it shows has changed, as server-sent events. Each
// event is the name of what changed and nothing more: the page asks again through the
// ordinary paths, with the ordinary checks.
func (s *Server) events(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	full := s.feeds >= maxFeeds
	if !full {
		s.feeds++
	}
	s.mu.Unlock()
	if full {
		http.Error(w, "too many pages are listening", http.StatusServiceUnavailable)
		return
	}
	defer func() {
		s.mu.Lock()
		s.feeds--
		s.mu.Unlock()
	}()
	changes, stop := s.Backend.Watch(r.Context())
	defer stop()
	rc := http.NewResponseController(w)
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	send := func(line string) bool {
		// Each write has its own limit; the server's limit for a whole answer would
		// otherwise end the feed mid-way.
		_ = rc.SetWriteDeadline(time.Now().Add(15 * time.Second))
		if _, err := fmt.Fprint(w, line); err != nil {
			return false
		}
		return rc.Flush() == nil
	}
	if !send("retry: 3000\n\n") {
		return
	}
	beat := time.NewTicker(25 * time.Second)
	defer beat.Stop()
	// A device signed out elsewhere stops hearing at the next look.
	dev, _ := r.Context().Value(deviceKey{}).(Device)
	for {
		select {
		case <-r.Context().Done():
			return
		case what, ok := <-changes:
			if !ok {
				return // the daemon went away; the page reconnects
			}
			if !changeName(what) || !send("data: "+what+"\n\n") {
				return
			}
		case <-beat.C:
			if !s.Devices.Still(r.Context(), dev.ID) || !send(": still here\n\n") {
				return
			}
		}
	}
}

// changeName reports whether what is a plain word: all that is ever written into the feed.
func changeName(what string) bool {
	for _, c := range what {
		if c < 'a' || c > 'z' {
			return false
		}
	}
	return what != ""
}
