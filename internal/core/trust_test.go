package core

import (
	"slices"
	"testing"

	"github.com/mayusuk/agent-loop/contract"
)

// The pre-stage trust check and owner approvals (FR-13 AC5, AC6,
// TECHNICAL-SPEC §8.3, INTEGRATION-SPEC §9.8).

func untrusted(commits ...string) TrustReport {
	return TrustReport{Causes: []string{CauseRulesetChanged}, Commits: commits}
}

func (h *harness) refuse(r TrustReport) *harness {
	h.t.Helper()
	return h.do(TrustRefused{At: h.at(), RunID: h.runID(), Report: r})
}

func (h *harness) approvals() []ApproveCommits {
	var out []ApproveCommits
	for _, a := range h.acts {
		if x, ok := a.(ApproveCommits); ok {
			out = append(out, x)
		}
	}
	return out
}

func TestFR13AC5_TrustVerdict(t *testing.T) {
	for _, tc := range []struct {
		name     string
		r        TrustReport
		approved []string
		want     TrustVerdict
	}{
		{"no causes", TrustReport{Commits: []string{"c1"}}, nil, TrustVerdict{}},
		{"ruleset changed", untrusted("c1", "c2"), []string{"c1"},
			TrustVerdict{Untrusted: true, Commits: []string{"c2"}, Reason: ReasonUntrustedCommit, Causes: []string{CauseRulesetChanged}}},
		{"every commit approved", untrusted("c1"), []string{"c1"}, TrustVerdict{}},
		{"fork, even approved", TrustReport{Causes: []string{CauseFork}, Commits: []string{"c1"}}, []string{"c1"},
			TrustVerdict{Untrusted: true, Fork: true, Reason: ReasonForkChange, Causes: []string{CauseFork}}},
		{"outside prefix", TrustReport{Causes: []string{CauseBranchOutsidePrefix}, Commits: []string{"c1"}}, nil,
			TrustVerdict{Untrusted: true, Commits: []string{"c1"}, Reason: ReasonBranchOutsidePrefix, Causes: []string{CauseBranchOutsidePrefix}}},
		{"admin", TrustReport{Causes: []string{CauseAdminNotOwner}, Commits: []string{"c1", "c1"}}, nil,
			TrustVerdict{Untrusted: true, Commits: []string{"c1"}, Reason: ReasonUntrustedCommit, Causes: []string{CauseAdminNotOwner}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := tc.r.Check(tc.approved)
			if got.Untrusted != tc.want.Untrusted || got.Fork != tc.want.Fork || got.Reason != tc.want.Reason || !slices.Equal(got.Commits, tc.want.Commits) ||
				!slices.Equal(got.Causes, tc.want.Causes) {
				t.Fatalf("Check = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestFR13AC5_TrustIsCheckedBeforeAddressNotReview(t *testing.T) {
	h := inReview(t, Policy{})
	if h.runStage().Trust != nil {
		t.Fatal("review asks for no trust check")
	}
	h.reviewed([]Finding{open4}).addressMode(contract.ModeFindings)
	if h.runStage().Trust == nil {
		t.Fatal("address asks for the trust check")
	}
	h.refuse(untrusted("h1"))
	ps := h.escalation(ReasonUntrustedCommit)
	if ps.Stage != contract.StageAddress || !slices.Equal(ps.Commits, []string{"h1"}) {
		t.Fatalf("status = %+v", ps)
	}
}

// TestFR13AC5_TrustIsCheckedBeforeReviewInAnEnvironment: the review's
// container is built from the change, so an untrusted one escalates from
// in_review, and the review starts once the owner approves the commit
// (TECHNICAL-SPEC §8.3).
func TestFR13AC5_TrustIsCheckedBeforeReviewInAnEnvironment(t *testing.T) {
	h := inReview(t, Policy{Environment: true})
	if h.runStage().Trust == nil {
		t.Fatal("the review asks for no trust check")
	}
	h.refuse(untrusted("h1"))
	ps := h.escalation(ReasonUntrustedCommit)
	if ps.Stage != contract.StageReview || !slices.Equal(ps.Commits, []string{"h1"}) {
		t.Fatalf("status = %+v", ps)
	}
	h.reviewApproved("h1")
	if a := h.runStage().Trust; a == nil || !slices.Equal(a.Approved, []string{"h1"}) {
		t.Fatalf("trust = %+v", a)
	}
}

// reviewApproved resumes a trust escalation before a review: the commit is
// approved, the review starts with it, and a refusal naming only it doesn't
// stop the run (FR-13 AC6).
func (h *harness) reviewApproved(commit string) {
	h.t.Helper()
	h.do(Resumed{At: h.at()}).reviewKind(contract.KindRound)
	if a := h.approvals(); len(a) != 1 || !slices.Equal(a[0].Commits, []string{commit}) {
		h.t.Fatalf("approvals = %+v", a)
	}
	id := h.runID()
	h.refuse(untrusted(commit)).state(StateInReview)
	if r := h.runStage(); r.RunID != id || r.Stage != contract.StageReview || !slices.Equal(r.Approved, []string{commit}) {
		h.t.Fatalf("run = %+v", r)
	}
}

// TestFR13AC5_AnOlderItemsReviewIsRefusedByTheWorker: the policy of an item
// that started before the project had an environment asks for no check before
// a review, but the worker makes one before it builds. Its refusal escalates
// the item in the same way, and the owner's approval reaches the next run
// (TECHNICAL-SPEC §8.3).
func TestFR13AC5_AnOlderItemsReviewIsRefusedByTheWorker(t *testing.T) {
	h := inReview(t, Policy{})
	if r := h.runStage(); r.Trust != nil || len(r.Approved) != 0 {
		t.Fatalf("run = %+v", r)
	}
	h.refuse(untrusted("h1"))
	ps := h.escalation(ReasonUntrustedCommit)
	if ps.Stage != contract.StageReview || !slices.Equal(ps.Commits, []string{"h1"}) || !slices.Equal(ps.TrustCauses, []string{CauseRulesetChanged}) {
		t.Fatalf("status = %+v", ps)
	}
	h.reviewApproved("h1")
	if h.runStage().Trust != nil {
		t.Fatal("the workflow makes no check for an older item's review")
	}
}

func TestFR13AC6_EveryRunOnAChangeCarriesTheApprovedCommits(t *testing.T) {
	h := inReview(t, Policy{})
	h.s.ApprovedCommits = []string{"h1"}
	h.reviewed([]Finding{open4}).addressMode(contract.ModeFindings)
	a := h.runStage()
	if !slices.Equal(a.Approved, []string{"h1"}) {
		t.Fatalf("approved = %v", a.Approved)
	}
	a.Approved[0] = "x"
	if h.s.ApprovedCommits[0] != "h1" {
		t.Fatal("the action shares the state's approvals")
	}
}

// TestD53_AMovedHeadStartsTheRunAgain: the worker found the change at another
// head before it built the environment, so the run starts again with that
// head and the same attempt (TECHNICAL-SPEC §8.3).
func TestD53_AMovedHeadStartsTheRunAgain(t *testing.T) {
	t.Run("address", func(t *testing.T) {
		h := inReview(t, Policy{}).reviewed([]Finding{open4}).addressMode(contract.ModeFindings)
		h.result(contract.OutcomeFailed)
		first := h.runStage()
		h.do(RunMoved{At: h.at(), RunID: first.RunID, Head: "h2"}).addressMode(contract.ModeFindings)
		r := h.runStage()
		if r.Attempt != 2 || first.Attempt != 2 || r.RunID == first.RunID || r.Head != "h2" || h.s.Run.StartHead != "h2" || r.Trust == nil {
			t.Fatalf("run = %+v after %+v", r, first)
		}
		// The feed's own report of the move changes nothing more.
		h.do(HeadMoved{At: h.at(), Commit: "h2"}).noRunStage()
	})
	t.Run("review", func(t *testing.T) {
		h := inReview(t, Policy{Environment: true}).manual()
		first := h.runStage()
		h.do(RunMoved{At: h.at(), RunID: first.RunID, Head: "h2"}).state(StateVerifying).env(EnvironmentPassed).state(StateChecking)
		if c, ok := h.checkGates(); !ok || c.Head != "h2" {
			t.Fatalf("check = %+v: the gates of the new head come first", c)
		}
		h.gates("h2")
		if r := h.runStage(); r.Attempt != first.Attempt || r.Head != "h2" || r.Review.Commit != "h2" || r.Review.Kind != first.Review.Kind || r.Review.Round != first.Review.Round {
			t.Fatalf("run = %+v", r)
		}
	})
	t.Run("gate fix", func(t *testing.T) {
		// Nobody has read the new head's gates, so the ones that failed on
		// the old head say nothing about it (FR-5 AC8).
		h := checkingH1(t, Policy{}).gates("h1", fail("test")).addressMode(contract.ModeGateFailed)
		h.do(RunMoved{At: h.at(), RunID: h.runID(), Head: "h2"}).checking(contract.KindRound)
		if h.s.GateFixes != 1 {
			t.Errorf("%d gate fixes, want the posted one to stay counted", h.s.GateFixes)
		}
		h.gates("h2", pass("test")).reviewKind(contract.KindRound)
		if r := h.runStage(); r.Attempt != 1 || r.Review.Commit != "h2" {
			t.Errorf("run = %+v", r)
		}
	})
	t.Run("gate fix, and the gate fails there too", func(t *testing.T) {
		h := checkingH1(t, Policy{}).gates("h1", fail("test")).addressMode(contract.ModeGateFailed)
		h.result(contract.OutcomeFailed).addressMode(contract.ModeGateFailed)
		h.do(RunMoved{At: h.at(), RunID: h.runID(), Head: "h2"}).checking(contract.KindRound)
		h.gates("h2", fail("lint")).addressMode(contract.ModeGateFailed)
		if r := h.runStage(); r.Attempt != 1 || len(r.Address.FailedGates) != 1 || r.Address.FailedGates[0].Name != "lint" || r.Status.Attempt != 2 {
			t.Errorf("run = %+v", r)
		}
	})
	t.Run("gate fix that pushed", func(t *testing.T) {
		// The core heard of the push before the run ended. The rerun still
		// names the head its gates failed on, so the worker can refuse it.
		for name, end := range map[string]func(*harness) Event{
			"crashed": func(h *harness) Event { return StageCrashed{At: h.at(), RunID: h.runID()} },
			"failed": func(h *harness) Event {
				return StageResult{At: h.at(), RunID: h.runID(), Stage: contract.StageAddress, Outcome: contract.OutcomeFailed}
			},
		} {
			h := checkingH1(t, Policy{}).gates("h1", fail("test")).addressMode(contract.ModeGateFailed)
			h.do(HeadMoved{At: h.at(), Commit: "h2"})
			h.do(end(h)).addressMode(contract.ModeGateFailed)
			if r := h.runStage(); r.Head != "h2" || r.Address.GatesHead != "h1" {
				t.Errorf("%s: run = %+v, address = %+v", name, r, r.Address)
			}
			h.do(RunMoved{At: h.at(), RunID: h.runID(), Head: "h2"}).checking(contract.KindRound)
		}
	})
	t.Run("another run", func(t *testing.T) {
		h := inReview(t, Policy{})
		h.do(RunMoved{At: h.at(), RunID: "other", Head: "h2"}).noRunStage()
		if h.s.Change.Head != "h1" || h.record().Rule != "ignored" {
			t.Fatalf("head %s, rule %q", h.s.Change.Head, h.record().Rule)
		}
	})
	t.Run("paused", func(t *testing.T) {
		h := inReview(t, Policy{}).reviewed([]Finding{open4}).addressMode(contract.ModeFindings)
		id := h.runID()
		h.owner(MarkerPaused, true).state(StatePaused)
		h.do(RunMoved{At: h.at(), RunID: id, Head: "h2"}).state(StatePaused).noRunStage()
		if h.s.Change.Head != "h2" || h.s.Run != nil {
			t.Fatalf("state = %+v", h.s)
		}
	})
}

func TestFR13AC5_TrustIsCheckedBeforeImplementOnAChange(t *testing.T) {
	h := newHarness(t, Policy{}).start(nil)
	if h.runStage().Trust != nil {
		t.Fatal("implement with no change has nothing to check")
	}
	h = newHarness(t, Policy{}).start(&Change{Ref: "57", Head: "h1"})
	h.call(func(d *decision) { d.start(plan{stage: contract.StageImplement}, 1, 0) }).state(StateImplementing)
	if h.runStage().Trust == nil {
		t.Fatal("implement on a change asks for the trust check")
	}
	h.refuse(untrusted("h1"))
	if ps := h.escalation(ReasonUntrustedCommit); ps.Stage != contract.StageImplement {
		t.Fatalf("status = %+v", ps)
	}
}

func TestFR13AC5_RefusalForAnotherRunIsIgnored(t *testing.T) {
	h := inReview(t, Policy{}).reviewed([]Finding{open4})
	h.do(TrustRefused{At: h.at(), RunID: "other", Report: untrusted("h1")}).state(StateAddressing)
	if h.record().Rule != "ignored" {
		t.Fatalf("rule = %q", h.record().Rule)
	}
}

func TestFR13AC6_ResumeApprovesExactlyTheNamedCommits(t *testing.T) {
	h := merging(t, Policy{})
	h.check(MergeChecked{Head: "h2", ContainsBase: true,
		Trust: TrustReport{Causes: []string{CauseRulesetChanged}, Commits: []string{"h2"}}})
	h.escalation(ReasonUntrustedCommit)

	h.do(Resumed{At: h.at()}).reviewKind(contract.KindRound) // §8.2 rule 4: h2 not reviewed
	a := h.approvals()
	if len(a) != 1 || !slices.Equal(a[0].Commits, []string{"h2"}) || !slices.Equal(h.s.ApprovedCommits, []string{"h2"}) {
		t.Fatalf("approvals = %+v, approved = %v", a, h.s.ApprovedCommits)
	}
	if !hasAction[PostStatus](h.acts) {
		t.Fatal("resume status missing")
	}

	// The approved commit is trusted from then on.
	h.reviewed(nil).state(StateMerging)
	h.check(MergeChecked{Head: "h2", ContainsBase: true,
		Trust: TrustReport{Causes: []string{CauseRulesetChanged}, Commits: []string{"h2"}}}).mergeAction()

	// A later untrusted commit escalates again, naming only it.
	h.mergeResult(MergeHeadMoved)
	h.check(MergeChecked{Head: "h3", ContainsBase: true,
		Trust: TrustReport{Causes: []string{CauseRulesetChanged}, Commits: []string{"h2", "h3"}}})
	if ps := h.escalation(ReasonUntrustedCommit); !slices.Equal(ps.Commits, []string{"h3"}) {
		t.Fatalf("status = %+v", ps)
	}
	h.do(Resumed{At: h.at()})
	if !slices.Equal(h.s.ApprovedCommits, []string{"h2", "h3"}) {
		t.Fatalf("approved = %v", h.s.ApprovedCommits)
	}
}

func TestFR13AC6_ApprovedCommitsLetARefusedRunStart(t *testing.T) {
	h := inReview(t, Policy{}).reviewed([]Finding{open4})
	h.s.ApprovedCommits = []string{"h1"}
	id := h.runID()
	h.refuse(untrusted("h1")).addressMode(contract.ModeFindings)
	if r := h.runStage(); r.RunID != id || !slices.Equal(r.Trust.Approved, []string{"h1"}) {
		t.Fatalf("run = %+v", r)
	}
}

func TestFR13AC6_ForkIsNeverApproved(t *testing.T) {
	fork := TrustReport{Causes: []string{CauseFork}, Commits: []string{"h1"}}
	h := inReview(t, Policy{}).reviewed([]Finding{open4})
	h.refuse(fork)
	if ps := h.escalation(ReasonForkChange); ps.Stage != contract.StageAddress || !h.s.Escalation.Fork {
		t.Fatalf("status = %+v", ps)
	}
	h.do(Resumed{At: h.at()}).addressMode(contract.ModeFindings)
	if len(h.approvals()) != 0 || len(h.s.ApprovedCommits) != 0 {
		t.Fatalf("a fork was approved: %v", h.s.ApprovedCommits)
	}
	if got := h.runStage().Trust.Approved; len(got) != 0 {
		t.Fatalf("approved = %v", got)
	}
	h.refuse(fork)
	h.escalation(ReasonForkChange) // escalated again on every check
}

func TestFR13AC6_OtherResumesApproveNothing(t *testing.T) {
	h := escalate(inReview(t, Policy{}))
	h.do(Resumed{At: h.at()})
	if len(h.approvals()) != 0 {
		t.Fatal("approved commits on a needs_owner resume")
	}
}

func TestFR13AC6_StartedRebuildsApprovedCommits(t *testing.T) {
	h := newHarness(t, Policy{})
	h.do(Started{At: h.at(), WorkflowID: "item/p/42", Item: "42", Claim: 2,
		Change:          &Change{Ref: "57", Head: "h1"},
		Reviews:         []ReviewRecord{{Commit: "h1", Kind: contract.KindRound}},
		ApprovedCommits: []string{"h0"}}).state(StateMerging)
	h.check(MergeChecked{Head: "h1", ContainsBase: true, Trust: untrusted("h0")}).mergeAction()
}

// Issue #401 (TECHNICAL-SPEC §8.3): an untrusted escalation names the trust
// causes, in the report's order, on its status, before a stage and at
// merge, and its state keeps them.
func TestFR13AC5_UntrustedEscalationNamesTheTrustCauses(t *testing.T) {
	causes := []string{CauseRulesetChanged, CauseAdminNotOwner}
	h := inReview(t, Policy{}).reviewed([]Finding{open4})
	h.refuse(TrustReport{Causes: causes, Commits: []string{"h1"}})
	if ps := h.escalation(ReasonUntrustedCommit); !slices.Equal(ps.TrustCauses, causes) {
		t.Fatalf("before address: status = %+v", ps)
	}
	if !slices.Equal(h.s.Escalation.TrustCauses, causes) {
		t.Fatalf("escalation = %+v", h.s.Escalation)
	}
	c := h.s.Clone()
	c.Escalation.TrustCauses[0] = "x"
	if h.s.Escalation.TrustCauses[0] != CauseRulesetChanged {
		t.Fatal("Clone shares the trust causes")
	}

	m := merging(t, Policy{})
	m.check(MergeChecked{Head: "h1", ContainsBase: true,
		Trust: TrustReport{Causes: []string{CausePushedBeforeRuleset}, Commits: []string{"h1"}}})
	if ps := m.escalation(ReasonUntrustedCommit); !slices.Equal(ps.TrustCauses, []string{CausePushedBeforeRuleset}) {
		t.Fatalf("at merge: status = %+v", ps)
	}
}

// Issue #398: untrusted_commit covers every cause but a fork and a branch
// outside the prefix, so the decision's rule names the code host's causes,
// before a stage and at merge.
func TestFR13AC5_UntrustedEscalationRuleNamesTheTrustCauses(t *testing.T) {
	h := inReview(t, Policy{}).reviewed([]Finding{open4})
	h.refuse(TrustReport{Causes: []string{CauseRulesetChanged, CauseAdminNotOwner}, Commits: []string{"h1"}})
	h.escalation(ReasonUntrustedCommit)
	if got, want := h.record().Rule, "FR-13 AC5 untrusted change before address (causes: ruleset_changed, admin_not_owner)"; got != want {
		t.Fatalf("rule = %q, want %q", got, want)
	}

	m := merging(t, Policy{})
	m.check(MergeChecked{Head: "h2", ContainsBase: true, Trust: untrusted("h2")})
	m.escalation(ReasonUntrustedCommit)
	if got, want := m.record().Rule, "TECHNICAL-SPEC §8.1 cause 1: untrusted change (causes: ruleset_changed)"; got != want {
		t.Fatalf("rule = %q, want %q", got, want)
	}
}
