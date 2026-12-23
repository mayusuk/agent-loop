package core

import (
	"testing"

	"github.com/mayusuk/agent-loop/contract"
)

// TestTECH85_AnotherPushOfTheCodersIsChecked (#640 D14): a coder's push that
// the read after its run missed is heard of as a head move. Wherever D47 calls
// that move the coder's, its commit is checked before its review.
func TestTECH85_AnotherPushOfTheCodersIsChecked(t *testing.T) {
	moved := func(h *harness, head string) *harness { return h.do(HeadMoved{At: h.at(), Commit: head}) }
	runMoved := func(h *harness, head string) *harness {
		return h.do(RunMoved{At: h.at(), RunID: h.runID(), Head: head})
	}
	t.Run("in the daily-limit wait", func(t *testing.T) {
		h := findingsRun(t, envPolicy()).crash("").dailyLimited()
		moved(h, "h2").state(StateWaitingLimit).waitEnds().checkedThen("h2", contract.KindRound)
	})
	t.Run("found by the rerun", func(t *testing.T) {
		h := findingsRun(t, envPolicy()).crash("")
		runMoved(h, "h2").addressMode(contract.ModeFindings).dailyLimited().waitEnds().checkedThen("h2", contract.KindRound)
	})
	t.Run("while the rerun runs", func(t *testing.T) {
		h := findingsRun(t, envPolicy()).crash("")
		moved(h, "h2").dailyLimited().waitEnds().checkedThen("h2", contract.KindRound)
	})
	t.Run("while the item is blocked", func(t *testing.T) {
		h := findingsRun(t, envPolicy())
		h.do(StageResult{At: h.at(), RunID: h.runID(), Stage: contract.StageAddress, Outcome: contract.OutcomeBlocked,
			Blocked: &BlockedOutcome{Dependency: "61", State: DependencyOpen}})
		moved(h, "h2").do(DependencyClosed{At: h.at(), Dependency: "61", Done: true}).checkedThen("h2", contract.KindRound)
	})
	t.Run("while checking", func(t *testing.T) {
		h := moved(checkingH1(t, envPolicy()), "h2").state(StateChecking)
		// The gates of h2 aren't read, so none can start a gate fix or a base update on it.
		h.do(GatesChecked{At: h.at(), Head: "h1", Gates: []Gate{{Name: "test", State: GateMissing}}, Conflicts: true}).checkedThen("h2", contract.KindRound)
	})
	t.Run("found by the gate read", func(t *testing.T) {
		h := checkingH1(t, envPolicy())
		h.do(GatesChecked{At: h.at(), Head: "h1", Moved: "h2", Gates: []Gate{fail("test")}}).checkedThen("h2", contract.KindRound)
	})
	t.Run("while a review runs", func(t *testing.T) {
		h := moved(inReview(t, envPolicy()).manual(), "h2")
		h.do(StageResult{At: h.at(), RunID: h.runID(), Stage: contract.StageReview, Outcome: contract.OutcomeDone,
			Review: &ReviewOutcome{Commit: "h1", Kind: contract.KindRound}}).checkedThen("h2", contract.KindRound)
	})
	t.Run("found by the review", func(t *testing.T) {
		runMoved(inReview(t, envPolicy()).manual(), "h2").checkedThen("h2", contract.KindRound)
	})
	t.Run("found by the merge check", func(t *testing.T) {
		h := inReview(t, envPolicy()).manual().reviewed(nil).state(StateMerging)
		h.do(MergeChecked{At: h.at(), Head: "h2", ContainsBase: true}).checkedThen("h2", contract.KindRound)
	})
	t.Run("between the check and the post", func(t *testing.T) {
		h := findingsRun(t, envPolicy()).held("h2").env(EnvironmentPassed)
		moved(h, "h3").posted().checkedThen("h3", contract.KindRound)
	})
	t.Run("before the first change", func(t *testing.T) {
		h := newHarness(t, envPolicy()).manual().start(nil).crash("")
		runMoved(h, "h1").implemented("h1").checkedThen("h1", contract.KindRound)
	})
	t.Run("a late event for an older commit", func(t *testing.T) {
		h := findingsRun(t, envPolicy()).held("h2").env(EnvironmentPassed).posted().checking(contract.KindRound)
		moved(h, "h1")
		h.do(GatesChecked{At: h.at(), Head: "h1", Gates: []Gate{pass("test")}}).state(StateVerifying)
		// The worker finds the branch at h2, which has passed.
		h.do(EnvironmentChecked{At: h.at(), RunID: h.s.Held.Check.RunID, Head: "h2", Answer: EnvironmentPassed}).checking(contract.KindRound)
	})
}

// TestTECH85_PushesThatGetNoCheck: the owner's own (D47), and the loop's
// conflict-free base merge, whose head the feed can name first.
func TestTECH85_PushesThatGetNoCheck(t *testing.T) {
	t.Run("the owner's, after an escalation", func(t *testing.T) {
		h := findingsRun(t, envPolicy())
		h.do(StageTimedOut{At: h.at(), RunID: h.runID()}).escalation(ReasonTimeLimit)
		h.do(HeadMoved{At: h.at(), Commit: "o1"}).owner(MarkerNeedsOwner, false).noCheck().checking(contract.KindOwnerPush)
	})
	t.Run("the owner's, under a pause", func(t *testing.T) {
		h := findingsRun(t, envPolicy()).owner(MarkerPaused, true)
		run := h.runID()
		h.do(StageCrashed{At: h.at(), RunID: run}).do(HeadMoved{At: h.at(), Commit: "o1"})
		if len(h.s.Unchecked) != 0 {
			t.Fatalf("unchecked %+v", h.s.Unchecked)
		}
	})
	t.Run("a base merge", func(t *testing.T) {
		h := checkingH1(t, envPolicy())
		h.do(GatesChecked{At: h.at(), Head: "h1", Gates: []Gate{{Name: "test", State: GateMissing}}, Conflicts: true})
		h.do(HeadMoved{At: h.at(), Commit: "m1"}).do(BaseUpdated{At: h.at(), Head: "m1"}).noCheck().checking(contract.KindRound)
	})
	t.Run("before the version gate", func(t *testing.T) {
		p := envPolicy()
		p.NoPushCheck = true
		h := findingsRun(t, p).crash("")
		h.do(RunMoved{At: h.at(), RunID: h.runID(), Head: "h2"}).dailyLimited()
		h.do(HeadMoved{At: h.at(), Commit: "h3"}).waitEnds().noCheck().checking(contract.KindRound)
		if h.s.Unchecked != nil {
			t.Errorf("unchecked %+v", h.s.Unchecked)
		}
	})
}

// TestTECH85_ADroppedResultsCommitIsStillUnchecked (#640 D15): the commit of a
// held result that has passed no check is checked when its change is adopted.
func TestTECH85_ADroppedResultsCommitIsStillUnchecked(t *testing.T) {
	closed := func(h *harness) *harness {
		h.do(ChangeClosed{At: h.at(), By: RoleOwner, Change: "57"}).escalation(ReasonChangeClosed)
		return h
	}
	reopened := func(h *harness, head string) *harness {
		return h.do(ChangeReopened{At: h.at(), Change: Change{Ref: "57", Head: head}})
	}
	t.Run("an environment fix adopts a change at the failed head", func(t *testing.T) {
		h := newHarness(t, envPolicy()).manual().start(nil).held("h1").env(EnvironmentFailed).state(StateImplementing)
		h.implemented("h1").checkedThen("h1", contract.KindRound)
	})
	t.Run("closed during the check", func(t *testing.T) {
		reopened(closed(findingsRun(t, envPolicy()).held("h2")), "h2").checkedThen("h2", contract.KindRound)
	})
	t.Run("closed during the check, reopened under a pause", func(t *testing.T) {
		h := findingsRun(t, envPolicy()).held("h2").owner(MarkerPaused, true)
		h.do(ChangeClosed{At: h.at(), By: RoleOwner, Change: "57"})
		reopened(h, "h2").state(StatePaused).owner(MarkerPaused, false).checkedThen("h2", contract.KindRound)
	})
	t.Run("closed while the run was going", func(t *testing.T) {
		reopened(closed(findingsRun(t, envPolicy())), "h2").checkedThen("h2", contract.KindRound)
	})
	t.Run("closed while the run was going, with no push", func(t *testing.T) {
		reopened(closed(findingsRun(t, envPolicy())), "h1").noCheck().checking(contract.KindRound)
	})
	t.Run("closed during a review", func(t *testing.T) {
		reopened(closed(inReview(t, envPolicy()).manual()), "o1").noCheck().checking(contract.KindRound)
	})
	t.Run("closed after the check passed", func(t *testing.T) {
		h := findingsRun(t, envPolicy()).held("h2").env(EnvironmentPassed).posted()
		reopened(closed(h), "h2").noCheck().checking(contract.KindRound)
	})
	t.Run("another commit came between", func(t *testing.T) {
		h := closed(findingsRun(t, envPolicy()).held("h2")).owner(MarkerNeedsOwner, false).state(StateImplementing)
		reopened(h.cutLimited("x1"), "h2").waitEnds().checkedThen("h2", contract.KindRound)
	})
}

// TestTECH85_AnAbortOrAReleaseStartsNoCheckOfACutShortPush (#640 D4).
func TestTECH85_AnAbortOrAReleaseStartsNoCheckOfACutShortPush(t *testing.T) {
	for name, end := range map[string]Event{
		"abort":   OwnerCommand{Command: CommandAbort},
		"release": MarkerChanged{By: RoleOwner, Marker: MarkerInProgress},
	} {
		want := map[string]State{"abort": StateAborted, "release": StateReleased}[name]
		t.Run(name+" while the check runs", func(t *testing.T) {
			h := findingsRun(t, envPolicy()).cutLimited("h2").waitEnds().state(StateVerifying)
			h.do(end).env(EnvironmentNoAnswer).noCheck().nothingHeld().state(want)
			if h.s.Running != "" {
				t.Errorf("still running %s", h.s.Running)
			}
		})
		t.Run(name+" during the run that adopts", func(t *testing.T) {
			h := newHarness(t, envPolicy()).manual().start(nil)
			run := h.runID()
			h.do(end).do(StageResult{At: h.at(), RunID: run, Stage: contract.StageImplement, Outcome: contract.OutcomeDone, Pushed: "h1",
				Implement: &ImplementOutcome{Change: "57", Head: "h1"}}).noCheck().nothingHeld().state(want)
			if h.s.Running != "" {
				t.Errorf("still running %s", h.s.Running)
			}
		})
	}
}
