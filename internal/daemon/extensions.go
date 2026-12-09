package daemon

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"

	"github.com/pasiphae00/aurilis/internal/config"
	"github.com/pasiphae00/aurilis/internal/extension"
	"github.com/pasiphae00/aurilis/internal/tool"
)

// startExtensions runs the configured extensions (RFC 0011) and returns their tools. One
// that can't start is logged and shown in the status report; the daemon starts without it.
// The tool list has to be known before the agent is built, which is why these processes,
// unlike everything else, are started here and not in Run.
func (d *Daemon) startExtensions(ctx context.Context, builtin []tool.Tool) ([]tool.Tool, error) {
	taken := map[string]bool{}
	for _, t := range builtin {
		taken[t.Name] = true
	}
	names := make([]string, 0, len(d.cfg.Extensions))
	for name := range d.cfg.Extensions {
		names = append(names, name)
	}
	sort.Strings(names)
	var out []tool.Tool
	for _, name := range names {
		e := d.cfg.Extensions[name]
		// Each extension has a directory of its own to keep things in, and it is its home.
		dir := filepath.Join(d.cfg.Home, "extensions", name)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, fmt.Errorf("daemon: %w", err)
		}
		h, tools, err := extension.Start(ctx, extension.Config{
			Name: name, Command: e.Command, Dir: dir, Timeout: e.Timeout.D(),
			Env:   extensionEnv(name, dir, e.PassEnv),
			Tools: extensionTrust(e.Tools),
			Taken: func(n string) bool { return taken[n] },
		}, d.log)
		d.exts = append(d.exts, h)
		if err != nil {
			d.log.Error("daemon: an extension didn't start; carrying on without it", "extension", name, "error", err)
			continue
		}
		for _, t := range tools {
			taken[t.Name] = true
		}
		out = append(out, tools...)
	}
	return out, nil
}

func (d *Daemon) stopExtensions() {
	for _, e := range d.exts {
		e.Close()
	}
}

// extensionEnv is the whole environment an extension runs in: where to find programs, a
// home of its own, and the variables the owner named. Nothing else of the daemon's.
func extensionEnv(name, dir string, pass []string) []string {
	env := []string{"HOME=" + dir, "AURILIS_EXTENSION=" + name}
	for _, k := range append([]string{"PATH", "LANG", "TZ"}, pass...) {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	return env
}

func extensionTrust(tools map[string]config.ExtensionTool) map[string]extension.Trust {
	out := map[string]extension.Trust{}
	for name, t := range tools {
		tr := extension.Trust{Acts: t.DoesAct(), Private: t.IsPrivate(), OwnerOnly: t.OwnerOnly, Approval: tool.Always}
		switch t.Approval {
		case "never":
			tr.Approval = tool.Never
		case "when_private":
			tr.Approval = tool.WhenPrivate
		}
		out[name] = tr
	}
	return out
}
