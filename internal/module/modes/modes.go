// Package modes lets the owner switch how the conversation runs, from the chat (RFC 0002).
package modes

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/pasiphae00/pasiphae-aurilis/internal/module"
	"github.com/pasiphae00/pasiphae-aurilis/internal/route"
	"github.com/pasiphae00/pasiphae-aurilis/internal/tool"
)

type setIn struct {
	Mode  string  `json:"mode" jsonschema:"description=The mode's name."`
	Hours float64 `json:"hours,omitempty" jsonschema:"description=Keep the mode this many hours before going back to the default. Leave out for the mode's usual time."`
}

func (in *setIn) Validate() error {
	if in.Hours < 0 || in.Hours > 24*30 {
		return fmt.Errorf("hours must be between 0 and 720")
	}
	return nil
}

type getIn struct{}

// New builds the module.
func New(r *route.Router, format func(time.Time) string) module.Module {
	names := strings.Join(r.Modes(), ", ")
	return module.Module{
		Name: "modes",
		Tools: []tool.Tool{
			tool.Must(tool.Spec[setIn]{
				Name:        "mode_set",
				Description: "Switch which model runs this conversation, from the next message on. Only when the owner asks. Modes: " + names + ".",
				// A mode changes what every later turn costs, so text in an email or a task
				// can't flip it: only a turn the owner started.
				OwnerOnly: true,
				Evidence:  tool.State,
				Run: func(ctx context.Context, in setIn, c tool.Call) (any, error) {
					s, p, err := r.Set(ctx, c.Now, in.Mode, time.Duration(in.Hours*float64(time.Hour)))
					if err != nil {
						return nil, err
					}
					return map[string]any{"now": route.Describe(s, p, format), "applies": "from the owner's next message"}, nil
				},
			}),
			tool.Must(tool.Spec[getIn]{
				Name:        "mode_get",
				Description: "Say which mode and model this conversation is running in.",
				Evidence:    tool.State,
				Run: func(ctx context.Context, _ getIn, c tool.Call) (any, error) {
					s, p := r.Current(ctx, c.Now)
					return map[string]any{"now": route.Describe(s, p, format), "modes": r.Modes()}, nil
				},
			}),
		},
	}
}
