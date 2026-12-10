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
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pasiphae00/pasiphae-aurilis/internal/buildinfo"
	"github.com/pasiphae00/pasiphae-aurilis/internal/channel"
	"github.com/pasiphae00/pasiphae-aurilis/internal/config"
	"github.com/pasiphae00/pasiphae-aurilis/internal/control"
	"github.com/pasiphae00/pasiphae-aurilis/internal/textsafe"
	"github.com/pasiphae00/pasiphae-aurilis/internal/web"
)

// Usage is the help text.
const Usage = `aurilis: talk to the Aurilis daemon on this machine

  aurilis chat                     talk to the assistant; Ctrl-D or /quit to leave
  aurilis chat "what's on today?"  send one message, print the reply
  aurilis status                   mode, guards, approvals waiting, jobs, today's tokens
  aurilis approvals                what is waiting for your OK
  aurilis approve K7RA             approve; add "except 2" or "only 1 3" for part of a batch
  aurilis deny K7RA                decline
  aurilis mode                     which model the conversation runs on
  aurilis mode smart --hours 4     switch it
  aurilis checks                   what the guards flagged lately
  aurilis history [N]              the last N things said, on any surface (default 20)
  aurilis records [KIND]           what the assistant keeps: notes, reminders
  aurilis web link [NAME]          a one-time link that signs a browser in to the web pages
  aurilis secret set NAME          save a credential for extensions to use; you type it unseen
  aurilis secret list              which are saved, and which extensions are given each
  aurilis secret delete NAME
  aurilis version

  --json           print status, approvals, checks, history, records and secret list as JSON
  --instance NAME  the installed instance to talk to (/run/aurilis-NAME/control.sock)
  --socket PATH    the daemon's control socket (default: $AURILIS_SOCKET, else
                   control.sock under $AURILIS_HOME, else ~/.aurilis)
`

type command struct {
	name   string
	args   []string
	json   bool
	socket string
	hours  float64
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

// plain writes text with control characters taken out, so an escape sequence in a reply,
// a note or an error can't move the cursor, change the title or rewrite the screen.
type plain struct{ w io.Writer }

func (p plain) Write(b []byte) (int, error) {
	if _, err := io.WriteString(p.w, textsafe.Display(string(b))); err != nil {
		return 0, err
	}
	return len(b), nil
}

// Run is the whole command: it returns the exit status.
func Run(args []string, env func(string) string, stdin io.Reader, stdout, stderr io.Writer) int {
	// Replies can repeat text from anywhere. None of it reaches the terminal as a command.
	stdout, stderr = plain{stdout}, plain{stderr}
	c, err := parse(args, env)
	if err != nil {
		fmt.Fprintf(stderr, "aurilis: %v\n\n%s", err, Usage)
		return 2
	}
	switch c.name {
	case "help":
		fmt.Fprint(stdout, Usage)
		return 0
	case "version":
		fmt.Fprintln(stdout, buildinfo.Version)
		return 0
	}
	run, ok := commands[c.name]
	if !ok {
		fmt.Fprintf(stderr, "aurilis: unknown command %q\n\n%s", c.name, Usage)
		return 2
	}
	conn, err := control.Dial(c.socket)
	if err != nil {
		fmt.Fprintf(stderr, "aurilis: %v\n", err)
		return 1
	}
	defer conn.Close()
	if err := run(conn, c, stdin, stdout); err != nil {
		fmt.Fprintf(stderr, "aurilis: %v\n", err)
		return 1
	}
	return 0
}

var commands = map[string]func(*control.Client, command, io.Reader, io.Writer) error{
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
		fmt.Fprintf(&b, "%s %s, up %s\n", s.Name, s.Version, time.Since(s.Started).Round(time.Second))
		fmt.Fprintf(&b, "mode: %s\n", s.Mode)
		guards := "none"
		if len(s.Guards) > 0 {
			guards = strings.Join(s.Guards, ", ")
		}
		fmt.Fprintf(&b, "guards: %s\n", guards)
		fmt.Fprintf(&b, "tools: %d\n", s.Tools)
		fmt.Fprintf(&b, "approvals waiting: %d\n", s.Approvals)
		if s.Waiting > 0 {
			fmt.Fprintf(&b, "messages waiting: %d (open `aurilis chat` to read them)\n", s.Waiting)
		}
		for _, j := range s.Jobs {
			state := "ok"
			if j.LastError != "" {
				state = "failing: " + j.LastError
			}
			fmt.Fprintf(&b, "job %s: %s, every %s, %d runs\n", j.Name, state, j.Every, j.Runs)
		}
		for _, e := range s.Extensions {
			state := "running"
			if !e.Running {
				state = "not running: " + e.Error
			}
			fmt.Fprintf(&b, "extension %s: %s, %d tools\n", e.Name, state, e.Tools)
			for _, n := range e.Notes {
				fmt.Fprintf(&b, "  %s\n", n)
			}
		}
		if len(s.Today) == 0 {
			b.WriteString("today: no model calls\n")
		}
		for _, u := range s.Today {
			fmt.Fprintf(&b, "today %s: %d calls, %d in, %d out, %d cached\n", u.Model, u.Calls, u.Input, u.Output, u.CacheRead)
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
			who := l.Who
			if who == "assistant" {
				who = c.Hello.Name
			}
			fmt.Fprintf(&b, "%s  %s: %s\n", l.At.Local().Format("2006-01-02 15:04"), who, strings.ReplaceAll(l.Text, "\n", "\n    "))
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
			return "Kept: " + strings.Join(kinds, ", ") + "\nSee one with: aurilis records KIND\n"
		})
	}
	var list []control.Record
	if err := c.Do(control.Request{Cmd: control.CmdRecords, Name: cmd.args[0]}, &list); err != nil {
		return err
	}
	return emit(cmd, out, list, func(list []control.Record) string {
		if len(list) == 0 {
			return "No " + cmd.args[0] + ".\n"
		}
		var b strings.Builder
		for _, r := range list {
			fmt.Fprintf(&b, "%d. %s", r.ID, strings.ReplaceAll(r.Text, "\n", " "))
			if r.Detail != "" {
				fmt.Fprintf(&b, " (%s)", r.Detail)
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
				fmt.Fprintf(&b, "%s, expires %s\n", code, a.Expires)
			}
			fmt.Fprintf(&b, "%d. %s\n   %s\n", a.Item, a.Tool, strings.ReplaceAll(a.Summary, "\n", "\n   "))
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
			fmt.Fprintf(&b, "%s  %s  %s  %s", r.At.Local().Format("2006-01-02 15:04"), r.Guard, r.Subject, r.Verdict)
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
	c.OnMessage = func(m channel.Message) { say("\n[%s] %s\n> ", m.At.Local().Format("15:04"), m.Text) }
	if err := c.Do(control.Request{Cmd: control.CmdListen}, nil); err != nil {
		return err
	}
	prompt := func() {}
	if f, ok := stdin.(*os.File); ok && isTerminal(f) {
		say("%s %s. Ctrl-D or /quit to leave.\n", c.Hello.Name, c.Hello.Version)
		prompt = func() { say("> ") }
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
		if err := c.Do(control.Request{Cmd: control.CmdSay, Text: line}, &t); err != nil {
			say("error: %v\n", err)
			continue
		}
		say("%s\n", t.Text)
	}
	return sc.Err()
}

// isTerminal is true for a character device (a tty), without pulling in x/term.
func isTerminal(f *os.File) bool {
	st, err := f.Stat()
	return err == nil && st.Mode()&os.ModeCharDevice != 0
}
