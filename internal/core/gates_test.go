package core

import (
	"slices"
	"testing"
	"time"

	"github.com/mayusuk/agent-loop/contract"
)

// The checking state: a review starts only once the head's required gates
// pass (TECHNICAL-SPEC §8.4, PRODUCT-SPEC FR-6 AC10).

// checking asserts the item waits in checking for a review of kind, with a
// first gate read of the head and no stage started.
func (h *harness) checking(kind contract.ReviewKind) *harness {
	h.t.Helper()
	h.state(StateChecking)
	h.noRunStage()
	cg, ok := h.checkGates()
	if !ok || cg.Head != h.s.Change.Head || cg.Change != h.s.Change.Ref || cg.Recheck {
		h.t.Fatalf("CheckGates = %+v (found %t), want a first read of %s", cg, ok, h.s.Change.Head)
	}
	if h.s.GateWait == nil || h.s.GateWait.Kind != kind {
		h.t.Fatalf("gate wait = %+v, want kind %s", h.s.GateWait, kind)
	}
	return h
}

// gates answers the gate check with the gates read on head.
func (h *harness) gates(head string, gs ...Gate) *harness {
	h.t.Helper()
	return h.do(GatesChecked{At: h.at(), Head: head, Gates: gs})
}

func pass(n string) Gate    { return Gate{Name: n, State: GatePass} }
func fail(n string) Gate    { return Gate{Name: n, State: GateFail} }
func pending(n string) Gate { return Gate{Name: n, State: GatePending} }
func missing(n string) Gate { return Gate{Name: n, State: GateMissing} }

// manual turns off the harness's automatic gate answers from here on.
func (h *harness) manual() *harness { h.manualGates = true; return h }

// TestFR6AC10_EveryReviewStartGoesThroughChecking: each path that starts a
// review enters checking first, keeps the review kind it had, and starts
// that review once the gates pass.
func TestFR6AC10_EveryReviewStartGoesThroughChecking(t *testing.T) {
	cases := []struct {
		name string
		// to brings the item to the step that starts a review, and takes
		// that step with automatic gate answers off.
		to   func(t *testing.T) *harness
		kind contract.ReviewKind
	}{
		{"implement done", func(t *testing.T) *harness {
			return newHarness(t, Policy{}).manual().start(nil).implemented("h1")
		}, contract.KindRound},
		{"change adopted", func(t *testing.T) *harness {
			return newHarness(t, Policy{}).manual().start(&Change{Ref: "57", Head: "h2"},
				ReviewRecord{Commit: "h1", Kind: contract.KindRound, Findings: []Finding{fixed4}})
		}, contract.KindRound},
		{"address done, findings mode", func(t *testing.T) *harness {
			h := inReview(t, Policy{}).reviewed([]Finding{open4}).addressMode(contract.ModeFindings)
			return h.manual().addressed("h2")
		}, contract.KindRound},
		{"address done, manual mode", func(t *testing.T) *harness {
			h := inReview(t, Policy{})
			h.do(ManualCommentChanged{At: h.at(), Comment: "MC-1"})
			h.reviewed(nil).state(StateMerging).check(clean()).addressMode(contract.ModeManual)
			return h.manual().addressed("h2")
		}, contract.KindManualReply},
		{"address done, base_update mode", func(t *testing.T) *harness {
			h := merging(t, Policy{})
			c := clean()
			c.ContainsBase = false
			h.check(c)
			h.do(BaseConflicts{At: h.at()}).addressMode(contract.ModeBaseUpdate)
			return h.manual().addressed("h3")
		}, contract.KindBaseUpdate},
		{"conflict-free base update", func(t *testing.T) *harness {
			h := merging(t, Policy{})
			c := clean()
			c.ContainsBase = false
			h.check(c)
			return h.manual().do(BaseUpdated{At: h.at(), Head: "h3"})
		}, contract.KindBaseUpdate},
		{"stale review", func(t *testing.T) *harness {
			h := inReview(t, Policy{}).manual()
			h.do(HeadMoved{At: h.at(), Commit: "h2"})
			return h.reviewed(nil) // a review of h1, now stale
		}, contract.KindRound},
		{"merge cause 2: head moved after the review", func(t *testing.T) *harness {
			h := merging(t, Policy{}).manual()
			c := clean()
			c.Head = "h2"
			return h.check(c)
		}, contract.KindRound},
		{"next-stage rule 4 after an owner push and resume", func(t *testing.T) *harness {
			h := merging(t, Policy{}).owner(MarkerNeedsOwner, true).state(StateEscalated)
			h.do(HeadMoved{At: h.at(), Commit: "h2"})
			return h.manual().owner(MarkerNeedsOwner, false)
		}, contract.KindOwnerPush},
		{"next-stage rule 3: replies not ruled on", func(t *testing.T) *harness {
			h := inReview(t, Policy{})
			h.do(ManualCommentChanged{At: h.at(), Comment: "MC-1"})
			h.reviewed(nil).check(clean()).addressMode(contract.ModeManual)
			// Paused while checking, nothing is in flight: the resume
			// chooses the stage again, by rule 3.
			h.manual().addressed("h2").state(StateChecking)
			h.owner(MarkerPaused, true).state(StatePaused)
			h.owner(MarkerPaused, false)
			if r := h.record().Rule; r != "FR-10 AC3 resume: TECHNICAL-SPEC §8.2 rule 3: manual-comment replies not ruled on" {
				t.Fatalf("resume rule %q", r)
			}
			return h
		}, contract.KindManualReply},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := c.to(t).checking(c.kind)
			head := h.s.Change.Head
			h.gates(head, pass("lint"), pass("test")).reviewKind(c.kind)
			if got := h.runStage().Review.Commit; got != head {
				t.Fatalf("review of %s, want %s", got, head)
			}
		})
	}
}

// TestFR6AC10_PassingGatesStartTheReviewWithNoWait: a head whose gates
// already pass (or that has none) goes to in_review on the first read.
func TestFR6AC10_PassingGatesStartTheReviewWithNoWait(t *testing.T) {
	for name, gs := range map[string][]Gate{"passing gates": {pass("lint"), pass("test")}, "no required gates": nil} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, Policy{}).manual().start(nil).implemented("h1").checking(contract.KindRound)
			h.gates("h1", gs...).reviewKind(contract.KindRound)
			if hasAction[Wait](h.acts) || hasAction[CheckGates](h.acts) {
				t.Fatalf("waited on passing gates: %v", h.record().Actions)
			}
			if h.s.GateWait != nil {
				t.Fatalf("gate wait kept after the review started: %+v", h.s.GateWait)
			}
		})
	}
}

// TestFR16AC1_PendingGatesWaitUntilTheTimeLimit: a pending or missing gate
// keeps the item in checking, read again each poll interval; at the merge
// stage's time limit, counted from entering checking, it escalates with
// time_limit naming each gate with no result (plan #481 D4, D10).
func TestFR16AC1_PendingGatesWaitUntilTheTimeLimit(t *testing.T) {
	h := newHarness(t, Policy{Stages: map[contract.Stage]StageLimits{StageMerge: {TimeLimit: time10m}}}).manual()
	h.start(nil).implemented("h1").checking(contract.KindRound)
	entered := h.record().At
	if want := entered.Add(time10m); !h.s.GateWait.Deadline.Equal(want) {
		t.Fatalf("deadline %v, want %v", h.s.GateWait.Deadline, want)
	}
	for range 3 {
		h.gates("h1", pass("lint"), pending("test"), missing("e2e")).state(StateChecking)
		h.noRunStage()
		cg, ok := h.checkGates()
		if !ok || !cg.Recheck || cg.Head != "h1" || !hasAction[Wait](h.acts) {
			t.Fatalf("pending gates: actions %v, CheckGates %+v", h.record().Actions, cg)
		}
	}
	h.do(GatesChecked{At: At{entered.Add(time10m)}, Head: "h1", Gates: []Gate{pass("lint"), pending("test"), missing("e2e")}})
	ps := h.escalation(ReasonTimeLimit)
	if !slices.Equal(ps.Gates, []string{"test", "e2e"}) || !slices.Equal(h.s.Escalation.Gates, ps.Gates) {
		t.Fatalf("escalation names %v, want the gates with no result [test e2e]", ps.Gates)
	}
	if ps.Stage != contract.StageReview || h.s.GateWait != nil {
		t.Fatalf("escalation stage %s, gate wait %+v", ps.Stage, h.s.GateWait)
	}

	// A pending gate that passes before the limit starts the review.
	h = newHarness(t, Policy{}).manual().start(nil).implemented("h1").checking(contract.KindRound)
	h.gates("h1", pending("test")).state(StateChecking)
	h.gates("h1", pass("test")).reviewKind(contract.KindRound)
}

// TestFR6AC10_FailedGateEscalates: until T5 (#486) sends it to the coder, a
// failed gate before a review escalates with gate_failed, naming the
// failed gates only.
func TestFR6AC10_FailedGateEscalates(t *testing.T) {
	h := newHarness(t, Policy{}).manual().start(nil).implemented("h1").checking(contract.KindRound)
	h.gates("h1", fail("test"), pass("lint"), pending("e2e"), fail("vet"))
	ps := h.escalation(ReasonGateFailed)
	h.noRunStage()
	if !slices.Equal(ps.Gates, []string{"test", "vet"}) || ps.Stage != contract.StageReview {
		t.Fatalf("gate_failed escalation = %+v", ps)
	}
	// The resume reads the gates again before the review.
	h.owner(MarkerNeedsOwner, false).checking(contract.KindRound)
}

// TestFR6AC10_RoundAllowanceIsCheckedBeforeTheGates: a counted round that
// the allowance refuses escalates at once; the loop never waits on gates
// for it (FR-6 AC8).
func TestFR6AC10_RoundAllowanceIsCheckedBeforeTheGates(t *testing.T) {
	h := inReview(t, Policy{}).reviewed([]Finding{open4}).manual()
	h.s.RoundsUsed = h.s.Allowance(h.p)
	h.addressed("h2")
	h.escalation(ReasonRoundLimit)
	if hasAction[CheckGates](h.acts) || h.s.GateWait != nil {
		t.Fatalf("gates read for a refused round: %v", h.record().Actions)
	}
	// An uncounted review isn't refused: it goes to checking.
	h = merging(t, Policy{}).manual()
	h.s.RoundsUsed = h.s.Allowance(h.p)
	c := clean()
	c.ContainsBase = false
	h.check(c).do(BaseUpdated{At: h.at(), Head: "h3"}).checking(contract.KindBaseUpdate)
}

// TestFR6AC10_HeadMovedWhileCheckingReadsTheNewHead: a read of an older
// head doesn't start the review; the new head's gates are read at once.
func TestFR6AC10_HeadMovedWhileCheckingReadsTheNewHead(t *testing.T) {
	h := newHarness(t, Policy{}).manual().start(nil).implemented("h1").checking(contract.KindRound)
	h.do(HeadMoved{At: h.at(), Commit: "h2"}).state(StateChecking)
	h.gates("h1", pass("test")).state(StateChecking)
	cg, ok := h.checkGates()
	if !ok || cg.Head != "h2" || cg.Recheck || hasAction[Wait](h.acts) {
		t.Fatalf("after a read of the old head: CheckGates %+v (found %t), actions %v", cg, ok, h.record().Actions)
	}
	h.gates("h2", pass("test")).reviewKind(contract.KindRound)
	if got := h.runStage().Review.Commit; got != "h2" {
		t.Fatalf("review of %s, want h2", got)
	}
}

// TestFR6AC10_AHoldDropsTheGateWait: a pause or an owner escalation drops
// the gate read, since no work is in flight; leaving the hold checks the
// gates again for a review of the kept kind.
func TestFR6AC10_AHoldDropsTheGateWait(t *testing.T) {
	h := inReview(t, Policy{})
	h.do(ManualCommentChanged{At: h.at(), Comment: "MC-1"})
	h.reviewed(nil).check(clean()).addressMode(contract.ModeManual)
	h.manual().addressed("h2").checking(contract.KindManualReply)

	h.owner(MarkerPaused, true).state(StatePaused)
	if h.s.GateWait != nil || h.s.Running != "" {
		t.Fatalf("paused: gate wait %+v, running %q", h.s.GateWait, h.s.Running)
	}
	h.gates("h2", pass("test")).state(StatePaused) // a late read is ignored
	h.noRunStage()
	h.owner(MarkerPaused, false).checking(contract.KindManualReply)

	h.owner(MarkerNeedsOwner, true).state(StateEscalated)
	h.owner(MarkerNeedsOwner, false).checking(contract.KindManualReply)
	h.gates("h2", pass("test")).reviewKind(contract.KindManualReply)
}

// TestFR10AC8_ProjectResumeGivesTheGateWaitANewTimeLimit: the project pause
// held the gate reads, so the wait gets a new limit.
func TestFR10AC8_ProjectResumeGivesTheGateWaitANewTimeLimit(t *testing.T) {
	h := newHarness(t, Policy{Stages: map[contract.Stage]StageLimits{StageMerge: {TimeLimit: time10m}}}).manual()
	h.start(nil).implemented("h1").checking(contract.KindRound)
	resumed := t0.Add(5 * time.Hour)
	h.do(ProjectResumed{At: At{resumed}}).state(StateChecking)
	if want := resumed.Add(time10m); !h.s.GateWait.Deadline.Equal(want) {
		t.Fatalf("deadline %v, want %v", h.s.GateWait.Deadline, want)
	}
	h.do(GatesChecked{At: At{resumed.Add(time.Minute)}, Head: "h1", Gates: []Gate{pending("test")}}).state(StateChecking)
}

// TestFR6AC10_RetriesAndCrashRerunsDontCheckAgain: a failed or crashed
// review runs again on the same head without another gate read.
func TestFR6AC10_RetriesAndCrashRerunsDontCheckAgain(t *testing.T) {
	h := inReview(t, Policy{}).manual()
	h.result(contract.OutcomeFailed).reviewKind(contract.KindRound)
	if h.runStage().Attempt != 2 || hasAction[CheckGates](h.acts) {
		t.Fatalf("retry: attempt %d, actions %v", h.runStage().Attempt, h.record().Actions)
	}
	h.do(StageCrashed{At: h.at(), RunID: h.runID()}).reviewKind(contract.KindRound)
	if h.runStage().Attempt != 2 || hasAction[CheckGates](h.acts) {
		t.Fatalf("crash rerun: attempt %d, actions %v", h.runStage().Attempt, h.record().Actions)
	}
}

// TestFR6AC10_GateEventsOutsideCheckingAreIgnored: a gate read that comes
// back after the item left checking changes nothing.
func TestFR6AC10_GateEventsOutsideCheckingAreIgnored(t *testing.T) {
	h := inReview(t, Policy{})
	before := h.s.Clone()
	h.gates("h1", fail("test"))
	h.state(StateInReview)
	if h.record().Rule != "ignored" || h.s.Run.RunID != before.Run.RunID {
		t.Fatalf("rule %q, run %+v", h.record().Rule, h.s.Run)
	}
}
