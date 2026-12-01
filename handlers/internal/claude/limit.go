package claude

import (
	"regexp"
	"strconv"
	"strings"
	"time"
)

// EnvAccount names the Claude account the handler runs as, for the scope of
// a usage limit it reports: claude:<account>, or claude:default when unset
// (v0.2 plan D13, agent-loop work plan #178 D13).
const EnvAccount = "AGENT_LOOP_CLAUDE_ACCOUNT"

// Limit is Claude Code stopping at its usage or rate limit. RetryAt is
// when the limit resets, or zero when the output doesn't say.
type Limit struct {
	RetryAt time.Time
}

var (
	// limitEpochRe is the older form: "Claude AI usage limit reached|<unix seconds>".
	limitEpochRe = regexp.MustCompile(`(?i)usage limit reached\|(\d{9,11})`)
	// limitRe is any limit message.
	limitRe = regexp.MustCompile(`(?i)(usage limit|rate limit|rate_limit|limit reached|hit your limit|limit will reset)`)
	// resetsRe is "resets 3pm", "resets 3:30pm (Europe/London)".
	resetsRe = regexp.MustCompile(`(?i)resets?(?: at)? (\d{1,2})(?::(\d{2}))?\s*(am|pm)(?:\s*\(([A-Za-z_]+(?:/[A-Za-z_+\-]+)*)\))?`)
)

// ParseLimit reads a usage or rate limit from claude's output, and its
// reset time when the output gives one (work plan #178 D13). A clock time
// with no date is the next such time after now, in the named zone or
// local time. It returns nil when the output shows no limit.
func ParseLimit(out []byte, now time.Time) *Limit {
	s := string(out)
	if m := limitEpochRe.FindStringSubmatch(s); m != nil {
		if n, err := strconv.ParseInt(m[1], 10, 64); err == nil {
			return &Limit{RetryAt: time.Unix(n, 0).UTC()}
		}
	}
	if !limitRe.MatchString(s) {
		return nil
	}
	l := &Limit{}
	m := resetsRe.FindStringSubmatch(s)
	if m == nil {
		return l
	}
	h, _ := strconv.Atoi(m[1])
	mins := 0
	if m[2] != "" {
		mins, _ = strconv.Atoi(m[2])
	}
	if h < 1 || h > 12 || mins > 59 {
		return l
	}
	if h == 12 {
		h = 0
	}
	if strings.EqualFold(m[3], "pm") {
		h += 12
	}
	loc := time.Local
	if m[4] != "" {
		z, err := time.LoadLocation(m[4])
		if err != nil {
			return l
		}
		loc = z
	}
	n := now.In(loc)
	t := time.Date(n.Year(), n.Month(), n.Day(), h, mins, 0, 0, loc)
	if !t.After(n) {
		t = t.AddDate(0, 0, 1)
	}
	l.RetryAt = t
	return l
}

// Scope is the limited scope this handler reports: claude:<account>.
func Scope(getenv func(string) string) string {
	s := "claude:default"
	if a := strings.Join(strings.Fields(getenv(EnvAccount)), "_"); a != "" {
		s = "claude:" + a
	}
	// Cut at 200 characters, as contract.MaxScope counts them, never
	// inside a multibyte one.
	if r := []rune(s); len(r) > 200 {
		s = string(r[:200])
	}
	return s
}
