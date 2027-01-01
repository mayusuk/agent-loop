package core

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/mayusuk/agent-loop/contract"
)

// This file takes up a claimed item whose workflow is gone: after `project
// remove` and a new `init`, or after the workflow was lost (FR-12 AC1, AC2,
// TECHNICAL-SPEC §6.2 step 3, work plan #705).

// ReasonTakenUp is the reason of the claim record of an item taken up again.
// It continues the claim that stands: a claim record without it starts a new
// one (INTEGRATION-SPEC §6.5, work plan #705 D3).
const ReasonTakenUp = "taken_up"

// StatusRecord is one of the loop's status records on an item, with the time
// it was written.
type StatusRecord struct {
	At     time.Time
	Record contract.Record
}

// StandingClaim is what an item's status records say of the loop's claim on
// it.
type StandingClaim struct {
	// Stands: the loop claimed the item and nothing ended the claim.
	Stands bool
	// Since is when the claim began.
	Since time.Time
	// Paused and Aborted are the holds the records left the item in.
	Paused, Aborted bool
	// Escalation is the escalation the owner hasn't resumed, if any.
	Escalation *Escalation
	// ChangeClosed is when the loop last recorded that the item's change
	// was closed by hand.
	ChangeClosed time.Time
}

// ReadClaim reads the item's status records, oldest first. Only records the
// workflow with this ID wrote count, so another project's claim on the same
// item is never taken over. The caller reads them author-checked
// (INTEGRATION-SPEC §6.1).
func ReadClaim(workflowID string, recs []StatusRecord) StandingClaim {
	var c StandingClaim
	for _, sr := range recs {
		r := sr.Record
		if !strings.HasPrefix(r.Key, workflowID+"#") {
			if r.Event == contract.EventClaim {
				c = StandingClaim{} // another project claimed it since
			}
			continue
		}
		if r.Event == contract.EventClaim {
			if r.Reason != ReasonTakenUp || !c.Stands {
				c = StandingClaim{Stands: true, Since: sr.At}
			}
			continue
		}
		if !c.Stands {
			continue
		}
		switch r.Event {
		case contract.EventPause:
			c.Paused = true
		case contract.EventAbort:
			c.Aborted, c.Paused, c.Escalation = true, false, nil
		case contract.EventEscalate:
			c.Escalation = recordedEscalation(r)
			if r.Reason == ReasonChangeClosed {
				c.ChangeClosed = sr.At
			}
		case contract.EventResume:
			if r.Reason == ReasonPaused {
				c.Paused = false
			} else {
				c.Escalation = nil
			}
		case contract.EventRelease:
			c = StandingClaim{}
		case contract.EventManualAction:
			if r.Reason != ReasonChangeReopened {
				c = StandingClaim{}
			} else if c.Escalation != nil && c.Escalation.Reason == ReasonChangeClosed {
				c.Escalation = nil
			}
		}
	}
	return c
}

// recordedEscalation rebuilds an escalation from its record, with all that
// resuming it needs (FR-10 AC5, FR-13 AC6).
func recordedEscalation(r contract.Record) *Escalation {
	e := Escalation{Reason: r.Reason, FindingIDs: slices.Clone(r.FindingIDs), CommentIDs: slices.Clone(r.CommentIDs),
		Commits: slices.Clone(r.Commits), Gates: slices.Clone(r.Gates), Attempt: r.Attempt, TrustCauses: slices.Clone(r.TrustCauses)}
	switch r.Reason {
	case ReasonUntrustedCommit, ReasonBranchOutsidePrefix, ReasonForkChange:
		e.Trust = true
		e.Fork = r.Reason == ReasonForkChange || slices.Contains(r.TrustCauses, CauseFork)
	case ReasonRoundLimit:
		e.AfterBlockingRound = len(r.FindingIDs) > 0
	}
	return &e
}

// Missing is what Started carries for a claimed item whose workflow is gone:
// its claim, its markers now, and what happened while no workflow ran.
type Missing struct {
	Claim StandingClaim
	// Closed: the item is closed. Unmarked: it lost the in-progress marker.
	// Assigned: a human is assigned (FR-2 AC1).
	Closed, Unmarked, Assigned bool
	// The item's markers now. The state doesn't say who set or removed
	// them, so a marker and a record each hold the item (work plan #705 D5).
	Paused, Aborted, NeedsOwner, Blocked bool
	// Dependency is the dependency a blocked item waits for, with its state
	// now; its Key is empty when the item has none.
	Dependency Dependency
	// Ended is the item's last change, when it was merged or closed during
	// the claim and nothing recorded it.
	Ended *EndedChange
}

// EndedChange is a change that was merged, or closed without merging.
type EndedChange struct {
	Change  Change
	Merged  bool
	By      Role // who merged it
	Reviews []ReviewRecord
}

// takeUp continues a claimed item whose workflow is gone (FR-12 AC2): it
// decides what happened meanwhile as if it happened now (FR-12 AC4), and
// otherwise puts the item back in the hold its records and markers show.
// With neither, the next stage follows from the records, as at any claim. The
// new claim is recorded before anything else, and says what came of it.
func (d *decision) takeUp(m Missing) {
	if !d.settledMeanwhile(m) {
		d.restore(m)
		d.changeMeanwhile(m)
		if dep := m.Dependency; d.s.BlockedOn != "" && dep.State != DependencyOpen {
			d.route(DependencyClosed{At: At{d.at}, Dependency: dep.Key, Done: dep.State == DependencyDone})
		}
		if d.s.State == StateNone {
			d.nextStage(false)
		}
	}
	claim := PostStatus{Key: fmt.Sprintf("%s#%d:claim", d.s.WorkflowID, d.s.Claim), Event: contract.EventClaim, Reason: ReasonTakenUp}
	switch d.s.State {
	case StatePaused, StateAborted, StateEscalated, StateMerged, StateClosed, StateReleased:
		claim.Hold = d.s.State
	case StateBlocked:
		claim.Hold, claim.Dependency = d.s.State, d.s.BlockedOn
	}
	d.actions = append([]Action{claim}, d.actions...)
	d.rule += " (run missing, FR-12 AC1)"
}

// settledMeanwhile ends the claim of an item whose change was merged, or that
// was closed, assigned to a human or lost the in-progress marker. A merge
// comes first, because it can't be undone and the code host can close the
// item with it. No hold matters any more.
func (d *decision) settledMeanwhile(m Missing) bool {
	e := m.Ended
	d.s.State = StateImplementing // claimed, with nothing in flight
	switch {
	case e != nil && e.Merged && e.By == RoleLoop:
		// The loop merged it, and the run ended before it finished the
		// item. The follow-up's key is the change's, so one that is filed
		// already stays the only one (FR-8 AC1).
		d.adopt(e.Change, e.Reviews)
		d.leave(StateMerged)
		d.clearHoldLabels()
		d.followUp()
	case e != nil && e.Merged:
		d.s.Change = &e.Change
		d.changeMerged(ChangeMerged{At: At{d.at}, By: e.By, Change: e.Change.Ref})
	case m.Closed:
		d.itemClosed()
	case m.Assigned:
		d.release("FR-12 AC4 item assigned to a human: release the claim")
	case m.Unmarked:
		d.release("FR-12 AC4 in-progress is gone: release the claim")
	default:
		d.s.State = StateNone
		return false
	}
	return true
}

// restore puts the item in the hold its records and markers show, and leaves
// it in StateNone when there is none. A hold with a record is the loop's own,
// so only its marker is set again; a marker with no record is decided as the
// owner's action, which records it. An abort ends every other hold, and a
// pause keeps an escalation for the resume (FR-12 AC4).
func (d *decision) restore(m Missing) {
	c := m.Claim
	switch {
	case c.Aborted:
		d.s.State = StateAborted
		d.emit(d.marker(MarkerAborted, true), Wait{Reason: "aborted"})
		d.rule = "FR-10 AC7 the item stays aborted"
		return
	case m.Aborted:
		d.s.State = StateImplementing // claimed, with nothing in flight
		d.abort()
		return
	}
	if m.Blocked && m.Dependency.Key != "" {
		d.s.State, d.s.BlockedOn = StateBlocked, m.Dependency.Key
		d.emit(Wait{Reason: "blocked on " + d.s.BlockedOn})
		d.rule = "FR-18 AC1 the item stays blocked"
	} else if m.Blocked {
		d.emit(d.marker(MarkerBlocked, false))
	}
	if c.Escalation != nil {
		esc := *c.Escalation
		d.s.State, d.s.Escalation = StateEscalated, &esc
		d.emit(d.marker(MarkerNeedsOwner, true), Wait{Reason: "escalated: " + esc.Reason})
		d.rule = "FR-10 AC2 the item stays escalated"
	}
	claimed := func() {
		if d.s.State == StateNone {
			d.s.State = StateImplementing
		}
	}
	switch {
	case c.Paused:
		d.s.State = StatePaused
		d.emit(d.marker(MarkerPaused, true), Wait{Reason: "paused"})
		d.rule = "FR-10 AC3 the item stays paused"
	case m.Paused:
		claimed()
		d.pause()
	}
	switch {
	case c.Escalation != nil:
	case m.NeedsOwner:
		claimed()
		d.ownerEscalate()
	case m.Blocked && m.Dependency.Key == "" && d.s.State == StatePaused:
		d.s.Escalation, d.s.PendingEscalation = &Escalation{Reason: ReasonBlockedNoDependency}, true
	case m.Blocked && m.Dependency.Key == "":
		// Blocked on something the tracker doesn't name: as a blocked
		// result with no dependency (FR-18 AC1).
		d.escalate(Escalation{Reason: ReasonBlockedNoDependency}, "FR-18 AC1 blocked with no dependency: escalate")
	}
	if r := d.s.LatestReview; d.stopped() && d.s.Change != nil && r != nil && r.Commit != d.s.Change.Head {
		// Nothing recorded who moved the head of an item that is stopped now,
		// so the push is the owner's (D47) and uses no round.
		d.s.OwnerPushed = true
	}
}

// changeMeanwhile decides a change that was reopened or closed by hand
// (FR-12 AC4) for an item restore has put in its hold.
func (d *decision) changeMeanwhile(m Missing) {
	closedEsc := d.s.Escalation != nil && d.s.Escalation.Reason == ReasonChangeClosed
	switch {
	case d.s.State == StateAborted:
		// It stays aborted, whatever happened to its change.
	case d.s.Change != nil && closedEsc:
		d.s.Escalation = nil
		d.filter(0, isEscalationAct, func(a Action) bool { _, ok := a.(Wait); return ok })
		d.emit(d.marker(MarkerNeedsOwner, false),
			PostStatus{Key: d.key("manual_action"), Event: contract.EventManualAction, Reason: ReasonChangeReopened})
		if d.s.State == StatePaused {
			d.emit(Wait{Reason: "paused"})
			d.rule = "FR-12 AC4 change reopened on a paused item: adopted, no escalation"
			return
		}
		if d.s.BlockedOn != "" {
			d.s.State = StateBlocked
			d.emit(Wait{Reason: "blocked on " + d.s.BlockedOn})
			d.rule = "FR-12 AC4 change reopened: adopted, still blocked on an open dependency"
			return
		}
		d.nextStage(false)
		d.rule = "FR-12 AC4 change reopened: adopted, " + d.rule
	case m.Ended != nil && d.s.Change == nil:
		// The closed change's branch is counted already; changeClosed
		// counts it again.
		if d.s.State == StateNone {
			d.s.State = StateImplementing
		}
		d.s.Change = &m.Ended.Change
		d.s.ClosedChanges = max(d.s.ClosedChanges-1, 0)
		d.changeClosed(ChangeClosed{At: At{d.at}, By: RoleOther, Change: m.Ended.Change.Ref})
	}
}
