package profile

import (
	"strings"
	"testing"
	"time"
)

func envMap(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

// Issue #392: the live test clock is refused outside a live test.
func TestIssue392_TheTestClockIsRefusedOutsideLiveMode(t *testing.T) {
	for _, live := range []string{"", "0", "true", "yes"} {
		_, err := LiveClockOffset(envMap(map[string]string{LiveClockEnv: "23h", "AGENT_LOOP_LIVE": live}))
		if err == nil || !strings.Contains(err.Error(), "refused unless AGENT_LOOP_LIVE=1") {
			t.Errorf("AGENT_LOOP_LIVE=%q: %v", live, err)
		}
	}
}

func TestIssue392_TheTestClockInLiveMode(t *testing.T) {
	if d, err := LiveClockOffset(envMap(nil)); d != 0 || err != nil {
		t.Fatalf("unset: %v %v", d, err)
	}
	// Unset is fine outside live mode too: it is the normal case.
	if d, err := LiveClockOffset(envMap(map[string]string{"AGENT_LOOP_LIVE": "1"})); d != 0 || err != nil {
		t.Fatalf("unset in live mode: %v %v", d, err)
	}
	for v, want := range map[string]time.Duration{"23h30m": 23*time.Hour + 30*time.Minute, "-10m": -10 * time.Minute, "0s": 0} {
		d, err := LiveClockOffset(envMap(map[string]string{LiveClockEnv: v, "AGENT_LOOP_LIVE": "1"}))
		if err != nil || d != want {
			t.Errorf("%s: %v %v", v, d, err)
		}
	}
	for _, bad := range []string{"soon", "24h", "-24h", "100h"} {
		if _, err := LiveClockOffset(envMap(map[string]string{LiveClockEnv: bad, "AGENT_LOOP_LIVE": "1"})); err == nil {
			t.Errorf("%s accepted", bad)
		}
	}
}
