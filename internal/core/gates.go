package core

import (
	"time"

	"github.com/mayusuk/agent-loop/contract"
)

// GateWait is the review an item keeps while it is checking: the review it
// starts once the head's required gates pass (TECHNICAL-SPEC §8.4).
type GateWait struct {
	// Kind is the kept review's kind (FR-6 AC6).
	Kind contract.ReviewKind
	// Attempt and Crashes are the kept review's counts: a review the daily
	// limit refused keeps them through the next check (work plan D12).
	Attempt int
	Crashes int
	// Deadline is the merge stage's time limit, counted from entering
	// checking (FR-16 AC1, plan #481 D4).
	Deadline time.Time
}

// CheckGates asks the workflow to read the required gates on the change
// head and answer with GatesChecked (TECHNICAL-SPEC §8.4). Recheck says to
// wait one poll interval first, because a gate had no result yet.
type CheckGates struct {
	Change  string
	Head    string
	Recheck bool
}

// GatesChecked is the workflow's answer to CheckGates. Head is the commit
// the gates were read on, and Gates are the required gates there; none
// means the project requires none.
type GatesChecked struct {
	At
	Head  string
	Gates []Gate
}

// check enters checking with the review to start once the gates pass. The
// round allowance is checked first, so the loop never waits on gates for a
// review it would refuse (FR-6 AC8, AC10).
func (d *decision) check(kind contract.ReviewKind, attempt, crashes int) {
	// The kind is kept for every rerun until a non-stale review completes
	// (work plan D25), and across a hold, which drops the gate wait.
	d.s.NextKind = kind
	if kind == contract.KindRound && d.s.RoundsUsed >= d.s.Allowance(d.p) {
		d.escalate(Escalation{Reason: ReasonRoundLimit, Stage: contract.StageReview, CommentIDs: d.s.UnclearedManual()},
			"FR-6 AC8 counted round refused, round allowance used up")
		return
	}
	d.s.State = StateChecking
	d.s.Run = nil
	d.s.Merge = nil
	d.s.GateWait = &GateWait{Kind: kind, Attempt: attempt, Crashes: crashes,
		Deadline: d.at.Add(d.p.limits(StageMerge).TimeLimit)}
	d.emit(CheckGates{Change: d.s.Change.Ref, Head: d.s.Change.Head})
	d.rule = "TECHNICAL-SPEC §8.4 a review starts only on passing gates: check the gates"
}

// decideChecking takes the gate events while the item is checking. Other
// events (head moves, manual comments) are recorded by the common handlers.
func (d *decision) decideChecking(e Event) bool {
	switch e := e.(type) {
	case GatesChecked:
		d.gatesChecked(e)
	case ProjectResumed:
		// The pause held the gate reads; the wait gets a new time limit, as
		// the merge stage does (work plan #12 D12).
		if d.s.GateWait != nil {
			d.s.GateWait.Deadline = d.at.Add(d.p.limits(StageMerge).TimeLimit)
			d.rule = "FR-10 AC8 project resumed: new time limit for the gate wait"
		}
	default:
		return false
	}
	return true
}

// gatesChecked applies the TECHNICAL-SPEC §8.4 rules to one read of the
// gates. A failed gate escalates here; T5 (#486) sends it to the coder.
func (d *decision) gatesChecked(e GatesChecked) {
	w := d.s.GateWait
	if w == nil {
		return
	}
	head := d.s.Change.Head
	if e.Head != head {
		// The head moved since the read: read the new head's gates now.
		d.emit(CheckGates{Change: d.s.Change.Ref, Head: head})
		d.rule = "TECHNICAL-SPEC §8.4 head moved while checking: read the new head's gates"
		return
	}
	var failed, noResult []string
	for _, g := range e.Gates {
		switch g.State {
		case GatePass:
		case GateFail:
			failed = append(failed, g.Name)
		default:
			noResult = append(noResult, g.Name)
		}
	}
	switch {
	case len(failed) > 0:
		d.escalate(Escalation{Reason: ReasonGateFailed, Stage: contract.StageReview, Gates: failed},
			"TECHNICAL-SPEC §8.4 a required gate failed before the review")
	case len(noResult) == 0:
		d.s.GateWait = nil
		d.run(plan{stage: contract.StageReview, kind: w.Kind}, w.Attempt, w.Crashes)
		if d.s.State != StateEscalated {
			d.rule = "TECHNICAL-SPEC §8.4 rule 1: every required gate passes, the kept review starts"
		}
	case !d.at.Before(w.Deadline):
		d.escalate(Escalation{Reason: ReasonTimeLimit, Stage: contract.StageReview, Gates: noResult},
			"TECHNICAL-SPEC §8.4 rule 6: gate wait time limit, gates with no result (plan #481 D10)")
	default:
		d.emit(CheckGates{Change: d.s.Change.Ref, Head: head, Recheck: true}, Wait{Reason: "required gate pending"})
		d.rule = "TECHNICAL-SPEC §8.4 rule 5: required gate pending, check again"
	}
}
