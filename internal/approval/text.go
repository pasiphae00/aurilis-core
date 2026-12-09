package approval

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/pasiphae00/pasiphae-aurilis/internal/textsafe"
)

// Canonical is input in the one form that is stored, hashed and run: keys sorted, no
// insignificant space, numbers exactly as written. The same arguments in any order
// canonicalise the same.
func Canonical(input json.RawMessage) (json.RawMessage, error) {
	dec := json.NewDecoder(bytes.NewReader(input))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, fmt.Errorf("approval: input is not JSON: %w", err)
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

// Hash identifies an exact action: the tool and its canonical input.
func Hash(tool string, canonical json.RawMessage) string {
	h := sha256.New()
	h.Write([]byte(tool))
	h.Write([]byte{'\n'})
	h.Write(canonical)
	return hex.EncodeToString(h.Sum(nil))
}

// ShortHash is the part of a hash shown to the owner.
func ShortHash(hash string) string { return hash[:12] }

const (
	fieldMax    = 300
	maxWarnings = 6
)

// stringsIn collects every string value in v.
func stringsIn(v any, out *[]string) {
	switch x := v.(type) {
	case string:
		*out = append(*out, x)
	case []any:
		for _, e := range x {
			stringsIn(e, out)
		}
	case map[string]any:
		for _, e := range x {
			stringsIn(e, out)
		}
	}
}

// Warnings lists lookalike risks anywhere in what runs (the input) or what the owner reads
// (the summary).
func Warnings(input json.RawMessage, summary string) []string {
	texts := []string{summary}
	var v any
	if json.Unmarshal(input, &v) == nil {
		stringsIn(v, &texts)
	}
	var all []string
	seen := map[string]bool{}
	for _, t := range texts {
		for _, w := range textsafe.SpoofWarnings(t) {
			if !seen[w] {
				seen[w] = true
				all = append(all, w)
			}
		}
	}
	if len(all) > maxWarnings {
		all = append(all[:maxWarnings:maxWarnings], fmt.Sprintf("and %d more", len(all)-maxWarnings))
	}
	return all
}

// clipFields cuts every long input string where the summary quotes it to its first 300
// characters, saying how much was left out. Longest first, so a field that contains another
// is cut as itself. The approval goes to a chat, so a long payload is summarised, not pasted.
func clipFields(summary string, input json.RawMessage) string {
	var v any
	if json.Unmarshal(input, &v) != nil {
		return summary
	}
	var all []string
	stringsIn(v, &all)
	var long []string
	for _, s := range all {
		if len([]rune(s)) > fieldMax {
			long = append(long, s)
		}
	}
	for i := range long { // insertion sort by length, longest first: these lists are tiny
		for j := i; j > 0 && len(long[j]) > len(long[j-1]); j-- {
			long[j], long[j-1] = long[j-1], long[j]
		}
	}
	for _, s := range long {
		r := []rune(s)
		cut := fmt.Sprintf("%s... (%d more chars)", string(r[:fieldMax]), len(r)-fieldMax)
		summary = strings.ReplaceAll(summary, s, cut)
	}
	return summary
}

// Text is what the owner reads for one action: the tool's summary with long fields cut and
// invisible characters shown, any lookalike warnings, and the action's short hash.
func Text(tool string, canonical json.RawMessage, summary string) string {
	var b strings.Builder
	b.WriteString(textsafe.RevealInvisible(clipFields(summary, canonical)))
	if w := Warnings(canonical, summary); len(w) > 0 {
		b.WriteString("\n⚠️ Check carefully, this may be a lookalike:")
		for _, x := range w {
			b.WriteString("\n- " + x)
		}
	}
	b.WriteString("\nAction " + ShortHash(Hash(tool, canonical)))
	return b.String()
}

// Item is one action as listed in an approval request.
type Item struct {
	Summary string // from Text
	Note    string // a guard's warning, shown under the summary
}

// Request is the message that asks the owner to approve a batch. One item looks plain;
// several are numbered, each with its full summary, so a high-risk item in a batch is as
// plain to see as it would be alone. expires is when the batch lapses, already formatted.
func Request(code string, items []Item, expires string) string {
	exp := "Expires " + expires + "."
	if len(items) == 1 {
		a := items[0]
		note := ""
		if a.Note != "" {
			note = "\n\n" + a.Note
		}
		return fmt.Sprintf("🔐 Needs your OK (code %s)\n%s%s\n\nReply \"yes %s\" to go ahead or \"no %s\" to cancel. %s", code, a.Summary, note, code, code, exp)
	}
	indent := func(s string) string { return strings.ReplaceAll(s, "\n", "\n   ") }
	var list []string
	for i, a := range items {
		s := fmt.Sprintf("%d. %s", i+1, indent(a.Summary))
		if a.Note != "" {
			s += "\n   " + indent(a.Note)
		}
		list = append(list, s)
	}
	n := len(items)
	return fmt.Sprintf("🔐 Needs your OK for %d actions (code %s)\n\n%s\n\nReply \"yes %s\" for all %d, \"yes %s except 2\" or \"yes %s only 1 3\" for some, or \"no %s\" to cancel all. %s",
		n, code, strings.Join(list, "\n\n"), code, n, code, code, code, exp)
}
