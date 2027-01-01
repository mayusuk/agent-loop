package core

import (
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mayusuk/agent-loop/contract"
)

const missingWF = "item/p/7"

// srec is a status record of the item's own workflow, minute min.
func srec(min int, e contract.StatusEvent, reason string, set ...func(*contract.Record)) StatusRecord {
	r := contract.Record{Type: contract.RecordStatus, Key: missingWF + "#1:x:1", Event: e, Reason: reason}
	for _, f := range set {
		f(&r)
	}
	return StatusRecord{At: time.Date(2026, 12, 31, 10, min, 0, 0, time.UTC), Record: r}
}

// FR-12 AC1, AC2, TECHNICAL-SPEC §6.2 step 3: which claim stands, and the
// hold it was left in, from the loop's own records (work plan #705 D1, D3).
func TestFR12AC2_ReadClaim(t *testing.T) {
	at := func(min int) time.Time { return srec(min, "", "").At }
	claim := srec(1, contract.EventClaim, "")
	again := srec(20, contract.EventClaim, ReasonTakenUp)
	key := func(k string) func(*contract.Record) { return func(r *contract.Record) { r.Key = k } }
	stands := StandingClaim{Stands: true, Since: at(1)}
	with := func(f func(*StandingClaim)) StandingClaim { c := stands; f(&c); return c }
	esc := func(reason string) *Escalation { return &Escalation{Reason: reason} }
	for _, tc := range []struct {
		name string
		recs []StatusRecord
		want StandingClaim
	}{
		{"no record: a label somebody set", nil, StandingClaim{}},
		{"claimed", []StatusRecord{claim}, stands},
		{"claimed by another project", []StatusRecord{srec(1, contract.EventClaim, "", key("item/q/7#1:claim"))}, StandingClaim{}},
		{"an item whose number starts alike", []StatusRecord{srec(1, contract.EventClaim, "", key("item/p/70#1:claim"))}, StandingClaim{}},
		{"claimed by another project since", []StatusRecord{claim, srec(2, contract.EventClaim, "", key("item/q/7#2:claim"))}, StandingClaim{}},
		{"released", []StatusRecord{claim, srec(2, contract.EventRelease, ReasonReleased)}, StandingClaim{}},
		{"closed by hand", []StatusRecord{claim, srec(2, contract.EventManualAction, ReasonItemClosed)}, StandingClaim{}},
		{"merged by hand", []StatusRecord{claim, srec(2, contract.EventManualAction, ReasonMergedByHand)}, StandingClaim{}},
		{"released and claimed again", []StatusRecord{claim, srec(2, contract.EventPause, ""), srec(3, contract.EventRelease, ReasonReleased), srec(4, contract.EventClaim, "")},
			StandingClaim{Stands: true, Since: at(4)}},
		{"a new claim with no release drops the old hold", []StatusRecord{claim, srec(2, contract.EventEscalate, ReasonNeedsOwner), srec(4, contract.EventClaim, "")},
			StandingClaim{Stands: true, Since: at(4)}},
		{"taken up again keeps the claim's start and its hold", []StatusRecord{claim, srec(2, contract.EventEscalate, ReasonNeedsOwner), again},
			with(func(c *StandingClaim) { c.Escalation = esc(ReasonNeedsOwner) })},
		{"paused", []StatusRecord{claim, srec(2, contract.EventPause, "")}, with(func(c *StandingClaim) { c.Paused = true })},
		{"paused and resumed", []StatusRecord{claim, srec(2, contract.EventPause, ""), srec(3, contract.EventResume, ReasonPaused)}, stands},
		{"escalated, paused, unpaused: still escalated", []StatusRecord{claim, srec(2, contract.EventEscalate, ReasonTimeLimit), srec(3, contract.EventPause, ""), srec(4, contract.EventResume, ReasonPaused)},
			with(func(c *StandingClaim) { c.Escalation = esc(ReasonTimeLimit) })},
		{"escalated and resumed while paused: still paused", []StatusRecord{claim, srec(2, contract.EventPause, ""), srec(3, contract.EventEscalate, ReasonTimeLimit), srec(4, contract.EventResume, ReasonTimeLimit)},
			with(func(c *StandingClaim) { c.Paused = true })},
		{"aborted", []StatusRecord{claim, srec(2, contract.EventEscalate, ReasonTimeLimit), srec(3, contract.EventAbort, "")}, with(func(c *StandingClaim) { c.Aborted = true })},
		{"change closed by hand", []StatusRecord{claim, srec(2, contract.EventEscalate, ReasonChangeClosed)},
			with(func(c *StandingClaim) { c.Escalation, c.ChangeClosed = esc(ReasonChangeClosed), at(2) })},
		{"change closed and reopened", []StatusRecord{claim, srec(2, contract.EventEscalate, ReasonChangeClosed), srec(3, contract.EventManualAction, ReasonChangeReopened)},
			with(func(c *StandingClaim) { c.ChangeClosed = at(2) })},
		{"round limit with a blocking finding", []StatusRecord{claim, srec(2, contract.EventEscalate, ReasonRoundLimit, func(r *contract.Record) { r.FindingIDs = []string{"F1"} })},
			with(func(c *StandingClaim) {
				c.Escalation = &Escalation{Reason: ReasonRoundLimit, FindingIDs: []string{"F1"}, AfterBlockingRound: true}
			})},
		{"untrusted commits", []StatusRecord{claim, srec(2, contract.EventEscalate, ReasonUntrustedCommit, func(r *contract.Record) {
			r.Commits, r.TrustCauses = []string{"c1"}, []string{CauseRulesetChanged}
		})}, with(func(c *StandingClaim) {
			c.Escalation = &Escalation{Reason: ReasonUntrustedCommit, Trust: true, Commits: []string{"c1"}, TrustCauses: []string{CauseRulesetChanged}}
		})},
		{"a fork is never approved", []StatusRecord{claim, srec(2, contract.EventEscalate, ReasonForkChange)},
			with(func(c *StandingClaim) { c.Escalation = &Escalation{Reason: ReasonForkChange, Trust: true, Fork: true} })},
		{"an escalation before the claim isn't the claim's", []StatusRecord{srec(0, contract.EventEscalate, ReasonDependencyNotDone, key(missingWF+"#0:dependency_not_done:1")), claim}, stands},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := ReadClaim(missingWF, tc.recs); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %+v\nwant %+v", got, tc.want)
			}
		})
	}
}

// startMissing decides the start of an item taken up again with claim 2.
func startMissing(m Missing, set ...func(*Started)) (ItemState, []Action) {
	m.Claim.Stands = true
	e := Started{At: At{t0}, WorkflowID: missingWF, Item: "7", Claim: 2, Missing: &m}
	for _, f := range set {
		f(&e)
	}
	return Decide(ItemState{}, e, Policy{})
}

func kinds(as []Action) []string {
	var out []string
	for _, a := range as {
		out = append(out, a.Kind())
	}
	return out
}

func started(as []Action) bool {
	return slices.ContainsFunc(as, func(a Action) bool {
		_, w := a.(Wait)
		return isStart(a) && !w
	})
}

func posts(as []Action) []PostStatus {
	var out []PostStatus
	for _, a := range as {
		if p, ok := a.(PostStatus); ok {
			out = append(out, p)
		}
	}
	return out
}

// FR-12 AC2, TECHNICAL-SPEC §6.1: an item taken up again records a new claim
// number first, so its keys never meet the earlier run's, and continues with
// the stage its change calls for.
func TestFR12AC2_TakenUpItemClaimsAgainAndContinues(t *testing.T) {
	s, as := startMissing(Missing{})
	ps := posts(as)
	if len(ps) != 1 || as[0].Kind() != "post_status" || ps[0].Key != "item/p/7#2:claim" || ps[0].Event != contract.EventClaim || ps[0].Reason != ReasonTakenUp || ps[0].Hold != "" {
		t.Fatalf("first actions %+v, want the claim record", as)
	}
	if s.State != StateImplementing || !started(as) {
		t.Fatalf("state %s, actions %v, want implement to start", s.State, kinds(as))
	}
	review := []ReviewRecord{{Commit: "h1", Kind: contract.KindRound, Findings: []Finding{{ID: "F1", Score: 5, Status: contract.StatusOpen}}}}
	s, _ = startMissing(Missing{}, func(e *Started) { e.Change, e.Reviews = &Change{Ref: "9", Head: "h1"}, review })
	if s.State != StateAddressing || s.RoundsUsed != 1 {
		t.Fatalf("state %s, rounds %d, want the address run after the first review round", s.State, s.RoundsUsed)
	}
	_, as = startMissing(Missing{Ready: true})
	if !slices.ContainsFunc(as, func(a Action) bool { m, ok := a.(SetMarker); return ok && m.Marker == MarkerReady && !m.On }) {
		t.Fatalf("ready stays on a claimed item: %+v", as)
	}
}

// FR-12 AC2, FR-10: an item that was held starts nothing when it is taken up
// again, whether its marker or its record says so, and the owner's action
// ends the hold as before.
func TestFR12AC2_TakenUpItemStaysHeld(t *testing.T) {
	unlabel := func(m string) Event { return MarkerChanged{At: At{t0}, By: RoleOwner, Marker: m} }
	round := Escalation{Reason: ReasonRoundLimit, FindingIDs: []string{"F1"}, AfterBlockingRound: true}
	open := Dependency{Key: "3", State: DependencyOpen}
	for _, tc := range []struct {
		name    string
		m       Missing
		want    State
		marker  string
		records []contract.StatusEvent // after the claim record
		end     Event
		after   State
	}{
		{"paused", Missing{Paused: true, Claim: StandingClaim{Paused: true}}, StatePaused, MarkerPaused, nil, unlabel(MarkerPaused), StateImplementing},
		{"paused, label gone", Missing{Claim: StandingClaim{Paused: true}}, StatePaused, MarkerPaused, nil, OwnerCommand{At: At{t0}, Command: CommandResume}, StateImplementing},
		{"paused meanwhile", Missing{Paused: true}, StatePaused, MarkerPaused, []contract.StatusEvent{contract.EventPause}, unlabel(MarkerPaused), StateImplementing},
		{"aborted", Missing{Aborted: true, Claim: StandingClaim{Aborted: true}}, StateAborted, MarkerAborted, nil, unlabel(MarkerAborted), StateReleased},
		{"aborted meanwhile", Missing{Aborted: true, Paused: true, Claim: StandingClaim{Paused: true}}, StateAborted, MarkerAborted, []contract.StatusEvent{contract.EventAbort}, unlabel(MarkerAborted), StateReleased},
		{"escalated", Missing{NeedsOwner: true, Claim: StandingClaim{Escalation: &round}}, StateEscalated, MarkerNeedsOwner, nil, unlabel(MarkerNeedsOwner), StateAddressing},
		{"escalated, label gone", Missing{Claim: StandingClaim{Escalation: &round}}, StateEscalated, MarkerNeedsOwner, nil, unlabel(MarkerNeedsOwner), StateAddressing},
		{"escalated meanwhile", Missing{NeedsOwner: true}, StateEscalated, MarkerNeedsOwner, []contract.StatusEvent{contract.EventEscalate}, unlabel(MarkerNeedsOwner), StateImplementing},
		{"escalated and paused", Missing{NeedsOwner: true, Paused: true, Claim: StandingClaim{Paused: true, Escalation: &round}}, StatePaused, MarkerPaused, nil, unlabel(MarkerPaused), StateEscalated},
		{"blocked", Missing{Blocked: true, Dependency: open}, StateBlocked, "", nil, DependencyClosed{At: At{t0}, Dependency: "3", Done: true}, StateImplementing},
		{"blocked and paused", Missing{Blocked: true, Dependency: open, Paused: true, Claim: StandingClaim{Paused: true}}, StatePaused, MarkerPaused, nil, unlabel(MarkerPaused), StateBlocked},
		{"blocked on nothing the tracker names", Missing{Blocked: true}, StateEscalated, MarkerNeedsOwner, []contract.StatusEvent{contract.EventEscalate}, unlabel(MarkerNeedsOwner), StateImplementing},
		{"blocked by an item closed without being done", Missing{Blocked: true, Dependency: Dependency{Key: "3", State: DependencyNotDone}}, StateEscalated, MarkerNeedsOwner, []contract.StatusEvent{contract.EventEscalate}, unlabel(MarkerNeedsOwner), StateImplementing},
		{"paused, its blocker done meanwhile", Missing{Blocked: true, Dependency: Dependency{Key: "3", State: DependencyDone}, Paused: true, Claim: StandingClaim{Paused: true}}, StatePaused, MarkerPaused, nil, unlabel(MarkerPaused), StateImplementing},
	} {
		t.Run(tc.name, func(t *testing.T) {
			withChange := func(e *Started) {
				if tc.after == StateAddressing {
					e.Change = &Change{Ref: "9", Head: "h1"}
					e.Reviews = []ReviewRecord{{Commit: "h1", Kind: contract.KindRound, Findings: []Finding{{ID: "F1", Score: 5, Status: contract.StatusOpen}}}}
				}
			}
			s, as := startMissing(tc.m, withChange)
			if s.State != tc.want || started(as) {
				t.Fatalf("state %s, actions %v, want %s with nothing started", s.State, kinds(as), tc.want)
			}
			if tc.marker != "" && !slices.ContainsFunc(as, func(a Action) bool { m, ok := a.(SetMarker); return ok && m.Marker == tc.marker && m.On }) {
				t.Errorf("%s isn't set: %+v", tc.marker, as)
			}
			var events []contract.StatusEvent
			for _, p := range posts(as)[1:] {
				events = append(events, p.Event)
			}
			if !slices.Equal(events, tc.records) {
				t.Errorf("records after the claim %v, want %v", events, tc.records)
			}
			if s, _ = Decide(s, tc.end, Policy{}); s.State != tc.after {
				t.Errorf("after %s: %s, want %s", tc.end.Name(), s.State, tc.after)
			}
		})
	}
	// A blocked item whose blocker is done meanwhile goes on.
	s, as := startMissing(Missing{Blocked: true, Dependency: Dependency{Key: "3", State: DependencyDone}})
	if s.State != StateImplementing || !started(as) || s.BlockedOn != "" {
		t.Fatalf("blocker done: %s, %v", s.State, kinds(as))
	}
}

// FR-12 AC1, AC2, FR-8 AC1, AC4: a change merged or closed while no workflow
// ran is decided, and the item is never implemented again for it.
func TestFR12AC2_TakenUpItemWhoseChangeEnded(t *testing.T) {
	reviews := []ReviewRecord{{Commit: "h1", Kind: contract.KindRound, Findings: []Finding{{ID: "F1", Score: 2, Status: contract.StatusOpen}}}}
	merged := func(by Role) Missing {
		return Missing{Ended: &EndedChange{Change: Change{Ref: "9", Head: "h1"}, Merged: true, By: by, Reviews: reviews}}
	}
	follow := func(as []Action) bool { return slices.Contains(kinds(as), FileFollowUp{}.Kind()) }

	s, as := startMissing(merged(RoleLoop))
	if s.State != StateMerged || started(as) || !follow(as) {
		t.Fatalf("merged by the loop: %s, %v, want merged with its follow-up", s.State, kinds(as))
	}
	held := merged(RoleLoop)
	held.Claim.Paused = true
	if s, as = startMissing(held); s.State != StateMerged || !follow(as) {
		t.Fatalf("merged by the loop, paused: %s, %v", s.State, kinds(as))
	}
	s, as = startMissing(merged(RoleOwner))
	if s.State != StateMerged || started(as) || follow(as) || !slices.Contains(kinds(as), EndItem{}.Kind()) {
		t.Fatalf("merged by hand: %s, %v, want ended with no follow-up", s.State, kinds(as))
	}

	closed := Missing{Ended: &EndedChange{Change: Change{Ref: "9", Head: "h1"}}}
	s, as = startMissing(closed, func(e *Started) { e.ClosedChanges = 1 })
	if s.State != StateEscalated || s.Escalation.Reason != ReasonChangeClosed || s.ClosedChanges != 1 || s.Change != nil || started(as) {
		t.Fatalf("closed by hand: %+v, %v, want escalated with one closed change", s, kinds(as))
	}
	closed.Claim.Paused = true
	if s, _ = startMissing(closed); s.State != StatePaused || !s.PendingEscalation {
		t.Fatalf("closed by hand, paused: %+v", s)
	}

	s, as = startMissing(Missing{Assigned: true})
	if s.State != StateReleased || started(as) || !slices.Contains(kinds(as), EndItem{}.Kind()) {
		t.Fatalf("assigned to a human: %s, %v, want released (FR-12 AC4)", s.State, kinds(as))
	}
	if r := as[len(as)-1].(RecordDecision).Record.Rule; !strings.Contains(r, "FR-12 AC4") {
		t.Errorf("rule %q", r)
	}
}
