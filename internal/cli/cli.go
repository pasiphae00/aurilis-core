// Package cli is the aurilis command: the owner's command-line client for the daemon. It
// talks to the running daemon over the local control socket (RFC 0007) and is one more
// owner channel, with the same conversation, tools and approval rules as any other.
package cli

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pasiphae00/aurilis-core/internal/buildinfo"
	"github.com/pasiphae00/aurilis-core/internal/channel"
	"github.com/pasiphae00/aurilis-core/internal/config"
	"github.com/pasiphae00/aurilis-core/internal/control"
	"github.com/pasiphae00/aurilis-core/internal/web"
)

// Usage is the help text.
const Usage = `aurilis: talk to the Aurilis daemon on this machine

Talk
  aurilis chat                       a conversation; Ctrl-D or /quit to leave
  aurilis chat "what's on today?"    send one message, print the reply
  aurilis history [N]                the last N things said, on any surface (default 20)

Approve what it wants to do
  aurilis approvals                  what is waiting for your OK
  aurilis approve K7RA               approve; add "except 2" or "only 1 3" for part of a batch
  aurilis deny K7RA                  decline

What it keeps
  aurilis records                    the kinds of thing it keeps: notes, reminders
  aurilis records notes              list one kind
  aurilis records notes add TEXT     add to it yourself
  aurilis records notes delete ID    delete one, by the number in the list
  aurilis records KIND ACTION ID     do what a record offers in [brackets]: pause, resume

How it runs
  aurilis status                     mode, guards, extensions, jobs, today's tokens
  aurilis mode                       which model the conversation runs on, and the others
  aurilis mode smart --hours 4       switch it
  aurilis checks                     what the guards flagged lately

Set up
  aurilis secret set NAME            save a credential for extensions; you type it unseen
  aurilis secret list                which are saved, and which extensions are given each
  aurilis secret delete NAME
  aurilis web link [NAME]            a one-time link that signs a browser in to the web pages
  aurilis version

Options
  --json           print status, approvals, checks, history, records and secret list as JSON
  --no-color       plain text. Colour is used only at a terminal, and never if NO_COLOR is set
  --instance NAME  the installed instance to talk to (/run/aurilis-NAME/control.sock)
  --socket PATH    the daemon's control socket (default: $AURILIS_SOCKET, else
                   control.sock under $AURILIS_HOME, else ~/.aurilis)
`

// hint ends a message about a mistyped command line. The whole help text after every slip
// buries the one line that says what was wrong.
const hint = "Run `aurilis help` for the commands."

type command struct {
	name   string
	args   []string
	json   bool
	socket string
	hours  float64
	colour *bool // --color or --no-color; nil leaves it to the terminal
	paint        // for what goes to standard output
}

func parse(args []string, env func(string) string) (command, error) {
	var c command
	for i := 0; i < len(args); i++ {
		a := args[i]
		value := func() (string, error) {
			if _, v, ok := strings.Cut(a, "="); ok {
				return v, nil
			}
			if i+1 >= len(args) {
				return "", fmt.Errorf("%s needs a value", a)
			}
			i++
			return args[i], nil
		}
		switch {
		case a == "--json":
			c.json = true
		case a == "--color" || a == "--colour" || a == "--no-color" || a == "--no-colour":
			on := !strings.HasPrefix(a, "--no-")
			c.colour = &on
		case a == "--socket" || strings.HasPrefix(a, "--socket="):
			v, err := value()
			if err != nil {
				return c, err
			}
			c.socket = v
		case a == "--instance" || strings.HasPrefix(a, "--instance="):
			v, err := value()
			if err != nil {
				return c, err
			}
			if v == "" || strings.ContainsAny(v, "/. ") {
				return c, fmt.Errorf("--instance needs an instance name")
			}
			c.socket = "/run/aurilis-" + v + "/control.sock"
		case a == "--hours" || strings.HasPrefix(a, "--hours="):
			v, err := value()
			if err != nil {
				return c, err
			}
			h, err := strconv.ParseFloat(v, 64)
			if err != nil {
				return c, fmt.Errorf("--hours needs a number")
			}
			c.hours = h
		case a == "-h" || a == "--help":
			c.name = "help"
		case a == "--version" && c.name == "":
			c.name = "version"
		case strings.HasPrefix(a, "-") && len(a) > 1 && c.name != "chat":
			return c, fmt.Errorf("unknown option %s", a)
		case c.name == "":
			c.name = a
		default:
			c.args = append(c.args, a)
		}
	}
	if c.name == "" {
		c.name = "help"
	}
	if c.socket == "" {
		c.socket = env("AURILIS_SOCKET")
	}
	if c.socket == "" {
		home, err := config.Home(env)
		if err != nil {
			return c, err
		}
		c.socket = filepath.Join(home, "control.sock")
	}
	return c, nil
}

// Run is the whole command: it returns the exit status.
func Run(args []string, env func(string) string, stdin io.Reader, stdout, stderr io.Writer) int {
	c, err := parse(args, env)
	// Replies can repeat text from anywhere. None of it reaches the terminal as a command:
	// the only styling that gets through is this program's own.
	c.paint = paint(!c.json && colours(stdout, env, c.colour))
	oops := paint(colours(stderr, env, c.colour)).red("aurilis:")
	stdout, stderr = plain{stdout, bool(c.paint)}, plain{stderr, colours(stderr, env, c.colour)}
	if err != nil {
		fmt.Fprintf(stderr, "%s %v\n%s\n", oops, err, hint)
		return 2
	}
	switch c.name {
	case "help":
		fmt.Fprint(stdout, c.help())
		return 0
	case "version":
		fmt.Fprintln(stdout, buildinfo.Version)
		return 0
	}
	run, ok := commands[c.name]
	if !ok {
		fmt.Fprintf(stderr, "%s unknown command %q%s\n%s\n", oops, c.name, nearest(c.name), hint)
		return 2
	}
	conn, err := control.Dial(c.socket)
	if err != nil {
		fmt.Fprintf(stderr, "%s %v\n", oops, err)
		return 1
	}
	defer conn.Close()
	if err := run(conn, c, stdin, stdout); err != nil {
		fmt.Fprintf(stderr, "%s %v\n", oops, err)
		return 1
	}
	return 0
}

// help is the help text, with its headings and the commands picked out.
func (c command) help() string {
	if !c.paint {
		return Usage
	}
	lines := strings.Split(Usage, "\n")
	for i, l := range lines {
		switch {
		case i == 0:
			name, rest, _ := strings.Cut(l, ":")
			lines[i] = c.title(name) + ":" + rest
		case l != "" && !strings.HasPrefix(l, " "):
			lines[i] = c.bold(l)
		case strings.HasPrefix(l, "  aurilis ") || strings.HasPrefix(l, "  --"):
			// The command or option, then its description after a run of spaces.
			if at := strings.Index(l[2:], "  "); at > 0 {
				lines[i] = "  " + c.cyan(l[2:2+at]) + l[2+at:]
			} else {
				lines[i] = "  " + c.cyan(l[2:])
			}
		}
	}
	return strings.Join(lines, "\n")
}

// nearest suggests the command a mistyped one was probably meant to be.
func nearest(name string) string {
	best, score := "", 3
	for _, known := range append([]string{"help", "version"}, sortedCommands()...) {
		if d := distance(name, known); d < score {
			best, score = known, d
		}
	}
	if best == "" {
		return ""
	}
	return fmt.Sprintf(". Did you mean %q?", best)
}

func sortedCommands() []string {
	names := make([]string, 0, len(commands))
	for name := range commands {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// distance is how many single-character edits, or swaps of two neighbours, turn a into b.
func distance(a, b string) int {
	x, y := []rune(a), []rune(b)
	prev2, prev, cur := make([]int, len(y)+1), make([]int, len(y)+1), make([]int, len(y)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(x); i++ {
		cur[0] = i
		for j := 1; j <= len(y); j++ {
			cost := 1
			if x[i-1] == y[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
			if i > 1 && j > 1 && x[i-1] == y[j-2] && x[i-2] == y[j-1] {
				cur[j] = min(cur[j], prev2[j-2]+1)
			}
		}
		prev2, prev, cur = prev, cur, prev2
	}
	return prev[len(y)]
}

var commands map[string]func(*control.Client, command, io.Reader, io.Writer) error

func init() {
	commands = map[string]func(*control.Client, command, io.Reader, io.Writer) error{
		"chat":      chat,
		"status":    status,
		"approvals": approvals,
		"approve":   answer,
		"deny":      answer,
		"mode":      mode,
		"checks":    checks,
		"web":       webLink,
		"secret":    secrets,
		"history":   history,
		"records":   records,
	}
}

// text sends a command whose answer is a line of text, and prints it.
func text(c *control.Client, req control.Request, out io.Writer) error {
	var t control.Text
	if err := c.Do(req, &t); err != nil {
		return err
	}
	_, err := fmt.Fprintln(out, t.Text)
	return err
}

// show fetches a command's answer and prints it with format, or as JSON.
func show[T any](c *control.Client, cmd command, name string, out io.Writer, format func(T) string) error {
	var v T
	if err := c.Do(control.Request{Cmd: name}, &v); err != nil {
		return err
	}
	if cmd.json {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return enc.Encode(v)
	}
	_, err := fmt.Fprint(out, format(v))
	return err
}

func answer(c *control.Client, cmd command, _ io.Reader, out io.Writer) error {
	if len(cmd.args) == 0 {
		return fmt.Errorf("%s needs the code from the approval request", cmd.name)
	}
	req := control.Request{Cmd: control.CmdDeny, Code: cmd.args[0]}
	if cmd.name == "approve" {
		req.Cmd, req.Pick = control.CmdApprove, strings.Join(cmd.args[1:], " ")
	} else if len(cmd.args) > 1 {
		return fmt.Errorf("deny takes just the code: it cancels the whole batch")
	}
	return text(c, req, out)
}

func mode(c *control.Client, cmd command, _ io.Reader, out io.Writer) error {
	req := control.Request{Cmd: control.CmdMode, Hours: cmd.hours}
	if len(cmd.args) > 0 {
		req.Mode = cmd.args[0]
	}
	return text(c, req, out)
}

func webLink(c *control.Client, cmd command, _ io.Reader, out io.Writer) error {
	if len(cmd.args) == 0 || cmd.args[0] != "link" {
		return fmt.Errorf("the only web command is: aurilis web link [NAME]")
	}
	var t control.Text
	if err := c.Do(control.Request{Cmd: control.CmdWebLink, Text: strings.Join(cmd.args[1:], " ")}, &t); err != nil {
		return err
	}
	_, err := fmt.Fprintf(out, "%s\n\nOpen it on the device to sign in. It works once, for %s.\n", t.Text, web.LinkTTL)
	return err
}

func status(c *control.Client, cmd command, _ io.Reader, out io.Writer) error {
	return show(c, cmd, control.CmdStatus, out, func(s control.Status) string {
		var b strings.Builder
		// Labels are padded before they are styled, so the columns line up either way.
		row := func(label, value string) { fmt.Fprintf(&b, "  %s %s\n", cmd.dim(fmt.Sprintf("%-11s", label)), value) }
		// Names in a group are padded to the longest, so what follows them lines up.
		width := 0
		for _, j := range s.Jobs {
			width = max(width, len(j.Name))
		}
		for _, e := range s.Extensions {
			width = max(width, len(e.Name))
		}
		name := func(n string) string { return cmd.bold(fmt.Sprintf("%-*s", width, n)) }
		sep := cmd.dim(" · ")
		fmt.Fprintf(&b, "%s %s%sup %s\n", cmd.title(s.Name), s.Version, sep, time.Since(s.Started).Round(time.Second))
		row("mode", s.Mode)
		guards := cmd.yellow("none")
		if len(s.Guards) > 0 {
			guards = strings.Join(s.Guards, ", ")
		}
		row("guards", guards)
		row("tools", strconv.Itoa(s.Tools))
		if s.Approvals > 0 {
			row("approvals", cmd.alert(fmt.Sprintf("%d waiting", s.Approvals))+sep+"see them with `aurilis approvals`")
		} else {
			row("approvals", "0 waiting")
		}
		if s.Waiting > 0 {
			row("messages", cmd.alert(fmt.Sprintf("%d waiting", s.Waiting))+sep+"open `aurilis chat` to read them")
		}
		label := "jobs"
		for _, j := range s.Jobs {
			state := cmd.green("ok")
			if j.LastError != "" {
				state = cmd.red("failing: " + j.LastError)
			}
			row(label, fmt.Sprintf("%s %s%severy %s%s%d runs", name(j.Name), state, sep, j.Every, sep, j.Runs))
			label = ""
		}
		label = "extensions"
		for _, e := range s.Extensions {
			state := cmd.green("running")
			if !e.Running {
				state = cmd.red("not running: " + e.Error)
			}
			row(label, fmt.Sprintf("%s %s%s%d tools", name(e.Name), state, sep, e.Tools))
			label = ""
			for _, n := range e.Notes {
				row("", cmd.yellow(n))
			}
		}
		if len(s.Today) == 0 {
			row("today", "no model calls")
		}
		label = "today"
		for _, u := range s.Today {
			row(label, fmt.Sprintf("%s%s%d calls%s%d in%s%d out%s%d cached", cmd.bold(u.Model), sep, u.Calls, sep, u.Input, sep, u.Output, sep, u.CacheRead))
			label = ""
		}
		return b.String()
	})
}

// emit writes v with format, or as JSON.
func emit[T any](cmd command, out io.Writer, v T, format func(T) string) error {
	if cmd.json {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return enc.Encode(v)
	}
	_, err := fmt.Fprint(out, format(v))
	return err
}

func history(c *control.Client, cmd command, _ io.Reader, out io.Writer) error {
	max := 20
	if len(cmd.args) > 0 {
		n, err := strconv.Atoi(cmd.args[0])
		if err != nil || n < 1 {
			return fmt.Errorf("history takes how many lines to show, a number")
		}
		max = n
	}
	var lines []control.Line
	if err := c.Do(control.Request{Cmd: control.CmdHistory, Max: max}, &lines); err != nil {
		return err
	}
	return emit(cmd, out, lines, func(lines []control.Line) string {
		if len(lines) == 0 {
			return "Nothing has been said yet.\n"
		}
		var b strings.Builder
		for _, l := range lines {
			who := cmd.cyan(l.Who)
			switch l.Who {
			case "assistant":
				who = cmd.green(c.Hello.Name)
			case "daemon":
				who = cmd.dim(c.Hello.Name + " (service)")
			}
			fmt.Fprintf(&b, "%s  %s: %s\n", cmd.dim(l.At.Local().Format("2006-01-02 15:04")), who, strings.ReplaceAll(l.Text, "\n", "\n    "))
		}
		return b.String()
	})
}

func records(c *control.Client, cmd command, _ io.Reader, out io.Writer) error {
	if len(cmd.args) == 0 {
		var st control.Status
		if err := c.Do(control.Request{Cmd: control.CmdStatus}, &st); err != nil {
			return err
		}
		return emit(cmd, out, st.Records, func(kinds []string) string {
			if len(kinds) == 0 {
				return "Nothing is kept.\n"
			}
			return "Kept: " + cmd.bold(strings.Join(kinds, ", ")) + "\n" + cmd.dim("See one with: aurilis records "+kinds[0]) + "\n"
		})
	}
	kind := cmd.args[0]
	if len(cmd.args) > 1 {
		switch verb, rest := cmd.args[1], cmd.args[2:]; {
		case verb == "add" && len(rest) > 0:
			var added control.Added
			if err := c.Do(control.Request{Cmd: control.CmdRecordAdd, Name: kind, Text: strings.Join(rest, " ")}, &added); err != nil {
				return err
			}
			return emit(cmd, out, added, func(a control.Added) string { return fmt.Sprintf("Added to %s as %d.\n", kind, a.ID) })
		case (verb == "delete" || verb == "rm") && len(rest) == 1:
			id, err := strconv.ParseInt(rest[0], 10, 64)
			if err != nil {
				return fmt.Errorf("delete takes the number from `aurilis records %s`", kind)
			}
			if err := c.Do(control.Request{Cmd: control.CmdRecordDelete, Name: kind, ID: id}, nil); err != nil {
				return err
			}
			_, err = fmt.Fprintf(out, "Deleted %d from %s.\n", id, kind)
			return err
		case len(rest) == 1:
			// Anything else is one of the record's own actions: the daemon knows which.
			id, err := strconv.ParseInt(rest[0], 10, 64)
			if err != nil {
				return fmt.Errorf("%s takes the number from `aurilis records %s`", verb, kind)
			}
			action := strings.ReplaceAll(verb, "-", "_")
			if err := c.Do(control.Request{Cmd: control.CmdRecordAct, Name: kind, ID: id, Action: action}, nil); err != nil {
				return err
			}
			_, err = fmt.Fprintf(out, "Done: %s %d in %s.\n", verb, id, kind)
			return err
		}
		return fmt.Errorf("use: aurilis records %[1]s, aurilis records %[1]s add TEXT, aurilis records %[1]s delete ID, or aurilis records %[1]s ACTION ID", kind)
	}
	var list []control.Record
	if err := c.Do(control.Request{Cmd: control.CmdRecords, Name: kind}, &list); err != nil {
		return err
	}
	return emit(cmd, out, list, func(list []control.Record) string {
		if len(list) == 0 {
			return "No " + cmd.args[0] + ".\n"
		}
		var b strings.Builder
		for _, r := range list {
			fmt.Fprintf(&b, "%s %s", cmd.dim(fmt.Sprintf("%3d.", r.ID)), strings.ReplaceAll(r.Text, "\n", " "))
			if r.Detail != "" {
				b.WriteString(cmd.dim(" (" + r.Detail + ")"))
			}
			if len(r.Actions) > 0 {
				b.WriteString(cmd.dim(" [" + strings.ReplaceAll(strings.Join(r.Actions, ", "), "_", "-") + "]"))
			}
			b.WriteString("\n")
		}
		return b.String()
	})
}

func approvals(c *control.Client, cmd command, _ io.Reader, out io.Writer) error {
	return show(c, cmd, control.CmdApprovals, out, func(list []control.Approval) string {
		if len(list) == 0 {
			return "Nothing is waiting for approval.\n"
		}
		var b strings.Builder
		batch := int64(-1)
		for _, a := range list {
			if a.Batch != batch {
				if batch != -1 {
					b.WriteString("\n")
				}
				batch = a.Batch
				code := a.Code
				if code == "" {
					code = "(code on your other device)"
				}
				fmt.Fprintf(&b, "%s%s\n", cmd.alert(code), cmd.dim(", expires "+a.Expires))
			}
			// A summary the daemon wrote for an extension's tool opens with the tool's name.
			summary := strings.TrimPrefix(strings.TrimPrefix(a.Summary, a.Tool), "\n")
			fmt.Fprintf(&b, "%d. %s\n", a.Item, cmd.bold(a.Tool))
			if summary != "" {
				fmt.Fprintf(&b, "   %s\n", strings.ReplaceAll(summary, "\n", "\n   "))
			}
		}
		if list[0].Code != "" {
			fmt.Fprintf(&b, "\n%s %s%s%s\n", cmd.dim("Answer with:"), cmd.cyan("aurilis approve "+list[0].Code), cmd.dim(", or "), cmd.cyan("aurilis deny "+list[0].Code))
		}
		return b.String()
	})
}

func checks(c *control.Client, cmd command, _ io.Reader, out io.Writer) error {
	return show(c, cmd, control.CmdChecks, out, func(list control.Checks) string {
		if len(list) == 0 {
			return "The guards have flagged nothing.\n"
		}
		var b strings.Builder
		for _, r := range list {
			verdict := string(r.Verdict)
			switch verdict {
			case "block":
				verdict = cmd.red(verdict)
			case "warn", "verify":
				verdict = cmd.yellow(verdict)
			default:
				verdict = cmd.dim(verdict)
			}
			fmt.Fprintf(&b, "%s  %s  %s  %s", cmd.dim(r.At.Local().Format("2006-01-02 15:04")), cmd.bold(r.Guard), r.Subject, verdict)
			if r.Reason != "" {
				fmt.Fprintf(&b, ": %s", r.Reason)
			}
			b.WriteString("\n")
		}
		return b.String()
	})
}

// chat sends one message, or runs a conversation until the input ends.
func chat(c *control.Client, cmd command, stdin io.Reader, out io.Writer) error {
	if len(cmd.args) > 0 {
		return text(c, control.Request{Cmd: control.CmdSay, Text: strings.Join(cmd.args, " ")}, out)
	}
	// What the daemon says on its own (a reminder coming due) prints as it arrives, from
	// the client's reader goroutine, so writes to out are serialised.
	var mu sync.Mutex
	say := func(format string, a ...any) {
		mu.Lock()
		defer mu.Unlock()
		fmt.Fprintf(out, format, a...)
	}
	arrow := cmd.title(">") + " "
	c.OnMessage = func(m channel.Message) {
		stamp := "[" + m.At.Local().Format("15:04") + "]"
		if m.Level == channel.Urgent {
			// Said again until acknowledged; typing anything here acknowledges it.
			stamp = cmd.alert(strings.TrimSpace("urgent "+map[bool]string{true: "(again) "}[m.Repeat > 0]) + " " + stamp)
		} else {
			stamp = cmd.dim(stamp)
		}
		say("\n%s %s\n%s", stamp, m.Text, arrow)
	}
	if err := c.Do(control.Request{Cmd: control.CmdListen}, nil); err != nil {
		return err
	}
	prompt := func() {}
	waiting := func(func(string, ...any)) func() { return func() {} }
	if f, ok := stdin.(*os.File); ok && isTerminal(f) {
		say("%s %s%s\n", cmd.title(c.Hello.Name), c.Hello.Version, cmd.dim(" · Ctrl-D or /quit to leave"))
		prompt = func() { say("%s", arrow) }
		waiting = func(say func(string, ...any)) func() { return working(say, cmd.dim(".")) }
	}
	sc := bufio.NewScanner(stdin)
	sc.Buffer(make([]byte, 64<<10), control.MaxLine/2)
	for prompt(); sc.Scan(); prompt() {
		line := strings.TrimSpace(sc.Text())
		switch line {
		case "":
			continue
		case "/quit", "/exit":
			return nil
		}
		var t control.Text
		done := waiting(say)
		err := c.Do(control.Request{Cmd: control.CmdSay, Text: line}, &t)
		done()
		if err != nil {
			say("%s %v\n", cmd.red("error:"), err)
			continue
		}
		say("%s\n", t.Text)
	}
	return sc.Err()
}

// working shows that a turn is under way, since the reply comes all at once and a turn
// with tools can take a while: a dot every few seconds, after the first two. The function
// it returns ends the line.
func working(say func(string, ...any), dot string) func() {
	stop, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		shown := false
		t := time.NewTimer(2 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-stop:
				if shown {
					say("\n")
				}
				return
			case <-t.C:
				say("%s", dot)
				shown = true
				t.Reset(3 * time.Second)
			}
		}
	}()
	return func() { close(stop); <-stopped }
}

// isTerminal is true for a character device (a tty), without pulling in x/term.
func isTerminal(f *os.File) bool {
	st, err := f.Stat()
	return err == nil && st.Mode()&os.ModeCharDevice != 0
}
