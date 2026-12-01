package main

import (
	"strings"
	"testing"

	"github.com/mayusuk/agent-loop/internal/core"
	"github.com/mayusuk/agent-loop/internal/workflows"
)

// FR-17 AC9, work plan #160 D1, D5: `plan abandon` abandons a plan in
// materialise_escalated, and in any other state, or with no running plan
// workflow, prints why and exits 1.
func TestFR17AC9_PlanAbandonCommand(t *testing.T) {
	cfg, wf, _ := testServer(t, "p")
	wf.abandons = map[string]workflows.PlanAbandonReply{
		"p/003-auth": {Abandoned: true, State: core.StatePlanAbandoned},
		"p/004-pay":  {State: core.StateMaterialising},
	}
	code, out, errs := cli(t, "plan", "abandon", "--config", cfg, "003-auth")
	if code != 0 || out != "Abandoned plan/p/003-auth\n" || errs != "" {
		t.Fatalf("abandon: exit %d, stdout %q, stderr %q", code, out, errs)
	}
	if len(wf.abandoned) != 1 || wf.abandoned[0] != "p/003-auth" {
		t.Fatalf("abandons sent = %v", wf.abandoned)
	}
	for _, c := range []struct {
		plan, want string
	}{
		{"004-pay", "agent-loop plan abandon: plan 004-pay is in materialising: only a plan in materialise_escalated can be abandoned\n"},
		{"005-gone", "agent-loop plan abandon: plan 005-gone of project p isn't waiting for the owner: only a plan in materialise_escalated can be abandoned\n"},
	} {
		code, out, errs := cli(t, "plan", "abandon", "--config", cfg, c.plan)
		if code != 1 || out != "" || errs != c.want {
			t.Errorf("abandon %s: exit %d, stdout %q, stderr %q; want 1 and %q", c.plan, code, out, errs, c.want)
		}
	}
	if code, _, errs := cli(t, "plan", "abandon", "--config", cfg, "--project", "nope", "003-auth"); code != 1 ||
		errs != "agent-loop plan abandon: project \"nope\" isn't registered in the deployment config\n" {
		t.Errorf("unknown project: exit %d, stderr %q", code, errs)
	}
	if code, _, _ := cli(t, "plan", "abandon", "--config", cfg); code != 2 {
		t.Errorf("abandon with no plan: exit %d, want 2", code)
	}
}

// FR-17 AC9: with several projects registered the plan's project must be
// named.
func TestFR17AC9_PlanAbandonNamesTheProjectWhenThereAreSeveral(t *testing.T) {
	cfg, wf, _ := testServer(t, "p", "q")
	wf.abandons = map[string]workflows.PlanAbandonReply{"q/003-auth": {Abandoned: true}}
	code, _, errs := cli(t, "plan", "abandon", "--config", cfg, "003-auth")
	if code != 1 || !strings.Contains(errs, "name the plan's project with --project: registered projects are p, q") {
		t.Fatalf("exit %d, stderr %q", code, errs)
	}
	if code, out, _ := cli(t, "plan", "abandon", "--config", cfg, "--project", "q", "003-auth"); code != 0 || out != "Abandoned plan/q/003-auth\n" {
		t.Fatalf("with --project: exit %d, stdout %q", code, out)
	}
}

// FR-11 AC1, work plan #160 D4: the board shows a materialising plan and a
// materialise escalation with the owner's next action.
func TestFR11AC1_BoardShowsMaterialiseWaitsWithTheNextAction(t *testing.T) {
	cfg, wf, _ := testServer(t, "p")
	wf.projects["p"] = workflows.ProjectView{State: workflows.ProjectState{Plans: []core.PlanState{
		{State: core.StateMaterialising, MintID: "mint-1", PlanKey: "003-auth", Proposal: "12"},
		{State: core.StateMaterialiseEscalated, MintID: "mint-2", PlanKey: "004-pay", Proposal: "14", Escalation: &core.PlanEscalation{Reason: core.ReasonInvalidTaskList}},
	}}}
	code, out, errs := cli(t, "board", "--config", cfg)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errs)
	}
	for _, want := range []string{
		"materialising (003-auth, mint-1, proposal 12) -> materialise creates the task items",
		"materialise_escalated (invalid_task_list, 004-pay, mint-2, proposal 14) -> merge a fix to the plan, or run agent-loop plan abandon 004-pay",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("board lacks %q:\n%s", want, out)
		}
	}
}
