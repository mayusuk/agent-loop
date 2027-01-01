package projection

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"reflect"
	"strconv"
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
		PlanRow{State: core.StatePlanProposed, PlanKey: "003-auth", Proposal: "12", Labelled: []string{"21"}, Seen: `{"Change":"12"}`})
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
		{Project: "p", MintID: "mint-3", PlanKey: "003-auth", State: core.StatePlanProposed, Proposal: "12", Labelled: []string{"21"}, Seen: `{"Change":"12"}`, UpdatedAt: t0.Add(time.Minute), Seq: 2},
		{Project: "p", MintID: "mint-4", State: core.StateMintEscalated, Reason: "needs_owner", UpdatedAt: t0, Seq: 1},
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

// work plan #158 D6: Plans orders rows by mint number, so mint-2 comes
// before mint-10.
func TestFR11AC1_PlansOrderByMintNumber(t *testing.T) {
	db := openTest(t)
	ctx := context.Background()
	for _, n := range []int{10, 2, 1} {
		id := "mint-" + strconv.Itoa(n)
		if err := db.RecordPlanDecision(ctx, planDecision(1, t0, id, n, core.StateMinting, PlanRow{State: core.StateMinting})); err != nil {
			t.Fatal(err)
		}
	}
	got, err := db.Plans(ctx, "p")
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, r := range got {
		ids = append(ids, r.MintID)
	}
	if !reflect.DeepEqual(ids, []string{"mint-1", "mint-2", "mint-10"}) {
		t.Fatalf("plans order = %v, want mint-1, mint-2, mint-10", ids)
	}
}

// FR-17 AC9, AC10, FR-11 AC2, work plan #160 D4: the plans row follows a
// plan through its escalation to an abandon (the reason is cleared), and a
// materialised plan through the close of its tracking item; each decision
// is in the plan's log.
func TestFR17AC9_PlansRowFollowsAnAbandonAndADone(t *testing.T) {
	db := openTest(t)
	ctx := context.Background()
	rec := func(seq int, mint string, n int, ev string, from, to core.State, row PlanRow) PlanDecision {
		d := planDecision(seq, t0.Add(time.Duration(seq)*time.Minute), mint, n, to, row)
		d.Record.Event, d.Record.From, d.Record.Result, d.Record.Actions = ev, from, nil, []string{"record_decision"}
		return d
	}
	for _, d := range []PlanDecision{
		rec(1, "mint-1", 1, "plan_fix_merged", core.StateMaterialising, core.StateMaterialiseEscalated,
			PlanRow{State: core.StateMaterialiseEscalated, PlanKey: "003-auth", Proposal: "12", Reason: "invalid_task_list"}),
		rec(2, "mint-1", 1, "plan_abandoned", core.StateMaterialiseEscalated, core.StatePlanAbandoned,
			PlanRow{State: core.StatePlanAbandoned, PlanKey: "003-auth", Proposal: "12"}),
		rec(1, "mint-2", 2, "materialise_result", core.StateMaterialising, core.StateMaterialised,
			PlanRow{State: core.StateMaterialised, PlanKey: "004-pay", Proposal: "14", Items: []string{"21", "22"}}),
		rec(2, "mint-2", 2, "plan_tasks_closed", core.StateMaterialised, core.StateMaterialised,
			PlanRow{State: core.StateMaterialised, PlanKey: "004-pay", Proposal: "14", Items: []string{"21", "22"}}),
	} {
		if err := db.RecordPlanDecision(ctx, d); err != nil {
			t.Fatal(err)
		}
	}
	got, err := db.Plans(ctx, "p")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].State != core.StatePlanAbandoned || got[0].Reason != "" || got[1].State != core.StateMaterialised || len(got[1].Items) != 2 {
		t.Fatalf("plans = %+v", got)
	}
	log, err := db.Decisions(ctx, "p", "mint-1")
	if err != nil || len(log) != 2 || log[1].Record.Event != "plan_abandoned" || log[1].Record.To != core.StatePlanAbandoned {
		t.Fatalf("log = %+v, %v", log, err)
	}
	log, err = db.Decisions(ctx, "p", "mint-2")
	if err != nil || len(log) != 2 || log[1].Record.Event != "plan_tasks_closed" {
		t.Fatalf("log = %+v, %v", log, err)
	}
}

// FR-17 AC8 (#705, work plan D10): a 0.6.0 projection's plans table has no
// labelled and seen columns. Opening it adds them, and keeps the row and the
// schema version. A second open adds nothing, and a 0.6.0 worker can still
// write its row.
func TestFR17AC8_OpenAddsWhatAPlansWorkflowKnewToA060Table(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "projection.db")
	old, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	insert := `INSERT INTO plans (project, mint_id, plan_key, state, proposal, items, reason, seq, updated_at) VALUES ('p', '%s', '003-auth', 'materialised', '12', '["21"]', '', 4, %d)`
	for _, s := range []string{
		`CREATE TABLE schema_version (version BIGINT NOT NULL)`,
		`INSERT INTO schema_version (version) VALUES (1)`,
		`CREATE TABLE plans (project TEXT NOT NULL, mint_id TEXT NOT NULL, plan_key TEXT NOT NULL, state TEXT NOT NULL,
			proposal TEXT NOT NULL, items TEXT NOT NULL, reason TEXT NOT NULL, seq BIGINT NOT NULL, updated_at BIGINT NOT NULL,
			PRIMARY KEY (project, mint_id))`,
		fmt.Sprintf(insert, "mint-1", t0.UnixNano()),
	} {
		if _, err := old.Exec(s); err != nil {
			t.Fatal(err)
		}
	}
	old.Close()
	for range 2 {
		p, err := Open(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := p.db.Exec(`DELETE FROM plans WHERE mint_id = 'mint-2'`); err != nil {
			t.Fatal(err)
		}
		if _, err := p.db.Exec(fmt.Sprintf(insert, "mint-2", t0.UnixNano())); err != nil {
			t.Fatalf("a 0.6.0 worker's write: %v", err)
		}
		got, err := p.Plans(ctx, "p")
		if err != nil || len(got) != 2 {
			t.Fatalf("plans %+v, %v", got, err)
		}
		for _, r := range got {
			if r.State != core.StateMaterialised || !reflect.DeepEqual(r.Items, []string{"21"}) || r.Labelled != nil || r.Seen != "" {
				t.Errorf("row %+v, want it kept, with nothing in the new columns", r)
			}
		}
		var v int
		if err := p.db.QueryRow(`SELECT version FROM schema_version`).Scan(&v); err != nil || v != SchemaVersion {
			t.Fatalf("schema version %d (%v), want %d", v, err, SchemaVersion)
		}
		p.Close()
	}
}
