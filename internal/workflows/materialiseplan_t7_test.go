package workflows

import (
	"errors"
	"slices"
	"testing"
	"time"

	"go.temporal.io/sdk/converter"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/workflow"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/internal/core"
)

// abandonAt sends the owner's abandon Update at d and returns its reply.
func (p *planEnv) abandonAt(d time.Duration) *PlanAbandonReply {
	r := &PlanAbandonReply{}
	p.env.RegisterDelayedCallback(func() { p.sendAbandon(d.String(), r) }, d)
	return r
}

// sendAbandon sends the abandon Update named name; r gets its reply.
func (p *planEnv) sendAbandon(name string, r *PlanAbandonReply) { p.sendAbandonProbe(name, r, nil) }

// abandonProbe says how far an abandon Update got.
type abandonProbe struct{ accepted, completed bool }

func (p *planEnv) sendAbandonProbe(name string, r *PlanAbandonReply, probe *abandonProbe) {
	p.env.UpdateWorkflow(UpdatePlanAbandon, "abandon-"+name, &testsuite.TestUpdateCallback{
		OnAccept: func() {
			if probe != nil {
				probe.accepted = true
			}
		},
		OnReject: func(err error) { p.t.Errorf("abandon rejected: %v", err) },
		OnComplete: func(v any, err error) {
			if probe != nil {
				probe.completed = true
			}
			if err != nil {
				p.t.Errorf("abandon failed: %v", err)
			}
			if a, ok := v.(PlanAbandonReply); ok {
				*r = a
			}
		},
	})
}

// FR-17 AC9, work plan #160 D1: a plan in materialise_escalated that the
// owner abandons ends at once: no more materialise runs, the project is
// told (so mint is allowed again) and the decision is recorded.
func TestFR17AC9_AbandonEndsAPlanInMaterialiseEscalated(t *testing.T) {
	p := newPlanEnv(t)
	p.versions = []PlanVersionReport{{}}
	p.reports = []MaterialiseReport{failedRun}
	reply := p.abandonAt(time.Hour)
	p.run(p.start(core.RoleOwner), 24*time.Hour)

	if err := p.env.GetWorkflowError(); err != nil {
		t.Fatal(err)
	}
	if !reply.Abandoned || reply.State != core.StatePlanAbandoned {
		t.Fatalf("reply = %+v", *reply)
	}
	if got := p.attempts(); !slices.Equal(got, []int{1, 2}) {
		t.Fatalf("materialise attempts = %v: abandon must create nothing more", got)
	}
	if last := p.states[len(p.states)-1]; last != core.StatePlanAbandoned {
		t.Fatalf("plan states sent = %v", p.states)
	}
	if last := p.decided[len(p.decided)-1]; last != "plan_abandoned" {
		t.Fatalf("decisions recorded = %v", p.decided)
	}
	if len(p.closes) != 0 {
		t.Fatalf("closed %v: abandon leaves created items alone", p.closes)
	}
}

// FR-17 AC9, work plan #160 D1: abandon is refused with the plan's state
// once it is materialised.
func TestFR17AC9_AbandonRefusedOnceMaterialised(t *testing.T) {
	p := newPlanEnv(t)
	p.versions = []PlanVersionReport{{Found: true, Commit: "c1"}}
	p.reports = []MaterialiseReport{doneRun}
	reply := p.abandonAt(time.Hour)
	p.run(p.start(core.RoleOwner), 2*time.Hour)

	if reply.Abandoned || reply.State != core.StateMaterialised {
		t.Fatalf("reply = %+v, want refused in materialised", *reply)
	}
	if last := p.states[len(p.states)-1]; last != core.StateMaterialised {
		t.Fatalf("plan states sent = %v", p.states)
	}
}

// FR-17 AC10, work plan #160 D3: a materialised plan keeps its workflow
// until every task item is closed, then closes the tracking item and
// ends. Before that it closes nothing.
func TestFR17AC10_TrackingItemClosesWhenEveryTaskItemIsClosed(t *testing.T) {
	p := newPlanEnv(t)
	p.versions = []PlanVersionReport{{Found: true, Commit: "c1"}}
	p.reports = []MaterialiseReport{doneRun}
	p.closedAt = 35 * time.Minute
	p.run(p.start(core.RoleOwner), 24*time.Hour)

	if err := p.env.GetWorkflowError(); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(p.closes, []string{"12"}) {
		t.Fatalf("closed %v, want the tracking item 12", p.closes)
	}
	if p.checks < 4 {
		t.Fatalf("checks = %d: the tracking item must not close before the items do", p.checks)
	}
	if !slices.Equal(p.items[0], []string{"10", "11"}) {
		t.Fatalf("checked items %v", p.items[0])
	}
	if last := p.decided[len(p.decided)-1]; last != "plan_tasks_closed" {
		t.Fatalf("decisions recorded = %v", p.decided)
	}
}

// FR-17 AC10: while a task item is open the tracking item stays open, and
// the workflow keeps waiting (it ends only when cancelled here).
func TestFR17AC10_OpenTaskItemKeepsTheTrackingItemOpen(t *testing.T) {
	p := newPlanEnv(t)
	p.versions = []PlanVersionReport{{Found: true, Commit: "c1"}}
	p.reports = []MaterialiseReport{doneRun}
	p.run(p.start(core.RoleOwner), 3*time.Hour)

	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.closes) != 0 || p.checks == 0 {
		t.Fatalf("closes = %v, checks = %d", p.closes, p.checks)
	}
}

// FR-17 AC10, work plan #160 D3: a plan that waits for its task items for
// weeks continues as new and goes on checking.
func TestFR17AC10_WatchingPlanContinuesAsNew(t *testing.T) {
	p := newPlanEnv(t)
	p.versions = []PlanVersionReport{{Found: true, Commit: "c1"}}
	p.reports = []MaterialiseReport{doneRun}
	in := p.start(core.RoleOwner)
	in.Settings.EventLimit = 6
	p.run(in, 24*time.Hour)

	var can *workflow.ContinueAsNewError
	if err := p.env.GetWorkflowError(); !errors.As(err, &can) {
		t.Fatalf("workflow error = %v, want continue-as-new", err)
	}
	var next MaterialiseInput
	if err := converter.GetDefaultDataConverter().FromPayloads(can.Input, &next); err != nil {
		t.Fatal(err)
	}
	if next.Plan.State != core.StateMaterialised || next.Plan.Tracking != "12" {
		t.Fatalf("carried input = %+v", next)
	}
}

// FR-17 AC9, work plan #160 D1, review R3: an abandon while the plan
// materialises (it waits for admission) is refused with that state, no
// abandon is recorded, and materialise still runs.
func TestFR17AC9_AbandonRefusedWhileMaterialising(t *testing.T) {
	p := newPlanEnv(t)
	p.versions = []PlanVersionReport{{Found: true, Commit: "c1"}}
	p.reports = []MaterialiseReport{doneRun}
	p.admitDelay = 2 * time.Hour
	reply := p.abandonAt(time.Hour)
	p.run(p.start(core.RoleOwner), 4*time.Hour)

	if reply.Abandoned || reply.State != core.StateMaterialising {
		t.Fatalf("reply = %+v, want refused in materialising", *reply)
	}
	if got := p.attempts(); !slices.Equal(got, []int{1}) {
		t.Fatalf("materialise attempts = %v: the refused abandon must not stop the run", got)
	}
	if slices.Contains(p.decided, "plan_abandoned") || len(p.comments) != 0 {
		t.Fatalf("decisions %v, comments %v: a refused abandon records nothing", p.decided, p.comments)
	}
}

// FR-17 AC9, work plan #160 D1, review R3: an abandon accepted in
// materialise_escalated that an owner's fix restarts before the loop serves
// it is answered with the new state, and the fix runs.
func TestFR17AC9_AbandonOvertakenByAnOwnerFixIsRefused(t *testing.T) {
	p := newPlanEnv(t)
	p.versions = []PlanVersionReport{{}}
	p.reports = []MaterialiseReport{failedRun, failedRun, doneRun}
	p.version(time.Hour, at("c2", "60", core.RoleOwner))
	reply := p.abandonAt(time.Hour)
	p.run(p.start(core.RoleOwner), 4*time.Hour)

	if reply.Abandoned {
		t.Fatalf("reply = %+v: the fix came first", *reply)
	}
	if reply.State != core.StateMaterialising && reply.State != core.StateMaterialised {
		t.Fatalf("reply = %+v, want the state the fix moved the plan to", *reply)
	}
	if got := p.attempts(); !slices.Equal(got, []int{1, 2, 1}) {
		t.Fatalf("materialise attempts = %v, want the fix to run", got)
	}
	if slices.Contains(p.decided, "plan_abandoned") {
		t.Fatalf("decisions = %v", p.decided)
	}
}

// FR-17 AC9, work plan #160 D8, review R1: an abandon that the workflow
// accepts while it drains plan versions before continue-as-new is answered
// (it used to wait for the main loop while the loop waited for it, until
// the workflow was cancelled). The Update is sent as each notification of
// the drain's escalate-again decisions completes.
func TestFR17AC9_AbandonDuringContinueAsNewDrainIsDecided(t *testing.T) {
	decided := 0
	for _, limit := range []int{3, 4, 5, 6} {
		for n := 2; n <= 8; n++ {
			p := newPlanEnv(t)
			p.versions = []PlanVersionReport{{}}
			p.reports = []MaterialiseReport{failedRun}
			in := p.start(core.RoleOwner)
			in.Settings.EventLimit = limit
			p.version(time.Hour, at("c2", "60", core.RoleOther))
			p.version(time.Hour, at("c3", "61", core.RoleOther))
			reply, probe := &PlanAbandonReply{}, &abandonProbe{}
			sent := false
			p.onNotify = func(got int) {
				if got == n && !sent {
					sent = true
					p.sendAbandonProbe("drain", reply, probe)
				}
			}
			p.run(in, 24*time.Hour)

			if probe.accepted && !probe.completed {
				t.Errorf("limit %d, notification %d: the abandon was accepted and never answered (deadlock)", limit, n)
			}
			if reply.Abandoned {
				decided++
				if err := p.env.GetWorkflowError(); err != nil {
					t.Errorf("limit %d, notification %d: workflow error %v after an abandon", limit, n, err)
				}
			}
		}
	}
	if decided == 0 {
		t.Fatal("no abandon was decided: the test never reached the drain")
	}
}

// FR-17 AC9, work plan #160 D2, D6: an abandon is recorded visibly: the
// comment request names the plan's proposal and workflow, which the activity
// finds the tracking item by (D6).
func TestFR17AC9_AbandonCommentsOnProposalAndTrackingItem(t *testing.T) {
	p := newPlanEnv(t)
	p.versions = []PlanVersionReport{{}}
	escalated := MaterialiseReport{Outcome: contract.OutcomeFailed, Reason: "the run failed", Items: []string{"10", "11"}}
	p.reports = []MaterialiseReport{escalated}
	reply := p.abandonAt(time.Hour)
	p.run(p.start(core.RoleOwner), 24*time.Hour)

	if !reply.Abandoned {
		t.Fatalf("reply = %+v", *reply)
	}
	if len(p.comments) != 1 {
		t.Fatalf("comment requests = %+v, want one", p.comments)
	}
	c := p.comments[0]
	if c.Action.Proposal != "57" || c.WorkflowID != PlanWorkflowID("p", "003-auth") || c.Action.Event != core.PlanRecordAbandoned || c.Plan.PlanKey != "003-auth" {
		t.Fatalf("comment request = %+v", c)
	}
	if len(p.closes) != 0 {
		t.Fatalf("closed %v: the tracking item stays open", p.closes)
	}
}
