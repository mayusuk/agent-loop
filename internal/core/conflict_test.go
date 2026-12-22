package core

import (
	"testing"
	"time"

	"github.com/mayusuk/agent-loop/contract"
)

// A change that conflicts with its base while it waits for its gates gets a
// base update from checking (TECHNICAL-SPEC §8.4 rule 5, D51, #539).

// conflict answers the gate check with a head that conflicts with its base.
func (h *harness) conflict(gs ...Gate) *harness {
	h.t.Helper()
	return h.do(GatesChecked{At: h.at(), Head: h.s.Change.Head, Gates: gs, Conflicts: true})
}

// updating asserts a base update from checking just started, counted, with
// the review of kind still kept.
func (h *harness) updating(kind contract.ReviewKind, count int) *harness {
	h.t.Helper()
	h.state(StateAddressing)
	h.noRunStage()
	if !hasAction[UpdateBase](h.acts) || hasAction[CheckGates](h.acts) || !h.s.UpdatingBase {
		h.t.Fatalf("actions %v, updating %t, want a base update", h.record().Actions, h.s.UpdatingBase)
	}
	if f := h.s.BaseUpdateFrom; f == nil || f.Kept.Kind != kind || f.Head != h.s.Change.Head || h.s.NextKind != kind {
		h.t.Fatalf("kept review %+v, next kind %q, want %s from %s", f, h.s.NextKind, kind, h.s.Change.Head)
	}
	return h.baseUpdates(count)
}

func (h *harness) baseUpdates(want int) *harness {
	h.t.Helper()
	if h.s.BaseUpdates != want {
		h.t.Fatalf("base updates = %d, want %d", h.s.BaseUpdates, want)
	}
	return h
}

// conflicted is an implemented item whose missing gate and conflict started
// a base update from checking.
func conflicted(t *testing.T, p Policy) *harness {
	t.Helper()
	return newHarness(t, p).manual().start(nil).implemented("h1").checking(contract.KindRound).
		conflict(missing("test")).updating(contract.KindRound, 1)
}

func TestFR6AC10_ConflictingChangeUpdatesBaseFromChecking(t *testing.T) {
	const rule = "TECHNICAL-SPEC §8.4 rule 5: no gate result and the change conflicts with its base: base update (D51)"
	for name, g := range map[string]Gate{"missing": missing("test"), "pending": pending("test")} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, Policy{}).manual().start(nil).implemented("h1").checking(contract.KindRound)
			h.conflict(pass("lint"), g).updating(contract.KindRound, 1)
			if r := h.record().Rule; r != rule {
				t.Fatalf("rule %q", r)
			}
			// The merge conflicts: a counted agent run in base_update mode.
			h.do(BaseConflicts{At: h.at()}).addressMode(contract.ModeBaseUpdate).baseUpdates(1)
			// It moves the head: back to checking for the same review, with a
			// new deadline, then that review.
			h.addressed("h2").checking(contract.KindRound).baseUpdates(1)
			if want := h.record().At.Add(h.p.limits(StageMerge).TimeLimit); !h.s.GateWait.Deadline.Equal(want) || h.s.BaseUpdateFrom != nil {
				t.Fatalf("deadline %v, want %v; still updating from %+v", h.s.GateWait.Deadline, want, h.s.BaseUpdateFrom)
			}
			h.gates("h2", pass("test")).reviewKind(contract.KindRound)
			h.reviewed(nil).state(StateMerging).baseUpdates(1)
		})
	}
}

// The merge was clean after all: back to checking for the kept review, not
// a base_update review, also when the feed showed the push first.
func TestFR6AC10_CleanBaseUpdateFromCheckingKeepsTheReview(t *testing.T) {
	for _, fed := range []bool{false, true} {
		h := conflicted(t, Policy{})
		old := h.s.BaseUpdateFrom.Kept.Deadline
		if fed {
			h.do(HeadMoved{At: h.at(), Commit: "h2"}).state(StateAddressing)
		}
		h.do(BaseUpdated{At: h.at(), Head: "h2"}).checking(contract.KindRound).baseUpdates(1)
		if !h.s.GateWait.Deadline.After(old) {
			t.Fatalf("fed %t: deadline %v, want a new one after %v", fed, h.s.GateWait.Deadline, old)
		}
		h.gates("h2", pass("test")).reviewKind(contract.KindRound)
	}
}

// Nothing was pushed: the item waits a poll interval in checking with its
// old deadline, never in merging. A moved head isn't counted; a head that
// already contained the base is, so a stale answer can't go on for ever.
func TestFR6AC7_BaseUpdateFromCheckingThatPushedNothing(t *testing.T) {
	waits := func(h *harness, deadline time.Time) {
		h.t.Helper()
		h.state(StateChecking)
		if cg, ok := h.checkGates(); !ok || !cg.Recheck || !hasAction[Wait](h.acts) {
			h.t.Fatalf("actions %v, want a gate read after a poll interval", h.record().Actions)
		}
		if w := h.s.GateWait; w.Kind != contract.KindRound || !w.Deadline.Equal(deadline) {
			h.t.Fatalf("gate wait %+v, want a round with the old deadline %v", w, deadline)
		}
	}
	h := conflicted(t, Policy{})
	d := h.s.BaseUpdateFrom.Kept.Deadline
	h.do(BaseUpdateRefused{At: h.at()}).baseUpdates(0)
	waits(h, d)

	h = conflicted(t, Policy{MaxBaseUpdates: 2})
	d = h.s.BaseUpdateFrom.Kept.Deadline
	h.do(BaseUpdated{At: h.at(), Head: "h1"}).baseUpdates(1)
	waits(h, d)
	h.conflict(missing("test")).updating(contract.KindRound, 2).do(BaseUpdated{At: h.at(), Head: "h1"})
	waits(h, d)
	h.conflict(missing("test")).escalation(ReasonBaseUpdateLimit)
}

func TestFR6AC7_BaseUpdateLimitFromChecking(t *testing.T) {
	h := conflicted(t, Policy{MaxBaseUpdates: 1})
	h.do(BaseConflicts{At: h.at()}).addressed("h2").checking(contract.KindRound)
	ps := h.conflict(missing("test")).escalation(ReasonBaseUpdateLimit)
	if ps.Stage != contract.StageReview || hasAction[UpdateBase](h.acts) || h.s.GateWait != nil {
		t.Fatalf("stage %s, actions %v, gate wait %+v", ps.Stage, h.record().Actions, h.s.GateWait)
	}
	if want := "TECHNICAL-SPEC §8.4 rule 5: the change conflicts with its base and the base updates are used up (FR-6 AC7)"; h.record().Rule != want {
		t.Fatalf("rule %q", h.record().Rule)
	}
}

// The other rules keep their order around rule 5.
func TestFR6AC10_ConflictRuleOrder(t *testing.T) {
	short := Policy{Stages: map[contract.Stage]StageLimits{StageMerge: {TimeLimit: time10m}}}
	checking := func(p Policy) *harness {
		return newHarness(t, p).manual().start(nil).implemented("h1").checking(contract.KindRound)
	}
	t.Run("only behind the base: rule 6 waits", func(t *testing.T) {
		h := checking(Policy{}).gates("h1", pending("test")).state(StateChecking).baseUpdates(0)
		if cg, ok := h.checkGates(); !ok || !cg.Recheck || hasAction[UpdateBase](h.acts) {
			t.Fatalf("actions %v", h.record().Actions)
		}
		if r := h.record().Rule; r != "TECHNICAL-SPEC §8.4 rule 6: required gate pending, check again" {
			t.Fatalf("rule %q", r)
		}
	})
	t.Run("a failed gate: rule 4 fixes it", func(t *testing.T) {
		checking(Policy{}).conflict(fail("test"), missing("lint")).addressMode(contract.ModeGateFailed).baseUpdates(0)
	})
	t.Run("every gate passes: rule 1 reviews", func(t *testing.T) {
		checking(Policy{}).conflict(pass("test")).reviewKind(contract.KindRound).baseUpdates(0)
	})
	t.Run("a read of an older head", func(t *testing.T) {
		h := checking(Policy{})
		h.do(HeadMoved{At: h.at(), Commit: "h2"})
		h.do(GatesChecked{At: h.at(), Head: "h1", Gates: []Gate{missing("test")}, Conflicts: true}).state(StateChecking).baseUpdates(0)
	})
	t.Run("at the deadline: rule 5 before rule 7", func(t *testing.T) {
		h := checking(short)
		h.do(GatesChecked{At: At{h.s.GateWait.Deadline}, Head: "h1", Gates: []Gate{missing("test")}, Conflicts: true})
		h.updating(contract.KindRound, 1)
	})
}

// A base update from merging is as before: its review is base_update.
func TestFR6AC6_BaseUpdateFromMergingStillGetsItsReview(t *testing.T) {
	h := merging(t, Policy{}).manual()
	c := clean()
	c.ContainsBase = false
	h.check(c).state(StateAddressing).baseUpdates(0)
	if h.s.BaseUpdateFrom != nil {
		t.Fatalf("kept %+v", h.s.BaseUpdateFrom)
	}
	h.do(BaseUpdated{At: h.at(), Head: "h3"}).checking(contract.KindBaseUpdate)
	// That review waits, and the base conflicts now: it stays a base_update.
	h.conflict(missing("test")).updating(contract.KindBaseUpdate, 1)
	h.do(BaseConflicts{At: h.at()}).addressed("h4").checking(contract.KindBaseUpdate)
	h.gates("h4", pass("test")).reviewKind(contract.KindBaseUpdate).reviewed(nil).baseUpdates(2)
}

// A hold during the update lets it finish; leaving the hold checks the
// gates for the kept review and never goes to merging.
func TestFR10AC3_HoldDuringABaseUpdateFromChecking(t *testing.T) {
	for _, m := range []string{MarkerPaused, MarkerNeedsOwner} {
		t.Run(m+", update done under the hold", func(t *testing.T) {
			h := conflicted(t, Policy{}).owner(m, true)
			h.do(BaseUpdated{At: h.at(), Head: "h2"}).baseUpdates(1)
			h.noRunStage()
			h.owner(m, false).checking(contract.KindRound)
		})
		t.Run(m+", merge conflicts under the hold", func(t *testing.T) {
			h := conflicted(t, Policy{}).owner(m, true)
			h.do(BaseConflicts{At: h.at()}).baseUpdates(0)
			h.noRunStage()
			h.owner(m, false).checking(contract.KindRound).conflict(missing("test")).updating(contract.KindRound, 1)
		})
		t.Run(m+", address run done under the hold", func(t *testing.T) {
			h := conflicted(t, Policy{})
			h.do(BaseConflicts{At: h.at()}).owner(m, true).addressed("h2").baseUpdates(1)
			h.owner(m, false).checking(contract.KindRound)
		})
		t.Run(m+", resumed while the address run goes on", func(t *testing.T) {
			h := conflicted(t, Policy{})
			h.do(BaseConflicts{At: h.at()}).owner(m, true).owner(m, false).state(StateAddressing)
			h.addressed("h2").checking(contract.KindRound).baseUpdates(1)
		})
	}
}

// A limit that refuses the address run doesn't use up a base update, and
// the kept review's attempt survives the wait.
func TestFR16AC3_LimitsOnABaseUpdateFromChecking(t *testing.T) {
	start := func() *harness {
		h := inReview(t, Policy{}).manual()
		h.result(contract.OutcomeFailed)
		h.do(DailyLimitReached{At: h.at(), RunID: h.runID()}).do(DayBoundary{At: h.at()}).checking(contract.KindRound)
		if h.s.GateWait.Attempt != 2 {
			t.Fatalf("gate wait %+v, want attempt 2", h.s.GateWait)
		}
		return h.conflict(missing("test")).updating(contract.KindRound, 1).do(BaseConflicts{At: h.at()}).addressMode(contract.ModeBaseUpdate)
	}
	after := func(h *harness) {
		h.t.Helper()
		h.checking(contract.KindRound).conflict(missing("test")).updating(contract.KindRound, 1)
		h.do(BaseConflicts{At: h.at()}).addressed("h2").checking(contract.KindRound)
		if h.s.GateWait.Attempt != 2 {
			h.t.Fatalf("gate wait %+v, want the kept attempt 2", h.s.GateWait)
		}
	}
	h := start()
	h.do(DailyLimitReached{At: h.at(), RunID: h.runID()}).state(StateWaitingLimit).baseUpdates(0)
	after(h.do(DayBoundary{At: h.at()}))

	h = start()
	until := h.at().Time.Add(time.Hour)
	h.do(ProviderLimitReached{At: h.at(), RunID: h.runID(), Until: until}).state(StateWaitingLimit).baseUpdates(0)
	after(h.do(ProviderLimitEnded{At: At{until.Add(time.Hour)}}))

	// A retry is a run that already happened: the update stays counted.
	h = start().result(contract.OutcomeFailed).addressMode(contract.ModeBaseUpdate)
	h.do(DailyLimitReached{At: h.at(), RunID: h.runID()}).baseUpdates(1)
}

// An address run that fails for good escalates; the owner's resume checks
// the gates for the kept review again.
func TestFR18AC1_FailedBaseUpdateFromCheckingEscalates(t *testing.T) {
	h := conflicted(t, Policy{Stages: map[contract.Stage]StageLimits{contract.StageAddress: {Attempts: 1}}})
	h.do(BaseConflicts{At: h.at()}).addressed("h1")
	h.escalation(ReasonRetriesExhausted)
	if h.s.BaseUpdateFrom != nil {
		t.Fatalf("still updating from %+v", h.s.BaseUpdateFrom)
	}
	h.owner(MarkerNeedsOwner, false).checking(contract.KindRound).baseUpdates(1)
}
