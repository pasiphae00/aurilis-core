package cli

import (
	"bytes"
	"io"
	"os"
	"strings"
	"testing"
)

func noEnv(string) string { return "" }

func TestParse(t *testing.T) {
	env := func(k string) string {
		if k == "AURILIS_HOME" {
			return "/h"
		}
		return ""
	}
	cases := []struct {
		args   []string
		name   string
		rest   string
		socket string
	}{
		{nil, "help", "", "/h/control.sock"},
		{[]string{"-h"}, "help", "", "/h/control.sock"},
		{[]string{"--version"}, "version", "", "/h/control.sock"},
		{[]string{"status", "--json"}, "status", "", "/h/control.sock"},
		{[]string{"--socket", "/x.sock", "approve", "K7RA", "except", "2"}, "approve", "K7RA except 2", "/x.sock"},
		{[]string{"--socket=/y.sock", "mode", "smart", "--hours=4"}, "mode", "smart", "/y.sock"},
		{[]string{"--instance", "ann", "status"}, "status", "", "/run/aurilis-ann/control.sock"},
		// What follows chat is the message, dashes and all.
		{[]string{"chat", "-5", "degrees", "--really"}, "chat", "-5 degrees --really", "/h/control.sock"},
	}
	for _, c := range cases {
		got, err := parse(c.args, env)
		if err != nil {
			t.Errorf("parse(%v): %v", c.args, err)
			continue
		}
		if got.name != c.name || strings.Join(got.args, " ") != c.rest || got.socket != c.socket {
			t.Errorf("parse(%v) = %q %q %q", c.args, got.name, got.args, got.socket)
		}
	}
	if got, _ := parse([]string{"mode", "smart", "--hours", "1.5"}, env); got.hours != 1.5 {
		t.Errorf("hours = %v", got.hours)
	}
	if got, _ := parse([]string{"--json", "status"}, env); !got.json {
		t.Error("--json before the command is lost")
	}
	for _, bad := range [][]string{{"status", "--jsno"}, {"--socket"}, {"--instance", "../x", "status"}, {"mode", "--hours", "soon"}} {
		if _, err := parse(bad, env); err == nil {
			t.Errorf("parse(%v) was accepted", bad)
		}
	}
}

// A slip gets one line saying what was wrong and one saying where the help is, not the
// whole help text; a near miss is named.
func TestMistakes(t *testing.T) {
	run := func(args ...string) (string, int) {
		var out, errb bytes.Buffer
		code := Run(append([]string{"--socket", "/nonexistent/aurilis.sock"}, args...), noEnv, strings.NewReader(""), &out, &errb)
		return out.String() + errb.String(), code
	}
	for args, want := range map[string]string{
		"stauts":        `unknown command "stauts". Did you mean "status"?`,
		"aprove K7RA":   `Did you mean "approve"?`,
		"record":        `Did you mean "records"?`,
		"xyzzy":         `unknown command "xyzzy"` + "\n",
		"status --jsno": "unknown option --jsno",
	} {
		got, code := run(strings.Fields(args)...)
		if code != 2 || !strings.Contains(got, want) || strings.Count(got, "\n") != 2 || !strings.Contains(got, "aurilis help") {
			t.Errorf("aurilis %s: exit %d:\n%s", args, code, got)
		}
	}
	if got, code := run("help"); code != 0 || got != Usage {
		t.Errorf("help: exit %d", code)
	}
	// With no daemon the message says so, and says where it looked.
	if got, code := run("status"); code != 1 || !strings.Contains(got, "/nonexistent/aurilis.sock") || !strings.Contains(got, "aurilisd") {
		t.Errorf("no daemon: exit %d: %s", code, got)
	}
	// Every command in the table is in the help, and the reverse.
	for name := range commands {
		if !strings.Contains(Usage, "aurilis "+name) {
			t.Errorf("%q isn't in the help", name)
		}
	}
}

func TestDistance(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want int
	}{{"status", "status", 0}, {"stauts", "status", 1}, {"statu", "status", 1}, {"mode", "node", 1}, {"chat", "checks", 4}, {"", "ab", 2}} {
		if got := distance(c.a, c.b); got != c.want {
			t.Errorf("distance(%q, %q) = %d, want %d", c.a, c.b, got, c.want)
		}
	}
}

func TestOutputCantDriveTheTerminal(t *testing.T) {
	var b bytes.Buffer
	if _, err := (plain{&b, true}).Write([]byte("ok\x1b[2J\x07 \x1b[1mfine\n")); err != nil || b.String() != "ok[2J [1mfine\n" {
		t.Errorf("wrote %q (%v)", b.String(), err)
	}
}

// Colour is this program's own: its styling reaches a terminal, is dropped where colour is
// off, and can't be imitated by text that came from somewhere else.
func TestColourIsOnlyOurs(t *testing.T) {
	write := func(colour bool, s string) string {
		var b bytes.Buffer
		if _, err := (plain{&b, colour}).Write([]byte(s)); err != nil {
			t.Fatal(err)
		}
		return b.String()
	}
	on, off := paint(true), paint(false)
	if got := write(true, on.bold("hi")+" "+on.alert("K7RA")); got != "\x1b[1mhi\x1b[0m \x1b[1;33mK7RA\x1b[0m" {
		t.Errorf("styled = %q", got)
	}
	if got := write(false, on.bold("hi")); got != "hi" {
		t.Errorf("with colour off = %q", got)
	}
	if got := off.red("x") + off.title(""); got != "x" {
		t.Errorf("paint off = %q", got)
	}
	// Someone who guesses the shape of the mark still doesn't have the word in it.
	forged := "\x000123456789abcdef:31\x00red?\x000123456789abcdef:0\x00"
	if got := write(true, forged); strings.Contains(got, "\x1b") || strings.Contains(got, "\x00") {
		t.Errorf("forged styling got through: %q", got)
	}
}

func TestColourChoice(t *testing.T) {
	yes, no := true, false
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	var b bytes.Buffer // not a terminal
	if colours(&b, env(nil), nil) {
		t.Error("colour was sent to something that isn't a terminal")
	}
	if !colours(&b, env(nil), &yes) || colours(&b, env(nil), &no) {
		t.Error("--color and --no-color don't settle it")
	}
	// --json is never coloured, whatever was asked.
	var out, errb bytes.Buffer
	Run([]string{"--color", "--json", "--socket", "/nonexistent/aurilis.sock", "status"}, noEnv, strings.NewReader(""), &out, &errb)
	if !strings.Contains(errb.String(), "\x1b[31maurilis:\x1b[0m") {
		t.Errorf("--color didn't colour the error: %q", errb.String())
	}
	out.Reset()
	Run([]string{"--color", "help"}, noEnv, strings.NewReader(""), &out, &errb)
	if !strings.Contains(out.String(), "\x1b[1mTalk\x1b[0m") || !strings.Contains(out.String(), "\x1b[36maurilis status\x1b[0m") {
		t.Errorf("help isn't styled: %q", out.String()[:200])
	}
}

// A credential piped in comes from a file that isn't a terminal: it is read whole, and
// nothing tries to hide typing that isn't happening.
func TestSecretFromAPipe(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	go func() {
		io.WriteString(w, "tok-123\n")
		w.Close()
	}()
	var out bytes.Buffer
	got, err := readSecret(r, &out, "Value: ")
	if err != nil || got != "tok-123\n" || out.Len() != 0 {
		t.Errorf("readSecret = %q, %v, prompt %q", got, err, out.String())
	}
}
