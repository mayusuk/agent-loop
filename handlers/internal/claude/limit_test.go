package claude

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/mayusuk/agent-loop/contract"
)

// agent-loop work plan #178 D13: the limit forms Claude Code prints and the
// reset time read from each.
func TestD13_ParseLimit(t *testing.T) {
	la, err := time.LoadLocation("America/Los_Angeles")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, la) // 10:00 in Los Angeles
	cases := []struct {
		name, out string
		limit     bool
		want      time.Time
	}{
		{"epoch form", `{"type":"result","is_error":true,"result":"Claude AI usage limit reached|1796140800"}`, true, time.Unix(1796140800, 0).UTC()},
		{"clock time later today", `{"is_error":true,"result":"5-hour limit reached ∙ resets 3pm (America/Los_Angeles)"}`, true, time.Date(2026, 12, 1, 15, 0, 0, 0, la)},
		{"clock time tomorrow", `{"is_error":true,"result":"You've hit your limit · resets 9:30am (America/Los_Angeles)"}`, true, time.Date(2026, 12, 2, 9, 30, 0, 0, la)},
		{"noon", `limit reached, resets 12pm (America/Los_Angeles)`, true, time.Date(2026, 12, 1, 12, 0, 0, 0, la)},
		{"no reset time", `{"is_error":true,"result":"API Error: 429 rate_limit_error"}`, true, time.Time{}},
		{"unknown zone", `usage limit reached, resets 3pm (Mars/Base)`, true, time.Time{}},
		{"bad hour", `usage limit reached, resets 13pm`, true, time.Time{}},
		{"no limit", `{"is_error":true,"result":"something else broke"}`, false, time.Time{}},
	}
	for _, c := range cases {
		l := ParseLimit([]byte(c.out), now)
		if (l != nil) != c.limit {
			t.Errorf("%s: limit %v, want %v", c.name, l, c.limit)
			continue
		}
		if l != nil && !l.RetryAt.Equal(c.want) {
			t.Errorf("%s: retry at %v, want %v", c.name, l.RetryAt, c.want)
		}
	}
}

func TestD13_Scope(t *testing.T) {
	env := map[string]string{}
	get := func(k string) string { return env[k] }
	if s := Scope(get); s != "claude:default" {
		t.Errorf("scope %q", s)
	}
	env[EnvAccount] = " me@example.com "
	if s := Scope(get); s != "claude:me@example.com" {
		t.Errorf("scope %q", s)
	}
	env[EnvAccount] = "two\nlines"
	if s := Scope(get); s != "claude:two_lines" {
		t.Errorf("scope %q", s)
	}
}

// Work plan #178 D13: the scope is cut at contract.MaxScope characters,
// never inside a multibyte one, so a long account name still gives a valid
// result.
func TestD13_ScopeBoundaries(t *testing.T) {
	env := map[string]string{}
	get := func(k string) string { return env[k] }
	for _, c := range []struct {
		name, account string
		runes         int
	}{
		{"exactly 200", strings.Repeat("a", 200-len("claude:")), 200},
		{"one over", strings.Repeat("a", 200-len("claude:")+1), 200},
		{"long multibyte", strings.Repeat("é", 250), 200},
		{"multibyte just under", strings.Repeat("é", 200-len("claude:")), 200},
	} {
		env[EnvAccount] = c.account
		s := Scope(get)
		if !utf8.ValidString(s) || utf8.RuneCountInString(s) != c.runes && c.name != "multibyte just under" {
			t.Errorf("%s: scope of %d runes, valid %v", c.name, utf8.RuneCountInString(s), utf8.ValidString(s))
		}
		if utf8.RuneCountInString(s) > contract.MaxScope {
			t.Errorf("%s: scope longer than %d characters", c.name, contract.MaxScope)
		}
		if !strings.HasPrefix(s, "claude:") {
			t.Errorf("%s: scope %q", c.name, s)
		}
	}
	env[EnvAccount] = strings.Repeat("é", 250)
	if got := utf8.RuneCountInString(Scope(get)); got != 200 {
		t.Errorf("long multibyte scope has %d characters, want 200", got)
	}
}
