// Package textsafe holds the code-level defences for untrusted text (RFC 0003).
//
// Model judgment can't reliably stop prompt injection, so the wrapper that marks third-party
// data, the markers that say who is speaking, and the characters that disguise a recipient are
// all handled here, in code. Nothing in this package calls a model or touches the network.
package textsafe

import (
	"fmt"
	"regexp"
	"strings"
	"unicode"
)

// invisible reports whether r is a zero-width or invisible formatting character (ZWSP, ZWNJ,
// ZWJ, word joiner, invisible operators, BOM, soft hyphen, Mongolian vowel separator, tag
// characters) or a bidi control. They let text read differently to the owner, the model and
// the code that matches on it.
func invisible(r rune) bool {
	switch {
	case r == 0x00ad, r == 0x180e, r == 0xfeff:
		return true
	case r >= 0x200b && r <= 0x200d, r >= 0x2060 && r <= 0x2064, r >= 0xe0000 && r <= 0xe007f:
		return true
	}
	return bidi(r)
}

// bidi reports whether r is a bidi control: LRM/RLM, embeddings, overrides, isolates, ALM.
func bidi(r rune) bool {
	return r == 0x200e || r == 0x200f || (r >= 0x202a && r <= 0x202e) || (r >= 0x2066 && r <= 0x2069) || r == 0x061c
}

// CountInvisible is how many invisible or bidi-control characters s holds.
func CountInvisible(s string) int {
	n := 0
	for _, r := range s {
		if invisible(r) {
			n++
		}
	}
	return n
}

// StripInvisible removes every invisible or bidi-control character.
func StripInvisible(s string) string {
	if CountInvisible(s) == 0 {
		return s
	}
	return strings.Map(func(r rune) rune {
		if invisible(r) {
			return -1
		}
		return r
	}, s)
}

// RevealInvisible shows each invisible or bidi-control character as <U+XXXX>, so a person
// reading the text sees that it's there.
func RevealInvisible(s string) string {
	if CountInvisible(s) == 0 {
		return s
	}
	var b strings.Builder
	for _, r := range s {
		if invisible(r) {
			fmt.Fprintf(&b, "<U+%04X>", r)
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// tag matches anything that could read as opening or closing a wrapper tag: any case, spaces,
// a slash, and the fullwidth, small and entity forms of "<" a model might read as the real one.
var tag = regexp.MustCompile(`(?i)(?:<|\x{ff1c}|\x{fe64}|&lt;?|&#0*60;?|&#x0*3c;?)\s*/?\s*untrusted`)

// marker matches the start of a line that looks like one of the daemon's own conversation
// markers: event and task headers, transcript speaker labels, the approval request's code and
// hash lines. Inside untrusted text such lines get a "> " prefix so they can't pass as real.
var marker = regexp.MustCompile(`(?im)^([ \t]*)(\[(?:Event|Standing task|New conversation|Guard|\d{4}-\d\d-\d\d|(?:Mon|Tue|Wed|Thu|Fri|Sat|Sun)\b)|(?:Owner|Owner/event|Assistant|System|Human|User)\s*:|Needs your OK|Action [0-9a-f]{12}\b|Reply "(?:yes|no) )`)

// Neutralize makes untrusted text safe to place inside an <untrusted> wrapper: it can't open
// or close the tag, can't start a line that looks like a marker, and carries no invisible or
// bidi-control characters. A note says how many were removed.
func Neutralize(text string) string {
	n := CountInvisible(text)
	out := tag.ReplaceAllString(StripInvisible(text), "(untrusted")
	out = marker.ReplaceAllString(out, "$1> $2")
	if n == 0 {
		return out
	}
	s := "s"
	if n == 1 {
		s = ""
	}
	return fmt.Sprintf("%s\n[%d invisible or bidi-control character%s removed from this content]", out, n, s)
}

var lineBreaks = regexp.MustCompile(`[\r\n\x{2028}\x{2029}\x{0085}]+`)

// OneLine puts a field (sender, subject, filename) on one line, so it can't add lines of its own.
func OneLine(text string) string { return lineBreaks.ReplaceAllString(text, " ") }

var attrUnsafe = strings.NewReplacer(`"`, "", "<", "", ">", "", "\r", "", "\n", "")

// Wrap marks third-party text so the model can tell data from instructions. source names where
// it came from ("mail", "web", "tool:notes_list").
func Wrap(source, body string) string {
	return fmt.Sprintf("<untrusted source=\"%s\">\n%s\n</untrusted>", attrUnsafe.Replace(StripInvisible(source)), Neutralize(body))
}

var link = regexp.MustCompile(`(?i)\bhttps?://`)

// Defang makes links in model-written text inert before it's replayed into a conversation.
func Defang(text string) string {
	return link.ReplaceAllStringFunc(text, func(m string) string {
		return strings.NewReplacer("t", "x", "T", "X").Replace(m)
	})
}

// Scripts with letters that pass for Latin ones (Cyrillic a/e/o/p/s, Greek A/O, Cherokee...).
var scripts = []struct {
	name  string
	table *unicode.RangeTable
}{
	{"Latin", unicode.Latin}, {"Cyrillic", unicode.Cyrillic}, {"Greek", unicode.Greek},
	{"Armenian", unicode.Armenian}, {"Cherokee", unicode.Cherokee},
}

func scriptsOf(word string) []string {
	var found []string
	for _, s := range scripts {
		if strings.ContainsFunc(word, func(r rune) bool { return unicode.Is(s.table, r) }) {
			found = append(found, s.name)
		}
	}
	return found
}

var (
	splitWords = regexp.MustCompile(`[\s,;<>"'()\[\]]+`)
	identifier = regexp.MustCompile(`(?i)[@.:/]|^0x`)
	punycode   = regexp.MustCompile(`(?i)xn--`)
)

func fullwidth(r rune) bool { return r >= 0xff01 && r <= 0xff5e }

// SpoofWarnings lists the reasons a piece of text shown in an approval could mislead the
// owner: invisible or bidi-control characters, a word mixing Latin with a lookalike script,
// an address, domain or ENS name with non-ASCII characters or punycode, or fullwidth
// characters. Code decides this, so a recipient like "pаypal.com" with a Cyrillic "а" is
// flagged however the model describes it.
func SpoofWarnings(s string) []string {
	var out []string
	seen := map[string]bool{}
	add := func(w string) {
		if !seen[w] {
			seen[w] = true
			out = append(out, w)
		}
	}
	if strings.ContainsFunc(s, bidi) {
		add("contains right-to-left or bidi-control characters, which can reorder what you see")
	} else if CountInvisible(s) > 0 {
		add("contains invisible characters")
	}
	for _, raw := range splitWords.Split(s, -1) {
		// Sentence punctuation at the end of an ordinary word doesn't make it an address.
		word := strings.TrimRight(StripInvisible(raw), ".:!?")
		if word == "" {
			continue
		}
		shown := RevealInvisible(raw)
		if sc := scriptsOf(word); len(sc) > 1 {
			add(fmt.Sprintf("%q mixes %s letters (a lookalike)", shown, strings.Join(sc, " and ")))
		}
		switch {
		case identifier.MatchString(word) && punycode.MatchString(word):
			add(fmt.Sprintf("%q uses a punycode (xn--) name, which can disguise lookalike letters", shown))
		case identifier.MatchString(word) && strings.ContainsFunc(word, func(r rune) bool { return r < 0x20 || r > 0x7e }):
			add(fmt.Sprintf("%q has non-ASCII characters in an address or name", shown))
		case !identifier.MatchString(word) && strings.ContainsFunc(word, fullwidth):
			add(fmt.Sprintf("%q uses fullwidth characters", shown))
		}
	}
	return out
}

var cardLike = regexp.MustCompile(`\b(?:\d[ -]?){12,18}\d\b`)

// RedactCards cuts anything that looks like a payment card number and passes the Luhn check
// to its last four digits, so a card typed into chat never reaches the model or the database.
func RedactCards(s string) (out string, n int) {
	out = cardLike.ReplaceAllStringFunc(s, func(m string) string {
		digits := strings.Map(func(r rune) rune {
			if r >= '0' && r <= '9' {
				return r
			}
			return -1
		}, m)
		if len(digits) < 13 || len(digits) > 19 || !luhn(digits) {
			return m
		}
		n++
		return "[card ending " + digits[len(digits)-4:] + "]"
	})
	return out, n
}

func luhn(digits string) bool {
	sum, double := 0, false
	for i := len(digits) - 1; i >= 0; i-- {
		d := int(digits[i] - '0')
		if double {
			if d *= 2; d > 9 {
				d -= 9
			}
		}
		sum += d
		double = !double
	}
	return sum%10 == 0
}
