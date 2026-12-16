package cli

import (
	"crypto/rand"
	"encoding/hex"
	"io"
	"os"
	"regexp"
	"strings"

	"github.com/pasiphae00/aurilis-core/internal/textsafe"
)

// Colour is the command line's own, and only its own. Everything printed goes through
// plain, which removes every control character, so nothing the daemon sends can colour
// text or do anything else to the terminal. The command's own styling gets past it by
// carrying a mark made of a random word chosen when the program starts: text that came
// from anywhere else can't contain it.

// mark opens and closes a style request inside text on its way to plain.
var mark = func() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic("cli: no randomness: " + err.Error())
	}
	return "\x00" + hex.EncodeToString(b[:]) + ":"
}()

var styled = regexp.MustCompile(regexp.QuoteMeta(mark) + `([0-9;]{1,5})\x00`)

// paint styles text when it is on. Off, every method returns its argument.
type paint bool

func (p paint) style(code, s string) string {
	if !p || s == "" {
		return s
	}
	return mark + code + "\x00" + s + mark + "0\x00"
}

func (p paint) bold(s string) string   { return p.style("1", s) }
func (p paint) dim(s string) string    { return p.style("2", s) }
func (p paint) red(s string) string    { return p.style("31", s) }
func (p paint) green(s string) string  { return p.style("32", s) }
func (p paint) yellow(s string) string { return p.style("33", s) }
func (p paint) cyan(s string) string   { return p.style("36", s) }
func (p paint) title(s string) string  { return p.style("1;36", s) }
func (p paint) alert(s string) string  { return p.style("1;33", s) }

// plain writes text with control characters taken out, so an escape sequence in a reply,
// a note or an error can't move the cursor, change the title or rewrite the screen. The
// one thing it lets through is this program's own styling, when colour is on.
type plain struct {
	w      io.Writer
	colour bool
}

func (p plain) Write(b []byte) (int, error) {
	s := string(b)
	var out strings.Builder
	for {
		m := styled.FindStringSubmatchIndex(s)
		if m == nil {
			break
		}
		out.WriteString(textsafe.Display(s[:m[0]]))
		if p.colour {
			out.WriteString("\x1b[" + s[m[2]:m[3]] + "m")
		}
		s = s[m[1]:]
	}
	out.WriteString(textsafe.Display(s))
	if _, err := io.WriteString(p.w, out.String()); err != nil {
		return 0, err
	}
	return len(b), nil
}

// colours decides whether w gets colour: a terminal does, unless NO_COLOR is set or the
// terminal says it can't. force is --color or --no-color, which settle it either way.
func colours(w io.Writer, env func(string) string, force *bool) bool {
	if force != nil {
		return *force
	}
	if env("NO_COLOR") != "" || env("TERM") == "dumb" {
		return false
	}
	f, ok := w.(*os.File)
	return ok && isTerminal(f)
}
