// Package approval is how a side effect waits for the owner's yes (RFC 0004).
//
// An action the model asks for is stored, hashed and shown to the owner with a code. The
// code is generated here and matched here: the model never sees it, and text inside an email
// or a web page can't supply it, because only messages from an authenticated owner channel
// reach ParseReply. What runs is the stored input, never the summary the owner read; the
// hash shown with the summary ties the two together.
//
// Everything one turn asks for is one batch under one code, so answering one approval can't
// leave the rest of the same request to expire unnoticed. Each item is still its own row,
// claimed, hash-checked and logged on its own.
package approval

import (
	"crypto/rand"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

const (
	alphabet = "ACDEFHJKMNPRTVWXY3479" // no 0/O, 1/I/L, 2/Z, 5/S, 6/G, 8/B
	letters  = "ACDEFHJKMNPRTVWXY"
	digits   = "3479"
	codeLen  = 4
)

// NewCode returns a fresh code. It always holds a letter and a digit, so it can't be an
// ordinary word: codes are matched anywhere in a message, and "ok see you next YEAR" must
// never approve anything.
func NewCode() string {
	for {
		b := make([]byte, codeLen)
		for i := range b {
			b[i] = alphabet[randInt(len(alphabet))]
		}
		s := string(b)
		if strings.ContainsAny(s, letters) && strings.ContainsAny(s, digits) {
			return s
		}
	}
}

// randInt is a uniform random number in [0, n), from the system's CSPRNG.
func randInt(n int) int {
	// Rejection sampling: discard the top of the byte range that would bias the result.
	limit := 256 - 256%n
	var b [1]byte
	for {
		if _, err := rand.Read(b[:]); err != nil {
			panic("approval: no system randomness: " + err.Error())
		}
		if int(b[0]) < limit {
			return int(b[0]) % n
		}
	}
}

// Selection is which items of a batch a reply approves: all but Except, or just Only.
// Numbers count from 1.
type Selection struct {
	Except []int
	Only   []int
}

// Verdict is what a reply means.
type Verdict int

const (
	Approve Verdict = iota
	Decline
	// Mismatch looks like an answer to an approval, but its code isn't an open one (a typo,
	// an expired code). It never approves.
	Mismatch
	// Several names more than one open code.
	Several
)

// Reply is a recognised answer to an approval.
type Reply struct {
	Verdict Verdict
	Code    string     // "" for a bare yes or no: the caller decides what it answers
	Pick    *Selection // nil for the whole batch
}

const nums = `(\d+\b(?:(?:\s*,\s*|\s+and\s+|\s*&\s*|\s+)\d+\b)*)`

var (
	declineWord = regexp.MustCompile(`(?i)\b(no|nope|n|deny|denied|decline|declined|cancel|don['’]?t|reject|stop)\b`)
	approveWord = regexp.MustCompile(`(?i)\b(yes|y|yep|yeah|yup|ok|okay|k|approve|approved|confirm|confirmed|sure|go|ship)\b`)
	exceptRe    = regexp.MustCompile(`(?i)\b(?:except|but not|skip|without|minus)\s+(?:items?\s*|#)?` + nums)
	onlyRe      = regexp.MustCompile(`(?i)\b(?:only|just)\s+(?:items?\s*|#)?` + nums)
	// The whole of a short reply that answers without a code ("no thanks" isn't one).
	bareRe   = regexp.MustCompile(`(?i)^\s*(yes|y|approve|confirm|ok|no|n|decline|cancel|deny)\b[\s,.:!-]*([ACDEFHJKMNPRTVWXY3479]{4})?\s*[.!]?\s*$`)
	bareNo   = regexp.MustCompile(`(?i)^(no|n|decline|cancel|deny)$`)
	tokenRe  = regexp.MustCompile(`[A-Za-z0-9]+`)
	numberRe = regexp.MustCompile(`\d+`)
	fillerRe = regexp.MustCompile(`[\s\pP]+`)
)

func numbers(s string) []int {
	var out []int
	for _, m := range numberRe.FindAllString(s, -1) {
		if n, err := strconv.Atoi(m); err == nil {
			out = append(out, n)
		}
	}
	return out
}

// oneOff reports whether a and b are one edit apart: a substitution, insertion, deletion or
// swap of two neighbours.
func oneOff(a, b string) bool {
	if a == b || len(a)-len(b) > 1 || len(b)-len(a) > 1 {
		return false
	}
	if len(a) == len(b) {
		var diff []int
		for i := range a {
			if a[i] != b[i] {
				diff = append(diff, i)
			}
		}
		if len(diff) == 1 {
			return true
		}
		return len(diff) == 2 && diff[1] == diff[0]+1 && a[diff[0]] == b[diff[1]] && a[diff[1]] == b[diff[0]]
	}
	short, long := a, b
	if len(a) > len(b) {
		short, long = b, a
	}
	for i := range long {
		if long[:i]+long[i+1:] == short {
			return true
		}
	}
	return false
}

// ParseReply recognises an answer to an approval. open is the codes waiting now.
//
// An open code counts anywhere in the message, in any case, as a whole word; it approves
// with a yes-word or when it's all there is, and a no-word anywhere makes it a refusal.
// Something one edit away from an open code, or a yes/no with a code that isn't open, is a
// Mismatch and never approves. A bare yes/no, with no code at all, comes back with an empty
// Code for the caller to place. ok is false when the text is ordinary conversation.
func ParseReply(text string, open []string) (r Reply, ok bool) {
	codes := map[string]bool{}
	for _, c := range open {
		codes[strings.ToUpper(c)] = true
	}
	tokens := tokenRe.FindAllString(text, -1)
	var hits []string
	seen := map[string]bool{}
	for _, t := range tokens {
		if u := strings.ToUpper(t); codes[u] && !seen[u] {
			seen[u] = true
			hits = append(hits, u)
		}
	}
	if len(hits) > 1 {
		return Reply{Verdict: Several}, true
	}
	declines := declineWord.MatchString(text)
	approves := approveWord.MatchString(text)
	if len(hits) == 1 {
		code := hits[0]
		if declines {
			return Reply{Verdict: Decline, Code: code}, true
		}
		rest := regexp.MustCompile(`(?i)\b`+code+`\b`).ReplaceAllString(text, " ")
		var pick *Selection
		ex, only := exceptRe.FindStringSubmatch(rest), onlyRe.FindStringSubmatch(rest)
		if ex != nil || only != nil {
			pick = &Selection{}
			if ex != nil {
				pick.Except = numbers(ex[1])
			}
			if only != nil {
				pick.Only = numbers(only[1])
			}
		}
		// "KPA3" or "KPA3 except 2" on its own approves; "what's KPA3 for?" is conversation.
		left := fillerRe.ReplaceAllString(onlyRe.ReplaceAllString(exceptRe.ReplaceAllString(rest, " "), " "), "")
		if !approves && left != "" {
			return Reply{}, false
		}
		return Reply{Verdict: Approve, Code: code, Pick: pick}, true
	}
	// A near miss only counts when it looks meant as a code (it has a digit, as every code
	// does) or comes with a yes or no, so an ordinary word a letter off a code stays conversation.
	for _, t := range tokens {
		if len(t) < 3 || len(t) > 5 || !(approves || declines || strings.ContainsAny(t, "0123456789")) {
			continue
		}
		for c := range codes {
			if oneOff(strings.ToUpper(t), c) {
				return Reply{Verdict: Mismatch}, true
			}
		}
	}
	m := bareRe.FindStringSubmatch(text)
	if m == nil {
		return Reply{}, false
	}
	if m[2] != "" {
		return Reply{Verdict: Mismatch}, true
	}
	if bareNo.MatchString(m[1]) {
		return Reply{Verdict: Decline}, true
	}
	return Reply{Verdict: Approve}, true
}

// Select splits a batch into the items a pick approves and the ones it leaves out. A bad
// pick is an error and nothing is partial.
func Select(items []Action, pick *Selection) (chosen, skipped []Action, err error) {
	if pick == nil {
		return items, nil, nil
	}
	n := len(items)
	if pick.Except != nil && pick.Only != nil {
		return nil, nil, fmt.Errorf(`Use "except" or "only", not both.`)
	}
	named := pick.Except
	if pick.Only != nil {
		named = pick.Only
	}
	in := map[int]bool{}
	for _, x := range named {
		if x < 1 || x > n {
			return nil, nil, fmt.Errorf("That approval has %d item%s; there's no item %d. Nothing was done.", n, plural(n), x)
		}
		in[x] = true
	}
	for _, a := range items {
		if in[a.Item] == (pick.Only != nil) {
			chosen = append(chosen, a)
		} else {
			skipped = append(skipped, a)
		}
	}
	if len(chosen) == 0 {
		code := ""
		if n > 0 {
			code = items[0].Code
		}
		return nil, nil, fmt.Errorf(`That leaves nothing to approve. Reply "no %s" to cancel it.`, code)
	}
	return chosen, skipped, nil
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}
