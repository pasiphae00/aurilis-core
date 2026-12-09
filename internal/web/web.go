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

	"github.com/pasiphae00/pasiphae-aurilis/internal/control"
	"github.com/pasiphae00/pasiphae-aurilis/internal/peercred"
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
}

const (
	maxBody  = 256 << 10
	turnTime = 10 * time.Minute
	shown    = 100 // transcript lines on the chat page
	// maxMisses failed sign-ins a minute, from anyone, before sign-in pauses. A link is
	// 256 random bits, so this is about noise, not about guessing.
	maxMisses = 20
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
	mux.HandleFunc("POST /library/notes", s.addNote)
	mux.HandleFunc("POST /library/notes/{id}/delete", s.deleteNote)
	mux.HandleFunc("DELETE /library/notes/{id}", s.deleteNote)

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
		h.Set("Content-Security-Policy", "default-src 'none'; style-src 'self'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'")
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
	type row struct{ Who, When, Text string }
	rows := make([]row, len(lines))
	for i, l := range lines {
		who := l.Who
		if who == "assistant" {
			who = s.Name
		}
		rows[i] = row{who, s.when(l.At), l.Text}
	}
	s.render(w, status, "chat", struct {
		head
		Lines []row
	}{s.head(r, "Chat", problem), rows})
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
	var batches []batch
	for _, a := range approvals {
		if n := len(batches); n == 0 || batches[n-1].Code != a.Code {
			batches = append(batches, batch{Code: a.Code, Expires: a.Expires})
		}
		batches[len(batches)-1].Items = append(batches[len(batches)-1].Items, a)
	}
	s.render(w, status, "ops", struct {
		head
		Status    control.Status
		Started   string
		Batches   []batch
		Modes     []string
		Reminders []Reminder
		Checks    control.Checks
		Devices   []deviceRow
	}{s.head(r, "Ops", problem), st, s.when(st.Started), batches, st.Modes, reminders, checks, rows})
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
		text, err := s.Backend.Answer(ctx, approve, in["code"], in["pick"])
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

func (s *Server) library(w http.ResponseWriter, r *http.Request) {
	s.libraryPage(w, r, http.StatusOK, "")
}

func (s *Server) libraryPage(w http.ResponseWriter, r *http.Request, status int, problem string) {
	kept, err := s.Backend.Records(r.Context(), "notes")
	notes := make([]Note, len(kept))
	for i, n := range kept {
		notes[i] = Note{ID: n.ID, Text: n.Text}
	}
	if err != nil {
		status, problem = http.StatusInternalServerError, err.Error()
	}
	if !wantsHTML(r) {
		if problem != "" {
			writeJSON(w, status, map[string]string{"error": problem})
			return
		}
		writeJSON(w, status, map[string]any{"notes": notes})
		return
	}
	s.render(w, status, "library", struct {
		head
		Notes []Note
	}{s.head(r, "Library", problem), notes})
}

func (s *Server) addNote(w http.ResponseWriter, r *http.Request) {
	in, err := input(r)
	if err != nil {
		s.fail(w, r, http.StatusBadRequest, err, s.libraryPage)
		return
	}
	id, err := s.Backend.AddRecord(r.Context(), "notes", in["text"])
	if err != nil {
		s.fail(w, r, http.StatusBadRequest, err, s.libraryPage)
		return
	}
	done(w, r, "/library", map[string]int64{"id": id})
}

func (s *Server) deleteNote(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err == nil {
		err = s.Backend.DeleteRecord(r.Context(), "notes", id)
	}
	if err != nil {
		s.fail(w, r, http.StatusNotFound, errors.New("no such note"), s.libraryPage)
		return
	}
	done(w, r, "/library", map[string]bool{"deleted": true})
}
