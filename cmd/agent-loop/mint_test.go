package main

import (
	"strings"
	"testing"

	"github.com/mayusuk/agent-loop/internal/core"
	"github.com/mayusuk/agent-loop/internal/workflows"
)

// FR-9 AC1, work plan #158 D7: agent-loop mint starts the project's mint,
// or prints the refusal reason and exits 1.
func TestFR9AC1_MintCommandStartsOrSaysWhyNot(t *testing.T) {
	cfg, wf, _ := testServer(t, "p", "q", "r", "s", "t")
	wf.mints = map[string]workflows.MintReply{
		"p": {WorkflowID: "mint/p"},
		"q": {WorkflowID: "mint/q", Refused: core.ReasonOpenProposal},
		"s": {WorkflowID: "mint/s", Refused: core.ReasonDailyLimit},
		"t": {WorkflowID: "mint/t", Refused: workflows.ReasonMintStopping},
	}
	code, out, errs := cli(t, "mint", "--config", cfg, "p")
	if code != 0 || out != "Started mint/p\n" {
		t.Fatalf("mint p: exit %d, stdout %q, stderr %q", code, out, errs)
	}
	for _, c := range []struct {
		project, want string
	}{
		{"q", "agent-loop mint: mint refused (open_proposal): the project has an open plan proposal: merge or close it first\n"},
		// #158 D10: the daily limit is the run limit or the spend limit.
		{"s", "agent-loop mint: mint refused (daily_limit): the project's daily limit (agent runs or spend) is reached: try again after 00:00\n"},
		{"t", "agent-loop mint: mint refused (mint_stopping): the last mint was stopped and its agent may still run: try again in 2 minutes\n"},
		{"r", "agent-loop mint: project r isn't running: start it with agent-loop server start\n"},
		{"nope", "agent-loop mint: project \"nope\" isn't registered in the deployment config\n"},
	} {
		code, out, errs := cli(t, "mint", "--config", cfg, c.project)
		if code != 1 || out != "" || errs != c.want {
			t.Errorf("mint %s: exit %d, stdout %q, stderr %q; want 1 and %q", c.project, code, out, errs, c.want)
		}
	}
	if code, _, _ := cli(t, "mint", "--config", cfg); code != 2 {
		t.Errorf("mint with no project: exit %d, want 2", code)
	}
}

// FR-11 AC1, FR-10 AC1, work plan #158 D8: the board shows a running mint,
// a mint waiting for the owner, and an open plan proposal.
func TestFR11AC1_MintBoardShowsPlanningWaits(t *testing.T) {
	cfg, wf, db := testServer(t, "p", "q")
	servedByMac(t, db, "p", "q")
	wf.projects["p"] = workflows.ProjectView{State: workflows.ProjectState{
		Minting: &workflows.RunningMint{WorkflowID: "mint/p", RunID: "r1"},
		Plans:   []core.PlanState{{State: core.StatePlanProposed, MintID: "mint-1", PlanKey: "003-auth", Proposal: "12"}},
	}}
	wf.projects["q"] = workflows.ProjectView{State: workflows.ProjectState{
		LastMint: &core.PlanState{State: core.StateMintEscalated, MintID: "mint-4", Escalation: &core.PlanEscalation{Reason: core.ReasonNeedsOwner}},
	}}
	code, out, errs := cli(t, "board", "--config", cfg)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errs)
	}
	for _, want := range []string{
		"Project p: minting -> the minter proposes a plan; plan_proposed (003-auth, mint-1, proposal 12) -> merge the proposal to approve it, or close it to reject it",
		"Project q: mint_escalated (needs_owner, mint-4) -> run agent-loop mint again",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("board lacks %q:\n%s", want, out)
		}
	}
}
