package daemon

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/pasiphae00/aurilis-core/internal/config"
	"github.com/pasiphae00/aurilis-core/internal/control"
	"github.com/pasiphae00/aurilis-core/internal/extension"
	"github.com/pasiphae00/aurilis-core/internal/module/standing"
	"github.com/pasiphae00/aurilis-core/internal/tool"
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
		if err := d.secrets.Share(filepath.Join(dir, "secrets"), e.Secrets); err != nil {
			return nil, err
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
			// The tool that reports what is new is the daemon's to call, on a timer
			// (RFC 0015). The model is never offered it.
			if e.Poll != "" && t.Name == name+"_"+e.Poll {
				every := e.PollEvery.D()
				if every == 0 {
					every = 2 * time.Minute
				}
				d.polls = append(d.polls, poll{source: name, every: every, tool: t})
				continue
			}
			out = append(out, t)
		}
		if e.Poll != "" && (len(d.polls) == 0 || d.polls[len(d.polls)-1].source != name) {
			d.log.Error("daemon: the extension has no tool with the name its `poll` setting gives; nothing is polled", "extension", name, "poll", e.Poll)
		}
	}
	return out, nil
}

// poll is one extension's tool for reporting what is new, and how often to ask.
type poll struct {
	source string
	every  time.Duration
	tool   tool.Tool
}

// standingAllowed is the tools the configuration lets a standing instruction call, by the
// extension that reports the items. Only an extension that is polled has any.
func (d *Daemon) standingAllowed() map[string][]standing.Allowed {
	out := map[string][]standing.Allowed{}
	for name, e := range d.cfg.Extensions {
		if e.Poll == "" {
			continue
		}
		out[name] = []standing.Allowed{}
		for t, trust := range e.Tools {
			if trust.Standing != "" {
				out[name] = append(out[name], standing.Allowed{Tool: name + "_" + t, Field: trust.Standing})
			}
		}
		sort.Slice(out[name], func(i, j int) bool { return out[name][i].Tool < out[name][j].Tool })
	}
	return out
}

func (d *Daemon) stopExtensions() {
	for _, e := range d.exts {
		e.Close()
	}
}

// extensionEnv is the whole environment an extension runs in: where to find programs, a
// home of its own, and the variables the owner named. Nothing else of the daemon's.
func extensionEnv(name, dir string, pass []string) []string {
	env := []string{"HOME=" + dir, "AURILIS_EXTENSION=" + name, "AURILIS_SECRETS=" + filepath.Join(dir, "secrets")}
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

// Secrets implements control.Backend: the saved credentials, never their values.
func (d *Daemon) Secrets(context.Context) ([]control.Secret, error) {
	out := []control.Secret{}
	for _, info := range d.secrets.List() {
		out = append(out, control.Secret{Name: info.Name, Changed: info.Changed, UsedBy: d.grantedTo(info.Name)})
	}
	return out, nil
}

// grantedTo is the extensions the configuration gives a credential to.
func (d *Daemon) grantedTo(name string) []string {
	out := []string{}
	for ext, e := range d.cfg.Extensions {
		for _, s := range e.Secrets {
			if s == name {
				out = append(out, ext)
			}
		}
	}
	sort.Strings(out)
	return out
}

// SetSecret implements control.Backend. The value comes from the owner over the control
// socket and goes to a file; it is not logged, recorded or shown to the model.
func (d *Daemon) SetSecret(ctx context.Context, name, value string) (string, error) {
	if err := d.secrets.Set(name, value); err != nil {
		return "", err
	}
	_ = d.db.Audit(ctx, time.Now(), "secret.set", map[string]any{"name": name})
	used := d.grantedTo(name)
	if err := d.shareSecrets(); err != nil {
		return "", err
	}
	if len(used) == 0 {
		return fmt.Sprintf("Saved %s. No extension is given it yet: add it to `secrets` under an [extensions.NAME] in the configuration.", name), nil
	}
	return fmt.Sprintf("Saved %s. Given to: %s.", name, strings.Join(used, ", ")), nil
}

// DeleteSecret implements control.Backend.
func (d *Daemon) DeleteSecret(ctx context.Context, name string) (string, error) {
	if err := d.secrets.Delete(name); err != nil {
		return "", err
	}
	_ = d.db.Audit(ctx, time.Now(), "secret.delete", map[string]any{"name": name})
	if err := d.shareSecrets(); err != nil {
		return "", err
	}
	return fmt.Sprintf("Deleted %s.", name), nil
}

// shareSecrets brings what each extension holds in line with what is saved and granted.
func (d *Daemon) shareSecrets() error {
	for name, e := range d.cfg.Extensions {
		if err := d.secrets.Share(filepath.Join(d.cfg.Home, "extensions", name, "secrets"), e.Secrets); err != nil {
			return err
		}
	}
	return nil
}
