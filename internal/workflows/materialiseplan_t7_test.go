package workflows

import (
	"errors"
	"slices"
	"testing"
	"time"

	"go.temporal.io/sdk/converter"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/workflow"

	"github.com/mayusuk/agent-loop/internal/core"
)

// abandonAt sends the owner's abandon Update at d and returns its reply.
func (p *planEnv) abandonAt(d time.Duration) *PlanAbandonReply {
	r := &PlanAbandonReply{}
	p.env.RegisterDelayedCallback(func() {
		p.env.UpdateWorkflow(UpdatePlanAbandon, "abandon-"+d.String(), &testsuite.TestUpdateCallback{
			OnAccept: func() {},
			OnReject: func(err error) { p.t.Errorf("abandon rejected: %v", err) },
			OnComplete: func(v any, err error) {
				if err != nil {
					p.t.Errorf("abandon failed: %v", err)
				}
				if a, ok := v.(PlanAbandonReply); ok {
					*r = a
				}
			},
		})
	}, d)
	return r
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
// while it materialises, and again once it is materialised.
func TestFR17AC9_AbandonRefusedOutsideMaterialiseEscalated(t *testing.T) {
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
