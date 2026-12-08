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
	"strconv"
	"strings"
	"time"

	"github.com/pasiphae00/aurilis/internal/control"
)

// Line is one thing said in the conversation, as the owner saw it.
type Line struct {
	At   time.Time `json:"at"`
	Who  string    `json:"who"` // "owner", "assistant" or "daemon"
	Text string    `json:"text"`
}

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

// Backend is the daemon, seen from the web.
type Backend interface {
	Name() string
	FormatTime(time.Time) string
	Say(ctx context.Context, text string) (string, error)
	Transcript(ctx context.Context, max int) ([]Line, error)
	Answer(ctx context.Context, approve bool, code, pick string) (string, error)
	Mode(ctx context.Context, mode string, hours float64) (string, error)
	Modes() []string
	Status(ctx context.Context) (control.Status, error)
	Approvals(ctx context.Context) ([]control.Approval, error)
	Checks(ctx context.Context) (control.Checks, error)
	Reminders(ctx context.Context) ([]Reminder, error)
	Notes(ctx context.Context) ([]Note, error)
	AddNote(ctx context.Context, text string) (int64, error)
	DeleteNote(ctx context.Context, id int64) error
}

// Server serves the surface.
type Server struct {
	Backend Backend
	ID      Identifier
	Log     *slog.Logger
	// Hosts are the Host values a request may carry. Anything else is refused: a hostile
	// DNS name pointed at this address would otherwise make a browser treat the daemon as
	// that site's own origin.
	Hosts []string
	// Allow are the logins served.
	Allow []string
}

const (
	maxBody  = 256 << 10
	turnTime = 10 * time.Minute
	shown    = 100 // transcript lines on the chat page
)

type loginKey struct{}

// Handler is the whole surface, checks included.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/chat", http.StatusSeeOther) })
	mux.HandleFunc("GET /static/style.css", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
		w.Header().Set("Cache-Control", "max-age=300")
		fmt.Fprint(w, stylesheet)
	})
	mux.HandleFunc("GET /chat", s.chat)
	mux.HandleFunc("POST /chat", s.say)
	mux.HandleFunc("GET /ops", s.ops)
	mux.HandleFunc("POST /ops/approve", s.answer(true))
	mux.HandleFunc("POST /ops/deny", s.answer(false))
	mux.HandleFunc("POST /ops/mode", s.mode)
	mux.HandleFunc("GET /library", s.library)
	mux.HandleFunc("POST /library/notes", s.addNote)
	mux.HandleFunc("POST /library/notes/{id}/delete", s.deleteNote)
	mux.HandleFunc("DELETE /library/notes/{id}", s.deleteNote)

	// A page on another site can make the owner's browser send a request here, with the
	// owner's network identity. Browsers say where a request came from; refuse the ones
	// that didn't come from these pages.
	guarded := http.NewCrossOriginProtection().Handler(mux)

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
		if !hosts[strings.ToLower(r.Host)] {
			http.Error(w, "this server isn't known by that name", http.StatusMisdirectedRequest)
			return
		}
		addr, _, err := net.SplitHostPort(r.RemoteAddr)
		if err != nil {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		login, err := s.ID.Login(r.Context(), addr)
		if err != nil || !allow[strings.ToLower(login)] {
			// The login is not logged: it is a person's address, and the log may travel.
			s.Log.Warn("web: refused a request", "addr", addr, "identified", err == nil, "error", err)
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxBody)
		guarded.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), loginKey{}, login)))
	})
}

// Serve listens on addr until ctx ends.
func (s *Server) Serve(ctx context.Context, addr string) error {
	l, err := net.Listen("tcp", addr)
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
	Title, Name, Login, Error string
}

func (s *Server) head(r *http.Request, title, problem string) head {
	login, _ := r.Context().Value(loginKey{}).(string)
	return head{Title: title, Name: s.Backend.Name(), Login: login, Error: problem}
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
	lines, err := s.Backend.Transcript(r.Context(), shown)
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
			who = s.Backend.Name()
		}
		rows[i] = row{who, s.Backend.FormatTime(l.At), l.Text}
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
	reminders, err4 := s.Backend.Reminders(ctx)
	if err := errors.Join(err, err2, err3, err4); err != nil {
		status, problem = http.StatusInternalServerError, err.Error()
	}
	if !wantsHTML(r) {
		if problem != "" {
			writeJSON(w, status, map[string]string{"error": problem})
			return
		}
		writeJSON(w, status, map[string]any{
			"status": st, "approvals": approvals, "checks": checks, "reminders": reminders, "modes": s.Backend.Modes(),
		})
		return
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
	}{s.head(r, "Ops", problem), st, s.Backend.FormatTime(st.Started), batches, s.Backend.Modes(), reminders, checks})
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
	notes, err := s.Backend.Notes(r.Context())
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
	id, err := s.Backend.AddNote(r.Context(), in["text"])
	if err != nil {
		s.fail(w, r, http.StatusBadRequest, err, s.libraryPage)
		return
	}
	done(w, r, "/library", map[string]int64{"id": id})
}

func (s *Server) deleteNote(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err == nil {
		err = s.Backend.DeleteNote(r.Context(), id)
	}
	if err != nil {
		s.fail(w, r, http.StatusNotFound, errors.New("no such note"), s.libraryPage)
		return
	}
	done(w, r, "/library", map[string]bool{"deleted": true})
}
