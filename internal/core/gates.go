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
	// Conflicts: the head conflicts with the base branch, read only when no
	// gate failed and one has no result (TECHNICAL-SPEC §8.4 rule 5). A
	// history recorded before #539 has none, so it replays as it ran.
	Conflicts bool `json:",omitempty"`
	// Moved is the change's head when it was no longer Head after a read
	// with a failed or never-started gate. Then nothing else is set: a push
	// makes the code host cancel the old head's run (#581).
	Moved string `json:",omitempty"`
}

// BaseUpdateFrom is the review an item keeps while a base update started
// from checking runs, and the head the update started from (TECHNICAL-SPEC
// §8.4 rule 5).
type BaseUpdateFrom struct {
	Kept GateWait
	Head string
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
	if d.unchecked() {
		d.checkPushed(kind, attempt, crashes)
		return
	}
	d.s.State = StateChecking
	d.s.Run = nil
	d.s.Merge = nil
	d.s.BaseUpdateFrom = nil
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
	case GateRerun:
		d.gateRerun(e, contract.StageReview)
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
	if e.Moved != "" && e.Head == d.s.Change.Head {
		d.headMoved(HeadMoved{At: e.At, Commit: e.Moved})
	}
	if d.unchecked() {
		// Before its gates, which could start a gate fix or a base update.
		d.checkPushed(w.Kind, w.Attempt, w.Crashes)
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
	case d.notStarted(e.Gates, contract.StageReview, w.Deadline):
	case len(noResult) == 0:
		d.s.GateWait = nil
		d.run(plan{stage: contract.StageReview, kind: w.Kind}, w.Attempt, w.Crashes)
		if !d.diverted() {
			d.rule = "TECHNICAL-SPEC §8.4 rule 1: every required gate passes, the kept review starts"
		}
	case e.Conflicts:
		d.updateBaseFromChecking()
	case !d.at.Before(w.Deadline):
		d.escalate(Escalation{Reason: ReasonTimeLimit, Stage: contract.StageReview, Gates: noResult},
			"TECHNICAL-SPEC §8.4 rule 7: gate wait time limit, gates with no result (plan #481 D10)")
	default:
		d.emit(CheckGates{Change: d.s.Change.Ref, Head: head, Recheck: true}, Wait{Reason: "required gate pending"})
		d.rule = "TECHNICAL-SPEC §8.4 rule 6: required gate pending, check again"
	}
}

// updateBaseFromChecking starts a base update for a change that conflicts
// with its base while it waits for its gates: the code host may run none on
// it (TECHNICAL-SPEC §8.4 rule 5, D51). The kept review stays kept. The
// update counts from here, since no base_update review will count it.
func (d *decision) updateBaseFromChecking() {
	kept := *d.s.GateWait
	d.beginBaseUpdate(contract.StageReview)
	if d.s.State == StateEscalated {
		d.rule = "TECHNICAL-SPEC §8.4 rule 5: the change conflicts with its base and the base updates are used up (FR-6 AC7)"
		return
	}
	d.s.BaseUpdates++
	d.s.BaseUpdateFrom = &BaseUpdateFrom{Kept: kept, Head: d.s.Change.Head}
	d.rule = "TECHNICAL-SPEC §8.4 rule 5: no gate result and the change conflicts with its base: base update (D51)"
}

// backToChecking ends a base update started from checking, if one runs: the
// item checks the gates again for the kept review. A new head gets a new
// deadline. When nothing was pushed (the code host's answer was out of
// date, or the head moved first) the old deadline stays, and the next read
// waits a poll interval for the code host to catch up.
func (d *decision) backToChecking(pushed bool) bool {
	from := d.s.BaseUpdateFrom
	if from == nil {
		return false
	}
	d.check(from.Kept.Kind, from.Kept.Attempt, from.Kept.Crashes)
	if d.s.State != StateChecking {
		return true
	}
	if pushed {
		d.rule = "TECHNICAL-SPEC §8.4 rule 5: base update done, check the gates again for the kept review"
		return true
	}
	d.s.GateWait.Deadline = from.Kept.Deadline
	d.actions[len(d.actions)-1] = CheckGates{Change: d.s.Change.Ref, Head: d.s.Change.Head, Recheck: true}
	d.emit(Wait{Reason: "required gate pending"})
	d.rule = "TECHNICAL-SPEC §8.4 rule 5: the base update pushed nothing, check the gates again for the kept review"
	return true
}

// uncountBaseUpdate takes back the count of a base update started from
// checking whose address run a limit, a hold or the trust check stopped on
// its first start: the next gate read starts the update again.
func (d *decision) uncountBaseUpdate() {
	if d.s.BaseUpdateFrom == nil || d.s.Held != nil {
		return // none, or its address run is done and waits for its check
	}
	if r := d.s.Run; r == nil || (r.Attempt == 1 && r.Crashes == 0) {
		d.s.BaseUpdates--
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
	kept := d.s.GateFixKept
	if kept != nil && kept.Head != e.Head {
		kept = nil // a fix runs only on the head its gates failed on (#632 D4)
	}
	if d.p.NoGateFixes || kept == nil && d.s.GateFixes >= d.p.maxGateFixes() {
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
	pl := plan{stage: contract.StageAddress, mode: contract.ModeGateFailed, gates: gates, gatesHead: e.Head, goesOn: kept != nil}
	if kept != nil {
		d.run(pl, kept.Attempt, kept.Crashes)
		d.rule = "TECHNICAL-SPEC §8.4 rule 4: a required gate still fails after a limit stopped the gate fix: the same one goes on"
		return
	}
	d.s.GateFixes++
	d.run(pl, 1, 0)
	if r := d.s.Run; r != nil && d.s.State == StateAddressing {
		// The record is posted when the run is admitted (RunStage.Status).
		r.GateFix, r.GateFixKey = d.s.GateFixes, d.key("gate_fix")
		d.actions[len(d.actions)-1] = d.runStageAction(r)
	}
	d.rule = "TECHNICAL-SPEC §8.4 rule 4: a required gate failed: gate fix by the coder"
}

// KeptGateFix is a gate fix that goes on when the gates of Head are read as
// failed again: with its attempt, no new record and no new count.
type KeptGateFix struct {
	FixRun
	Head string
}

// stopGateFix takes note of a gate fix whose run a limit stops. One refused
// before its gate_fix record was posted isn't a gate fix yet: its count is taken
// back, and the next read of the gates starts it again. Any other, a retry or a
// crash rerun included, is kept: the next read goes on with it (TECHNICAL-SPEC
// §6.3, §8.4). Only a limit keeps a fix. A run that ends in any other way has
// had its turn, so the next failed read counts a new fix. admitted: the run got
// its slot, so its record is posted.
func (d *decision) stopGateFix(admitted bool, fix FixRecord) {
	r := d.s.Run
	if r == nil || r.Address == nil || r.Address.Mode != contract.ModeGateFailed {
		return
	}
	first := r.GateFix > 0 // the run that posts the record
	kept, refused := admitted || !first, first && !admitted
	if d.p.OldFixCount { // neither: the next failed read counts it again
		kept, refused = r.GateFixGoesOn || fix == FixPosted, first && fix == FixNotPosted
	}
	switch {
	case kept:
		d.s.GateFixKept = &KeptGateFix{FixRun{r.Attempt, r.Crashes}, r.Address.GatesHead}
	case refused:
		d.uncountFix(&d.s.GateFixes)
		r.GateFix, r.GateFixKey = 0, ""
	}
}

// uncountFix takes back the count of a fix that a limit refused before its
// record. An owner's resume since the fix was counted has done so already, and
// a count below 0 would give the item one more fix, with no record (#688).
func (d *decision) uncountFix(n *int) {
	if *n > 0 || d.p.OldFixCount {
		*n--
	}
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
	return countSinceResume(events, contract.EventGateFix)
}

func countSinceResume(events []contract.StatusEvent, event contract.StatusEvent) int {
	n := 0
	for _, e := range events {
		switch e {
		case contract.EventResume:
			n = 0
		case event:
			n++
		}
	}
	return n
}
