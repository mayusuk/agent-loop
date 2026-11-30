package projection

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/internal/core"
)

func planDecision(seq int, at time.Time, mintID string, n int, to core.State, row PlanRow) PlanDecision {
	row.Project, row.MintID = "p", mintID
	return PlanDecision{
		WorkflowID: "mint/p", MintNumber: n,
		Record: core.DecisionRecord{Seq: seq, At: at, Event: "stage_result", From: core.StateMinting, To: to, Rule: "r",
			Result:  &core.ResultRef{Stage: contract.StageMint, RunID: "mint/p#" + mintID + ":mint:1:1", Outcome: contract.OutcomeDone},
			Plan:    &core.PlanBasis{Attempt: 1},
			Actions: []string{"wait", "record_decision"}},
		Plan: row,
	}
}

// TECHNICAL-SPEC §10, work plan #158 D6: a planning decision writes the
// decision, readable in the mint's log, and the mint's plans row; a retry
// changes nothing and a late decision never moves the row back.
func TestFR9AC3_PlansTableRecordsTheMint(t *testing.T) {
	db := openTest(t)
	ctx := context.Background()
	first := planDecision(1, t0, "mint-3", 3, core.StateMinting, PlanRow{State: core.StateMinting})
	second := planDecision(2, t0.Add(time.Minute), "mint-3", 3, core.StatePlanProposed,
		PlanRow{State: core.StatePlanProposed, PlanKey: "003-auth", Proposal: "12"})
	for _, d := range []PlanDecision{first, second, second, first} {
		if err := db.RecordPlanDecision(ctx, d); err != nil {
			t.Fatal(err)
		}
	}
	other := planDecision(1, t0, "mint-4", 4, core.StateMintEscalated, PlanRow{State: core.StateMintEscalated, Reason: "needs_owner"})
	if err := db.RecordPlanDecision(ctx, other); err != nil {
		t.Fatal(err)
	}
	got, err := db.Plans(ctx, "p")
	if err != nil {
		t.Fatal(err)
	}
	want := []PlanRow{
		{Project: "p", MintID: "mint-3", PlanKey: "003-auth", State: core.StatePlanProposed, Proposal: "12", UpdatedAt: t0.Add(time.Minute)},
		{Project: "p", MintID: "mint-4", State: core.StateMintEscalated, Reason: "needs_owner", UpdatedAt: t0},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("plans = %+v\nwant %+v", got, want)
	}
	log, err := db.Decisions(ctx, "p", "mint-3")
	if err != nil {
		t.Fatal(err)
	}
	if len(log) != 2 || log[1].Record.To != core.StatePlanProposed || log[1].Claim != 3 ||
		log[1].Record.Plan == nil || log[1].Record.Plan.Attempt != 1 || log[1].Record.Result == nil {
		t.Fatalf("mint log = %+v", log)
	}
	// A mint's decisions never reach the items table, so the board is
	// unchanged.
	if rows, err := db.Board(ctx, "p", t0); err != nil || len(rows) != 0 {
		t.Fatalf("board = %+v, %v; want no items", rows, err)
	}
}

func TestRecordPlanDecisionRefusesAnIncompleteDecision(t *testing.T) {
	db := openTest(t)
	bad := []PlanDecision{
		planDecision(1, t0, "mint-1", 0, core.StateMinting, PlanRow{}),
		planDecision(0, t0, "mint-1", 1, core.StateMinting, PlanRow{}),
		planDecision(1, time.Time{}, "mint-1", 1, core.StateMinting, PlanRow{}),
		planDecision(1, t0, "", 1, core.StateMinting, PlanRow{}),
	}
	bad = append(bad, planDecision(1, t0, "mint-1", 1, core.StateMinting, PlanRow{}))
	bad[4].WorkflowID = ""
	for i, d := range bad {
		if err := db.RecordPlanDecision(context.Background(), d); err == nil {
			t.Errorf("%d: no error for %+v", i, d)
		}
	}
}
