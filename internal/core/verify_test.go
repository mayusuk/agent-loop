package core

import (
	"math/rand"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mayusuk/agent-loop/contract"
)

func envPolicy() Policy {
	return Policy{Environment: true, MaxEnvironmentFixes: 2,
		EnvironmentFixStages: []contract.Stage{contract.StageImplement, contract.StageAddress}}
}

// held ends the running coder run with a result held at head. An address run
// answers everything it was asked to.
func (h *harness) held(head string) *harness {
	h.t.Helper()
	res := StageResult{At: h.at(), RunID: h.runID(), Stage: h.s.Run.Stage, Outcome: contract.OutcomeDone, Held: true}
	if a := h.s.Run.Address; a != nil {
		res.Address = &AddressOutcome{Head: head}
		for _, id := range a.AnswerFindings {
			res.Address.Replies = append(res.Address.Replies, ReplyOutcome{To: id, Kind: contract.ReplyFixed, Counts: true})
		}
		for _, id := range a.AnswerManual {
			res.Address.ManualReplies = append(res.Address.ManualReplies, ReplyOutcome{To: id, Kind: contract.ReplyExplained, Counts: true})
		}
	} else {
		res.Implement = &ImplementOutcome{Head: head}
	}
	return h.do(res)
}

func (h *harness) env(a EnvironmentAnswer) *harness {
	h.t.Helper()
	if h.s.Held == nil || h.s.Held.Check == nil {
		h.t.Fatalf("no check runs in state %s", h.s.State)
	}
	e := EnvironmentChecked{At: h.at(), RunID: h.s.Held.Check.RunID, Head: h.s.Held.Head, Answer: a}
	switch a {
	case EnvironmentNotStarted:
		e.Head = "" // the workflow answers so without one
	case EnvironmentFailed:
		e.Step, e.ExitCode = contract.StepCheck, 1
	case EnvironmentUntrusted:
		e.Report = TrustReport{Causes: []string{CauseRulesetChanged}, Commits: []string{e.Head}}
	}
	return h.do(e)
}

func (h *harness) posted() *harness {
	h.t.Helper()
	e := HeldPosted{At: h.at(), Key: h.s.Held.Posting}
	if h.s.Held.Stage == contract.StageImplement {
		e.Change = "57"
	}
	return h.do(e)
}

func action[T Action](h *harness) (T, bool) {
	for _, a := range h.acts {
		if x, ok := a.(T); ok {
			return x, true
		}
	}
	var zero T
	return zero, false
}

func (h *harness) nothingHeld() *harness {
	h.t.Helper()
	if h.s.Held != nil {
		h.t.Fatalf("still held in %s: %+v", h.s.State, h.s.Held)
	}
	return h
}

func (h *harness) noCheck() *harness {
	h.t.Helper()
	if a, ok := action[CheckEnvironment](h); ok {
		h.t.Fatalf("unexpected check %+v", a)
	}
	return h
}

func TestFR3AC4_TheChangeOpensOnlyAfterTheCheckPasses(t *testing.T) {
	h := newHarness(t, envPolicy()).start(nil)
	if a := h.runStage(); !a.Hold || a.Trust == nil || a.Branch != 1 {
		t.Fatalf("implement = %+v, want Hold and a trust check", a)
	}
	h.held("h1").state(StateVerifying)
	c, ok := action[CheckEnvironment](h)
	if !ok || c.Stage != contract.StageImplement || c.Branch != 1 || c.Change != "" || !strings.Contains(c.RunID, ":environment_check:1:") {
		t.Fatalf("check = %+v", c)
	}
	h.env(EnvironmentPassed).state(StateVerifying)
	p, ok := action[PostHeld](h)
	if !ok || p.Head != "h1" || p.Stage != contract.StageImplement {
		t.Fatalf("post = %+v", p)
	}
	h.posted().nothingHeld().reviewKind(contract.KindRound)
	if h.s.Change.Ref != "57" || h.s.Change.Head != "h1" {
		t.Errorf("change = %+v", h.s.Change)
	}
	if a := h.runStage(); a.Hold {
		t.Error("a review's result is held")
	}
}

func TestFR3AC4_WithoutAnEnvironmentNothingIsHeld(t *testing.T) {
	h := newHarness(t, Policy{}).start(nil)
	if a := h.runStage(); a.Hold || a.Trust != nil {
		t.Fatalf("implement = %+v", a)
	}
	h.implemented("h1").nothingHeld().state(StateInReview)
}

func TestFR3AC4_AnAdoptedChangeIsNotChecked(t *testing.T) {
	newHarness(t, envPolicy()).start(nil).implemented("h1").nothingHeld().noCheck().state(StateInReview)
}

func TestFR3AC5_AFailedCheckStartsAnEnvironmentFix(t *testing.T) {
	h := newHarness(t, envPolicy()).start(nil).held("h1")
	check := h.s.Held.Check.RunID
	h.env(EnvironmentFailed).state(StateImplementing)
	a := h.runStage()
	if c := a.EnvironmentCheck; c == nil || c.Head != "h1" || c.ExitCode != 1 || c.Step != contract.StepCheck || c.RunID != check {
		t.Fatalf("fix input = %+v", a.EnvironmentCheck)
	}
	if s := a.Status; s == nil || s.Event != contract.EventEnvironmentFix || s.Attempt != 1 || !slices.Equal(s.Commits, []string{"h1"}) || s.Stage != contract.StageImplement {
		t.Fatalf("record = %+v", a.Status)
	}
	// A retry is the same fix: same input, no record.
	h.result(contract.OutcomeFailed).state(StateImplementing)
	if a := h.runStage(); a.Status != nil || a.EnvironmentCheck == nil || a.Attempt != 2 || h.s.EnvironmentFixes != 1 {
		t.Fatalf("retry = %+v, %d fixes", a, h.s.EnvironmentFixes)
	}
	fix := h.runID()
	h.held("h2").env(EnvironmentPassed)
	// The fix's result replaced the held one.
	if p, _ := action[PostHeld](h); p.RunID != fix || p.Head != "h2" {
		t.Fatalf("post = %+v, want run %s", p, fix)
	}
	h.posted().reviewKind(contract.KindRound)
}

func TestFR3AC5_AFixThatPushedNothingFails(t *testing.T) {
	h := newHarness(t, envPolicy()).start(nil).held("h1").env(EnvironmentFailed)
	h.held("h1").state(StateImplementing).noCheck()
	if a := h.runStage(); a.Attempt != 2 {
		t.Errorf("attempt %d", a.Attempt)
	}
}

func TestFR5AC9_AnAddressFixKeepsTheHeldReplies(t *testing.T) {
	h := inReview(t, envPolicy())
	h.do(ManualCommentChanged{At: h.at(), Comment: "MC-1"})
	h.reviewed([]Finding{open4}).addressMode(contract.ModeFindings)
	first := h.runID()
	h.held("h2").state(StateVerifying)
	if len(h.s.PendingRulings) != 0 {
		t.Error("held replies already wait for a ruling")
	}
	h.env(EnvironmentFailed).addressMode(contract.ModeEnvironmentFailed)
	if a := h.runStage().Address; len(a.AnswerFindings)+len(a.AnswerManual)+len(a.FailedGates) != 0 {
		t.Errorf("fix has something to answer: %+v", a)
	}
	h.held("h3").env(EnvironmentPassed)
	if p, _ := action[PostHeld](h); p.RunID != first || p.Head != "h3" || p.Mode != contract.ModeFindings || p.Change != "57" {
		t.Fatalf("post = %+v", p)
	}
	h.posted().reviewKind(contract.KindRound)
	if !slices.Equal(h.s.PendingRulings, []string{"MC-1"}) || h.s.Change.Head != "h3" {
		t.Errorf("rulings %v, head %s", h.s.PendingRulings, h.s.Change.Head)
	}
}

func TestFR3AC6_MaxFixesThenEscalateAndAResumeStartsAgain(t *testing.T) {
	h := newHarness(t, envPolicy()).start(nil).held("h1")
	h.env(EnvironmentFailed).held("h2").env(EnvironmentFailed)
	if s := h.runStage().Status; s == nil || s.Attempt != 2 {
		t.Fatalf("second record = %+v", s)
	}
	h.held("h3").env(EnvironmentFailed)
	ps := h.escalation(ReasonEnvironmentCheckFailed)
	if ps.Attempt != 2 || !slices.Equal(ps.Commits, []string{"h3"}) || ps.Stage != contract.StageImplement || ps.EnvironmentCheck == nil || ps.NoEnvironmentFixes {
		t.Errorf("escalation = %+v", ps)
	}
	h.do(Resumed{At: h.at()}).state(StateVerifying)
	if h.s.EnvironmentFixes != 0 {
		t.Errorf("%d fixes after a resume", h.s.EnvironmentFixes)
	}
	h.env(EnvironmentFailed).state(StateImplementing)
	if s := h.runStage().Status; s == nil || s.Attempt != 1 {
		t.Errorf("record after a resume = %+v", s)
	}
}

func TestFR3AC6_FixesAreCountedForBothStagesTogether(t *testing.T) {
	h := newHarness(t, envPolicy()).start(nil).held("h1").env(EnvironmentFailed).held("h2").env(EnvironmentPassed).posted()
	h.reviewed([]Finding{open4}).held("h3").env(EnvironmentFailed)
	if s := h.runStage().Status; s == nil || s.Attempt != 2 || s.Stage != contract.StageAddress {
		t.Fatalf("record = %+v", s)
	}
	h.held("h4").env(EnvironmentFailed).escalation(ReasonEnvironmentCheckFailed)
}

func TestFR3AC6_TheCountComesFromTheRecords(t *testing.T) {
	n := CountEnvironmentFixes([]contract.StatusEvent{contract.EventEnvironmentFix, contract.EventResume,
		contract.EventEnvironmentFix, contract.EventGateFix, contract.EventEnvironmentFix})
	if n != 2 {
		t.Fatalf("count = %d, want 2", n)
	}
	h := newHarness(t, envPolicy())
	h.do(Started{At: h.at(), WorkflowID: "item/p/42", Item: "42", Claim: 1, EnvironmentFixes: n})
	h.held("h1").env(EnvironmentFailed).escalation(ReasonEnvironmentCheckFailed)
}

func TestFR3AC5_AnOlderContractEscalatesWithNoRun(t *testing.T) {
	p := envPolicy()
	p.EnvironmentFixStages = []contract.Stage{contract.StageAddress}
	h := newHarness(t, p).start(nil).held("h1").env(EnvironmentFailed)
	h.noRunStage()
	if ps := h.escalation(ReasonEnvironmentCheckFailed); !ps.NoEnvironmentFixes || ps.Attempt != 0 {
		t.Errorf("escalation = %+v", ps)
	}
}

func TestFR3AC6_AFixRefusedByTheDailyLimitIsNotCounted(t *testing.T) {
	h := newHarness(t, envPolicy()).start(nil).held("h1").env(EnvironmentFailed)
	h.do(DailyLimitReached{At: h.at(), RunID: h.runID()}).state(StateWaitingLimit)
	if h.s.EnvironmentFixes != 0 {
		t.Fatalf("%d fixes", h.s.EnvironmentFixes)
	}
	h.do(DayBoundary{At: h.at()}).state(StateVerifying)
	h.env(EnvironmentFailed)
	if s := h.runStage().Status; s == nil || s.Attempt != 1 {
		t.Errorf("record = %+v", s)
	}
	// The retry has its record: refused, it goes on as the same fix.
	h.result(contract.OutcomeFailed)
	h.do(DailyLimitReached{At: h.at(), RunID: h.runID()}).do(DayBoundary{At: h.at()}).env(EnvironmentFailed)
	if a := h.runStage(); a.Status != nil || a.Attempt != 2 || h.s.EnvironmentFixes != 1 {
		t.Errorf("retry after the limit = %+v, %d fixes", a, h.s.EnvironmentFixes)
	}
}

// A provider hold can refuse a run before its first start, or when it asks
// again for the slot it gave back (TECHNICAL-SPEC §6.3). Then its record is
// posted, so it stays the same fix.
func TestFR3AC6_AFixRefusedByAProviderHold(t *testing.T) {
	for fix, recorded := range map[FixRecord]bool{"": false, FixNotPosted: false, FixPosted: true} {
		h := newHarness(t, envPolicy()).start(nil).held("h1").env(EnvironmentFailed)
		at := h.at()
		h.do(ProviderLimitReached{At: at, RunID: h.runID(), Until: at.Time.Add(time.Hour), Fix: fix}).state(StateWaitingLimit)
		if want := map[bool]int{false: 0, true: 1}[recorded]; h.s.EnvironmentFixes != want {
			t.Errorf("recorded %v: %d fixes, want %d", recorded, h.s.EnvironmentFixes, want)
		}
		h.do(ProviderLimitEnded{At{Time: at.Time.Add(2 * time.Hour)}}).env(EnvironmentFailed)
		if a := h.runStage(); (a.Status == nil) != recorded || a.Attempt != 1 || h.s.EnvironmentFixes != 1 {
			t.Errorf("recorded %v: the fix after the hold = %+v, %d fixes", recorded, a, h.s.EnvironmentFixes)
		}
	}
}

func TestFR3AC4_AMovedHeadIsCheckedAgain(t *testing.T) {
	h := newHarness(t, envPolicy()).start(nil).held("h1")
	h.do(EnvironmentChecked{At: h.at(), RunID: h.s.Held.Check.RunID, Head: "h1", Moved: "h2", Answer: EnvironmentPassed}).state(StateVerifying)
	if _, ok := action[PostHeld](h); ok || h.s.PassedHead != "" {
		t.Fatal("a dropped answer was used")
	}
	h.env(EnvironmentPassed)
	h.do(HeldPosted{At: h.at(), Key: h.s.Held.Posting, Moved: "h3"}).state(StateVerifying)
	if c, ok := action[CheckEnvironment](h); !ok || c.Passed != "h2" {
		t.Fatalf("check = %+v", c)
	}
	h.env(EnvironmentPassed).posted()
	if h.s.Change.Head != "h3" {
		t.Errorf("head = %s", h.s.Change.Head)
	}
}

func TestFR13AC5_AnUntrustedHeadEscalatesAndStaysHeld(t *testing.T) {
	h := newHarness(t, envPolicy()).start(nil).held("h1").env(EnvironmentUntrusted)
	h.escalation(ReasonUntrustedCommit)
	h.do(Resumed{At: h.at()}).state(StateVerifying)
	if c, _ := action[CheckEnvironment](h); !slices.Equal(c.Approved, []string{"h1"}) {
		t.Errorf("approved = %v", c.Approved)
	}
}

// TestFR13AC5_TheWorkersCheckOfABranchWithNoChange: an implement run whose
// branch has commits and no change never gets stuck on what its worker finds
// before the build (TECHNICAL-SPEC §8.3).
func TestFR13AC5_TheWorkersCheckOfABranchWithNoChange(t *testing.T) {
	h := newHarness(t, envPolicy()).start(nil).result(contract.OutcomeFailed).state(StateImplementing)
	first := h.runStage()
	h.do(RunMoved{At: h.at(), RunID: first.RunID, Head: "h2"}).state(StateImplementing)
	again := h.runStage()
	if again.RunID == first.RunID || again.Attempt != 2 || first.Attempt != 2 {
		t.Fatalf("run %+v after %+v", again, first)
	}
	h.do(TrustRefused{At: h.at(), RunID: again.RunID, Report: TrustReport{Causes: []string{CauseRulesetChanged}, Commits: []string{"h2"}}}).state(StateEscalated)
	h.owner(MarkerNeedsOwner, false)
	if !slices.Equal(h.s.ApprovedCommits, []string{"h2"}) || h.s.State == StateEscalated {
		t.Fatalf("after the resume: %s, approved %v", h.s.State, h.s.ApprovedCommits)
	}
}

func TestFR16AC1_ChecksWithNoAnswerAreRerunThreeTimes(t *testing.T) {
	h := newHarness(t, envPolicy()).start(nil).held("h1")
	for range MaxCrashReruns {
		h.env(EnvironmentNoAnswer).state(StateVerifying)
	}
	h.env(EnvironmentNoAnswer).escalation(ReasonWorkerLost)
	h.do(Resumed{At: h.at()}).env(EnvironmentTimedOut).escalation(ReasonTimeLimit)
	if h.s.Held == nil {
		t.Error("the held result is gone")
	}
}

// TestFR3AC7_ACheckAHoldCameBeforeCountsNothing: a check that never started is
// no lost worker, whatever came before it, and the hold leaves the result
// unanswered.
func TestFR3AC7_ACheckAHoldCameBeforeCountsNothing(t *testing.T) {
	fourth := func(t *testing.T) *harness {
		h := newHarness(t, envPolicy()).start(nil).held("h1")
		for range MaxCrashReruns {
			h.env(EnvironmentNoAnswer)
		}
		return h
	}
	command := func(c Command) func(*harness) {
		return func(h *harness) { h.do(OwnerCommand{At: h.at(), Command: c}) }
	}
	escalate := func(h *harness) { h.owner(MarkerNeedsOwner, true) }
	release := func(h *harness) { h.do(Assigned{At: h.at(), By: RoleOther}) }
	for name, hold := range map[string]func(*harness){"pause": command(CommandPause), "escalation": escalate} {
		for next, end := range map[string]func(*harness){"abort": command(CommandAbort), "release": release} {
			t.Run(name+" then "+next, func(t *testing.T) {
				h := fourth(t)
				hold(h)
				h.env(EnvironmentNotStarted).noCheck()
				if e := h.s.Escalation; h.s.Held == nil || h.s.Held.Answered || h.s.Running != "" || e != nil && e.Reason == ReasonWorkerLost {
					t.Fatalf("state = %+v, held %+v", h.s, h.s.Held)
				}
				end(h)
				if _, ok := action[CheckEnvironment](h); !ok {
					t.Fatalf("the result is dropped unchecked: %v", h.record().Actions)
				}
				h.env(EnvironmentPassed).posted().nothingHeld()
			})
		}
	}
	// The hold can end before the answer comes: the check then starts, with
	// the count it had.
	for name, end := range map[string]func(*harness){"resume": command(CommandResume), "abort": command(CommandAbort)} {
		t.Run("already ended by "+name, func(t *testing.T) {
			h := fourth(t)
			command(CommandPause)(h)
			end(h)
			h.env(EnvironmentNotStarted)
			if _, ok := action[CheckEnvironment](h); !ok || h.s.Held.Check.Crashes != MaxCrashReruns {
				t.Fatalf("actions %v, held %+v", h.record().Actions, h.s.Held)
			}
		})
	}
}

// TestTECH85_AFixWhoseHeadMovedIsCheckedAgain: a failed check says nothing
// about another head, so the fix goes back to verifying. It stays the same
// fix, with its number and attempt, if the new head fails too.
func TestTECH85_AFixWhoseHeadMovedIsCheckedAgain(t *testing.T) {
	implement := func(t *testing.T) *harness { return newHarness(t, envPolicy()).start(nil).held("h1") }
	address := func(t *testing.T) *harness { return inReview(t, envPolicy()).reviewed([]Finding{open4}).held("h1") }
	for name, start := range map[string]func(*testing.T) *harness{"implement": implement, "address": address} {
		moved := func(t *testing.T) *harness {
			h := start(t).env(EnvironmentFailed)
			h.result(contract.OutcomeFailed) // attempt 1 pushed h2, then failed
			h.do(RunMoved{At: h.at(), RunID: h.runID(), Head: "h2"}).state(StateVerifying)
			h.noRunStage()
			if _, ok := action[CheckEnvironment](h); !ok || h.s.Held.Head != "h2" || h.s.Held.Answered {
				t.Fatalf("actions %v, held %+v", h.record().Actions, h.s.Held)
			}
			return h
		}
		t.Run(name+"/pass", func(t *testing.T) {
			h := moved(t).env(EnvironmentPassed)
			if p, ok := action[PostHeld](h); !ok || p.Head != "h2" {
				t.Fatalf("post %+v", p)
			}
			h.posted().nothingHeld()
		})
		t.Run(name+"/fail", func(t *testing.T) {
			h := moved(t).env(EnvironmentFailed)
			a := h.runStage()
			if a.EnvironmentCheck == nil || a.EnvironmentCheck.Head != "h2" || a.Attempt != 2 || a.Status != nil || h.s.EnvironmentFixes != 1 {
				t.Fatalf("fix %+v, %d fixes", a, h.s.EnvironmentFixes)
			}
		})
	}
	// The fix was about to start when the owner stopped the item.
	for _, c := range []Command{CommandPause, CommandAbort} {
		t.Run("under "+string(c), func(t *testing.T) {
			h := implement(t).env(EnvironmentFailed)
			run := h.runID()
			h.do(OwnerCommand{At: h.at(), Command: c}).do(RunMoved{At: h.at(), RunID: run, Head: "h2"})
			if _, ok := action[CheckEnvironment](h); ok != (c == CommandAbort) || h.s.Held == nil || h.s.Held.Answered {
				t.Fatalf("actions %v, held %+v", h.record().Actions, h.s.Held)
			}
		})
	}
}

// TestFR5AC9_AGateFixsMovedHeadIsCheckedBeforeItsGates: a gate fix pushed and
// then failed. In a project with an environment nobody has checked that head,
// so the environment check comes before its gates are read (FR-6 AC11).
func TestFR5AC9_AGateFixsMovedHeadIsCheckedBeforeItsGates(t *testing.T) {
	moved := func(t *testing.T) *harness {
		h := checkingH1(t, envPolicy()).gates("h1", fail("test")).addressMode(contract.ModeGateFailed)
		h.result(contract.OutcomeFailed).addressMode(contract.ModeGateFailed)
		h.do(RunMoved{At: h.at(), RunID: h.runID(), Head: "h2"}).state(StateVerifying).noRunStage()
		if _, ok := h.checkGates(); ok || h.s.Held.Head != "h2" || h.s.GateFixes != 1 {
			t.Fatalf("actions %v, held %+v, %d gate fixes", h.record().Actions, h.s.Held, h.s.GateFixes)
		}
		return h
	}
	t.Run("pass", func(t *testing.T) {
		h := moved(t).env(EnvironmentPassed).posted().nothingHeld().checking(contract.KindRound)
		if c, ok := h.checkGates(); !ok || c.Head != "h2" {
			t.Fatalf("gates of %+v, want h2", c)
		}
	})
	t.Run("fail", func(t *testing.T) {
		h := moved(t).env(EnvironmentFailed).addressMode(contract.ModeEnvironmentFailed)
		if a := h.runStage(); a.EnvironmentCheck == nil || a.EnvironmentCheck.Head != "h2" || a.Attempt != 1 || len(a.Address.FailedGates) != 0 {
			t.Fatalf("fix %+v", a)
		}
		h.held("h3").env(EnvironmentPassed).posted().nothingHeld().checking(contract.KindRound)
	})
	t.Run("under a pause", func(t *testing.T) {
		h := checkingH1(t, envPolicy()).gates("h1", fail("test")).addressMode(contract.ModeGateFailed)
		run := h.runID()
		h.owner(MarkerPaused, true).do(RunMoved{At: h.at(), RunID: run, Head: "h2"}).state(StatePaused).noCheck().noRunStage()
		if h.s.Held == nil {
			t.Fatal("the pushed head is not held for its check")
		}
		h.owner(MarkerPaused, false).state(StateVerifying)
	})
}

// TestFR16AC5_TheBypassIsForTheFix: after an owner's resume of a provider
// wait, the fix asks for admission with the bypass. A check that passes drops
// it (#518 D14).
func TestFR16AC5_TheBypassIsForTheFix(t *testing.T) {
	resumed := func(t *testing.T, refused bool) *harness {
		h := newHarness(t, envPolicy()).start(nil).held("h1").env(EnvironmentFailed)
		if refused { // by the hold, before its first start
			h.do(ProviderLimitReached{At: h.at(), RunID: h.runID(), Until: t0.Add(3 * time.Hour)})
		} else {
			h.limited(t0.Add(3*time.Hour), "")
		}
		return h.do(OwnerCommand{At: h.at(), Command: CommandResume}).state(StateVerifying)
	}
	for name, refused := range map[string]bool{"limited": false, "refused by the hold": true} {
		t.Run(name, func(t *testing.T) {
			h := resumed(t, refused).env(EnvironmentNoAnswer)
			h.do(EnvironmentChecked{At: h.at(), RunID: h.s.Held.Check.RunID, Head: "h1", Moved: "h2", Answer: EnvironmentPassed})
			h.do(OwnerCommand{At: h.at(), Command: CommandPause}).env(EnvironmentFailed).noRunStage()
			h.do(OwnerCommand{At: h.at(), Command: CommandResume}).env(EnvironmentFailed).state(StateImplementing)
			// Once only.
			h.wantBypass(true).result(contract.OutcomeFailed).wantBypass(false)
		})
	}
	resumed(t, false).env(EnvironmentPassed).posted().nothingHeld().wantBypass(false)
}

func TestFR3AC4_ALostOrRefusedResultRunsTheStageAgain(t *testing.T) {
	h := newHarness(t, envPolicy()).start(nil).held("h1").env(EnvironmentFailed).held("h2").env(EnvironmentPassed)
	h.do(HeldPosted{At: h.at(), Key: h.s.Held.Posting, Lost: true}).nothingHeld().state(StateImplementing)
	if a := h.runStage(); a.Attempt != 1 || a.EnvironmentCheck != nil || h.s.Run.Crashes != 1 {
		t.Errorf("rerun = %+v", a)
	}
	h.held("h3").env(EnvironmentPassed)
	h.do(HeldPosted{At: h.at(), Key: h.s.Held.Posting, Refused: "no"}).nothingHeld().state(StateImplementing)
	if a := h.runStage(); a.Attempt != 2 {
		t.Errorf("retry = %+v", a)
	}
}

func TestFR3AC7_APauseFinishesTheCheckAndStartsNoFix(t *testing.T) {
	pause := func(t *testing.T) *harness {
		h := newHarness(t, envPolicy()).start(nil).held("h1")
		return h.do(OwnerCommand{At: h.at(), Command: CommandPause}).state(StatePaused)
	}
	t.Run("pass", func(t *testing.T) {
		h := pause(t).env(EnvironmentPassed).state(StatePaused).posted().state(StatePaused).nothingHeld()
		if h.s.Change == nil || h.s.Running != "" {
			t.Errorf("change %+v, running %q", h.s.Change, h.s.Running)
		}
	})
	t.Run("fail", func(t *testing.T) {
		h := pause(t).env(EnvironmentFailed).state(StatePaused)
		h.noRunStage()
		if h.s.Held == nil || h.s.EnvironmentFixes != 0 || h.s.Escalation != nil {
			t.Fatalf("state = %+v", h.s)
		}
		h.do(OwnerCommand{At: h.at(), Command: CommandResume}).state(StateVerifying).env(EnvironmentFailed).state(StateImplementing)
	})
	t.Run("moved", func(t *testing.T) {
		h := pause(t)
		h.do(EnvironmentChecked{At: h.at(), RunID: h.s.Held.Check.RunID, Head: "h1", Moved: "h2", Answer: EnvironmentPassed}).noCheck()
		h.do(OwnerCommand{At: h.at(), Command: CommandAbort}).state(StateAborted)
		if _, ok := action[CheckEnvironment](h); !ok {
			t.Error("an unanswered held result isn't checked on abort")
		}
	})
	t.Run("time limit", func(t *testing.T) {
		h := pause(t).env(EnvironmentTimedOut).state(StatePaused)
		h.do(OwnerCommand{At: h.at(), Command: CommandResume}).escalation(ReasonTimeLimit)
	})
}

func TestFR3AC7_AbortAndReleaseSettleTheHeldResult(t *testing.T) {
	end := map[string]func(*harness){
		"abort": func(h *harness) {
			h.do(OwnerCommand{At: h.at(), Command: CommandAbort}).state(StateAborted)
		},
		"release": func(h *harness) { h.do(Assigned{At: h.at(), By: RoleOther}).state(StateReleased) },
	}
	for name, stop := range end {
		t.Run(name+"/coder run", func(t *testing.T) {
			h := newHarness(t, envPolicy()).start(nil)
			stop(h)
			h.held("h1")
			if _, ok := action[CheckEnvironment](h); !ok || h.s.Running != StateVerifying {
				t.Fatalf("not checked: %v", h.record().Actions)
			}
			h.env(EnvironmentNoAnswer).env(EnvironmentPassed).posted().nothingHeld().noRunStage()
			if h.s.Running != "" || h.s.Change != nil && name == "release" && h.s.State != StateReleased {
				t.Fatalf("state = %+v", h.s)
			}
			marked := false
			for _, a := range h.acts {
				if m, ok := a.(SetMarker); ok && m.OnChange && m.Marker == MarkerAborted && m.On {
					marked = true
				}
			}
			_, ended := action[EndItem](h)
			if marked != (name == "abort") || ended != (name == "release") {
				t.Errorf("marked %t, ended %t", marked, ended)
			}
		})
		for _, a := range []EnvironmentAnswer{EnvironmentFailed, EnvironmentTimedOut, EnvironmentUntrusted} {
			t.Run(name+"/"+string(a), func(t *testing.T) {
				h := newHarness(t, envPolicy()).start(nil).held("h1")
				stop(h)
				h.env(a).nothingHeld().noRunStage()
				if h.s.Escalation != nil || h.s.Running != "" {
					t.Errorf("state = %+v", h.s)
				}
			})
		}
		t.Run(name+"/answered", func(t *testing.T) {
			h := newHarness(t, envPolicy()).start(nil).held("h1").env(EnvironmentTimedOut)
			stop(h)
			h.nothingHeld().noCheck()
		})
	}
}

func TestFR3AC7_ClosingStopsTheCheck(t *testing.T) {
	h := newHarness(t, envPolicy()).start(nil).held("h1")
	id := h.s.Held.Check.RunID
	h.do(ItemClosed{At: h.at(), By: RoleOwner}).state(StateClosed).nothingHeld()
	if s, ok := action[StopRun](h); !ok || s.RunID != id {
		t.Errorf("stop = %+v", s)
	}
	h = inReview(t, envPolicy()).reviewed([]Finding{open4}).held("h2")
	id = h.s.Held.Check.RunID
	h.do(ChangeClosed{At: h.at(), By: RoleOwner, Change: "57"}).escalation(ReasonChangeClosed)
	if s, ok := action[StopRun](h.nothingHeld()); !ok || s.RunID != id {
		t.Errorf("stop = %+v", s)
	}
}

func TestTECH85_AFixOfABaseUpdateFromCheckingKeepsTheReview(t *testing.T) {
	h := newHarness(t, envPolicy())
	h.manualGates = true
	h.start(nil).held("h1").env(EnvironmentPassed).posted().state(StateChecking)
	h.do(GatesChecked{At: h.at(), Head: "h1", Gates: []Gate{{Name: "test", State: GateMissing}}, Conflicts: true})
	h.do(BaseConflicts{At: h.at()}).addressMode(contract.ModeBaseUpdate)
	h.held("h2").env(EnvironmentFailed).addressMode(contract.ModeEnvironmentFailed)
	h.do(DailyLimitReached{At: h.at(), RunID: h.runID()}).do(DayBoundary{At: h.at()}).env(EnvironmentPassed).posted().state(StateChecking)
	if h.s.GateWait.Kind != contract.KindRound || h.s.BaseUpdates != 1 || h.s.BaseUpdateFrom != nil {
		t.Errorf("wait %+v, %d base updates", h.s.GateWait, h.s.BaseUpdates)
	}
}

// Whatever happens, a check or post in flight is one the item waits for, no
// item waits in verifying for nothing, a result is posted only for a head that
// passed, and the fixes stay within max_fixes (TECHNICAL-SPEC §8.5).
func TestFR3AC4_HeldResultsAreNeverStuckOrPostedUnchecked(t *testing.T) {
	seen := map[string]int{}
	for seed := int64(1); seed <= 4000; seed++ {
		r := rand.New(rand.NewSource(seed))
		p := envPolicy()
		p.MaxRounds, p.MaxEnvironmentFixes = 4, 1+r.Intn(2)
		s, unchecked := ItemState{}, map[string]bool{}
		for i := range 80 {
			e := randomEvent(r, s, i)
			at := At{t0.Add(time.Duration(i) * time.Minute)}
			head := []string{"h1", "h2", "h3", "h4"}[r.Intn(4)]
			if r.Intn(4) > 0 {
				switch h := s.Held; {
				case s.State == StateNone:
					e = Started{At: at, WorkflowID: "item/p/1", Item: "1", Claim: 1}
				case s.Run != nil && (s.Run.Stage == contract.StageImplement || s.Run.Stage == contract.StageAddress):
					res := StageResult{At: at, RunID: s.Run.RunID, Stage: s.Run.Stage, Outcome: contract.OutcomeDone, Held: true}
					if s.Run.Address != nil {
						res.Address = &AddressOutcome{Head: head}
					} else {
						res.Implement = &ImplementOutcome{Head: head}
					}
					e = res
					gateFix := s.Run.Address != nil && s.Run.Address.Mode == contract.ModeGateFailed
					if gateFix {
						seen["gate fix"]++
					}
					switch {
					case r.Intn(8) == 0:
						e = StageCrashed{At: at, RunID: s.Run.RunID, Pushed: head}
					case r.Intn(8) == 0:
						e = StageResult{At: at, RunID: s.Run.RunID, Stage: s.Run.Stage, Outcome: contract.OutcomeFailed, RetryAt: at.Time.Add(time.Minute), Pushed: head}
					}
					if (s.Run.EnvironmentCheck != nil || gateFix) && r.Intn(5) == 0 {
						e = RunMoved{At: at, RunID: s.Run.RunID, Head: head}
					}
				case h != nil && h.Check != nil:
					e = EnvironmentChecked{At: at, RunID: h.Check.RunID, Head: h.Head, Moved: []string{"", "", "", head}[r.Intn(4)],
						Answer: []EnvironmentAnswer{EnvironmentPassed, EnvironmentPassed, EnvironmentFailed, EnvironmentFailed, EnvironmentTimedOut, EnvironmentNoAnswer, EnvironmentUntrusted, EnvironmentNotStarted}[r.Intn(8)],
						Report: TrustReport{Causes: []string{CauseRulesetChanged}, Commits: []string{h.Head}}}
				case h != nil && h.Posting != "":
					e = HeldPosted{At: at, Key: h.Posting, Change: "57", Moved: []string{"", "", "", head}[r.Intn(4)], Lost: r.Intn(6) == 0}
				case s.State == StateInReview && s.Run != nil:
					e = StageResult{At: at, RunID: s.Run.RunID, Stage: s.Run.Stage, Outcome: contract.OutcomeDone,
						Review: &ReviewOutcome{Commit: s.Change.Head, Kind: s.Run.Review.Kind, Findings: []Finding{open4}}}
				}
			}
			before := s.Clone()
			next, acts := Decide(s, e, p)
			if !equalStates(before, s) {
				t.Fatalf("seed %d event %d %s: Decide changed its input", seed, i, e.Name())
			}
			coderCommits(s, next, e, unchecked)
			fail := func(what string) {
				t.Fatalf("seed %d event %d %s (%s -> %s/%s): %s; %s; held %+v", seed, i, e.Name(), s.State, next.State, next.Running,
					what, acts[len(acts)-1].(RecordDecision).Record.Rule, next.Held)
			}
			waits := next.State == StateVerifying || next.Running == StateVerifying
			if waits != next.Held.inFlight() {
				fail("a check or post in flight that nothing waits for, or a wait for nothing")
			}
			if next.EnvironmentFixes < 0 || next.EnvironmentFixes > p.MaxEnvironmentFixes {
				fail("fix count out of range")
			}
			if next.Held != nil && (!next.Claimed() && next.State != StateReleased || next.State == StateReleased && next.Running == "") {
				fail("an item that ended still holds a result")
			}
			if next.Held != nil && next.State == StateAborted && next.Running == "" {
				fail("an aborted item holds a result it never settles")
			}
			if h := next.Held; h != nil && h.Kept != nil {
				seen["cut short"]++
			}
			for _, a := range acts {
				if rs, ok := a.(RunStage); ok && rs.Review != nil && unchecked[rs.Review.Commit] {
					fail("reviews a coder's unchecked commit")
				}
				if m, ok := a.(Merge); ok && unchecked[m.Pinned] {
					fail("merges a coder's unchecked commit")
				}
				switch a := a.(type) {
				case PostHeld:
					seen["post"]++
					if a.Head != next.PassedHead {
						fail("posts a head that didn't pass")
					}
				case CheckEnvironment:
					seen["check in "+string(next.State)]++
					if next.State == StatePaused || next.State == StateEscalated {
						fail("a new check under a hold")
					}
				case RunStage:
					if a.EnvironmentCheck != nil {
						seen["fix"]++
					}
				}
			}
			s = next
		}
	}
	for _, k := range []string{"post", "fix", "gate fix", "cut short", "check in verifying", "check in aborted", "check in released"} {
		if seen[k] == 0 {
			t.Errorf("the events never reach %q: %v", k, seen)
		}
	}
}

// coderCommits keeps the commits a coder run was seen to push and no check has
// passed since, from the events alone.
func coderCommits(s, next ItemState, e Event, unchecked map[string]bool) {
	current := func(id string) bool {
		st := s.State
		if s.Running != "" {
			st = s.Running
		}
		return s.Run != nil && s.Run.RunID == id && s.Run.Stage != contract.StageReview && (st == StateImplementing || st == StateAddressing)
	}
	add := func(id, head string) {
		if current(id) && head != "" && head != s.PassedHead {
			unchecked[head] = true
		}
	}
	switch e := e.(type) {
	case StageCrashed:
		add(e.RunID, e.Pushed)
	case StageResult:
		add(e.RunID, e.Pushed)
	case RunMoved:
		add(e.RunID, e.Head)
	case HeadMoved:
		if s.State == StateWaitingLimit && s.Change != nil && e.Commit != s.Change.Head && e.Commit != s.PassedHead {
			unchecked[e.Commit] = true
		}
	case BaseUpdated:
		if s.UpdatingBase {
			delete(unchecked, e.Head)
		}
	}
	if next.PassedHead != s.PassedHead || next.Held == nil {
		delete(unchecked, next.PassedHead)
	}
}
