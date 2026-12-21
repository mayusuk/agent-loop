package core

import (
	"testing"
	"time"
)

// TestFR16AC4_RaisedDailyLimitWakesAWait: a raised daily limit wakes an
// item waiting for the daily limit as the day boundary does: the stage it
// waited to start runs with its attempt, and the decision names the raise
// (TECHNICAL-SPEC §6.5, work plan #532 D1).
func TestFR16AC4_RaisedDailyLimitWakesAWait(t *testing.T) {
	for _, h := range []*harness{
		newHarness(t, Policy{}).start(nil),
		inReview(t, Policy{}),
		inReview(t, Policy{}).reviewed([]Finding{open4}),
	} {
		st := h.s.Run.Stage
		h.do(DailyLimitReached{At: h.at(), RunID: h.runID()}).state(StateWaitingLimit)
		h.do(DailyLimitRaised{At: h.at()}).state(stateFor(st))
		if h.runStage().Stage != st || h.runStage().Attempt != 1 {
			t.Fatalf("after the raise: %+v", h.runStage())
		}
		if h.record().Event != "daily_limit_raised" {
			t.Fatalf("decision event %q, want daily_limit_raised", h.record().Event)
		}
	}
}

// TestFR16AC4_RaisedDailyLimitLeavesOtherStates: a provider-limit wait
// ends only at its retry_at, and outside waiting_limit the raise is
// ignored (TECHNICAL-SPEC §6.5).
func TestFR16AC4_RaisedDailyLimitLeavesOtherStates(t *testing.T) {
	h := inReview(t, Policy{})
	retry := t0.Add(3 * time.Hour)
	h.limited(retry, "claude:me").state(StateWaitingLimit)
	h.do(DailyLimitRaised{At: At{retry.Add(-time.Hour)}}).state(StateWaitingLimit)
	h.noRunStage()

	h = inReview(t, Policy{})
	before := h.s
	h.do(DailyLimitRaised{At: h.at()})
	if h.record().Rule != "ignored" || h.s.State != before.State || h.s.Run.RunID != before.Run.RunID {
		t.Fatalf("a raise in in_review changed the state: %+v", h.record())
	}
}
