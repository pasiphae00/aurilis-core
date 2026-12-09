package approval

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/pasiphae00/pasiphae-aurilis/internal/store"
)

func TestNewCode(t *testing.T) {
	for range 500 {
		c := NewCode()
		if len(c) != 4 || !strings.ContainsAny(c, letters) || !strings.ContainsAny(c, digits) || strings.Trim(c, alphabet) != "" {
			t.Fatalf("bad code %q", c)
		}
	}
}

func TestParseReply(t *testing.T) {
	open := []string{"K7RA", "M3XT"}
	type want struct {
		ok      bool
		verdict Verdict
		code    string
		pick    string
	}
	cases := map[string]want{
		"yes K7RA":                   {true, Approve, "K7RA", ""},
		"k7ra":                       {true, Approve, "K7RA", ""},
		"ok, K7RA. thanks":           {true, Approve, "K7RA", ""},
		"yes K7RA except 2":          {true, Approve, "K7RA", "except[2]"},
		"K7RA only 1, 3 and 4":       {true, Approve, "K7RA", "only[1 3 4]"},
		"no K7RA":                    {true, Decline, "K7RA", ""},
		"don't do K7RA":              {true, Decline, "K7RA", ""},
		"yes K7RA and M3XT":          {true, Several, "", ""},
		"what's K7RA for?":           {false, 0, "", ""},
		"yes K7RB":                   {true, Mismatch, "", ""}, // one edit away, with a yes
		"K7AR":                       {true, Mismatch, "", ""}, // a swap, and it has a digit
		"yes":                        {true, Approve, "", ""},
		"No.":                        {true, Decline, "", ""},
		"no thanks":                  {false, 0, "", ""},
		"yes ACDE":                   {true, Mismatch, "", ""}, // a code shape that isn't open
		"ok see you next YEAR":       {false, 0, "", ""},
		"sure, send the report over": {false, 0, "", ""},
	}
	for text, w := range cases {
		r, ok := ParseReply(text, open)
		pick := ""
		if r.Pick != nil {
			if r.Pick.Except != nil {
				pick = "except" + strings.ReplaceAll(strings.Trim(strings.Join(strings.Fields(strings.Trim(jsonOf(r.Pick.Except), "[]")), " "), ","), ",", " ")
				pick = "except[" + strings.TrimPrefix(pick, "except") + "]"
			}
			if r.Pick.Only != nil {
				pick = "only[" + strings.ReplaceAll(strings.Trim(jsonOf(r.Pick.Only), "[]"), ",", " ") + "]"
			}
		}
		if ok != w.ok || (ok && (r.Verdict != w.verdict || r.Code != w.code || pick != w.pick)) {
			t.Errorf("ParseReply(%q) = %+v pick=%q ok=%v, want %+v", text, r, pick, ok, w)
		}
	}
}

func jsonOf(v any) string { b, _ := json.Marshal(v); return string(b) }

func TestCanonicalAndHash(t *testing.T) {
	a, err := Canonical(json.RawMessage(`{"b": 1.50, "a": {"y": "<x>", "x": [2, 1]}}`))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := Canonical(json.RawMessage(`{"a":{"x":[2,1],"y":"<x>"},"b":1.50}`))
	if string(a) != string(b) || string(a) != `{"a":{"x":[2,1],"y":"<x>"},"b":1.50}` {
		t.Fatalf("canonical forms differ or lost precision: %s vs %s", a, b)
	}
	if Hash("t", a) == Hash("u", a) {
		t.Fatal("the tool name must be part of the hash")
	}
}

func TestTextWarnsAndClips(t *testing.T) {
	long := strings.Repeat("x", 500)
	in, _ := Canonical(json.RawMessage(`{"to":"bob@pаypal.com","body":"` + long + `"}`))
	got := Text("mail_send", in, "To: bob@pаypal.com\n\n"+long)
	for _, want := range []string{"lookalike", "(200 more chars)", "Action " + ShortHash(Hash("mail_send", in))} {
		if !strings.Contains(got, want) {
			t.Errorf("Text missing %q in:\n%s", want, got)
		}
	}
}

func TestStoreLifecycle(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s := NewStore(db)
	now := time.UnixMilli(1_700_000_000_000)
	in := json.RawMessage(`{"n":1}`)

	a1, err := s.Add(ctx, now, "t", in, "one", "")
	if err != nil {
		t.Fatal(err)
	}
	a2, _ := s.Add(ctx, now.Add(time.Minute), "t", json.RawMessage(`{"n":2}`), "two", a1.Code)
	if a2.Code != a1.Code || a2.Batch != a1.Batch || a2.Item != 2 || !a2.ExpiresAt.Equal(a1.ExpiresAt) {
		t.Fatalf("second item didn't join the batch: %+v vs %+v", a2, a1)
	}
	if d, _ := s.Duplicate(ctx, now, Hash("t", in)); d == nil || d.ID != a1.ID {
		t.Fatalf("duplicate not found: %+v", d)
	}

	// One claim wins; a second can't.
	if ok, _ := s.Claim(ctx, now, a1.ID, Running); !ok {
		t.Fatal("first claim failed")
	}
	if ok, _ := s.Claim(ctx, now, a1.ID, Running); ok {
		t.Fatal("an action was claimed twice")
	}
	if err := s.Finish(ctx, now, a1.ID, Done, "ok"); err != nil {
		t.Fatal(err)
	}

	// The rest of the batch lapses once, and is reported once.
	late := now.Add(TTL + time.Second)
	if ok, _ := s.Claim(ctx, late, a2.ID, Running); ok {
		t.Fatal("an expired action was claimed")
	}
	exp, _ := s.TakeExpired(ctx, late)
	if len(exp) != 1 || len(exp[0]) != 1 || exp[0][0].ID != a2.ID {
		t.Fatalf("expired = %+v", exp)
	}
	if again, _ := s.TakeExpired(ctx, late); len(again) != 0 {
		t.Fatal("an expiry was reported twice")
	}

	// A new batch never reuses the number; an interrupted run is failed, not retried.
	a3, _ := s.Add(ctx, late, "t", in, "three", a1.Code)
	if a3.Batch == a1.Batch || a3.Code == a1.Code {
		t.Fatalf("a finished batch was reopened: %+v", a3)
	}
	s.Claim(ctx, late, a3.ID, Running)
	lost, _ := s.Interrupted(ctx, late)
	if len(lost) != 1 || lost[0].ID != a3.ID {
		t.Fatalf("interrupted = %+v", lost)
	}
	if p, _ := s.Pending(ctx, late); len(p) != 0 {
		t.Fatalf("still pending: %+v", p)
	}
}

func TestSelect(t *testing.T) {
	items := []Action{{Item: 1, Code: "K7RA"}, {Item: 2}, {Item: 3}}
	c, sk, err := Select(items, &Selection{Except: []int{2}})
	if err != nil || len(c) != 2 || len(sk) != 1 || sk[0].Item != 2 {
		t.Fatalf("except: %v %v %v", c, sk, err)
	}
	if _, _, err := Select(items, &Selection{Only: []int{4}}); err == nil {
		t.Fatal("an item that doesn't exist must be an error")
	}
	if _, _, err := Select(items, &Selection{Except: []int{1, 2, 3}}); err == nil {
		t.Fatal("approving nothing must be an error")
	}
}
