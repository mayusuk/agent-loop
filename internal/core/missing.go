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
	// The item's markers now. The state doesn't say who set or removed
	// them, so a marker and a record each hold the item (work plan #705 D5).
	Ready, Paused, Aborted, NeedsOwner, Blocked bool
	// Dependency is the dependency a blocked item waits for, with its state
	// now; its Key is empty when the item has none.
	Dependency Dependency
	// Assigned: a human is assigned (FR-2 AC1).
	Assigned bool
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
// puts the item back in the hold its records and markers show, records the
// new claim number, and then decides what happened meanwhile as if it
// happened now. With no hold and no such event, the next stage follows from
// the records, as at any claim.
func (d *decision) takeUp(m Missing) {
	d.restore(m)
	claim := PostStatus{Key: fmt.Sprintf("%s#%d:claim", d.s.WorkflowID, d.s.Claim), Event: contract.EventClaim, Reason: ReasonTakenUp}
	if isHold(d.s.State) || d.s.State == StateBlocked {
		claim.Hold, claim.Dependency = d.s.State, d.s.BlockedOn
	}
	d.actions = append([]Action{claim}, d.actions...)
	if m.Ready {
		d.emit(d.marker(MarkerReady, false))
	}
	const why = " (run missing, FR-12 AC1)"
	switch e := m.Ended; {
	case e != nil && e.Merged && e.By == RoleLoop:
		// The loop merged it, and the run ended before it finished the
		// item. The follow-up's key is the change's, so one that is filed
		// already stays the only one (FR-8 AC1).
		d.adopt(e.Change, e.Reviews)
		d.leave(StateMerged)
		d.clearHoldLabels()
		d.followUp()
		d.rule += why
		return
	case e != nil && e.Merged:
		d.s.Change = &e.Change
		d.changeMerged(ChangeMerged{At: At{d.at}, By: e.By, Change: e.Change.Ref})
		d.rule += why
		return
	case m.Assigned:
		d.release("FR-12 AC4 item assigned to a human: release the claim" + why)
		return
	case e != nil && d.s.Change == nil:
		// The closed change's branch is counted already; changeClosed
		// counts it again.
		d.s.Change = &e.Change
		d.s.ClosedChanges = max(d.s.ClosedChanges-1, 0)
		d.changeClosed(ChangeClosed{At: At{d.at}, By: RoleOther, Change: e.Change.Ref})
		d.rule += why
		return
	}
	if dep := m.Dependency; d.s.BlockedOn != "" && dep.State != DependencyOpen {
		d.route(DependencyClosed{At: At{d.at}, Dependency: dep.Key, Done: dep.State == DependencyDone})
		d.rule += why
		return
	}
	if isHold(d.s.State) || d.s.State == StateBlocked {
		d.rule = "FR-12 AC2 run missing: the item stays " + string(d.s.State)
		return
	}
	d.nextStage(false)
	d.rule += why
}

// restore puts the item in the state its records and markers show. A hold
// with a record is the loop's own, so only its marker is set again; a marker
// with no record is decided as the owner's action, which records it.
func (d *decision) restore(m Missing) {
	c := m.Claim
	d.s.State = StateImplementing // claimed, with nothing in flight
	if m.Blocked && m.Dependency.Key != "" {
		d.s.State, d.s.BlockedOn = StateBlocked, m.Dependency.Key
		d.emit(Wait{Reason: "blocked on " + d.s.BlockedOn})
	} else if m.Blocked {
		d.emit(d.marker(MarkerBlocked, false))
	}
	switch {
	case c.Escalation != nil:
		esc := *c.Escalation
		d.s.State, d.s.Escalation = StateEscalated, &esc
		d.emit(d.marker(MarkerNeedsOwner, true), Wait{Reason: "escalated: " + esc.Reason})
	case m.NeedsOwner:
		d.ownerEscalate()
	case m.Blocked && m.Dependency.Key == "" && !m.Aborted && !c.Aborted:
		// Blocked on something the tracker doesn't name: as a blocked
		// result with no dependency (FR-18 AC1).
		d.escalate(Escalation{Reason: ReasonBlockedNoDependency}, "")
	}
	switch {
	case c.Paused:
		d.s.State = StatePaused
		d.emit(d.marker(MarkerPaused, true), Wait{Reason: "paused"})
	case m.Paused:
		d.pause()
	}
	switch {
	case c.Aborted:
		d.s.State, d.s.Escalation, d.s.PendingEscalation = StateAborted, nil, false
		d.emit(d.marker(MarkerAborted, true), Wait{Reason: "aborted"})
	case m.Aborted:
		d.abort()
	}
}
