// Package module is how a feature plugs into the daemon (RFC 0005).
//
// A module owns its tables, its tools and its periodic jobs, and nothing outside its own
// package reaches into them. The daemon builds each module that is switched on and hands
// its parts to the agent and the scheduler; a module that is off contributes nothing, so
// the model is never offered a tool that can't work.
package module

import (
	"context"

	"github.com/pasiphae00/aurilis/internal/sched"
	"github.com/pasiphae00/aurilis/internal/tool"
)

// Module is one feature's contribution to the daemon.
type Module struct {
	Name  string
	Tools []tool.Tool
	Jobs  []sched.Job
	// Opening, if set, gives a paragraph of standing context for a fresh conversation.
	Opening func(context.Context) string
}
