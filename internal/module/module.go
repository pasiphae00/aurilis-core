// Package module is how a feature plugs into the daemon (RFC 0005).
//
// A module owns its tables, its tools and its periodic jobs, and nothing outside its own
// package reaches into them. The daemon builds each module that is switched on and hands
// its parts to the agent and the scheduler; a module that is off contributes nothing, so
// the model is never offered a tool that can't work.
package module

import (
	"context"

	"github.com/pasiphae00/aurilis-core/internal/sched"
	"github.com/pasiphae00/aurilis-core/internal/tool"
)

// Module is one feature's contribution to the daemon.
type Module struct {
	Name  string
	Tools []tool.Tool
	Jobs  []sched.Job
	// Opening, if set, gives a paragraph of standing context for a fresh conversation.
	Opening func(context.Context) string
	// Records are what the module keeps that the owner may look at from any surface.
	Records []Records
}

// Record is one thing a module keeps, as a surface shows it.
type Record struct {
	ID     int64  `json:"id"`
	Text   string `json:"text"`
	Detail string `json:"detail,omitempty"` // a line beside the text: when a reminder is due
	// Actions are what the owner can do to this one from a surface, beyond deleting it:
	// "pause", "resume". Lower-case words, with _ for a space.
	Actions []string `json:"actions,omitempty"`
}

// Records is one kind of thing a module keeps ("notes", "reminders"), offered to every
// surface through the client API (RFC 0007). A surface needs to know nothing about the
// module to list it. The owner uses these directly, so nothing here asks for approval.
type Records struct {
	Name string // a lower-case word, unique across modules
	// About is a sentence a surface shows above the list, saying what these are.
	About string
	List  func(ctx context.Context) ([]Record, error)
	// Add and Delete are nil when the owner can't do that to this kind from a surface.
	Add    func(ctx context.Context, text string) (int64, error)
	Delete func(ctx context.Context, id int64) error
	// Act does one of a record's Actions to it. Nil when the kind has none.
	Act func(ctx context.Context, id int64, action string) error
}
