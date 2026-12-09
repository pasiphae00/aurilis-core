// Package route decides which model runs a call (RFC 0002).
//
// There are two kinds of choice. A mode is how the owner's own conversation runs; the owner
// switches it from the chat, and a costly mode lapses back to the default so a forgotten
// switch can't quietly multiply the bill. A role is a fixed job with its own model (a guard,
// a classifier), set in config and never switched from the chat.
package route

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/pasiphae00/pasiphae-aurilis/internal/llm"
	"github.com/pasiphae00/pasiphae-aurilis/internal/store"
)

// Profile is one way to run the conversation.
type Profile struct {
	Name      string
	Model     string
	Effort    string
	Speed     llm.Speed
	Advisor   string        // consulted mid-turn on hard things; "" for none
	Fallbacks bool          // let the provider re-serve a declined request on another model
	Lapse     time.Duration // back to the default after this long; 0 means until changed
}

// State is the mode in force.
type State struct {
	Mode  string    `json:"mode"`
	SetAt time.Time `json:"set_at"`
	Until time.Time `json:"until,omitzero"` // zero means until changed
}

// Router holds the profiles and the current mode.
type Router struct {
	db       *store.DB
	profiles map[string]Profile
	fallback string // the default mode's name

	mu        sync.Mutex
	fastUntil time.Time // fast output is rate limited until then
}

const key = "route.mode"

// fastBackoff is how long to stay at standard speed after fast capacity is rate limited.
const fastBackoff = 10 * time.Minute

// New returns a Router. def names the default profile, which must exist and must not lapse.
func New(db *store.DB, profiles []Profile, def string) (*Router, error) {
	r := &Router{db: db, profiles: map[string]Profile{}, fallback: def}
	for _, p := range profiles {
		if p.Name == "" || p.Model == "" {
			return nil, fmt.Errorf("route: a mode needs a name and a model")
		}
		if p.Speed == "" {
			p.Speed = llm.Standard
		}
		r.profiles[p.Name] = p
	}
	d, ok := r.profiles[def]
	if !ok {
		return nil, fmt.Errorf("route: default mode %q isn't defined", def)
	}
	if d.Lapse != 0 {
		return nil, fmt.Errorf("route: the default mode %q can't lapse", def)
	}
	return r, nil
}

// Modes lists the mode names, the default first.
func (r *Router) Modes() []string {
	out := []string{r.fallback}
	var rest []string
	for n := range r.profiles {
		if n != r.fallback {
			rest = append(rest, n)
		}
	}
	sort.Strings(rest)
	return append(out, rest...)
}

// Current is the mode in force now and its profile. A lapsed, unknown or unreadable stored
// mode reads as the default.
func (r *Router) Current(ctx context.Context, now time.Time) (State, Profile) {
	def := State{Mode: r.fallback}
	raw, ok, err := r.db.Get(ctx, key)
	if err != nil || !ok {
		return def, r.profiles[r.fallback]
	}
	var s State
	if json.Unmarshal([]byte(raw), &s) != nil {
		return def, r.profiles[r.fallback]
	}
	p, known := r.profiles[s.Mode]
	if !known || (!s.Until.IsZero() && !now.Before(s.Until)) {
		return def, r.profiles[r.fallback]
	}
	return s, p
}

// Set switches the mode. A zero keep uses the profile's own lapse.
func (r *Router) Set(ctx context.Context, now time.Time, mode string, keep time.Duration) (State, Profile, error) {
	p, ok := r.profiles[mode]
	if !ok {
		return State{}, Profile{}, fmt.Errorf("no mode %q (modes: %s)", mode, strings.Join(r.Modes(), ", "))
	}
	s := State{Mode: mode, SetAt: now}
	if mode != r.fallback {
		if keep == 0 {
			keep = p.Lapse
		}
		if keep > 0 {
			s.Until = now.Add(keep)
		}
	}
	b, _ := json.Marshal(s)
	if err := r.db.Set(ctx, key, string(b), now); err != nil {
		return State{}, Profile{}, err
	}
	return s, p, nil
}

// For is the profile a turn runs with: the owner's chosen mode for their own conversation,
// always the default for work nobody is waiting on. Fast output applies only where the
// owner is waiting, and not while it is rate limited.
func (r *Router) For(ctx context.Context, now time.Time, ownerWaiting bool) Profile {
	if !ownerWaiting {
		p := r.profiles[r.fallback]
		p.Speed = llm.Standard
		return p
	}
	_, p := r.Current(ctx, now)
	r.mu.Lock()
	defer r.mu.Unlock()
	if p.Speed == llm.Fast && now.Before(r.fastUntil) {
		p.Speed = llm.Standard
	}
	return p
}

// FastLimited records that fast output was rate limited, so turns run at standard speed
// for a while instead of failing.
func (r *Router) FastLimited(now time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.fastUntil = now.Add(fastBackoff)
}

// Describe is the mode in plain words: "smart (claude-opus-5-5) until 2026-11-30 17:30 UTC".
func Describe(s State, p Profile, format func(time.Time) string) string {
	var extra []string
	if p.Advisor != "" {
		extra = append(extra, "consulting "+p.Advisor+" on hard things")
	}
	if p.Speed == llm.Fast {
		extra = append(extra, "fast output")
	}
	what := fmt.Sprintf("%s (%s)", p.Name, strings.Join(append([]string{p.Model}, extra...), ", "))
	if s.Until.IsZero() {
		return what
	}
	return what + " until " + format(s.Until)
}
