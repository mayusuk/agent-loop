package profile

import (
	"fmt"
	"time"
)

// LiveClockEnv is the live test clock (TECHNICAL-SPEC §14, #392): a Go
// duration added to "now" for the project's day, so the release gate's step
// 9 reaches 00:00 without waiting for it. Only a live test may set it.
const LiveClockEnv = "AGENT_LOOP_LIVE_CLOCK_OFFSET"

// liveEnv is the switch every live test needs.
const liveEnv = "AGENT_LOOP_LIVE"

// LiveClockOffset reads the live test clock through getenv: zero when it is
// unset, and an error when it is set outside a live test (AGENT_LOOP_LIVE=1),
// is not a duration, or is 24 hours or more either way.
func LiveClockOffset(getenv func(string) string) (time.Duration, error) {
	v := getenv(LiveClockEnv)
	if v == "" {
		return 0, nil
	}
	if getenv(liveEnv) != "1" {
		return 0, fmt.Errorf("%s is a live-test clock and is refused unless %s=1: unset it", LiveClockEnv, liveEnv)
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		return 0, fmt.Errorf("%s=%q is not a duration: %w", LiveClockEnv, v, err)
	}
	if d <= -24*time.Hour || d >= 24*time.Hour {
		return 0, fmt.Errorf("%s=%q must be less than 24h either way", LiveClockEnv, v)
	}
	return d, nil
}
