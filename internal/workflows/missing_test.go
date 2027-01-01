package workflows

import (
	"context"
	"slices"
	"testing"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/internal/core"
	"github.com/mayusuk/agent-loop/internal/ports"
)

// claimed claims item as the supervisor does and starts no workflow: the
// state `agent-loop project remove` leaves behind (#705).
func (w *wfHarness) claimed(item ports.ItemRef) ClaimPlanReport {
	w.t.Helper()
	ctx := context.Background()
	plan, err := w.a.PlanClaim(ctx, string(item))
	if err != nil {
		w.t.Fatal(err)
	}
	if ok, err := w.a.Claim(ctx, plan); err != nil || !ok {
		w.t.Fatalf("claim %s: %v %v", item, ok, err)
	}
	return plan
}

// PRODUCT-SPEC FR-12 AC1, AC2, TECHNICAL-SPEC §6.2 step 3 and §11 "Project
// remove" (#705): a project that starts with no state takes up an item the
// loop claimed earlier and whose workflow is gone, and works it to its merge.
func TestFR12AC1_AFreshProjectStartsAClaimedItemsMissingRun(t *testing.T) {
	w := newWF(t)
	item := w.item()
	w.claimed(item)
	w.handle(contract.StageImplement, passing("agent/"+string(item)))
	w.handle(contract.StageReview, approving())

	st := w.runProject()

	started, _ := w.rec.stages()
	if !slices.Equal(started, []contract.Stage{contract.StageImplement, contract.StageReview}) {
		t.Fatalf("stages started %v", started)
	}
	if !slices.Contains(w.rec.states(), core.StateMerged) {
		t.Fatalf("states %v, want merged", w.rec.states())
	}
	if it := w.itemState(item); it.CloseReason != ports.CloseCompleted || hasMarker(it, ports.MarkerInProgress) {
		t.Fatalf("item after merge: %+v", it)
	}
	if len(st.Items) != 0 {
		t.Fatalf("WIP still holds %v", st.Items)
	}
}
