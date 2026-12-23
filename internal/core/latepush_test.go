package core

import (
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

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
		moved(h, "g2") // the commit before h2 in the same push
		h.do(GatesChecked{At: h.at(), Head: "g2", Gates: []Gate{pass("test")}}).asks("g2")
		if c, _ := action[CheckEnvironment](h); !slices.Equal(c.Unchecked[0].After, []string{"h1", "h2"}) {
			t.Errorf("asks about %+v, want g2 after h1 and h2", c.Unchecked)
		}
		h.notNeeded("h2", "g2").checking(contract.KindRound)
		if len(h.s.Unchecked) != 0 {
			t.Errorf("unchecked %+v", h.s.Unchecked)
		}
	})
	for name, e := range map[string]func(h *harness) Event{
		"the daily limit": func(h *harness) Event { return DailyLimitReached{At: h.at(), RunID: h.runID(), Pushed: "h2"} },
		"the provider's hold": func(h *harness) Event {
			return ProviderLimitReached{At: h.at(), RunID: h.runID(), Until: t0.Add(100 * time.Hour), Pushed: "h2"}
		},
		"the trust check": func(h *harness) Event {
			return TrustRefused{At: h.at(), RunID: h.runID(), Pushed: "h2",
				Report: TrustReport{Head: "h2", Causes: []string{CauseRulesetChanged}, Commits: []string{"h2"}}}
		},
	} {
		t.Run("found by a rerun that "+name+" refused", func(t *testing.T) {
			h := findingsRun(t, envPolicy()).crash("")
			h.do(e(h))
			if h.s.State == StateWaitingLimit {
				h.owner(MarkerPaused, true).do(HeadMoved{At: h.at(), Commit: "h2"}).owner(MarkerPaused, false)
			} else {
				h.owner(MarkerNeedsOwner, false)
			}
			h.checkedThen("h2", contract.KindRound)
		})
	}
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
	t.Run("the owner's, listed late commit by commit", func(t *testing.T) {
		// The worker read o2 before the resume. The feed names o1 only now.
		h := checkingH1(t, envPolicy()).owner(MarkerPaused, true)
		h.do(HeadMoved{At: h.at(), Commit: "o2"}).owner(MarkerPaused, false).noCheck().checking(contract.KindRound)
		h.do(HeadMoved{At: h.at(), Commit: "o1"}).do(HeadMoved{At: h.at(), Commit: "o2"})
		h.do(GatesChecked{At: h.at(), Head: "o2", Gates: []Gate{pass("test")}}).asks("o2")
		h.notNeeded("o2", "o1").checking(contract.KindRound)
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

// TestTECH85_AnItemClaimedAgainChecksItsChange (#640 D7): an earlier claim's
// coder can have pushed any commit of the change, and nothing remembers which.
func TestTECH85_AnItemClaimedAgainChecksItsChange(t *testing.T) {
	claimed := func(p Policy, claim int, head string, reviews ...ReviewRecord) *harness {
		h := newHarness(t, p).manual()
		return h.do(Started{At: h.at(), WorkflowID: "item/p/42", Item: "42", Claim: claim, Change: &Change{Ref: "57", Head: head}, Reviews: reviews})
	}
	review := func(commit string, stale bool) ReviewRecord {
		return ReviewRecord{Commit: commit, Kind: contract.KindRound, Stale: stale}
	}
	always := func(h *harness) *harness {
		t.Helper()
		if c, ok := action[CheckEnvironment](h); !ok || c.OnlyCoders {
			t.Fatalf("check %+v, want one of any head", c)
		}
		return h
	}
	always(claimed(envPolicy(), 2, "h2")).checkedThen("h2", contract.KindRound)
	always(claimed(envPolicy(), 2, "h2", review("h1", false))).checkedThen("h2", contract.KindRound)
	always(claimed(envPolicy(), 2, "h2", review("h2", true))).checkedThen("h2", contract.KindRound)
	claimed(envPolicy(), 2, "h2", review("h2", false)).noCheck().state(StateMerging)
	claimed(envPolicy(), 1, "h2").noCheck().checking(contract.KindRound)
	claimed(Policy{}, 2, "h2").noCheck().checking(contract.KindRound)
	old := envPolicy()
	old.NoPushCheck = true
	claimed(old, 2, "h2").noCheck().checking(contract.KindRound)

	t.Run("the owner pushes before the check ended", func(t *testing.T) {
		h := claimed(envPolicy(), 2, "h2").owner(MarkerPaused, true).do(HeadMoved{At: At{t0.Add(time.Hour)}, Commit: "o1"}).env(EnvironmentNotStarted)
		always(h.owner(MarkerPaused, false))
		h.do(EnvironmentChecked{At: h.at(), RunID: h.s.Held.Check.RunID, Head: "o1", Answer: EnvironmentPassed}).nothingHeld().
			checking(contract.KindRound).gates("o1", pass("test")).reviewKind(contract.KindRound)
		// One pass is enough: the owner's next push is the owner's.
		h.owner(MarkerPaused, true).reviewedUnderHold(nil)
		h.do(HeadMoved{At: h.at(), Commit: "o2"}).owner(MarkerPaused, false).noCheck().checking(contract.KindOwnerPush)
	})
	t.Run("the change is found or reopened after the claim", func(t *testing.T) {
		start := func() *harness {
			h := newHarness(t, envPolicy()).manual()
			return h.do(Started{At: h.at(), WorkflowID: "item/p/42", Item: "42", Claim: 2, ClosedChanges: 1})
		}
		always(start().implemented("h1")).checkedThen("h1", contract.KindRound)
		// Posting a held result found the change, at a head of its own.
		adopts := func(h *harness) *harness {
			h.held("h1").env(EnvironmentPassed)
			return h.do(HeldPosted{At: h.at(), Key: h.s.Held.Posting, Change: "57", Head: "o9"})
		}
		always(adopts(start())).checkedThen("o9", contract.KindRound)
		adopts(newHarness(t, envPolicy()).manual().start(nil)).noCheck().checking(contract.KindRound)
		h := start().owner(MarkerPaused, true)
		h.do(StageCrashed{At: h.at(), RunID: h.runID()})
		h.do(ChangeReopened{At: h.at(), Change: Change{Ref: "57", Head: "h1"}})
		always(h.owner(MarkerPaused, false)).checkedThen("h1", contract.KindRound)
	})
}

// TestTECH85_TheRuleSaysWhyACrashedReviewDoesntRunAgain (NFR-5).
func TestTECH85_TheRuleSaysWhyACrashedReviewDoesntRunAgain(t *testing.T) {
	h := inReview(t, envPolicy()).manual()
	h.do(HeadMoved{At: h.at(), Commit: "h2"}).crash("").asks("h2")
	if rule := h.record().Rule; !strings.Contains(rule, "§8.5") {
		t.Errorf("rule %q", rule)
	}
}

// TestTECH85_ALateEventDoesntReplaceTheOwnersHead (#640 D16, review R17): the
// feed names the owner's commits o1 and o2 late, o1 while the item is stopped
// again. Both stay the owner's, and count as known for every later push.
func TestTECH85_ALateEventDoesntReplaceTheOwnersHead(t *testing.T) {
	h := newHarness(t, envPolicy()).manual().start(&Change{Ref: "57", Head: "h1"})
	moved := func(c string) { t.Helper(); h.do(HeadMoved{At: h.at(), Commit: c}) }
	h.owner(MarkerPaused, true)
	moved("o2")
	h.owner(MarkerPaused, false).noCheck()
	moved("x1")
	h.owner(MarkerPaused, true)
	moved("o1")
	moved("x1") // read before the resume
	h.owner(MarkerPaused, false).asks("x1")
	moved("o2")
	moved("x2")
	want := []CoderPush{{Head: "x1", Attempt: 1, After: []string{"h1", "o2"}}, {Head: "x2", Attempt: 1, After: []string{"h1", "o2", "o1"}}}
	if !reflect.DeepEqual(h.s.Unchecked, want) {
		t.Errorf("unchecked %+v, want %+v", h.s.Unchecked, want)
	}
}
