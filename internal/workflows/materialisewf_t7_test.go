package workflows

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/mock"
	"go.temporal.io/sdk/testsuite"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/internal/adapters/fake"
	"github.com/mayusuk/agent-loop/internal/core"
	"github.com/mayusuk/agent-loop/internal/ports"
)

// FR-17 AC9, FR-9 AC1, work plan #160 D1: a plan a non-owner merged waits in
// materialise_escalated and mint is refused. The owner abandons it: nothing
// is created, the proposal's needs-owner marker is cleared, the abandon is
// recorded, and mint is allowed again.
func TestFR17AC9_AbandonAllowsMintAgainAndCreatesNothing(t *testing.T) {
	w := newMaterialiseWF(t)
	w.handle(contract.StageMint, minter("003-auth", twoTaskPlan("plans/003-auth", "003-auth")))
	w.env.OnSignalExternalWorkflow(mock.Anything, mock.Anything, "", SignalPlanVersion, mock.Anything).Return(nil).Maybe()
	other := ports.Actor{ID: "777", Login: "someone", Kind: ports.ActorHuman}
	if err := w.f.AddAdmin(other); err != nil {
		t.Fatal(err)
	}
	w.mintAt(time.Minute)
	var prop ports.ChangeRef
	w.at(20*time.Minute, func() { prop = w.proposal(); w.merge(other, prop) })
	refused := w.mintAt(30 * time.Minute)
	var reply PlanAbandonReply
	w.at(40*time.Minute, func() {
		err := w.env.UpdateWorkflowByID(PlanWorkflowID("p", "003-auth"), UpdatePlanAbandon, "abandon-1", &testsuite.TestUpdateCallback{
			OnAccept: func() {},
			OnReject: func(err error) { t.Errorf("abandon rejected: %v", err) },
			OnComplete: func(v any, err error) {
				if err != nil {
					t.Errorf("abandon failed: %v", err)
				}
				reply, _ = v.(PlanAbandonReply)
			},
		})
		if err != nil {
			t.Errorf("abandon: %v", err)
		}
	})
	allowed := w.mintAt(time.Hour)
	st := w.runProject()

	refused.want(t, core.ReasonMaterialiseUnfinished)
	if !reply.Abandoned {
		t.Fatalf("abandon reply = %+v", reply)
	}
	allowed.want(t, "")
	if n := len(w.loopItems()); n != 0 {
		t.Fatalf("loop items = %d: abandon creates nothing", n)
	}
	ch, err := w.f.Host().Change(context.Background(), prop)
	if err != nil || slices.Contains(ch.Markers, ports.MarkerNeedsOwner) {
		t.Fatalf("proposal %+v, %v: needs-owner should be cleared", ch, err)
	}
	if got := w.planStates(); !slices.Contains(got, core.StatePlanAbandoned) {
		t.Fatalf("plan states recorded = %v", got)
	}
	for _, p := range st.Plans {
		if p.MintID == "mint-1" {
			t.Fatalf("the abandoned plan is still in the project's planning state: %+v", st.Plans)
		}
	}
}

// FR-17 AC10, work plan #160 D3: after materialise, the tracking item stays
// open while a task item is open, and closes at the next check once both
// are closed.
func TestFR17AC10_TrackingItemClosesAfterTheTaskItems(t *testing.T) {
	w := newMaterialiseWF(t)
	w.handle(contract.StageMint, minter("003-auth", twoTaskPlan("plans/003-auth", "003-auth")))
	w.env.OnSignalExternalWorkflow(mock.Anything, mock.Anything, "", SignalPlanVersion, mock.Anything).Return(nil).Maybe()
	w.cfg.SupervisorInterval = 24 * time.Hour
	w.cfg.Item.SupervisorInterval = 10 * time.Minute
	w.mintAt(time.Minute)
	w.at(20*time.Minute, func() { w.merge(fake.Owner, w.proposal()) })
	var trackingMid ports.CloseReason
	closeTask := func(i int) {
		items := w.loopItems()
		if len(items) != 3 {
			t.Errorf("loop items = %d", len(items))
			return
		}
		if err := w.f.CloseItem(fake.Owner, items[i].Ref, ports.CloseCompleted); err != nil {
			t.Error(err)
		}
	}
	w.at(time.Hour, func() { closeTask(0) })
	w.at(2*time.Hour, func() { trackingMid = w.itemState(w.loopItems()[2].Ref).CloseReason })
	w.at(3*time.Hour, func() { closeTask(1) })
	w.runProject()

	if trackingMid != ports.CloseOpen {
		t.Fatalf("tracking item with one task item open: %q", trackingMid)
	}
	if got := w.itemState(w.loopItems()[2].Ref).CloseReason; got != ports.CloseCompleted {
		t.Fatalf("tracking item after both closed: %q", got)
	}
	for _, it := range w.loopItems()[:2] {
		if w.itemState(it.Ref).CloseReason != ports.CloseCompleted {
			t.Fatalf("task item %s changed: %+v", it.Ref, w.itemState(it.Ref))
		}
	}
}
