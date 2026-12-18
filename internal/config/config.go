// Package config reads the daemon's configuration: one TOML file, checked strictly.
//
// Secrets never go in the config. The model provider's credentials come from the
// environment (ANTHROPIC_API_KEY, or a profile from `ant auth login`); key files live under
// secrets/ in the home directory.
package config

import (
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/BurntSushi/toml"

	"github.com/pasiphae00/aurilis-core/internal/secret"
)

// Duration is a time.Duration written as text: "30s", "24h".
type Duration time.Duration

// UnmarshalText implements encoding.TextUnmarshaler.
func (d *Duration) UnmarshalText(b []byte) error {
	v, err := time.ParseDuration(string(b))
	if err != nil {
		return err
	}
	*d = Duration(v)
	return nil
}

// D is d as a time.Duration.
func (d Duration) D() time.Duration { return time.Duration(d) }

// Config is the whole file.
type Config struct {
	Assistant Assistant       `toml:"assistant"`
	Modes     map[string]Mode `toml:"modes"`
	Tiers     Tiers           `toml:"tiers"`
	Alerts    Alerts          `toml:"alerts"`
	Guard     Guard           `toml:"guard"`
	Session   Session         `toml:"session"`
	Web       Web             `toml:"web"`
	Control   Control         `toml:"control"`
	HTTP      HTTP            `toml:"http"`
	// Extensions are programs that give the assistant more tools (RFC 0011), by name.
	Extensions map[string]Extension `toml:"extensions"`

	// Home is the directory the daemon keeps its state in. Not in the file: it comes from
	// AURILIS_HOME.
	Home string `toml:"-"`
}

// Assistant is who the assistant is and who it works for.
type Assistant struct {
	Name        string `toml:"name"`
	Timezone    string `toml:"timezone"`     // IANA name; the owner's
	DefaultMode string `toml:"default_mode"` // a key of [modes]
}

// Mode is one way to run the conversation (RFC 0002).
type Mode struct {
	Model     string   `toml:"model"`
	Effort    string   `toml:"effort"`
	Speed     string   `toml:"speed"`     // "standard" or "fast"
	Advisor   string   `toml:"advisor"`   // a stronger model consulted mid-turn; "" for none
	Fallbacks bool     `toml:"fallbacks"` // re-serve a declined request on another model
	Lapse     Duration `toml:"lapse"`     // back to the default mode after this long
	Disabled  bool     `toml:"disabled"`  // takes a built-in mode away
}

// Alerts is when the daemon says things to the owner unprompted (RFC 0016).
type Alerts struct {
	// Quiet is the hours an ordinary message waits out, as "22:00-07:00" in the owner's
	// timezone. Empty: there are none.
	Quiet string `toml:"quiet"`
	// An urgent message is said again every Repeat until acknowledged, Repeats times in all.
	Repeat  Duration `toml:"repeat"`
	Repeats int      `toml:"repeats"`
}

var quietRe = regexp.MustCompile(`^([01]\d|2[0-3]):([0-5]\d)-([01]\d|2[0-3]):([0-5]\d)$`)

// QuietHours is Quiet as minutes after midnight. Both are zero when there are none.
func (a Alerts) QuietHours() (from, to int, err error) {
	if a.Quiet == "" {
		return 0, 0, nil
	}
	m := quietRe.FindStringSubmatch(a.Quiet)
	if m == nil {
		return 0, 0, fmt.Errorf(`config: [alerts] quiet must be two times of day, like "22:00-07:00"`)
	}
	n := func(s string) int { v, _ := strconv.Atoi(s); return v }
	from, to = n(m[1])*60+n(m[2]), n(m[3])*60+n(m[4])
	if from == to {
		return 0, 0, fmt.Errorf("config: [alerts] quiet starts and ends at the same time")
	}
	return from, to, nil
}

// Tiers maps the three sizes of model that code asks for to models (RFC 0013). Work
// outside the conversation names a tier, never a model. A tier left empty is the default
// mode's model.
type Tiers struct {
	Small    string `toml:"small"`
	Standard string `toml:"standard"`
	Large    string `toml:"large"`
}

// Tier is the model for a tier: "small", "standard" or "large".
func (c Config) Tier(name string) string {
	m := map[string]string{"small": c.Tiers.Small, "standard": c.Tiers.Standard, "large": c.Tiers.Large}[name]
	if m == "" {
		m = c.Modes[c.Assistant.DefaultMode].Model
	}
	return m
}

// Guard configures the checks (RFC 0003).
type Guard struct {
	Policy Check `toml:"policy"`
	Facts  Check `toml:"facts"`
}

// Check is one guard's model call.
type Check struct {
	Enabled bool     `toml:"enabled"`
	Model   string   `toml:"model"`
	Effort  string   `toml:"effort"`
	Timeout Duration `toml:"timeout"`
	// Jurisdiction is the law the policy check assumes ("New York, United States").
	// Policy only.
	Jurisdiction string `toml:"jurisdiction"`
}

// Session is when a conversation rolls over.
type Session struct {
	Idle           Duration `toml:"idle"`
	MaxMessages    int      `toml:"max_messages"`
	RolloverTokens int64    `toml:"rollover_tokens"`
}

// Web is the model's hosted web tools.
type Web struct {
	Search  bool `toml:"search"`
	Fetch   bool `toml:"fetch"`
	MaxUses int  `toml:"max_uses"` // per model call
}

// Extension is one program that offers tools over the Model Context Protocol (RFC 0011).
type Extension struct {
	// Command is the program and its arguments. The program is an absolute path.
	Command []string `toml:"command"`
	// PassEnv names variables of the daemon's environment to hand to the program. It gets
	// no others, and never the model provider's credentials.
	PassEnv []string `toml:"pass_env"`
	// Secrets names the saved credentials (RFC 0012) the program is given. It gets no others.
	Secrets []string `toml:"secrets"`
	Timeout Duration `toml:"timeout"` // for one call; 60s if not set
	// Poll names the extension's tool that reports what is new (RFC 0015). The daemon calls
	// it every PollEvery; it is not offered to the model. Empty: nothing is polled.
	Poll      string   `toml:"poll"`
	PollEvery Duration `toml:"poll_every"` // 2m if not set; at least 30s
	// Tools is the owner's word on a tool, by the extension's own name for it. A tool not
	// listed is treated as strictly as a tool can be.
	Tools map[string]ExtensionTool `toml:"tools"`
}

// ExtensionTool relaxes how one tool of an extension is treated. Each setting left out
// keeps its strict default.
type ExtensionTool struct {
	Acts      *bool  `toml:"acts"`       // reaches the outside world; default true
	Private   *bool  `toml:"private"`    // its output may hold your private data; default true
	OwnerOnly bool   `toml:"owner_only"` // usable only when you ask directly; default false
	Approval  string `toml:"approval"`   // "always" (default), "when_private" or "never"
	// Standing lets a standing instruction (RFC 0015) call this tool unattended, once the
	// owner has approved the instruction. Its value is the field of the tool's input that
	// names the item being acted on. Empty (default): no instruction may call the tool.
	Standing string `toml:"standing"`
}

// DoesAct reports whether the tool is treated as acting on the world.
func (t ExtensionTool) DoesAct() bool { return t.Acts == nil || *t.Acts }

// IsPrivate reports whether the tool's output is treated as private.
func (t ExtensionTool) IsPrivate() bool { return t.Private == nil || *t.Private }

// Control is the local socket the CLI talks to (RFC 0007).
type Control struct {
	Socket string `toml:"socket"` // default: control.sock in the home directory
	// AllowUIDs are the users, besides the daemon's own, who may connect. Everyone listed
	// can act as the owner.
	AllowUIDs []uint32 `toml:"allow_uids"`
	// ShowCodes sends approval codes over the socket. Turn it off once another owner
	// channel (a phone) carries them, to make approving need that second device.
	ShowCodes bool `toml:"show_codes"`
}

// Default is the configuration with nothing in the file.
func Default() Config {
	return Config{
		Assistant: Assistant{Name: "Aurilis", Timezone: "UTC", DefaultMode: "standard"},
		Modes: map[string]Mode{
			"standard": {Model: "claude-opus-5-5", Effort: "medium", Fallbacks: true},
			// The two the owner reaches for by name. Both cost more than standard, so
			// both lapse back to it.
			"smart": {Model: "claude-fable-5-2", Effort: "high", Fallbacks: true, Lapse: Duration(4 * time.Hour)},
			"fast":  {Model: "claude-opus-5-5", Effort: "medium", Speed: "fast", Fallbacks: true, Lapse: Duration(time.Hour)},
		},
		Tiers:  Tiers{Small: "claude-haiku-5-5"},
		Alerts: Alerts{Repeat: Duration(10 * time.Minute), Repeats: 6},
		Guard: Guard{
			Policy: Check{Enabled: true, Model: "claude-haiku-5-5", Timeout: Duration(15 * time.Second)},
			Facts:  Check{Enabled: true, Model: "claude-haiku-5-5", Timeout: Duration(8 * time.Second)},
		},
		Session: Session{Idle: Duration(8 * time.Hour), MaxMessages: 400, RolloverTokens: 400_000},
		Web:     Web{Search: true, Fetch: true, MaxUses: 12},
		Control: Control{ShowCodes: true},
		HTTP:    HTTP{TailscaleSocket: "/run/tailscale/tailscaled.sock"},
	}
}

// Home is the state directory: $AURILIS_HOME, else ~/.aurilis.
func Home(env func(string) string) (string, error) {
	if h := env("AURILIS_HOME"); h != "" {
		return filepath.Abs(h)
	}
	h, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("config: no home directory; set AURILIS_HOME: %w", err)
	}
	return filepath.Join(h, ".aurilis"), nil
}

// Load reads the configuration: $AURILIS_CONFIG, else config.toml in the home directory.
// A missing file is the defaults. An unknown key is an error, so a typo can't silently
// leave a setting at its default.
// HTTP is the web surface (RFC 0008): /chat, /ops and /library. Off unless Listen is set.
// Devices sign in with one-time links (RFC 0009); nothing here is a password.
type HTTP struct {
	// Listen is where to serve: "127.0.0.1:8788", or "unix:/run/aurilis/http.sock" for a
	// reverse proxy on this machine to forward to.
	Listen string `toml:"listen"`
	// URL is how the owner reaches the surface: "https://aurilis.example.com". Sign-in
	// links are built from it.
	URL string `toml:"url"`
	// Hosts are the names a request may address the daemon by. Empty: the host in URL.
	Hosts []string `toml:"hosts"`
	// ProxyUID is the user the reverse proxy runs as, required for a unix: listener.
	// Only its connections are served.
	ProxyUID *uint32 `toml:"proxy_uid"`
	// AllowLogins, if set, also requires callers to be one of these Tailscale logins: a
	// second lock for a server on a tailnet. TailscaleSocket is tailscaled's local API.
	AllowLogins     []string `toml:"allow_logins"`
	TailscaleSocket string   `toml:"tailscale_socket"`
}

func Load(env func(string) string) (Config, error) {
	cfg := Default()
	home, err := Home(env)
	if err != nil {
		return cfg, err
	}
	cfg.Home = home
	path := env("AURILIS_CONFIG")
	if path == "" {
		path = filepath.Join(home, "config.toml")
	}
	// A file's [modes] are added to the built-in ones. One with a built-in's name takes
	// its place whole, settings it doesn't give included.
	var probe struct {
		Modes map[string]toml.Primitive `toml:"modes"`
	}
	if _, err := toml.DecodeFile(path, &probe); err == nil {
		for name := range probe.Modes {
			delete(cfg.Modes, name)
		}
	}
	md, err := toml.DecodeFile(path, &cfg)
	switch {
	case os.IsNotExist(err):
	case err != nil:
		return cfg, fmt.Errorf("config: %s: %w", path, err)
	default:
		if extra := md.Undecoded(); len(extra) > 0 {
			keys := make([]string, len(extra))
			for i, k := range extra {
				keys[i] = k.String()
			}
			sort.Strings(keys)
			return cfg, fmt.Errorf("config: %s: unknown setting%s: %s", path, plural(len(keys)), strings.Join(keys, ", "))
		}
	}
	for name, m := range cfg.Modes {
		if m.Disabled {
			delete(cfg.Modes, name)
		}
	}
	if cfg.Control.Socket == "" {
		cfg.Control.Socket = filepath.Join(home, "control.sock")
	}
	if err := cfg.Validate(); err != nil {
		return cfg, err
	}
	if h := &cfg.HTTP; h.Listen != "" && len(h.Hosts) == 0 {
		u, _ := url.Parse(h.URL)
		h.Hosts = []string{u.Host}
	}
	return cfg, nil
}

var efforts = map[string]bool{"": true, "low": true, "medium": true, "high": true, "xhigh": true, "max": true}

// Validate reports the first thing wrong with the configuration.
func (c Config) Validate() error {
	if c.Assistant.Name == "" || strings.ContainsAny(c.Assistant.Name, "\r\n<>") {
		return fmt.Errorf("config: [assistant] name must be one line of plain text")
	}
	if _, err := time.LoadLocation(c.Assistant.Timezone); err != nil {
		return fmt.Errorf("config: [assistant] timezone %q: %w", c.Assistant.Timezone, err)
	}
	if _, _, err := c.Alerts.QuietHours(); err != nil {
		return err
	}
	if c.Alerts.Repeat.D() < time.Minute || c.Alerts.Repeats < 1 || c.Alerts.Repeats > 50 {
		return fmt.Errorf("config: [alerts] repeat must be at least 1m, and repeats between 1 and 50")
	}
	def, ok := c.Modes[c.Assistant.DefaultMode]
	if !ok {
		return fmt.Errorf("config: [assistant] default_mode %q has no [modes.%s]", c.Assistant.DefaultMode, c.Assistant.DefaultMode)
	}
	if def.Lapse != 0 {
		return fmt.Errorf("config: [modes.%s] is the default, so it can't have a lapse", c.Assistant.DefaultMode)
	}
	for name, m := range c.Modes {
		switch {
		case m.Model == "":
			return fmt.Errorf("config: [modes.%s] needs a model", name)
		case !efforts[m.Effort]:
			return fmt.Errorf("config: [modes.%s] effort %q isn't one of low, medium, high, xhigh, max", name, m.Effort)
		case m.Speed != "" && m.Speed != "standard" && m.Speed != "fast":
			return fmt.Errorf(`config: [modes.%s] speed must be "standard" or "fast"`, name)
		case m.Lapse < 0:
			return fmt.Errorf("config: [modes.%s] lapse can't be negative", name)
		}
	}
	for name, g := range map[string]Check{"policy": c.Guard.Policy, "facts": c.Guard.Facts} {
		if !g.Enabled {
			continue
		}
		if g.Model == "" || g.Timeout <= 0 || !efforts[g.Effort] {
			return fmt.Errorf("config: [guard.%s] needs a model, a timeout and a valid effort", name)
		}
	}
	for name, e := range c.Extensions {
		if err := e.validate(name); err != nil {
			return err
		}
	}
	if c.Session.Idle <= 0 || c.Session.MaxMessages < 2 {
		return fmt.Errorf("config: [session] idle and max_messages must be positive")
	}
	if h := c.HTTP; h.Listen != "" {
		if path, ok := strings.CutPrefix(h.Listen, "unix:"); ok {
			if !filepath.IsAbs(path) || h.ProxyUID == nil {
				return fmt.Errorf("config: [http] a unix: listener needs an absolute path and proxy_uid")
			}
		} else if _, _, err := net.SplitHostPort(h.Listen); err != nil {
			return fmt.Errorf("config: [http] listen must be address:port or unix:/path: %v", err)
		}
		u, err := url.Parse(h.URL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || strings.Trim(u.Path, "/") != "" {
			return fmt.Errorf(`config: [http] url must be how you reach it, like "https://aurilis.example.com"`)
		}
		if len(h.AllowLogins) > 0 && h.TailscaleSocket == "" {
			return fmt.Errorf("config: [http] allow_logins needs tailscale_socket")
		}
	}
	return nil
}

var (
	extensionName = regexp.MustCompile(`^[a-z][a-z0-9]{0,19}$`)
	envName       = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	toolName      = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,62}$`)
)

func (e Extension) validate(name string) error {
	at := fmt.Sprintf("config: [extensions.%s]", name)
	switch {
	case !extensionName.MatchString(name):
		return fmt.Errorf("%s the name must be a lower-case word of at most 20 letters and digits", at)
	case len(e.Command) == 0 || !filepath.IsAbs(e.Command[0]):
		return fmt.Errorf(`%s command must start with the program's absolute path, like ["/usr/local/bin/thing"]`, at)
	case e.Timeout < 0:
		return fmt.Errorf("%s timeout can't be negative", at)
	}
	for _, v := range e.PassEnv {
		if !envName.MatchString(v) {
			return fmt.Errorf("%s pass_env holds names of variables, and %q isn't one", at, v)
		}
		// The key that pays for the model is the daemon's alone.
		if strings.HasPrefix(strings.ToUpper(v), "ANTHROPIC_") {
			return fmt.Errorf("%s pass_env can't hand over %s: the model provider's credentials stay with the daemon", at, v)
		}
	}
	for _, v := range e.Secrets {
		if !secret.ValidName(v) {
			return fmt.Errorf("%s secrets holds names of saved credentials, and %q isn't one", at, v)
		}
	}
	switch {
	case e.Poll != "" && !toolName.MatchString(e.Poll):
		return fmt.Errorf("%s poll is the name of one of the extension's tools", at)
	case e.PollEvery != 0 && e.PollEvery.D() < 30*time.Second:
		return fmt.Errorf("%s poll_every must be at least 30s", at)
	case e.PollEvery != 0 && e.Poll == "":
		return fmt.Errorf("%s poll_every needs poll: the tool to ask", at)
	}
	for tool, t := range e.Tools {
		if t.Standing != "" {
			if !toolName.MatchString(t.Standing) {
				return fmt.Errorf("%s tool %q: standing is the name of the input field that takes the item, like \"ids\"", at, tool)
			}
			if e.Poll == "" {
				return fmt.Errorf("%s tool %q: standing needs poll on the extension, or nothing ever arrives for an instruction to act on", at, tool)
			}
		}
		switch t.Approval {
		case "", "always", "when_private":
		case "never":
			// The same rule built-in tools are held to (RFC 0005).
			if t.DoesAct() {
				return fmt.Errorf(`%s tool %q: approval = "never" needs acts = false; a tool that acts always asks`, at, tool)
			}
		default:
			return fmt.Errorf(`%s tool %q: approval must be "always", "when_private" or "never"`, at, tool)
		}
	}
	return nil
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}
