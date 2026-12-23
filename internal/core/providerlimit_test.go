package core

import (
	"testing"
	"time"

	"github.com/mayusuk/agent-loop/contract"
)

// limited reports the running run as failed with retry_at and scope.
func (h *harness) limited(retryAt time.Time, scope string) *harness {
	h.t.Helper()
	return h.do(StageResult{At: h.at(), RunID: h.runID(), Stage: h.s.Run.Stage, Outcome: contract.OutcomeFailed,
		Reason: "usage limit", RetryAt: retryAt, Scope: scope})
}

// wantBypass checks whether the stage the decision starts has the bypass.
func (h *harness) wantBypass(want bool) *harness {
	h.t.Helper()
	if got := h.runStage().Bypass; got != want {
		h.t.Fatalf("bypass = %t, want %t (rule %q)", got, want, h.record().Rule)
	}
	return h
}

func (h *harness) act(kind string) Action {
	h.t.Helper()
	for _, a := range h.acts {
		if a.Kind() == kind {
			return a
		}
	}
	return nil
}

// FR-16 AC1, v0.2 plan D13: a failed result with retry_at uses no attempt;
// the item waits in waiting_limit with reason provider_limit until
// retry_at, tells the project, then runs the same stage with the same
// attempt and a new time limit.
func TestFR16AC1_ProviderLimitWaitsWithoutAnAttempt(t *testing.T) {
	h := inReview(t, Policy{})
	retry := t0.Add(3 * time.Hour)
	h.limited(retry, "claude:me").state(StateWaitingLimit)
	w := h.s.LimitWait
	if w == nil || w.Reason != WaitProviderLimit || w.Scope != "claude:me" || !w.Until.Equal(retry) {
		t.Fatalf("limit wait %+v", w)
	}
	hold, ok := h.act("provider_hold").(ProviderHold)
	if !ok || hold.Scope != "claude:me" || !hold.Until.Equal(retry) || hold.Stage != contract.StageReview {
		t.Fatalf("provider hold %+v in %v", hold, h.record().Actions)
	}
	if wt, _ := h.act("wait").(Wait); wt.Reason != "provider limit (claude:me) until "+retry.Format(time.RFC3339) {
		t.Fatalf("wait %q", wt.Reason)
	}
	if h.act("notify") != nil || h.act("set_marker") != nil {
		t.Fatalf("a provider wait has no label or item notification: %v", h.record().Actions)
	}
	h.noRunStage()

	// The day boundary and an early timer don't end it.
	h.do(DayBoundary{At: At{retry.Add(-time.Hour)}}).state(StateWaitingLimit)
	h.do(ProviderLimitEnded{At: At{retry.Add(-time.Second)}}).state(StateWaitingLimit)

	h.do(ProviderLimitEnded{At: At{retry}}).reviewKind(contract.KindRound)
	rs := h.runStage()
	if rs.Attempt != 1 {
		t.Fatalf("attempt = %d, want 1 (no attempt used)", rs.Attempt)
	}
	if !rs.Deadline.Equal(retry.Add(DefaultTimeLimit)) {
		t.Fatalf("deadline %v: the time limit must start after the wait", rs.Deadline)
	}
	if h.s.LimitWait != nil {
		t.Fatalf("limit wait kept after it ended: %+v", h.s.LimitWait)
	}
}

// FR-16 AC1: failed without retry_at uses an attempt and then escalates,
// as before.
func TestFR16AC1_FailedWithoutRetryAtUsesAttempts(t *testing.T) {
	h := inReview(t, Policy{})
	h.result(contract.OutcomeFailed).state(StateInReview)
	if h.runStage().Attempt != 2 {
		t.Fatalf("attempt = %d, want 2", h.runStage().Attempt)
	}
	h.result(contract.OutcomeFailed).escalation(ReasonRetriesExhausted)
}

// FR-16, work plan #178 D4: waits are clamped to at least a minute and to
// what is left of limits.provider_wait; with nothing left the item
// escalates with reason provider_limit.
func TestFR16_ProviderWaitsAreBounded(t *testing.T) {
	h := inReview(t, Policy{ProviderWait: time.Hour})
	// A retry_at in the past waits a minute.
	h.limited(t0.Add(-time.Hour), "")
	start := h.record().At
	if got := h.s.LimitWait.Until.Sub(start); got != MinProviderWait {
		t.Fatalf("past retry_at waits %v, want %v", got, MinProviderWait)
	}
	if wt, _ := h.act("wait").(Wait); wt.Reason != "provider limit until "+h.s.LimitWait.Until.Format(time.RFC3339) {
		t.Fatalf("wait %q", wt.Reason)
	}
	h.do(ProviderLimitEnded{At: At{h.s.LimitWait.Until}}).state(StateInReview)
	h.n += 2
	// One far ahead waits only what is left: 59 minutes.
	h.limited(t0.Add(48*time.Hour), "s")
	start = h.record().At
	if got := h.s.LimitWait.Until.Sub(start); got != 59*time.Minute {
		t.Fatalf("far retry_at waits %v, want 59m", got)
	}
	h.do(ProviderLimitEnded{At: At{h.s.LimitWait.Until}}).state(StateInReview)
	h.n += 60
	h.limited(t0.Add(48*time.Hour), "s").escalation(ReasonProviderLimit)

	// A resume gives a new budget (work plan #178 D6).
	h.do(Resumed{At: h.at()}).state(StateInReview)
	if h.s.ProviderWaited != 0 {
		t.Fatalf("provider waited %v after a resume", h.s.ProviderWaited)
	}
}

// FR-10 AC2, work plan #178 D7: an owner resume ends the wait at once and
// bypasses the project's hold for this item only; a pause holds the item
// past retry_at.
func TestFR10AC2_OwnerResumeEndsProviderWait(t *testing.T) {
	h := inReview(t, Policy{})
	retry := t0.Add(time.Hour)
	h.limited(retry, "claude:me")
	h.do(OwnerCommand{At: h.at(), Command: CommandResume}).reviewKind(contract.KindRound).wantBypass(true)

	p := inReview(t, Policy{})
	p.limited(retry, "")
	p.do(OwnerCommand{At: p.at(), Command: CommandPause}).state(StatePaused)
	p.do(ProviderLimitEnded{At: At{retry}}).state(StatePaused)
	p.noRunStage()
	p.do(OwnerCommand{At: At{retry.Add(time.Minute)}, Command: CommandResume}).state(StateInReview)
}

// D13, work plan #178 D9: a stage the project's hold refuses waits until
// the hold's end, and it isn't reported to the project again.
func TestD13_HoldRefusalWaits(t *testing.T) {
	h := inReview(t, Policy{})
	until := t0.Add(2 * time.Hour)
	h.do(ProviderLimitReached{At: h.at(), RunID: h.runID(), Scope: "claude:me", Until: until}).state(StateWaitingLimit)
	if h.act("provider_hold") != nil {
		t.Fatalf("a hold refusal is reported again: %v", h.record().Actions)
	}
	if !h.s.LimitWait.Until.Equal(until) {
		t.Fatalf("until %v", h.s.LimitWait.Until)
	}
	// A refusal for another run is ignored.
	h.do(ProviderLimitReached{At: h.at(), RunID: "other", Until: until}).state(StateWaitingLimit)
}

// FR-16 AC4: the daily-limit wait has reason daily_limit, and the day
// boundary still ends it.
func TestFR16AC4_DailyLimitWaitHasReason(t *testing.T) {
	h := inReview(t, Policy{})
	h.do(DailyLimitReached{At: h.at(), RunID: h.runID()}).state(StateWaitingLimit)
	if h.s.LimitWait == nil || h.s.LimitWait.Reason != WaitDailyLimit {
		t.Fatalf("limit wait %+v", h.s.LimitWait)
	}
	h.do(ProviderLimitEnded{At: h.at()}).state(StateWaitingLimit)
	h.do(DayBoundary{At: h.at()}).state(StateInReview)
}

// Work plan #178 D12: a limited mint stays minting, waits, then runs the
// same attempt; past the bound it escalates.
func TestFR16_MintProviderLimit(t *testing.T) {
	h := newPlan(t)
	h.p = Policy{ProviderWait: 2 * time.Hour}
	h.mint()
	retry := t0.Add(time.Hour)
	h.do(StageResult{At: h.at(), RunID: h.runID(), Stage: contract.StageMint, Outcome: contract.OutcomeFailed,
		Reason: "limit", RetryAt: retry, Scope: "claude:me"}).state(StateMinting)
	if h.s.LimitWait == nil || !h.s.LimitWait.Until.Equal(retry) {
		t.Fatalf("limit wait %+v", h.s.LimitWait)
	}
	run := h.s.Run.RunID
	h.do(StageCrashed{At: h.at(), RunID: run}).state(StateMinting)
	if h.s.Run.RunID != run {
		t.Fatal("an event for the waiting run started it")
	}
	h.do(ProviderLimitEnded{At: At{retry}}).state(StateMinting)
	if h.s.LimitWait != nil || h.s.Run.Attempt != 1 || h.s.Run.RunID == run {
		t.Fatalf("after the wait: run %+v, wait %+v", h.s.Run, h.s.LimitWait)
	}
	h.do(ProviderLimitReached{At: At{retry.Add(time.Minute)}, RunID: h.runID(), Until: t0.Add(10 * time.Hour)}).state(StateMinting)
	h.do(ProviderLimitEnded{At: At{h.s.LimitWait.Until}}).state(StateMinting)
	h.do(StageResult{At: At{t0.Add(5 * time.Hour)}, RunID: h.runID(), Stage: contract.StageMint, Outcome: contract.OutcomeFailed,
		Reason: "limit", RetryAt: t0.Add(6 * time.Hour)}).state(StateMintEscalated)
	if h.s.Escalation.Reason != ReasonProviderLimit {
		t.Fatalf("escalation %+v", h.s.Escalation)
	}
}

// D13: picking stops while the project holds a provider-limit wait.
func TestD13_PickStopsUnderProviderHold(t *testing.T) {
	r := Pick("p", []Candidate{cand("1", "bug", 0)}, ProjectView{ProviderLimited: true}, PickPolicy{})
	if len(r.Picks) != 0 || r.Verdicts[0].Reason != ExcludeProviderLimit {
		t.Fatalf("pick %+v", r)
	}
}

// FR-10 AC8, work plan #178 D6: an owner resume of a provider wait gives
// the next stage a new attempt count and a new provider-wait total.
func TestFR10AC8_ResumeOfProviderWaitResetsAttemptAndTotal(t *testing.T) {
	h := inReview(t, Policy{})
	h.result(contract.OutcomeFailed).state(StateInReview)
	if h.runStage().Attempt != 2 {
		t.Fatalf("attempt = %d, want 2", h.runStage().Attempt)
	}
	h.limited(t0.Add(3*time.Hour), "claude:me").state(StateWaitingLimit)
	if h.s.ProviderWaited == 0 {
		t.Fatal("the wait was not counted")
	}
	h.do(OwnerCommand{At: h.at(), Command: CommandResume}).reviewKind(contract.KindRound)
	if got := h.runStage().Attempt; got != 1 {
		t.Fatalf("attempt after resume = %d, want 1", got)
	}
	if h.s.ProviderWaited != 0 {
		t.Fatalf("provider waited %v after a resume", h.s.ProviderWaited)
	}
}

// FR-16 AC5, work plan #178 D15: the project's hold lasts until retry_at,
// whatever the item's clamped wait is, and is also set when the item
// escalates for exceeding limits.provider_wait.
func TestFR16AC5_HoldLastsUntilRetryAt(t *testing.T) {
	h := inReview(t, Policy{ProviderWait: time.Hour})
	retry := t0.Add(5 * time.Hour)
	h.limited(retry, "claude:me").state(StateWaitingLimit)
	hold, ok := h.act("provider_hold").(ProviderHold)
	if !ok || !hold.Until.Equal(retry) {
		t.Fatalf("hold %+v, want until %v", hold, retry)
	}
	if h.s.LimitWait.Until.Equal(retry) {
		t.Fatalf("the item's wait should be clamped, got %v", h.s.LimitWait.Until)
	}
	h.do(ProviderLimitEnded{At: At{h.s.LimitWait.Until}}).state(StateInReview)
	h.n += 60
	h.limited(retry, "claude:me").escalation(ReasonProviderLimit)
	hold, ok = h.act("provider_hold").(ProviderHold)
	if !ok || !hold.Until.Equal(retry) {
		t.Fatalf("escalation emitted hold %+v, want until %v", hold, retry)
	}

	// A past retry_at holds a minute.
	p := inReview(t, Policy{})
	p.limited(t0.Add(-time.Hour), "s")
	hold, _ = p.act("provider_hold").(ProviderHold)
	if got := hold.Until.Sub(p.record().At); got != MinProviderWait {
		t.Fatalf("past retry_at holds %v", got)
	}
}

// TestFR16AC5_TheBypassIsForTheNextAgentStage: the next agent stage after an
// owner's resume of a provider wait asks for admission with the bypass. The
// gate check, a merge check, a base update and a pause before it don't use the
// bypass up (issue #637).
func TestFR16AC5_TheBypassIsForTheNextAgentStage(t *testing.T) {
	resumed := func(t *testing.T) *harness {
		h := checkingH1(t, Policy{}).gates("h1", pass("test")).reviewKind(contract.KindRound)
		return h.limited(t0.Add(3*time.Hour), "").cmd(CommandResume).state(StateChecking)
	}
	atStart := func(t *testing.T, h *harness) {
		t.Helper()
		h.wantBypass(true).result(contract.OutcomeFailed).wantBypass(false)
	}
	t.Run("review", func(t *testing.T) {
		atStart(t, resumed(t).gates("h1", pending("test")).gates("h1", pass("test")).state(StateInReview))
	})
	t.Run("gate fix", func(t *testing.T) {
		atStart(t, resumed(t).gates("h1", fail("test")).addressMode(contract.ModeGateFailed))
	})
	conflict := func(t *testing.T) *harness {
		h := resumed(t)
		return h.do(GatesChecked{At: h.at(), Head: "h1", Gates: []Gate{pending("test")}, Conflicts: true}).state(StateAddressing)
	}
	t.Run("base update", func(t *testing.T) {
		h := conflict(t)
		atStart(t, h.do(BaseConflicts{At: h.at()}).addressMode(contract.ModeBaseUpdate))
	})
	t.Run("merge check", func(t *testing.T) {
		behind := clean()
		behind.ContainsBase = false
		h := inReview(t, Policy{}).reviewed(nil).state(StateMerging).check(behind)
		h.do(BaseConflicts{At: h.at()}).addressMode(contract.ModeBaseUpdate)
		h.limited(t0.Add(3*time.Hour), "").cmd(CommandResume).state(StateMerging).checkMerge()
		h.check(behind).state(StateAddressing).noRunStage()
		atStart(t, h.do(BaseConflicts{At: h.at()}).addressMode(contract.ModeBaseUpdate))
	})
	t.Run("paused before the stage", func(t *testing.T) {
		h := conflict(t).cmd(CommandPause)
		h.do(BaseConflicts{At: h.at()}).state(StatePaused).noRunStage()
		atStart(t, h.cmd(CommandResume).state(StateChecking).gates("h1", pass("test")).state(StateInReview))
	})
	t.Run("escalated before the stage", func(t *testing.T) {
		// That wait is over, and this resume is of something else.
		h := resumed(t).owner(MarkerNeedsOwner, true).state(StateEscalated)
		h.owner(MarkerNeedsOwner, false).state(StateChecking).gates("h1", pass("test")).wantBypass(false)
	})
}

// TestFR16AC5_TheBypassLastsUntilAHandlerStarts: every way a resumed stage's
// run can end, or its item can stop, before the next agent stage. The bypass
// is still there when no handler started. A handler that ran, or may have,
// uses it up, and an escalation drops it.
func TestFR16AC5_TheBypassLastsUntilAHandlerStarts(t *testing.T) {
	retry := t0.Add(3 * time.Hour)
	review := func(t *testing.T) *harness {
		h := inReview(t, Policy{}).limited(retry, "").cmd(CommandResume).state(StateInReview)
		return h.wantBypass(true)
	}
	address := func(t *testing.T) *harness {
		h := inReview(t, Policy{}).reviewed([]Finding{open4}).limited(retry, "").cmd(CommandResume).state(StateAddressing)
		return h.wantBypass(true)
	}
	gateFix := func(t *testing.T) *harness {
		h := checkingH1(t, Policy{}).gates("h1", pass("test")).limited(retry, "").cmd(CommandResume)
		h.gates("h1", fail("test")).addressMode(contract.ModeGateFailed).wantBypass(true)
		h.manualGates = false
		return h
	}
	envGateFix := func(t *testing.T) *harness {
		h := gateFix(t)
		h.p.Environment = true
		return h
	}
	checking := func(t *testing.T) *harness { // no stage yet
		h := checkingH1(t, Policy{}).gates("h1", pass("test")).limited(retry, "").cmd(CommandResume)
		return h.state(StateChecking)
	}
	fix := func(t *testing.T) *harness {
		h := newHarness(t, envPolicy()).start(nil).held("h1").env(EnvironmentFailed).limited(retry, "").cmd(CommandResume)
		return h.env(EnvironmentFailed).state(StateImplementing).wantBypass(true)
	}
	moved := func(h *harness) *harness { return h.do(RunMoved{At: h.at(), RunID: h.runID(), Head: "h2"}) }
	daily := func(h *harness) *harness {
		return h.do(DailyLimitReached{At: h.at(), RunID: h.runID()}).state(StateWaitingLimit)
	}
	nextDay := func(h *harness) *harness { return h.do(DayBoundary{At: h.at()}) }
	// ended is a result of a run that ended before its handler.
	ended := func(h *harness, res StageResult) *harness {
		res.At, res.RunID, res.Stage, res.NotStarted = h.at(), h.s.Run.RunID, h.s.Run.Stage, true
		return h.do(res)
	}
	noImage := func(h *harness) *harness { return ended(h, StageResult{Outcome: contract.OutcomeFailed}) }
	adopted := func(h *harness) *harness {
		ended(h, StageResult{Outcome: contract.OutcomeDone, Implement: &ImplementOutcome{Change: "57", Head: "h1"}})
		if h.s.State == StateVerifying { // the held commit failed its check
			h.env(EnvironmentPassed)
		}
		return h.state(StateInReview)
	}
	implement := func(t *testing.T) *harness {
		return newHarness(t, Policy{}).start(nil).limited(retry, "").cmd(CommandResume).wantBypass(true)
	}
	late := func(h *harness) *harness {
		return h.do(StageTimedOut{At: h.at(), RunID: h.runID(), LateHost: &LateHost{Commit: "h2", Shown: "h1"}})
	}
	resolved := func(h *harness) *harness { return h.state(StateEscalated).owner(MarkerNeedsOwner, false) }
	closed := func(h *harness) *harness { return h.do(ChangeClosed{At: h.at(), Change: "57"}) }
	reopened := func(h *harness) *harness {
		return h.do(ChangeReopened{At: h.at(), Change: Change{Ref: "57", Head: "h1"}})
	}
	for _, c := range []struct {
		name  string
		stage func(*testing.T) *harness
		then  func(*harness) *harness // to the next agent stage's start
		want  bool
	}{
		// No handler started.
		{"review, head moved", review, moved, true},
		{"address, head moved", address, moved, true},
		{"gate fix, head moved", gateFix, moved, true},
		{"gate fix, head moved, then the environment check passes", envGateFix, func(h *harness) *harness {
			return moved(h).state(StateVerifying).env(EnvironmentPassed).posted()
		}, true},
		{"environment fix, head moved, then the check passes", fix, func(h *harness) *harness {
			return moved(h).env(EnvironmentPassed).posted()
		}, false},
		{"environment fix, head moved", fix, func(h *harness) *harness { return moved(h).state(StateVerifying).env(EnvironmentFailed) }, true},
		{"review, daily limit", review, func(h *harness) *harness { return nextDay(daily(h)) }, true},
		{"address, daily limit", address, func(h *harness) *harness { return nextDay(daily(h)) }, true},
		{"environment fix, daily limit", fix, func(h *harness) *harness { return nextDay(daily(h)).env(EnvironmentFailed) }, true},
		{"head moved, then daily limit", review, func(h *harness) *harness { return nextDay(daily(moved(h))) }, true},
		{"daily limit, then a pause", review, func(h *harness) *harness {
			return daily(h).cmd(CommandPause).cmd(CommandResume)
		}, true},
		{"head moved under a pause", review, func(h *harness) *harness {
			return moved(h.cmd(CommandPause)).state(StatePaused).cmd(CommandResume)
		}, true},
		{"daily limit under a pause", address, func(h *harness) *harness {
			return h.cmd(CommandPause).do(DailyLimitReached{At: h.at(), RunID: h.s.Run.RunID}).state(StatePaused).cmd(CommandResume)
		}, true},
		{"refused, but the owner approved it", address, func(h *harness) *harness {
			h.s.ApprovedCommits = []string{"h1"}
			return h.refuse(untrusted("h1")).state(StateAddressing)
		}, true},
		{"review, image not built", review, noImage, true},
		{"address, image not built", address, noImage, true},
		{"gate fix, image not built", gateFix, noImage, true},
		{"environment fix, image not built", fix, noImage, true},
		{"image not built under a pause", review, func(h *harness) *harness {
			return noImage(h.cmd(CommandPause)).state(StatePaused).cmd(CommandResume)
		}, true},
		{"implement adopts an open change", implement, adopted, true},
		{"environment fix adopts an open change", fix, adopted, true},
		{"review was posted before a crash", review, func(h *harness) *harness {
			ended(h, StageResult{Outcome: contract.OutcomeDone, Review: &ReviewOutcome{Commit: "h1", Kind: contract.KindRound, Findings: []Finding{open4}}})
			return h.state(StateAddressing)
		}, true},
		// The item escalated.
		{"image not built, attempts used up", review, func(h *harness) *harness {
			return resolved(noImage(noImage(h)))
		}, false},
		{"untrusted address", address, func(h *harness) *harness { return resolved(h.refuse(untrusted("h1"))) }, false},
		{"untrusted environment fix", fix, func(h *harness) *harness { return resolved(h.refuse(untrusted("h1"))).env(EnvironmentFailed) }, false},
		{"late code host", address, func(h *harness) *harness { return resolved(late(h)) }, false},
		{"daily limit, then needs-owner", review, func(h *harness) *harness {
			return resolved(daily(h).owner(MarkerNeedsOwner, true))
		}, false},
		{"needs-owner, then daily limit", review, func(h *harness) *harness {
			h.owner(MarkerNeedsOwner, true)
			return resolved(h.do(DailyLimitReached{At: h.at(), RunID: h.s.Run.RunID}))
		}, false},
		{"change closed, then reopened", review, func(h *harness) *harness { return reopened(closed(h)) }, false},
		{"daily limit, then change closed and reopened", review, func(h *harness) *harness { return reopened(closed(daily(h))) }, false},
		{"change closed in the gate check, then reopened", checking, func(h *harness) *harness {
			return reopened(closed(h)).gates("h1", pass("test"))
		}, false},
		{"the same on a paused item", review, func(h *harness) *harness {
			return reopened(closed(daily(h).cmd(CommandPause))).state(StatePaused).cmd(CommandResume)
		}, false},
		// A handler ran, or may have.
		{"crash", review, func(h *harness) *harness { return h.do(StageCrashed{At: h.at(), RunID: h.runID()}) }, false},
		{"implement done", implement, func(h *harness) *harness { return h.implemented("h1").state(StateInReview) }, false},
		{"failed", review, func(h *harness) *harness { return h.result(contract.OutcomeFailed) }, false},
		{"failed environment fix", fix, func(h *harness) *harness { return h.result(contract.OutcomeFailed) }, false},
	} {
		t.Run(c.name, func(t *testing.T) { c.then(c.stage(t)).wantBypass(c.want) })
	}
}
