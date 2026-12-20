package workflows

import (
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/mock"
	"go.temporal.io/sdk/converter"
	"go.temporal.io/sdk/workflow"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/internal/adapters/fake"
	"github.com/mayusuk/agent-loop/internal/ports"
)

// runProjectInput is runProject, returning the whole input the first run
// carried to the next: its config as well as its state.
func (w *wfHarness) runProjectInput() ProjectInput {
	w.t.Helper()
	w.env.OnSignalExternalWorkflow(mock.Anything, DeploymentID, "", SignalRegister, mock.Anything).Return(nil).Maybe()
	w.deployment()
	w.env.ExecuteWorkflow(ProjectWorkflow, ProjectInput{Config: w.cfg})
	if !w.env.IsWorkflowCompleted() {
		w.t.Fatal("project workflow did not finish")
	}
	var can *workflow.ContinueAsNewError
	if err := w.env.GetWorkflowError(); !errors.As(err, &can) {
		w.t.Fatalf("project workflow ended with %v, want continue-as-new", err)
	}
	var in ProjectInput
	if err := converter.GetDefaultDataConverter().FromPayloads(can.Input, &in); err != nil {
		w.t.Fatal(err)
	}
	return in
}

// roundsAllowed is the rounds-allowed value of each decision recorded for
// the item, as the board shows it: the item's max_rounds before any resume.
func (r *recorder) roundsAllowed(item ports.ItemRef) []int {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []int
	for _, d := range r.decisions {
		if d.Item.Item == string(item) {
			out = append(out, d.Item.RoundsAllowed)
		}
	}
	return out
}

func allEqual(xs []int, v int) bool {
	for _, x := range xs {
		if x != v {
			return false
		}
	}
	return len(xs) > 0
}

// FR-12 AC5 (profile changes), TECHNICAL-SPEC §6.2, #523 D-a, D-b, #524:
// the project starts with config A (wip 1, max_rounds 2) and claims item 1,
// which escalates and keeps its WIP slot. A config signal brings config B
// (wip 2, max_rounds 5). Item 1 keeps A's policy; item 2 is picked under
// B's WIP and runs with B's policy; continue-as-new carries B.
func TestFR12AC5_ConfigSignalAppliesToNewWorkOnly(t *testing.T) {
	w := newWF(t)
	w.cfg.SupervisorInterval = 30 * time.Minute
	w.cfg.Pick.WIP = 1
	w.cfg.Item.Policy.MaxRounds = 2
	item1 := w.item()
	var item2 ports.ItemRef
	w.handle(contract.StageImplement, func(h *harness, in contract.Input, out string) string {
		if in.Item.Ref == string(item1) {
			write(h.t, out, "q.md", "Which API?")
			return resultJSON(in, "needs_owner", map[string]any{"question_file": "q.md"})
		}
		return passing("agent/"+in.Item.Ref)(h, in, out)
	})
	w.handle(contract.StageReview, approving())
	b := w.cfg
	b.Pick.WIP = 2
	b.Item.Policy.MaxRounds = 5
	w.env.RegisterDelayedCallback(func() {
		if it := w.itemState(item1); !hasMarker(it, ports.MarkerNeedsOwner) {
			t.Errorf("item 1 not escalated before the config signal: %v", it.Markers)
		}
		item2 = w.item()
		w.env.SignalWorkflow(SignalConfig, ConfigSignal{Config: b})
	}, 10*time.Minute)
	// Item 2 is picked while item 1 still holds a WIP slot; then the owner
	// closes item 1, so its workflow ends before the run does.
	w.env.RegisterDelayedCallback(func() {
		if it := w.itemState(item2); !hasMarker(it, ports.MarkerInProgress) && it.CloseReason != ports.CloseCompleted {
			t.Errorf("item 2 not picked while item 1 holds a slot: %+v", it)
		}
		if err := w.f.CloseItem(fake.Owner, item1, ports.CloseNotDone); err != nil {
			t.Error(err)
		}
	}, 20*time.Minute)

	in := w.runProjectInput()

	if it := w.itemState(item2); it.CloseReason != ports.CloseCompleted {
		t.Fatalf("item 2 was not picked and merged under config B's WIP: %+v", it)
	}
	if got := w.rec.roundsAllowed(item1); !allEqual(got, 2) {
		t.Errorf("item 1 rounds allowed %v, want config A's 2 throughout", got)
	}
	if got := w.rec.roundsAllowed(item2); !allEqual(got, 5) {
		t.Errorf("item 2 rounds allowed %v, want config B's 5", got)
	}
	if in.Config.Pick.WIP != 2 || in.Config.Item.Policy.MaxRounds != 5 {
		t.Errorf("continue-as-new carried wip %d, max_rounds %d; want config B's 2 and 5", in.Config.Pick.WIP, in.Config.Item.Policy.MaxRounds)
	}
}
