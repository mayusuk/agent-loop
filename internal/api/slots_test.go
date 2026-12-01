package api

import (
	"context"
	"testing"

	apiv1 "github.com/mayusuk/agent-loop/internal/api/v1"
	"github.com/mayusuk/agent-loop/internal/core"
	"github.com/mayusuk/agent-loop/internal/workflows"
)

// NFR-6 AC1, FR-16 AC2, work plan #161 D7: the board shows "waiting for an
// agent-run slot" for a stage that waits for one, keeping the item's
// state, and for a running mint whose run waits; other items show no wait.
func TestNFR6AC1_BoardShowsAgentRunSlotWait(t *testing.T) {
	s, _ := hostsService(t)
	st := workflows.ProjectState{
		Minting: &workflows.RunningMint{WorkflowID: "mint/p", RunID: "r"},
		Slots: workflows.SlotState{Waiting: []workflows.SlotWaiter{
			{AdmitRequest: workflows.AdmitRequest{WorkflowID: "item/p/42", Item: "42", RunID: "x", Agent: true, Slots: true}},
			{AdmitRequest: workflows.AdmitRequest{WorkflowID: "mint/p", Item: "mint-1", RunID: "m", Agent: true, Mint: true, Slots: true}},
		}},
	}
	s.Workflows = &viewWorkflows{view: workflows.ProjectView{State: st}}
	if r := boardRow(t, s, "42"); r.GetWaitReason() != "waiting for an agent-run slot" || r.GetState() != string(core.StateInReview) {
		t.Errorf("item 42: wait %q, state %q", r.GetWaitReason(), r.GetState())
	}
	if r := boardRow(t, s, "7"); r.GetWaitReason() != "" {
		t.Errorf("item 7 waits for nothing: wait %q", r.GetWaitReason())
	}
	b, err := s.Board(context.Background(), &apiv1.BoardRequest{})
	if err != nil {
		t.Fatal(err)
	}
	plans := b.GetProjects()[0].GetPlans()
	if len(plans) != 1 || plans[0].GetState() != string(core.StateMinting) || plans[0].GetReason() != "waiting for an agent-run slot" {
		t.Fatalf("plans %v", plans)
	}
}
