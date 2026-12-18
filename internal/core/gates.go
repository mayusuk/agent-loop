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
	// Base are the required gates on the base tip, read only when a gate
	// failed on Head (TECHNICAL-SPEC §8.4 rule 2).
	Base []Gate `json:",omitempty"`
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
// gates.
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
		d.gateFailed(e, failed)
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

// gateFailed applies TECHNICAL-SPEC §8.4 rules 2 to 4 to a read with failed
// gates: a gate failing on the base tip too is the owner's; otherwise a
// gate fix while the item has one left and the address stage speaks 1.1.
func (d *decision) gateFailed(e GatesChecked, failed []string) {
	var onBase []string
	for _, n := range failed {
		for _, g := range e.Base {
			if g.Name == n && g.State == GateFail {
				onBase = append(onBase, n)
				break
			}
		}
	}
	if len(onBase) > 0 {
		d.escalate(Escalation{Reason: ReasonBaseGateFailed, Stage: contract.StageReview, Gates: onBase},
			"TECHNICAL-SPEC §8.4 rule 2: the failed gate fails on the base tip too")
		return
	}
	if d.p.NoGateFixes || d.s.GateFixes >= d.p.maxGateFixes() {
		rule := "TECHNICAL-SPEC §8.4 rule 3: a required gate failed and the gate fixes are used up"
		if d.p.NoGateFixes {
			rule = "TECHNICAL-SPEC §8.4 rule 3: a required gate failed and the address stage declares contract 1.0"
		}
		d.escalate(Escalation{Reason: ReasonGateFailed, Stage: contract.StageReview, Gates: failed, Attempt: d.s.GateFixes}, rule)
		return
	}
	var gates []contract.FailedGate
	for _, g := range e.Gates {
		if g.State == GateFail {
			gates = append(gates, contract.FailedGate{Name: g.Name, Conclusion: g.Conclusion, URL: g.URL,
				BuildSystem: g.BuildSystem, RunRef: g.RunRef})
		}
	}
	d.s.GateFixes++
	d.run(plan{stage: contract.StageAddress, mode: contract.ModeGateFailed, gates: gates}, 1, 0)
	if r := d.s.Run; r != nil && d.s.State == StateAddressing {
		// The record is posted when the run is admitted (RunStage.Status).
		r.GateFix, r.GateFixKey = d.s.GateFixes, d.key("gate_fix")
		d.actions[len(d.actions)-1] = d.runStageAction(r)
	}
	d.rule = "TECHNICAL-SPEC §8.4 rule 4: a required gate failed: gate fix by the coder"
}

// gateFixStatus is the gate_fix record a gate fix posts when it is admitted
// (INTEGRATION-SPEC §6.5).
func gateFixStatus(r *Run) *PostStatus {
	if r.GateFix == 0 || r.Address == nil {
		return nil
	}
	ps := &PostStatus{Key: r.GateFixKey, Event: contract.EventGateFix, Stage: contract.StageAddress, Attempt: r.GateFix}
	for _, g := range r.Address.FailedGates {
		ps.Gates = append(ps.Gates, g.Name)
	}
	return ps
}

// CountGateFixes is the gate fixes since the last resume, from an item's
// status records in order (TECHNICAL-SPEC §10, plan #481 D6).
func CountGateFixes(events []contract.StatusEvent) int {
	n := 0
	for _, e := range events {
		switch e {
		case contract.EventResume:
			n = 0
		case contract.EventGateFix:
			n++
		}
	}
	return n
}
