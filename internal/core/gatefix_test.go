package core

import (
	"slices"
	"testing"
	"time"

	"github.com/mayusuk/agent-loop/contract"
)

// Gate fixes: a failed gate goes back to the coder in gate_failed mode
// within max_gate_fixes (TECHNICAL-SPEC §8.4 rules 2–4, PRODUCT-SPEC
// FR-5 AC8, FR-6 AC11).

// failedCI is a failed GitHub Actions gate with the code host's details.
func failedCI(name, job string) Gate {
	return Gate{Name: name, State: GateFail, Conclusion: "failure",
		URL: "https://github.com/o/r/actions/runs/1/job/" + job, BuildSystem: "github-actions", RunRef: job}
}

// gateFix asserts the decision started gate fix n for the named gates.
func (h *harness) gateFix(n int, gates ...string) RunStage {
	h.t.Helper()
	h.addressMode(contract.ModeGateFailed)
	rs := h.runStage()
	var names []string
	for _, g := range rs.Address.FailedGates {
		names = append(names, g.Name)
	}
	if !slices.Equal(names, gates) || len(rs.Address.AnswerFindings) != 0 || len(rs.Address.AnswerManual) != 0 {
		h.t.Fatalf("gate fix input %+v, want gates %v and nothing to answer", rs.Address, gates)
	}
	st := rs.Status
	if st == nil || st.Event != contract.EventGateFix || st.Attempt != n || !slices.Equal(st.Gates, gates) || st.Key == "" {
		h.t.Fatalf("gate fix %d: status %+v", n, st)
	}
	if hasAction[PostStatus](h.acts) {
		h.t.Fatalf("the gate_fix record must wait for the run's admission: %v", h.record().Actions)
	}
	if h.s.GateFixes != n {
		h.t.Fatalf("GateFixes = %d, want %d", h.s.GateFixes, n)
	}
	return rs
}

// pushed ends the running gate fix with a new head.
func (h *harness) pushed(head string) *harness {
	h.t.Helper()
	return h.addressedWith(&AddressOutcome{Head: head})
}

// TestFR5AC8_FailedGateStartsAGateFix: a failed gate with a fix left starts
// a gate_failed address run whose input lists each failed gate's details.
func TestFR5AC8_FailedGateStartsAGateFix(t *testing.T) {
	h := newHarness(t, Policy{}).manual().start(nil).implemented("h1").checking(contract.KindRound)
	h.do(GatesChecked{At: h.at(), Head: "h1", Gates: []Gate{failedCI("test", "7"), pass("lint"), failedCI("vet", "8")},
		Base: []Gate{pass("test"), pass("lint"), pass("vet")}})
	rs := h.gateFix(1, "test", "vet")
	want := contract.FailedGate{Name: "test", Conclusion: "failure", URL: "https://github.com/o/r/actions/runs/1/job/7", BuildSystem: "github-actions", RunRef: "7"}
	if rs.Address.FailedGates[0] != want || rs.Head != "h1" || rs.Trust == nil {
		t.Fatalf("gate fix run %+v", rs)
	}
}

// TestFR6AC11_GateFixReturnsToTheKeptReview: once the fix is pushed and the
// gates pass, the review the item waited for starts, of the same kind, and
// no round is used.
func TestFR6AC11_GateFixReturnsToTheKeptReview(t *testing.T) {
	t.Run("round", func(t *testing.T) {
		h := newHarness(t, Policy{}).manual().start(nil).implemented("h1").checking(contract.KindRound)
		h.gates("h1", fail("test"))
		h.gateFix(1, "test")
		h.pushed("h2").checking(contract.KindRound)
		h.gates("h2", pass("test")).reviewKind(contract.KindRound)
		if rv := h.runStage().Review; rv.Round != 1 || rv.Commit != "h2" || h.s.RoundsUsed != 0 {
			t.Fatalf("review %+v, rounds used %d", rv, h.s.RoundsUsed)
		}
	})
	t.Run("base_update", func(t *testing.T) {
		h := merging(t, Policy{})
		c := clean()
		c.ContainsBase = false
		h.check(c)
		h.manual().do(BaseUpdated{At: h.at(), Head: "h3"}).checking(contract.KindBaseUpdate)
		h.gates("h3", fail("test"))
		h.gateFix(1, "test")
		h.pushed("h4").checking(contract.KindBaseUpdate)
		h.gates("h4", pass("test")).reviewKind(contract.KindBaseUpdate)
		if h.s.RoundsUsed != 1 {
			t.Fatalf("rounds used %d, want 1 (the gate fix used none)", h.s.RoundsUsed)
		}
	})
}

// TestFR6AC11_GateFixesAreLimited: with the default limit of 2, the third
// failure escalates with gate_failed, naming the gate and the attempts.
func TestFR6AC11_GateFixesAreLimited(t *testing.T) {
	h := newHarness(t, Policy{}).manual().start(nil).implemented("h1").checking(contract.KindRound)
	h.gates("h1", fail("test"))
	h.gateFix(1, "test")
	h.pushed("h2").gates("h2", fail("test"))
	h.gateFix(2, "test")
	h.pushed("h3").gates("h3", fail("test"))
	ps := h.escalation(ReasonGateFailed)
	h.noRunStage()
	if !slices.Equal(ps.Gates, []string{"test"}) || ps.Attempt != 2 || h.s.Escalation.Attempt != 2 {
		t.Fatalf("escalation %+v", ps)
	}

	// The resume starts the count again (FR-6 AC11, plan #481 D2).
	h.owner(MarkerNeedsOwner, false).checking(contract.KindRound)
	if h.s.GateFixes != 0 {
		t.Fatalf("GateFixes = %d after the resume", h.s.GateFixes)
	}
	h.gates("h3", fail("test"))
	h.gateFix(1, "test")

	// A limit from the profile.
	h = newHarness(t, Policy{MaxGateFixes: 1}).manual().start(nil).implemented("h1")
	h.gates("h1", fail("test"))
	h.gateFix(1, "test")
	h.pushed("h2").gates("h2", fail("test"))
	if ps := h.escalation(ReasonGateFailed); ps.Attempt != 1 {
		t.Fatalf("escalation %+v", ps)
	}
}

// TestFR6AC11_GateFailingOnTheBaseTipEscalates: a failed gate whose latest
// result on the base tip is a failure too is the owner's; a pending or
// missing base result doesn't count (plan #481 D5).
func TestFR6AC11_GateFailingOnTheBaseTipEscalates(t *testing.T) {
	h := newHarness(t, Policy{}).manual().start(nil).implemented("h1")
	h.do(GatesChecked{At: h.at(), Head: "h1", Gates: []Gate{fail("test"), fail("lint")}, Base: []Gate{fail("test"), pass("lint")}})
	ps := h.escalation(ReasonBaseGateFailed)
	h.noRunStage()
	if !slices.Equal(ps.Gates, []string{"test"}) || h.s.GateFixes != 0 {
		t.Fatalf("escalation %+v, gate fixes %d", ps, h.s.GateFixes)
	}

	for name, base := range map[string][]Gate{"pending": {pending("test")}, "missing": {missing("test")}, "unread": nil} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, Policy{}).manual().start(nil).implemented("h1")
			h.do(GatesChecked{At: h.at(), Head: "h1", Gates: []Gate{fail("test")}, Base: base})
			h.gateFix(1, "test")
		})
	}
}

// TestFR6AC11_Contract10AddressStageEscalates: an address stage on
// contract 1.0 can't take gate_failed, so a failed gate escalates
// (INTEGRATION-SPEC §2, plan #481 D3).
func TestFR6AC11_Contract10AddressStageEscalates(t *testing.T) {
	h := newHarness(t, Policy{NoGateFixes: true}).manual().start(nil).implemented("h1")
	h.gates("h1", fail("test"))
	ps := h.escalation(ReasonGateFailed)
	h.noRunStage()
	if !slices.Equal(ps.Gates, []string{"test"}) || ps.Attempt != 0 || h.s.GateFixes != 0 {
		t.Fatalf("escalation %+v", ps)
	}
}

// TestFR5AC8_GateFixThatPushedNothingFails: a gate_failed run that doesn't
// move the head is failed and retried per FR-18, as the same gate fix: no
// new record and no new count.
func TestFR5AC8_GateFixThatPushedNothingFails(t *testing.T) {
	h := newHarness(t, Policy{}).manual().start(nil).implemented("h1")
	h.gates("h1", fail("test"))
	h.gateFix(1, "test")
	h.addressedWith(&AddressOutcome{Head: "h1"}).addressMode(contract.ModeGateFailed)
	rs := h.runStage()
	if rs.Attempt != 2 || rs.Status != nil || len(rs.Address.FailedGates) != 1 || h.s.GateFixes != 1 {
		t.Fatalf("retry %+v (status %+v), gate fixes %d", rs, rs.Status, h.s.GateFixes)
	}
	h.addressedWith(&AddressOutcome{Head: "h1"}) // the last attempt (DefaultAttempts)
	h.escalation(ReasonRetriesExhausted)
}

// TestFR6AC11_GateFixesAreRebuiltAfterARestart: a restarted item counts the
// gate_fix records after its last resume record (TECHNICAL-SPEC §10, plan
// #481 D6).
func TestFR6AC11_GateFixesAreRebuiltAfterARestart(t *testing.T) {
	ev := []contract.StatusEvent{contract.EventClaim, contract.EventGateFix, contract.EventGateFix, contract.EventEscalate,
		contract.EventResume, contract.EventGateFix}
	if n := CountGateFixes(ev); n != 1 {
		t.Fatalf("CountGateFixes = %d, want 1 (after the last resume)", n)
	}
	if n := CountGateFixes(ev[:3]); n != 2 {
		t.Fatalf("CountGateFixes = %d, want 2", n)
	}

	h := newHarness(t, Policy{}).manual()
	h.do(Started{At: h.at(), WorkflowID: "item/p/42", Item: "42", Claim: 2, Change: &Change{Ref: "57", Head: "h5"}, GateFixes: 2})
	h.checking(contract.KindRound)
	h.gates("h5", fail("test"))
	if ps := h.escalation(ReasonGateFailed); ps.Attempt != 2 {
		t.Fatalf("escalation %+v", ps)
	}
}

// TestFR6AC11_PauseResumeStartsTheCountAgain: leaving a pause posts a
// resume record, so the count starts again, as it would on a restart.
func TestFR6AC11_PauseResumeStartsTheCountAgain(t *testing.T) {
	h := newHarness(t, Policy{}).manual().start(nil).implemented("h1")
	h.gates("h1", fail("test"))
	h.gateFix(1, "test")
	h.pushed("h2").checking(contract.KindRound)
	h.owner(MarkerPaused, true).state(StatePaused)
	h.owner(MarkerPaused, false).checking(contract.KindRound)
	if h.s.GateFixes != 0 {
		t.Fatalf("GateFixes = %d after leaving the pause", h.s.GateFixes)
	}
}

// TestFR16AC3_DailyLimitIsCheckedBeforeEachGateFix: a gate fix the daily
// limit refuses posts no gate_fix record and isn't counted; after the day
// boundary the gates are read again and the fix starts with the same
// number.
func TestFR16AC3_DailyLimitIsCheckedBeforeEachGateFix(t *testing.T) {
	h := newHarness(t, Policy{}).manual().start(nil).implemented("h1")
	h.gates("h1", fail("test"))
	rs := h.gateFix(1, "test")
	h.do(DailyLimitReached{At: h.at(), RunID: rs.RunID}).state(StateWaitingLimit)
	if h.s.GateFixes != 0 || hasAction[PostStatus](h.acts) {
		t.Fatalf("refused gate fix: count %d, actions %v", h.s.GateFixes, h.record().Actions)
	}
	h.do(DayBoundary{At: h.at()}).checking(contract.KindRound)
	h.gates("h1", fail("test"))
	h.gateFix(1, "test")
}

// TestFR6AC11_AGateFixRefusedByAProviderHold: a gate fix that a provider hold
// refuses before its record is posted isn't counted, and starts again with the
// same number. One refused after it is the same fix: it goes on where it was,
// with no new record and no new count, also at max_gate_fixes (TECHNICAL-SPEC
// §6.3, §8.4).
func TestFR6AC11_AGateFixRefusedByAProviderHold(t *testing.T) {
	refused := func(t *testing.T, p Policy, fix FixRecord) *harness {
		t.Helper()
		h := newHarness(t, p).manual().start(nil).implemented("h1")
		h.gates("h1", fail("test"))
		h.gateFix(1, "test")
		at := h.at()
		h.do(ProviderLimitReached{At: at, RunID: h.runID(), Until: at.Time.Add(time.Hour), Fix: fix}).state(StateWaitingLimit)
		return h
	}
	ended := func(h *harness) {
		h.do(ProviderLimitEnded{At{Time: h.at().Time.Add(2 * time.Hour)}}).checking(contract.KindRound)
	}
	for _, max := range []int{0, 1} {
		h := refused(t, Policy{MaxGateFixes: max}, FixNotPosted)
		if h.s.GateFixes != 0 {
			t.Errorf("not posted: %d fixes, want 0", h.s.GateFixes)
		}
		ended(h)
		h.gates("h1", fail("test"))
		h.gateFix(1, "test")

		h = refused(t, Policy{MaxGateFixes: max}, FixPosted)
		ended(h)
		h.gates("h1", fail("test")).addressMode(contract.ModeGateFailed)
		if rs := h.runStage(); rs.Status != nil || rs.Attempt != 1 || h.s.GateFixes != 1 || len(rs.Address.FailedGates) != 1 || rs.Address.GatesHead != "h1" {
			t.Errorf("posted: the fix after the hold = %+v, status %+v, %d fixes", rs, rs.Status, h.s.GateFixes)
		}
	}

	t.Run("a retry keeps its attempt", func(t *testing.T) {
		h := newHarness(t, Policy{}).manual().start(nil).implemented("h1")
		h.gates("h1", fail("test"))
		h.gateFix(1, "test")
		h.addressedWith(&AddressOutcome{Head: "h1"}) // failed: attempt 2
		at := h.at()
		h.do(ProviderLimitReached{At: at, RunID: h.runID(), Until: at.Time.Add(time.Hour), Fix: FixPosted})
		ended(h)
		h.gates("h1", fail("test"))
		if rs := h.runStage(); rs.Attempt != 2 || rs.Status != nil || h.s.GateFixes != 1 {
			t.Errorf("after the hold %+v, %d fixes", rs, h.s.GateFixes)
		}
	})
	// The run that goes on asks for a slot and a daily-limit unit of its own,
	// so it, a retry and a crash rerun of it can be refused too.
	again := map[string]func(h *harness){
		"the daily limit": func(h *harness) {
			h.do(DailyLimitReached{At: h.at(), RunID: h.runID()}).state(StateWaitingLimit)
			h.do(DayBoundary{At: h.at()}).checking(contract.KindRound)
		},
		"a hold on its first request": func(h *harness) {
			at := h.at()
			h.do(ProviderLimitReached{At: at, RunID: h.runID(), Until: at.Time.Add(time.Hour)}).state(StateWaitingLimit)
			ended(h)
		},
		"a hold on its second request": func(h *harness) {
			at := h.at()
			h.do(ProviderLimitReached{At: at, RunID: h.runID(), Until: at.Time.Add(time.Hour), Fix: FixPosted}).state(StateWaitingLimit)
			ended(h)
		},
		"its provider's limit": func(h *harness) {
			at := h.at()
			h.do(StageResult{At: at, RunID: h.runID(), Stage: contract.StageAddress, Outcome: contract.OutcomeFailed, RetryAt: at.Time.Add(time.Hour), Scope: "claude:me"}).state(StateWaitingLimit)
			ended(h)
		},
	}
	for by, refuse := range again {
		for _, c := range []struct {
			name    string
			before  func(h *harness)
			attempt int
			crashes int
		}{
			{"the run that goes on", func(*harness) {}, 1, 0},
			{"its retry", func(h *harness) { h.addressedWith(&AddressOutcome{Head: "h1"}) }, 2, 0},
			{"its crash rerun", func(h *harness) { h.do(StageCrashed{At: h.at(), RunID: h.runID()}) }, 1, 1},
		} {
			t.Run(c.name+" refused by "+by, func(t *testing.T) {
				h := refused(t, Policy{MaxGateFixes: 1}, FixPosted)
				ended(h)
				h.gates("h1", fail("test"))
				c.before(h)
				for range 2 {
					refuse(h)
					h.gates("h1", fail("test")).addressMode(contract.ModeGateFailed)
					if rs := h.runStage(); rs.Status != nil || h.s.GateFixes != 1 {
						t.Fatalf("after the wait: status %+v, %d fixes; want the same fix", rs.Status, h.s.GateFixes)
					}
					if by == "the daily limit" && (h.s.Run.Attempt != c.attempt || h.s.Run.Crashes != c.crashes) {
						t.Errorf("attempt %d, crashes %d; want %d and %d", h.s.Run.Attempt, h.s.Run.Crashes, c.attempt, c.crashes)
					}
				}
			})
		}
	}
	t.Run("the owner ends the wait", func(t *testing.T) {
		h := refused(t, Policy{MaxGateFixes: 1}, FixPosted)
		h.do(OwnerCommand{At: h.at(), Command: CommandResume}).checking(contract.KindRound)
		h.gates("h1", fail("test"))
		if rs := h.runStage(); rs.Attempt != 1 || rs.Status != nil || h.s.GateFixes != 1 {
			t.Errorf("after the resume %+v, %d fixes", rs, h.s.GateFixes)
		}
	})
	t.Run("the gates of a new head start a new fix", func(t *testing.T) {
		h := refused(t, Policy{}, FixPosted)
		h.do(HeadMoved{At: h.at(), Commit: "h2"})
		h.do(ProviderLimitEnded{At{Time: h.at().Time.Add(2 * time.Hour)}})
		h.gates("h2", fail("test"))
		h.gateFix(2, "test")
	})
	t.Run("passing gates end it", func(t *testing.T) {
		h := refused(t, Policy{}, FixPosted)
		ended(h)
		h.gates("h1", pass("test")).state(StateInReview)
		if h.s.GateFixKept != nil {
			t.Error("the fix is kept after its gates passed")
		}
	})
	t.Run("a resume that starts the count again", func(t *testing.T) {
		h := refused(t, Policy{}, FixPosted)
		h.do(OwnerCommand{At: h.at(), Command: CommandPause})
		h.do(OwnerCommand{At: h.at(), Command: CommandResume})
		if h.s.GateFixes != 0 || h.s.GateFixKept != nil {
			t.Errorf("%d fixes, kept %+v", h.s.GateFixes, h.s.GateFixKept)
		}
	})
	// A history from before the field: decided as it was then.
	h := refused(t, Policy{}, "")
	ended(h)
	h.gates("h1", fail("test"))
	h.gateFix(2, "test")
}

// TestFR13AC5_ApprovedTrustCheckKeepsTheGateFixRecord: a gate fix that the
// trust check holds until its commits are approved still posts its record
// when it starts, under the same key.
func TestFR13AC5_ApprovedTrustCheckKeepsTheGateFixRecord(t *testing.T) {
	h := newHarness(t, Policy{}).manual().start(nil).implemented("h1")
	h.gates("h1", fail("test"))
	first := h.gateFix(1, "test")
	h.s.ApprovedCommits = []string{"x1"}
	h.do(TrustRefused{At: h.at(), RunID: first.RunID, Report: TrustReport{Causes: []string{CauseRulesetChanged}, Commits: []string{"x1"}}})
	rs := h.runStage()
	if rs.Status == nil || rs.Status.Key != first.Status.Key || rs.Status.Attempt != 1 {
		t.Fatalf("started after approval with status %+v, want %+v", rs.Status, first.Status)
	}
}
