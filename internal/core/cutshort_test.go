package core

import (
	"testing"
	"time"

	"github.com/mayusuk/agent-loop/contract"
)

// limited ends the running run at its provider's limit. pushed is the commit
// the run left on the branch, if any.
func (h *harness) cutLimited(pushed string) *harness {
	h.t.Helper()
	at := h.at()
	return h.do(StageResult{At: at, RunID: h.runID(), Stage: h.s.Run.Stage, Outcome: contract.OutcomeFailed, RetryAt: at.When().Add(time.Hour), Pushed: pushed})
}

func (h *harness) crash(pushed string) *harness {
	h.t.Helper()
	return h.do(StageCrashed{At: h.at(), RunID: h.runID(), Pushed: pushed})
}

func (h *harness) dailyLimited() *harness {
	h.t.Helper()
	return h.do(DailyLimitReached{At: h.at(), RunID: h.runID()}).state(StateWaitingLimit)
}

func (h *harness) waitEnds() *harness {
	h.t.Helper()
	if h.s.LimitWait.Reason == WaitProviderLimit {
		return h.do(ProviderLimitEnded{At{h.s.LimitWait.Until}})
	}
	return h.do(DayBoundary{At: h.at()})
}

// checkedThen wants the environment check of head in verifying, with no gate
// read, and then, once it passes, the kept review of kind on head.
func (h *harness) checkedThen(head string, kind contract.ReviewKind) *harness {
	h.t.Helper()
	h.state(StateVerifying).noRunStage()
	c, ok := action[CheckEnvironment](h)
	if _, gates := h.checkGates(); !ok || gates || c.Stage != contract.StageAddress || c.Change != "57" || h.s.Held.Head != head {
		h.t.Fatalf("actions %v, held %+v; want the environment check of %s", h.record().Actions, h.s.Held, head)
	}
	h.env(EnvironmentPassed).nothingHeld().checking(kind)
	if _, ok := action[PostHeld](h); ok {
		h.t.Fatal("a commit with no result was posted")
	}
	if c, ok := h.checkGates(); !ok || c.Head != head {
		h.t.Fatalf("gates of %+v, want %s", c, head)
	}
	return h.gates(head, pass("test")).reviewKind(kind)
}

// findingsRun is an address run in findings mode on h1.
func findingsRun(t *testing.T, p Policy) *harness {
	t.Helper()
	return inReview(t, p).manual().reviewed([]Finding{open4}).addressMode(contract.ModeFindings)
}

// cutShort are the ways a coder run that pushed h2 can be cut short, each up
// to the item's next stage.
var cutShort = map[string]func(h *harness) *harness{
	"provider limit": func(h *harness) *harness { return h.cutLimited("h2").state(StateWaitingLimit).waitEnds() },
	"provider limit, resumed": func(h *harness) *harness {
		h.cutLimited("h2")
		return h.do(OwnerCommand{At: h.at(), Command: CommandResume})
	},
	"crash, then daily limit": func(h *harness) *harness { return h.crash("h2").dailyLimited().waitEnds() },
	"failed, then daily limit": func(h *harness) *harness {
		h.do(StageResult{At: h.at(), RunID: h.runID(), Stage: h.s.Run.Stage, Outcome: contract.OutcomeFailed, Pushed: "h2"})
		return h.dailyLimited().waitEnds()
	},
	"crash, then the project's provider hold": func(h *harness) *harness {
		h.crash("h2")
		h.do(ProviderLimitReached{At: h.at(), RunID: h.runID(), Until: t0.Add(100 * time.Hour)})
		return h.waitEnds()
	},
	"crash under a pause": func(h *harness) *harness {
		run := h.runID()
		h.owner(MarkerPaused, true).do(StageCrashed{At: h.at(), RunID: run, Pushed: "h2"}).state(StatePaused)
		return h.owner(MarkerPaused, false)
	},
	"limit under an owner escalation": func(h *harness) *harness {
		run := h.runID()
		h.owner(MarkerNeedsOwner, true)
		h.do(StageResult{At: h.at(), RunID: run, Stage: contract.StageAddress, Outcome: contract.OutcomeFailed, RetryAt: t0.Add(100 * time.Hour), Pushed: "h2"})
		return h.state(StateEscalated).owner(MarkerNeedsOwner, false)
	},
	"time limit": func(h *harness) *harness {
		h.do(StageTimedOut{At: h.at(), RunID: h.runID(), Pushed: "h2"}).escalation(ReasonTimeLimit)
		return h.owner(MarkerNeedsOwner, false)
	},
	"needs_owner": func(h *harness) *harness {
		h.do(StageResult{At: h.at(), RunID: h.runID(), Stage: h.s.Run.Stage, Outcome: contract.OutcomeNeedsOwner, Pushed: "h2"})
		return h.owner(MarkerNeedsOwner, false)
	},
	"blocked": func(h *harness) *harness {
		h.do(StageResult{At: h.at(), RunID: h.runID(), Stage: h.s.Run.Stage, Outcome: contract.OutcomeBlocked, Pushed: "h2",
			Blocked: &BlockedOutcome{Dependency: "61", State: DependencyOpen}}).state(StateBlocked)
		return h.do(DependencyClosed{At: h.at(), Dependency: "61", Done: true})
	},
	"fourth crash": func(h *harness) *harness {
		h.crash("h2").crash("").crash("").crash("").escalation(ReasonWorkerLost)
		// The feed's late event for the coder's own push is no owner push.
		h.do(HeadMoved{At: h.at(), Commit: "h2"})
		return h.owner(MarkerNeedsOwner, false)
	},
}

// TestTECH85_ACutShortRunsPushIsCheckedBeforeItsReview (#640): the head that
// an address run in findings mode, or a gate fix, pushed before it was cut
// short gets the environment check before its gates and its review.
func TestTECH85_ACutShortRunsPushIsCheckedBeforeItsReview(t *testing.T) {
	runs := map[string]func(t *testing.T) *harness{
		"findings": func(t *testing.T) *harness { return findingsRun(t, envPolicy()) },
		"gate fix": func(t *testing.T) *harness {
			h := checkingH1(t, envPolicy())
			h.s.PassedHead = "h1"
			return h.gates("h1", fail("test")).addressMode(contract.ModeGateFailed)
		},
	}
	for mode, start := range runs {
		for name, cut := range cutShort {
			t.Run(mode+"/"+name, func(t *testing.T) { cut(start(t)).checkedThen("h2", contract.KindRound) })
		}
	}
}

// TestFR5AC9_ACutShortBaseUpdateIsChecked: a conflicting base update from
// checking pushed its merge and was then limited. The kept review keeps its
// kind and counts.
func TestFR5AC9_ACutShortBaseUpdateIsChecked(t *testing.T) {
	h := checkingH1(t, envPolicy())
	h.do(GatesChecked{At: h.at(), Head: "h1", Gates: []Gate{{Name: "test", State: GateMissing}}, Conflicts: true})
	h.do(BaseConflicts{At: h.at()}).addressMode(contract.ModeBaseUpdate)
	h.cutLimited("h2").waitEnds().checkedThen("h2", contract.KindRound)
}

// TestFR3AC4_ACutShortImplementsPushIsChecked: an implement run pushed and was
// cut short, and a pull request from its branch was opened by hand. The run
// after it adopts that change, whose head nothing has checked.
func TestFR3AC4_ACutShortImplementsPushIsChecked(t *testing.T) {
	h := newHarness(t, envPolicy()).manual().start(nil).cutLimited("h1").waitEnds().state(StateImplementing).noCheck()
	h.implemented("h1").checkedThen("h1", contract.KindRound)

	// The change appeared while the run that pushed was still going.
	h = newHarness(t, envPolicy()).manual().start(nil)
	h.do(StageResult{At: h.at(), RunID: h.runID(), Stage: contract.StageImplement, Outcome: contract.OutcomeDone, Pushed: "h1",
		Implement: &ImplementOutcome{Change: "57", Head: "h1"}}).checkedThen("h1", contract.KindRound)

	// Another change, which no coder run of the item pushed: git says so.
	newHarness(t, envPolicy()).manual().start(nil).cutLimited("h1").waitEnds().implemented("x1").asks("x1").
		notNeeded("x1").checking(contract.KindRound)
}

// asks wants verifying to ask whether head has an unchecked commit of a coder,
// before any check.
func (h *harness) asks(head string) *harness {
	h.t.Helper()
	h.state(StateVerifying).noRunStage()
	c, ok := action[CheckEnvironment](h)
	if !ok || !c.OnlyCoders || len(c.Unchecked) == 0 || h.s.Change.Head != head {
		h.t.Fatalf("check %+v of %s, want the question about %s", c, h.s.Change.Head, head)
	}
	return h
}

// notNeeded answers that the head has none.
func (h *harness) notNeeded(head string, settled ...string) *harness {
	h.t.Helper()
	return h.do(EnvironmentChecked{At: h.at(), RunID: h.s.Held.Check.RunID, Head: head, Answer: EnvironmentNotNeeded, Settled: settled}).noCheck().nothingHeld()
}

// TestFR12AC4_AnOwnersPushStaysOutOfTheCheck (D3): it is checked only while the
// branch still has a coder's unchecked commit.
func TestFR12AC4_AnOwnersPushStaysOutOfTheCheck(t *testing.T) {
	paused := func(h *harness, pushed string) *harness {
		run := h.runID()
		h.owner(MarkerPaused, true).do(StageCrashed{At: h.at(), RunID: run, Pushed: pushed}).state(StatePaused)
		return h.do(HeadMoved{At: h.at(), Commit: "o1"}).owner(MarkerPaused, false)
	}
	t.Run("the coder pushed nothing", func(t *testing.T) {
		paused(findingsRun(t, envPolicy()), "").noCheck().nothingHeld().checking(contract.KindOwnerPush)
	})
	t.Run("on top of the coder's push", func(t *testing.T) {
		h := paused(findingsRun(t, envPolicy()), "h2").asks("o1")
		h.do(EnvironmentChecked{At: h.at(), RunID: h.s.Held.Check.RunID, Head: "o1", Answer: EnvironmentPassed, Contains: []string{"h2"}})
		h.nothingHeld().checking(contract.KindOwnerPush)
		if len(h.s.Unchecked) != 0 {
			t.Errorf("unchecked %+v after the pass", h.s.Unchecked)
		}
	})
	t.Run("on top, and the check fails", func(t *testing.T) {
		h := paused(findingsRun(t, envPolicy()), "h2").asks("o1").env(EnvironmentFailed).addressMode(contract.ModeEnvironmentFailed)
		if c := h.runStage().EnvironmentCheck; c == nil || c.Head != "o1" {
			t.Errorf("fix of %+v, want o1", c)
		}
	})
	t.Run("in place of the coder's push", func(t *testing.T) {
		h := paused(findingsRun(t, envPolicy()), "h2").asks("o1").notNeeded("o1").checking(contract.KindOwnerPush)
		// A later owner's push is asked about once, and a base merge isn't.
		h.owner(MarkerPaused, true).do(HeadMoved{At: h.at(), Commit: "o2"}).owner(MarkerPaused, false).asks("o2").notNeeded("o2")
		h.do(GatesChecked{At: h.at(), Head: "o2", Gates: []Gate{{Name: "test", State: GateMissing}}, Conflicts: true})
		h.do(BaseUpdated{At: h.at(), Head: "m1"}).noCheck().checking(contract.KindOwnerPush).gates("m1", pass("test")).reviewKind(contract.KindOwnerPush)
	})
	t.Run("back to the coder's push", func(t *testing.T) {
		h := paused(findingsRun(t, envPolicy()), "h2").asks("o1").notNeeded("o1")
		h.owner(MarkerPaused, true).do(HeadMoved{At: h.at(), Commit: "h2"}).owner(MarkerPaused, false).checkedThen("h2", contract.KindOwnerPush)
	})
	t.Run("in place of it, during its check", func(t *testing.T) {
		h := findingsRun(t, envPolicy()).cutLimited("h2").waitEnds().owner(MarkerPaused, true)
		h.do(HeadMoved{At: h.at(), Commit: "o1"}).env(EnvironmentNotStarted).owner(MarkerPaused, false).asks("o1")
		h.notNeeded("o1").checking(contract.KindRound)
	})
	t.Run("another coder's push during the question", func(t *testing.T) {
		h := paused(findingsRun(t, envPolicy()), "h2").asks("o1")
		h.do(HeadMoved{At: h.at(), Commit: "h3"}).owner(MarkerPaused, true).do(HeadMoved{At: h.at(), Commit: "o2"}).owner(MarkerPaused, false)
		// The answer is about h2 only.
		h.do(EnvironmentChecked{At: h.at(), RunID: h.s.Held.Check.RunID, Head: "o2", Answer: EnvironmentNotNeeded}).asks("o2")
		if c, _ := action[CheckEnvironment](h); len(c.Unchecked) != 2 {
			t.Errorf("asks about %+v", c.Unchecked)
		}
	})
	t.Run("with no coder run", func(t *testing.T) {
		h := inReview(t, envPolicy()).manual().owner(MarkerPaused, true)
		h.reviewedUnderHold(nil)
		h.do(HeadMoved{At: h.at(), Commit: "o1"}).owner(MarkerPaused, false).noCheck().nothingHeld()
	})
}

func (h *harness) reviewedUnderHold(fs []Finding) {
	h.t.Helper()
	rv := h.s.Run.Review
	h.do(StageResult{At: h.at(), RunID: h.runID(), Stage: contract.StageReview, Outcome: contract.OutcomeDone,
		Review: &ReviewOutcome{Commit: rv.Commit, Kind: rv.Kind, Findings: fs}})
}

// TestFR3AC5_ACutShortPushThatFailsItsCheckIsFixed: a failed check starts an
// environment fix, and its result goes on to the kept review.
func TestFR3AC5_ACutShortPushThatFailsItsCheckIsFixed(t *testing.T) {
	h := findingsRun(t, envPolicy()).cutLimited("h2").waitEnds().env(EnvironmentFailed).addressMode(contract.ModeEnvironmentFailed)
	if a := h.runStage(); a.EnvironmentCheck == nil || a.EnvironmentCheck.Head != "h2" || a.Attempt != 1 || a.Status == nil {
		t.Fatalf("fix %+v", a)
	}
	h.held("h3").env(EnvironmentPassed).nothingHeld().checking(contract.KindRound)
	if _, ok := action[PostHeld](h); ok {
		t.Error("nothing is to be posted")
	}
}

// TestFR6AC8_NoEnvironmentCheckForARefusedReview (D5): the round allowance
// comes first.
func TestFR6AC8_NoEnvironmentCheckForARefusedReview(t *testing.T) {
	p := envPolicy()
	p.MaxRounds, p.ResumeRounds = 1, 1
	h := inReview(t, p).manual().reviewed([]Finding{open4}).owner(MarkerNeedsOwner, false).addressMode(contract.ModeFindings)
	h.s.RoundsAdded = 0
	h.cutLimited("h2").waitEnds().noCheck().escalation(ReasonRoundLimit)
	h.owner(MarkerNeedsOwner, false).checkedThen("h2", contract.KindRound)
}

// TestFR3AC7_HoldsOfACutShortPush (D4): a pause keeps the commit waiting for
// its check, and an abort or a release drops it, since nothing is to be
// posted.
func TestFR3AC7_HoldsOfACutShortPush(t *testing.T) {
	verifying := func() *harness {
		return findingsRun(t, envPolicy()).cutLimited("h2").waitEnds().state(StateVerifying)
	}
	t.Run("pause before the answer", func(t *testing.T) {
		h := verifying().owner(MarkerPaused, true).env(EnvironmentFailed).state(StatePaused).owner(MarkerPaused, false)
		h.checkedThen("h2", contract.KindRound)
	})
	t.Run("pass under a pause", func(t *testing.T) {
		h := verifying().owner(MarkerPaused, true).env(EnvironmentPassed).state(StatePaused).nothingHeld()
		if _, ok := h.checkGates(); ok {
			t.Fatal("the gates are read under a pause")
		}
		h.owner(MarkerPaused, false).noCheck().checking(contract.KindRound)
	})
	for _, end := range []Event{OwnerCommand{Command: CommandAbort}, MarkerChanged{By: RoleOwner, Marker: MarkerInProgress}} {
		h := verifying().owner(MarkerPaused, true).env(EnvironmentNotStarted).state(StatePaused)
		h.do(end).noCheck().nothingHeld()
	}
}

// TestFR16AC5_TheReviewAfterTheCheckKeepsTheBypass: the owner ended the
// provider wait, and the item's next agent stage is the review.
func TestFR16AC5_TheReviewAfterTheCheckKeepsTheBypass(t *testing.T) {
	h := cutShort["provider limit, resumed"](findingsRun(t, envPolicy())).checkedThen("h2", contract.KindRound)
	if !h.runStage().Bypass {
		t.Error("the review doesn't have the owner's bypass")
	}
}

// TestFR3AC4_WithoutAnEnvironmentACutShortPushIsReviewed.
func TestFR3AC4_WithoutAnEnvironmentACutShortPushIsReviewed(t *testing.T) {
	h := findingsRun(t, Policy{}).cutLimited("h2")
	h.do(HeadMoved{At: h.at(), Commit: "h2"}).waitEnds().noCheck().checking(contract.KindRound)
}
