package api

import (
	"context"
	"errors"
	"testing"
	"time"

	"google.golang.org/grpc/codes"

	"github.com/mayusuk/agent-loop/contract"
	apiv1 "github.com/mayusuk/agent-loop/internal/api/v1"
	"github.com/mayusuk/agent-loop/internal/core"
	"github.com/mayusuk/agent-loop/internal/projection"
	"github.com/mayusuk/agent-loop/internal/workflows"
)

// buildWaitService is hostsService (items 42 and 7 in in_review, review
// needs agent,x) on server build 0.5.0, whose Temporal reports item 42
// pinned to 0.4.0 and item 7 pinned to 0.5.0.
func buildWaitService(t *testing.T) (*Service, *projection.DB, *stubWorkflows) {
	t.Helper()
	s, db := hostsService(t)
	wf := &stubWorkflows{pinned: []PinnedWorkflow{
		{WorkflowID: "item/p/42", Type: "ItemWorkflow", BuildID: "0.4.0"},
		{WorkflowID: "item/p/7", Type: "ItemWorkflow", BuildID: "0.5.0"},
	}}
	s.Workflows, s.BuildID = wf, "0.5.0"
	return s, db, wf
}

// refuse records that the workflow's run run-<id> couldn't move from 0.4.0 to
// 0.5.0.
func refuse(t *testing.T, db *projection.DB, ids ...string) {
	t.Helper()
	for _, id := range ids {
		if _, err := db.RecordMove(context.Background(), projection.Move{WorkflowID: id, RunID: "run-" + id, From: "0.4.0", To: "0.5.0",
			At: hostsNow, Outcome: projection.MoveReplayFailed, Event: "e"}); err != nil {
			t.Fatal(err)
		}
	}
}

// TestFR11AC4_BoardShowsBuildWait: item 42, pinned to 0.4.0, waits for build
// 0.4.0, with its next action unchanged while the server hasn't found that it
// can't move it. Item 7, pinned to the server's build, shows no such wait
// (TECHNICAL-SPEC §6.4 "Build wait").
func TestFR11AC4_BoardShowsBuildWait(t *testing.T) {
	s, db, _ := buildWaitService(t)
	upsertHost(t, db, projection.Host{Name: "mac", Capabilities: []string{"agent", "x"}, BuildID: "0.5.0", LastSeen: hostsNow})
	r := boardRow(t, s, "42")
	if r.GetWaitReason() != "build 0.4.0" || r.GetNextAction() != "run_stage" {
		t.Fatalf("item 42: wait %q next %q, want build 0.4.0 and run_stage", r.GetWaitReason(), r.GetNextAction())
	}
	if r := boardRow(t, s, "7"); r.GetWaitReason() != "" {
		t.Fatalf("item 7 is pinned to the server's build: wait %q, want none", r.GetWaitReason())
	}
}

// TestFR12AC5_AnOldWorkerDoesntHideTheBuildWait (#704): no worker runs
// workflows, so neither a healthy worker of build 0.4.0 nor one that records
// no build gets item 42 going, and the board keeps showing that it waits.
// Once the move was refused, the next action is the command that helps.
func TestFR12AC5_AnOldWorkerDoesntHideTheBuildWait(t *testing.T) {
	for _, build := range []string{"0.4.0", ""} {
		s, db, wf := buildWaitService(t)
		wf.pinned[0].RunID = "run-item/p/42"
		upsertHost(t, db, projection.Host{Name: "old", Capabilities: []string{"agent", "x"}, BuildID: build, LastSeen: hostsNow})
		if r := boardRow(t, s, "42"); r.GetWaitReason() != "build 0.4.0" {
			t.Errorf("a worker of build %q runs: wait %q, want build 0.4.0", build, r.GetWaitReason())
		}
		refuse(t, db, "item/p/42")
		if r := boardRow(t, s, "42"); r.GetWaitReason() != "build 0.4.0" || r.GetNextAction() != "run agent-loop restart item/p/42" {
			t.Errorf("refused: wait %q, next %q", r.GetWaitReason(), r.GetNextAction())
		}
	}
}

// TestFR12AC5_TheBuildWaitNamesThePinnedBuild (#704): an item that was refused
// from two builds waits with the one it is on, and every other command names
// that one too.
func TestFR12AC5_TheBuildWaitNamesThePinnedBuild(t *testing.T) {
	s, db, wf := buildWaitService(t)
	wf.pinned[0].RunID, wf.pinned[0].BuildID = "run-item/p/42", "0.4.5"
	wf.runs = map[string]Run{"item/p/42": {RunID: "run-item/p/42", Running: true, BuildID: "0.4.5"}}
	refuse(t, db, "item/p/42") // from 0.4.0
	if r := boardRow(t, s, "42"); r.GetWaitReason() != "build 0.4.5" {
		t.Errorf("one refusal, from another build: wait %q, want build 0.4.5", r.GetWaitReason())
	}
	if _, err := db.RecordMove(context.Background(), projection.Move{WorkflowID: "item/p/42", RunID: "run-item/p/42", From: "0.4.5", To: "0.5.0",
		At: hostsNow.Add(time.Hour), Outcome: projection.MoveReplayFailed, Event: "e"}); err != nil {
		t.Fatal(err)
	}
	if r := boardRow(t, s, "42"); r.GetWaitReason() != "build 0.4.5" {
		t.Errorf("wait %q, want build 0.4.5", r.GetWaitReason())
	}
	_, err := item(s, apiv1.ItemCommandKind_ITEM_COMMAND_KIND_PAUSE, "42")
	wantErr(t, err, codes.FailedPrecondition, "stuck on build 0.4.5")
}

// TestFR12AC5_BoardShowsAnItemThatCouldntMoveBack (#704): an item whose move
// back to its build failed is pinned to the server's build, which can't
// replay it, so it waits as the others do.
func TestFR12AC5_BoardShowsAnItemThatCouldntMoveBack(t *testing.T) {
	s, db, wf := buildWaitService(t)
	wf.pinned[1].RunID = "run-item/p/7"
	refuse(t, db, "item/p/7")
	if r := boardRow(t, s, "7"); r.GetWaitReason() != "build 0.4.0" || r.GetNextAction() != "run agent-loop restart item/p/7" {
		t.Fatalf("wait %q, next %q", r.GetWaitReason(), r.GetNextAction())
	}
}

// TestFR11AC4_BuildWaitReplacesTheCapableHostWait: a stage that waits for
// a capable host on an item pinned to another build shows
// the build wait instead, and the other item keeps its capable-host wait
// (TECHNICAL-SPEC §6.4).
func TestFR11AC4_BuildWaitReplacesTheCapableHostWait(t *testing.T) {
	s, db, _ := buildWaitService(t)
	ctx := context.Background()
	upsertHost(t, db, projection.Host{Name: "mac", Capabilities: []string{"agent"}, BuildID: "0.5.0", LastSeen: hostsNow})
	for _, it := range []string{"42", "7"} {
		if err := db.StartRun(ctx, projection.StageRun{RunID: "r" + it, Project: "p", Item: it, Stage: contract.StageReview, Attempt: 1, Started: hostsNow.Add(-time.Minute)}); err != nil {
			t.Fatal(err)
		}
	}
	if r := boardRow(t, s, "42"); r.GetWaitReason() != "build 0.4.0" {
		t.Fatalf("item 42: wait %q, want build 0.4.0", r.GetWaitReason())
	}
	if r := boardRow(t, s, "7"); r.GetWaitReason() != "capable_host agent,x" {
		t.Fatalf("item 7: wait %q, want capable_host agent,x", r.GetWaitReason())
	}
}

// buildView is a running project with a mint, a plan materialising, and
// items 42 and 7 both waiting for an agent-run slot.
type buildView struct {
	*stubWorkflows
	view workflows.ProjectView
}

func (b buildView) QueryProject(context.Context, string) (workflows.ProjectView, error) {
	return b.view, nil
}

// TestFR11AC4_BuildWaitOnMintPlanAndSlotWaits: the build wait replaces the
// slot wait on an item row, and shows on the minting row for mint/<project>
// and on the plan row for plan/<project>/<key> (work plan #529 D6).
func TestFR11AC4_BuildWaitOnMintPlanAndSlotWaits(t *testing.T) {
	s, db, wf := buildWaitService(t)
	upsertHost(t, db, projection.Host{Name: "mac", Capabilities: []string{"agent", "x"}, BuildID: "0.5.0", LastSeen: hostsNow})
	wf.pinned = append(wf.pinned,
		PinnedWorkflow{WorkflowID: "mint/p", Type: "MintWorkflow", BuildID: "0.4.0", RunID: "run-mint/p"},
		PinnedWorkflow{WorkflowID: "plan/p/003-auth", Type: "MaterialiseWorkflow", BuildID: "0.4.0"},
		PinnedWorkflow{WorkflowID: "plan/p/004-ok", Type: "MaterialiseWorkflow", BuildID: "0.5.0"},
	)
	refuse(t, db, "mint/p")
	waiting := func(item string) workflows.SlotWaiter {
		return workflows.SlotWaiter{AdmitRequest: workflows.AdmitRequest{Item: item}}
	}
	s.Workflows = buildView{stubWorkflows: wf, view: workflows.ProjectView{State: workflows.ProjectState{
		Minting: &workflows.RunningMint{},
		Plans: []core.PlanState{
			{PlanKey: "003-auth", State: core.StateMaterialising},
			{PlanKey: "004-ok", State: core.StateMaterialising},
		},
		Slots: workflows.SlotState{Waiting: []workflows.SlotWaiter{waiting("42"), waiting("7")}},
	}}}
	if r := boardRow(t, s, "42"); r.GetWaitReason() != "build 0.4.0" {
		t.Fatalf("item 42: wait %q, want build 0.4.0", r.GetWaitReason())
	}
	if r := boardRow(t, s, "7"); r.GetWaitReason() != workflows.SlotWait {
		t.Fatalf("item 7: wait %q, want %s", r.GetWaitReason(), workflows.SlotWait)
	}
	b, err := s.Board(context.Background(), &apiv1.BoardRequest{})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, pl := range b.GetProjects()[0].GetPlans() {
		got[pl.GetState()+" "+pl.GetPlanKey()] = pl.GetReason()
		if want := "run agent-loop restart mint/p"; (pl.GetState() == "minting") != (pl.GetNextAction() == want) {
			t.Errorf("plan row %s: next action %q, want %q on the refused mint only", pl.GetState(), pl.GetNextAction(), want)
		}
	}
	want := map[string]string{"minting ": "build 0.4.0", "materialising 003-auth": "build 0.4.0", "materialising 004-ok": ""}
	for k, w := range want {
		if got[k] != w {
			t.Errorf("plan row %q: reason %q, want %q (all %v)", k, got[k], w, got)
		}
	}
}

// TestFR11AC4_BoardWithoutTemporalShowsNoBuildWait: when the pinned
// workflows can't be listed, the board still answers, with no build waits
// (work plan #529 D5).
func TestFR11AC4_BoardWithoutTemporalShowsNoBuildWait(t *testing.T) {
	s, _, wf := buildWaitService(t)
	wf.pinnedErr = errors.New("unavailable")
	if r := boardRow(t, s, "42"); r.GetWaitReason() != "" {
		t.Fatalf("wait %q, want none", r.GetWaitReason())
	}
}
