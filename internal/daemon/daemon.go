// Package daemon wires the parts into the running service (RFC 0001).
package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/pasiphae00/aurilis-core/internal/agent"
	"github.com/pasiphae00/aurilis-core/internal/approval"
	"github.com/pasiphae00/aurilis-core/internal/buildinfo"
	"github.com/pasiphae00/aurilis-core/internal/channel"
	"github.com/pasiphae00/aurilis-core/internal/config"
	"github.com/pasiphae00/aurilis-core/internal/control"
	"github.com/pasiphae00/aurilis-core/internal/extension"
	"github.com/pasiphae00/aurilis-core/internal/guard"
	"github.com/pasiphae00/aurilis-core/internal/llm"
	"github.com/pasiphae00/aurilis-core/internal/module"
	"github.com/pasiphae00/aurilis-core/internal/module/modes"
	"github.com/pasiphae00/aurilis-core/internal/module/notes"
	"github.com/pasiphae00/aurilis-core/internal/module/reminders"
	"github.com/pasiphae00/aurilis-core/internal/module/standing"
	"github.com/pasiphae00/aurilis-core/internal/module/tasks"
	"github.com/pasiphae00/aurilis-core/internal/route"
	"github.com/pasiphae00/aurilis-core/internal/sched"
	"github.com/pasiphae00/aurilis-core/internal/secret"
	"github.com/pasiphae00/aurilis-core/internal/session"
	"github.com/pasiphae00/aurilis-core/internal/store"
	"github.com/pasiphae00/aurilis-core/internal/textsafe"
	"github.com/pasiphae00/aurilis-core/internal/tool"
	"github.com/pasiphae00/aurilis-core/internal/usage"
	"github.com/pasiphae00/aurilis-core/internal/web"
)

// Daemon is the running service.
type Daemon struct {
	cfg     config.Config
	log     *slog.Logger
	db      *store.DB
	agent   *agent.Agent
	router  *route.Router
	hub     *channel.Hub
	sched   *sched.Scheduler
	usage   *usage.Recorder
	tools   *tool.Registry
	loc     *time.Location
	started time.Time
	web     *web.Server // nil when the web surface is off
	exts    []*extension.Host
	polls   []poll // extension tools the daemon asks for what is new (RFC 0015)
	secrets *secret.Store
	records map[string]module.Records // what modules keep, by kind
	changed changes                   // what surfaces that are watching are told
}

// New builds the daemon: it opens the database and assembles every part, but starts
// nothing. client is the model provider.
func New(ctx context.Context, cfg config.Config, client llm.Client, log *slog.Logger) (*Daemon, error) {
	// The home directory holds the conversation and, later, key files: the owner's only.
	if err := os.MkdirAll(cfg.Home, 0o700); err != nil {
		return nil, fmt.Errorf("daemon: %w", err)
	}
	if err := os.Chmod(cfg.Home, 0o700); err != nil {
		return nil, fmt.Errorf("daemon: %w", err)
	}
	loc, err := time.LoadLocation(cfg.Assistant.Timezone)
	if err != nil {
		return nil, err
	}
	path := filepath.Join(cfg.Home, "aurilis.db")
	db, err := store.Open(ctx, path)
	if err != nil {
		return nil, err
	}
	// A database made by an earlier run under a looser umask is tightened here.
	if err := os.Chmod(path, 0o600); err != nil {
		db.Close()
		return nil, fmt.Errorf("daemon: %w", err)
	}
	secrets, err := secret.Open(filepath.Join(cfg.Home, "secrets"))
	if err != nil {
		db.Close()
		return nil, err
	}
	d := &Daemon{cfg: cfg, log: log, db: db, loc: loc, started: time.Now(), usage: usage.New(db), secrets: secrets}
	ok := false
	defer func() {
		if !ok {
			d.stopExtensions()
			db.Close()
		}
	}()

	var profiles []route.Profile
	for name, m := range cfg.Modes {
		profiles = append(profiles, route.Profile{
			Name: name, Model: m.Model, Effort: m.Effort, Speed: llm.Speed(m.Speed),
			Advisor: m.Advisor, Fallbacks: m.Fallbacks, Lapse: m.Lapse.D(),
		})
	}
	if d.router, err = route.New(db, profiles, cfg.Assistant.DefaultMode); err != nil {
		return nil, err
	}
	quietFrom, quietTo, err := cfg.Alerts.QuietHours()
	if err != nil {
		return nil, err
	}
	d.hub = channel.NewHub(db, time.Now, channel.Options{
		Location: loc, QuietFrom: quietFrom, QuietTo: quietTo,
		Repeat: cfg.Alerts.Repeat.D(), Repeats: cfg.Alerts.Repeats,
	})
	if err := db.Migrate(ctx, "transcript", transcriptMigrations); err != nil {
		return nil, err
	}
	format := func(t time.Time) string { return t.In(loc).Format("2006-01-02 15:04 MST") }

	// Modules. Each owns its tables, tools and jobs (RFC 0005).
	var mods []module.Module
	n, err := notes.New(ctx, db)
	if err != nil {
		return nil, err
	}
	r, err := reminders.New(ctx, reminders.Deps{DB: db, Now: time.Now, Format: format, Deliver: func(ctx context.Context, text string) error {
		// The owner chose the moment, so it is said then, quiet hours or not.
		if err := d.alert(ctx, channel.Alert{Kind: "reminder", Level: channel.Notify, Text: text, Timed: true}); err != nil {
			return err
		}
		// The model wrote the text earlier, perhaps after reading a stranger's: it comes
		// back as data, not as the daemon's own words.
		d.agent.Note(ctx, "A reminder came due and was sent to the owner:\n"+textsafe.Wrap("reminder", text))
		d.changed.say(control.ChangeRecords)
		return nil
	}})
	if err != nil {
		return nil, err
	}
	st, engine, err := standing.New(ctx, standing.Deps{
		DB: db, Now: time.Now, Format: format, Allowed: d.standingAllowed,
		Tool: func(name string) (tool.Tool, bool) {
			if d.tools == nil {
				return tool.Tool{}, false
			}
			return d.tools.Get(name)
		},
		Tell: func(ctx context.Context, level, text string) error {
			return d.alert(ctx, channel.Alert{Kind: "notice", Level: level, Text: text})
		},
		Ask: func(ctx context.Context, system, prompt string, schema json.RawMessage) (string, error) {
			return d.ask(ctx, client, "small", "standing.question", system, prompt, schema)
		},
		Changed: func() { d.changed.say(control.ChangeRecords) },
	})
	if err != nil {
		return nil, err
	}
	tk, err := tasks.New(ctx, tasks.Deps{
		DB: db, Now: time.Now, Location: loc, Format: format,
		Run: func(ctx context.Context, instructions string) (tasks.Outcome, error) {
			res, err := d.agent.Task(ctx, instructions)
			if err != nil {
				d.log.Error("daemon: a scheduled task failed", "error", err)
				return tasks.Outcome{}, err
			}
			return tasks.Outcome{Reply: res.Reply, Notices: res.Notices, Asks: res.Asks}, nil
		},
		Report:  d.report,
		Tell:    func(ctx context.Context, text string) error { return d.announce(ctx, "notice", text) },
		Changed: func() { d.changed.say(control.ChangeRecords) },
	})
	if err != nil {
		return nil, err
	}
	mods = append(mods, n, r, st, tk, modes.New(d.router, format))

	var tools []tool.Tool
	var jobs []sched.Job
	var opening []func(context.Context) string
	d.records = map[string]module.Records{"alerts": d.alertRecords(format)}
	tools = append(tools, d.alertTool(format))
	jobs = append(jobs, d.alertsJob())
	for _, m := range mods {
		for _, r := range m.Records {
			if _, dup := d.records[r.Name]; dup {
				return nil, fmt.Errorf("daemon: two modules keep records called %q", r.Name)
			}
			d.records[r.Name] = r
		}
		tools = append(tools, m.Tools...)
		jobs = append(jobs, m.Jobs...)
		if m.Opening != nil {
			opening = append(opening, m.Opening)
		}
	}
	extra, err := d.startExtensions(ctx, tools)
	if err != nil {
		return nil, err
	}
	tools = append(tools, extra...)
	if d.tools, err = tool.NewRegistry(tools...); err != nil {
		return nil, err
	}

	deps := agent.Deps{
		LLM: client, Router: d.router, Tools: d.tools, Approvals: approval.NewStore(db),
		Sessions: session.New(db, session.Options{Idle: cfg.Session.Idle.D(), MaxMessages: cfg.Session.MaxMessages}),
		Usage:    d.usage, DB: db, Log: log, Now: time.Now, Opening: opening, Scrub: secrets.Scrub,
	}
	check := func(name string, c config.Check) guard.Check {
		return guard.Check{Name: name, Client: client, Model: c.Model, Effort: c.Effort, Timeout: c.Timeout.D(), DB: db, Usage: d.usage, Log: log, Now: time.Now}
	}
	if c := cfg.Guard.Policy; c.Enabled {
		deps.Policy = &guard.Policy{Check: check("policy", c), Jurisdiction: c.Jurisdiction}
	}
	if c := cfg.Guard.Facts; c.Enabled {
		deps.Facts = &guard.Facts{Check: check("facts", c)}
	}
	var hosted []llm.HostedTool
	if cfg.Web.Search {
		hosted = append(hosted, llm.HostedTool{Name: "web_search", MaxUses: cfg.Web.MaxUses})
	}
	if cfg.Web.Fetch {
		hosted = append(hosted, llm.HostedTool{Name: "web_fetch", MaxUses: cfg.Web.MaxUses})
	}
	d.agent = agent.New(agent.Config{
		Name: cfg.Assistant.Name, Location: loc, Hosted: hosted,
		System:         systemPrompt(cfg.Assistant.Name, cfg.Assistant.Timezone, cfg.Home),
		RolloverTokens: cfg.Session.RolloverTokens,
	}, deps)

	jobs = append(jobs, sched.Job{Name: "approvals", Every: 30 * time.Second, Run: func(ctx context.Context) error {
		notices, err := d.agent.Expired(ctx)
		for _, n := range notices {
			err = errors.Join(err, d.announce(ctx, "notice", n))
		}
		if len(notices) > 0 {
			d.changed.say(control.ChangeApprovals)
		}
		return err
	}})
	for _, p := range d.polls {
		jobs = append(jobs, sched.Job{Name: "new " + p.source, Every: p.every, Run: func(ctx context.Context) error {
			return engine.Poll(ctx, p.source, func(ctx context.Context, cursor string) (string, error) {
				in, _ := json.Marshal(map[string]string{"cursor": cursor})
				out, err := p.tool.Run(ctx, in, tool.Call{Turn: tool.Task, Now: time.Now()})
				if err != nil {
					return "", err
				}
				text, _ := out.(string)
				return text, nil
			})
		}})
	}
	d.sched = sched.New(log, jobs...)
	if h := cfg.HTTP; h.Listen != "" {
		devices, err := web.NewDevices(ctx, db, time.Now)
		if err != nil {
			return nil, err
		}
		// The web surface is a client like any other: it is handed the client API
		// (RFC 0007) and nothing else of the daemon's.
		d.web = &web.Server{Backend: webBackend{d}, Name: cfg.Assistant.Name, Location: loc, Devices: devices, Log: log, URL: h.URL, Hosts: h.Hosts, Allow: h.AllowLogins}
		if h.ProxyUID != nil {
			d.web.ProxyUID = *h.ProxyUID
		}
		if len(h.AllowLogins) > 0 {
			d.web.ID = web.NewTailscale(h.TailscaleSocket)
		}
	}
	ok = true
	return d, nil
}

// Run serves until ctx ends, then shuts down cleanly.
func (d *Daemon) Run(ctx context.Context) error {
	defer d.db.Close()
	defer d.stopExtensions()
	// Anything a previous run was in the middle of is reported, never retried.
	lost, err := d.agent.Interrupted(ctx)
	if err != nil {
		return err
	}
	for _, n := range lost {
		if err := d.announce(ctx, "notice", n); err != nil {
			return err
		}
	}
	allow := map[uint32]bool{uint32(os.Getuid()): true}
	for _, u := range d.cfg.Control.AllowUIDs {
		allow[u] = true
	}
	l, err := control.Listen(d.cfg.Control.Socket, len(d.cfg.Control.AllowUIDs) > 0)
	if err != nil {
		return err
	}
	defer os.Remove(d.cfg.Control.Socket)
	d.log.Info("daemon: ready", "version", buildinfo.Version, "name", d.cfg.Assistant.Name, "socket", d.cfg.Control.Socket, "tools", len(d.tools.All()))

	// If the web surface can't start or stops, the daemon stops with it and says why:
	// a daemon that looks up but can't be reached is worse than one that restarts.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		d.sched.Run(ctx)
	}()
	webDone := make(chan error, 1)
	if h := d.cfg.HTTP; h.Listen != "" {
		ws := d.web
		d.log.Info("daemon: web surface", "listen", h.Listen)
		go func() {
			err := ws.Serve(ctx, h.Listen)
			cancel()
			webDone <- err
		}()
	} else {
		webDone <- nil
	}
	srv := &control.Server{Backend: d, Log: d.log, Allow: allow}
	err = errors.Join(srv.Serve(ctx, l), <-webDone)
	<-done
	d.log.Info("daemon: stopped")
	return err
}

func (d *Daemon) format(t time.Time) string { return d.agent.FormatTime(t) }

// ask is one model call outside the conversation, on a tier (RFC 0013): no tools, no
// history, a reply matching schema. It returns the reply's text, or nothing if the model
// stopped without finishing one. An error means the call itself failed.
func (d *Daemon) ask(ctx context.Context, client llm.Client, tier, purpose, system, prompt string, schema json.RawMessage) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	res, err := client.Complete(ctx, &llm.Request{
		Purpose: purpose, Model: d.cfg.Tier(tier), MaxTokens: 500, System: system,
		// What is asked about came from outside (a message, an instruction's text): no
		// model reads a saved credential in it (RFC 0012, rule 9).
		Messages: []llm.Message{{Role: llm.User, Content: []llm.Block{llm.TextBlock(d.secrets.Scrub(prompt))}}},
		Format:   &llm.Format{Schema: schema},
	})
	if err != nil {
		return "", err
	}
	if err := d.usage.Record(ctx, time.Now(), purpose, res.Usage); err != nil {
		d.log.Warn("daemon: couldn't record usage", "purpose", purpose, "error", err)
	}
	if res.Stop != llm.StopEnd {
		return "", nil
	}
	return res.Message.Text(), nil
}

// Hello implements control.Backend.
func (d *Daemon) Hello() control.Hello {
	return control.Hello{Protocol: control.Protocol, Version: buildinfo.Version, Name: d.cfg.Assistant.Name, Timezone: d.cfg.Assistant.Timezone}
}

// hidden stands in for an approval code on a socket that isn't shown them.
const hidden = "[code on your other device]"

// mask replaces every open approval code in text, for a channel that isn't shown them.
func (d *Daemon) mask(ctx context.Context, text string, codes bool) string {
	if codes {
		return text
	}
	pending, err := d.agent.Pending(ctx)
	if err != nil {
		// Unable to tell which codes are open: say nothing that might hold one.
		return "(a message was withheld: the open approvals couldn't be read)"
	}
	for _, a := range pending {
		text = strings.ReplaceAll(text, a.Code, hidden)
	}
	return text
}

// Say implements control.Backend: a message from the owner, over the socket.
func (d *Daemon) Say(ctx context.Context, text string) (string, error) {
	return d.say(ctx, text, d.cfg.Control.ShowCodes)
}

// say is a message from the owner on a channel that is, or isn't, shown approval codes.
func (d *Daemon) say(ctx context.Context, text string, codes bool) (string, error) {
	if strings.TrimSpace(text) == "" {
		return "", errors.New("nothing to say")
	}
	// A credential pasted into the conversation goes no further than this line.
	text = d.secrets.Scrub(text)
	d.seen(ctx)
	d.record(ctx, "owner", text)
	// A turn can open or answer approvals and change what is kept, whether or not it
	// ends well.
	defer d.changed.say(control.ChangeApprovals, control.ChangeRecords)
	// A bare "yes" answers an approval only on a channel that was shown its code.
	res, err := d.agent.Receive(ctx, text, codes)
	if err != nil {
		// The provider's own words stay in the log: what crosses to a surface is the
		// daemon's (RFC 0007, rule 7).
		d.log.Error("daemon: a turn failed", "error", err)
		err = turnError(err)
		d.record(ctx, "daemon", "That message failed: "+err.Error())
		return "", err
	}
	d.said(ctx, res)
	return d.mask(ctx, res.Message(), codes), nil
}

// turnError is why a turn failed, in the daemon's words. A provider's error can repeat
// what it was sent, or say anything at all.
func turnError(err error) error {
	switch {
	case errors.Is(err, llm.ErrAuth):
		return errors.New("the model provider refused the daemon's key. Set ANTHROPIC_API_KEY in the daemon's environment or in a .env where it starts, then restart it")
	case errors.Is(err, llm.ErrRateLimited):
		return errors.New("the model provider is limiting how fast the daemon may call it. Try again in a minute")
	case errors.Is(err, llm.ErrUnavailable):
		return errors.New("the model provider is having trouble. Try again in a minute")
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return errors.New("the turn was stopped before it finished")
	}
	return errors.New("the model couldn't be reached, or refused the request. The daemon's log has the details")
}

var (
	codeRe = regexp.MustCompile(`^[A-Za-z0-9]{4}$`)
	pickRe = regexp.MustCompile(`^(?:except|only)(?: \d{1,3})+$`)
)

// Answer implements control.Backend: `aurilis approve` and `aurilis deny`. It only ever
// answers an approval: unlike a chat message, it can't fall through to the conversation.
// The pick goes through the same parser as a chat reply, so there is one grammar for it.
func (d *Daemon) Answer(ctx context.Context, approve bool, code, pick string) (string, error) {
	return d.answer(ctx, approve, code, pick, d.cfg.Control.ShowCodes)
}

func (d *Daemon) answer(ctx context.Context, approve bool, code, pick string, codes bool) (string, error) {
	if !codeRe.MatchString(code) {
		return "", errors.New("that isn't an approval code")
	}
	code = strings.ToUpper(code)
	d.seen(ctx)
	defer d.changed.say(control.ChangeApprovals, control.ChangeRecords)
	if !approve {
		if pick != "" {
			return "", errors.New("deny cancels the whole batch")
		}
		text, err := d.agent.Decline(ctx, code)
		if err == nil {
			d.record(ctx, "daemon", text)
		}
		return text, err
	}
	var sel *approval.Selection
	if pick != "" {
		r, ok := approval.ParseReply("yes "+code+" "+pick, []string{code})
		if !pickRe.MatchString(pick) || !ok || r.Verdict != approval.Approve || r.Pick == nil {
			return "", errors.New(`pick some items with "except 2" or "only 1 3"`)
		}
		sel = r.Pick
	}
	res, err := d.agent.Approve(ctx, code, sel)
	if err != nil {
		return "", err
	}
	d.said(ctx, res)
	return d.mask(ctx, res.Message(), codes), nil
}

// Mode implements control.Backend.
func (d *Daemon) Mode(ctx context.Context, mode string, hours float64) (string, error) {
	now := time.Now()
	if mode == "" {
		s, p := d.router.Current(ctx, now)
		return fmt.Sprintf("%s\nmodes: %s", route.Describe(s, p, d.format), strings.Join(d.router.Modes(), ", ")), nil
	}
	if hours < 0 || hours > 24*30 {
		return "", errors.New("hours must be between 0 and 720")
	}
	s, p, err := d.router.Set(ctx, now, mode, time.Duration(hours*float64(time.Hour)))
	if err != nil {
		return "", err
	}
	d.changed.say(control.ChangeStatus)
	return route.Describe(s, p, d.format), nil
}

// Approvals implements control.Backend.
func (d *Daemon) Approvals(ctx context.Context) ([]control.Approval, error) {
	return d.approvals(ctx, d.cfg.Control.ShowCodes)
}

func (d *Daemon) approvals(ctx context.Context, codes bool) ([]control.Approval, error) {
	pending, err := d.agent.Pending(ctx)
	if err != nil {
		return nil, err
	}
	out := []control.Approval{}
	for _, a := range pending {
		ap := control.Approval{Batch: a.Batch, Item: a.Item, Tool: a.Tool, Summary: a.Summary, Expires: d.format(a.ExpiresAt), ExpiresAt: a.ExpiresAt}
		if codes {
			ap.Code = a.Code
		}
		out = append(out, ap)
	}
	return out, nil
}

// WebLink implements control.Backend: a one-time link that signs a browser in. Making one
// takes a shell on the server as a user the control socket serves, which is the owner.
func (d *Daemon) WebLink(ctx context.Context, name string) (string, error) {
	if d.web == nil {
		return "", errors.New("the web surface is off: set [http] in the configuration")
	}
	token, err := d.web.Devices.NewLink(ctx, name)
	if err != nil {
		return "", err
	}
	return d.web.Link(token), nil
}

// Checks implements control.Backend.
func (d *Daemon) Checks(ctx context.Context) (control.Checks, error) {
	return guard.Recent(ctx, d.db, 30)
}

// Subscribe implements control.Backend.
func (d *Daemon) Subscribe(ctx context.Context) ([]channel.Message, <-chan channel.Message, func(), error) {
	return d.hub.Subscribe(ctx)
}

// Status implements control.Backend.
func (d *Daemon) Status(ctx context.Context) (control.Status, error) {
	now := time.Now()
	s, p := d.router.Current(ctx, now)
	st := control.Status{
		Name: d.cfg.Assistant.Name, Version: buildinfo.Version, Started: d.started,
		Mode: route.Describe(s, p, d.format), Tools: len(d.tools.All()), Jobs: d.sched.States(), Guards: []string{},
		Modes: d.router.Modes(), Records: []string{},
	}
	for kind := range d.records {
		st.Records = append(st.Records, kind)
	}
	sort.Strings(st.Records)
	for _, kind := range st.Records {
		r := d.records[kind]
		st.Kinds = append(st.Kinds, control.Kind{Name: kind, About: r.About, Add: r.Add != nil, Delete: r.Delete != nil})
	}
	for _, e := range d.exts {
		s := e.State()
		for _, name := range d.cfg.Extensions[s.Name].Secrets {
			if !d.secrets.Has(name) {
				s.Notes = append(s.Notes, fmt.Sprintf("it is given the credential %s, which isn't saved yet: aurilis secret set %s", name, name))
			}
		}
		st.Extensions = append(st.Extensions, s)
	}
	if d.cfg.Guard.Policy.Enabled {
		st.Guards = append(st.Guards, "policy")
	}
	if d.cfg.Guard.Facts.Enabled {
		st.Guards = append(st.Guards, "facts")
	}
	pending, err := d.agent.Pending(ctx)
	if err != nil {
		return st, err
	}
	st.Approvals = len(pending)
	if st.Waiting, err = d.hub.Waiting(ctx); err != nil {
		return st, err
	}
	local := now.In(d.loc)
	midnight := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, d.loc)
	st.Today, err = d.usage.Since(ctx, midnight)
	return st, err
}
