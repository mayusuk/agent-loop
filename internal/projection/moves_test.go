package projection

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/mayusuk/agent-loop/internal/core"
)

// TestFR12AC5_RecordMoveLogsEachMoveOnce: a move or refused move is
// recorded with its run, builds, time and diverging event. Recording the
// same run, builds and outcome again reports it isn't new and only updates
// that row's time and event, so the last move stays known (#704 D1); another
// run, server build or outcome is a new row (work plan #530 D1, D2).
func TestFR12AC5_RecordMoveLogsEachMoveOnce(t *testing.T) {
	p := openTest(t)
	ctx := context.Background()
	record := func(m Move) bool {
		t.Helper()
		isNew, err := p.RecordMove(ctx, m)
		if err != nil {
			t.Fatal(err)
		}
		return isNew
	}
	failed := Move{WorkflowID: "item/p/42", RunID: "r1", From: "0.4.0", To: "0.5.0", At: t0, Outcome: MoveReplayFailed, Event: "history event X"}
	if !record(failed) {
		t.Fatal("first refusal: want new")
	}
	again := failed
	again.At, again.Event = t0.Add(time.Hour), "history event Y"
	if record(again) {
		t.Fatal("same run, builds and outcome: want not new")
	}
	// Another run of the workflow ID (continue-as-new, or a new claim or
	// mint) is a refusal of its own (work plan #530 D2, review R8).
	otherRun := failed
	otherRun.RunID, otherRun.At = "r2", t0.Add(3*time.Minute)
	if !record(otherRun) {
		t.Fatal("another run, same builds and outcome: want new")
	}
	next := failed
	next.To, next.At = "0.5.1", t0.Add(2*time.Minute)
	if !record(next) {
		t.Fatal("a later server build: want new")
	}
	moved := failed
	moved.Outcome, moved.Event, moved.At = MoveMoved, "", t0.Add(time.Minute)
	if !record(moved) {
		t.Fatal("moved after a refusal: want new")
	}
	got, err := p.Moves(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := []Move{moved, next, otherRun, again}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("moves:\n got %+v\nwant %+v", got, want)
	}
	for _, bad := range []Move{{RunID: "r", From: "a", To: "b", At: t0, Outcome: MoveMoved}, {WorkflowID: "w", From: "a", To: "b", At: t0},
		{WorkflowID: "w", Item: "42", From: "a", To: "b", At: t0, Outcome: MoveMoved}} {
		if _, err := p.RecordMove(ctx, bad); err == nil {
			t.Errorf("%+v: want an error", bad)
		}
	}
}

// TestFR12AC5_MoveIsADecisionInTheItemsLog: a move, and a refused move,
// is a decision in the decision log of the item (or mint) it names, so
// `agent-loop log` shows it (TECHNICAL-SPEC §6.3 "Upgrades": "logs a
// decision", work plan #530 D1). The state is the item's last recorded
// one and doesn't change. Its claim is 0, which no workflow uses, so the
// workflow's own next decision number never collides with it, and the
// item's board row isn't touched. A repeat of the same move writes no
// second decision. A move that names no item writes only the move.
func TestFR12AC5_MoveIsADecisionInTheItemsLog(t *testing.T) {
	p := openTest(t)
	ctx := context.Background()
	record(t, p, decision(1, t0, core.StatePaused))
	moved := Move{WorkflowID: "item/p/42", RunID: "r1", Project: "p", Item: "42", From: "0.4.0", To: "0.5.0", At: t0.Add(time.Minute), Outcome: MoveMoved}
	refused := Move{WorkflowID: "item/p/42", RunID: "r1", Project: "p", Item: "42", From: "0.5.0", To: "0.6.0", At: t0.Add(2 * time.Minute), Outcome: MoveReplayFailed, Event: "history event X"}
	for _, m := range []Move{moved, refused, refused} {
		if _, err := p.RecordMove(ctx, m); err != nil {
			t.Fatal(err)
		}
	}
	// The workflow's own next decision, numbered 2, still records.
	record(t, p, decision(2, t0.Add(3*time.Minute), core.StateMerging))
	ds, err := p.Decisions(ctx, "p", "42")
	if err != nil {
		t.Fatal(err)
	}
	type line struct {
		claim, seq int
		event      string
		from, to   core.State
		actions    []string
	}
	var got []line
	for _, d := range ds {
		got = append(got, line{d.Claim, d.Record.Seq, d.Record.Event, d.Record.From, d.Record.To, d.Record.Actions})
	}
	want := []line{
		{1, 1, "stage_result", core.StateInReview, core.StatePaused, []string{"run_stage", "record_decision"}},
		{0, 1, "build_moved", core.StatePaused, core.StatePaused, []string{"moved from build 0.4.0 to 0.5.0"}},
		{0, 2, "build_move_refused", core.StatePaused, core.StatePaused, []string{"stays on build 0.5.0: history event X"}},
		{1, 2, "stage_result", core.StateInReview, core.StateMerging, []string{"run_stage", "record_decision"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("log:\n got %+v\nwant %+v", got, want)
	}
	if b := board(t, p, t0.Add(time.Hour)); len(b) != 1 || b[0].State != core.StateMerging {
		t.Fatalf("board %+v, want the workflow's own last state", b)
	}

	// A mint's move goes in its mint ID's log; a move with no item only
	// in the move log.
	if _, err := p.RecordMove(ctx, Move{WorkflowID: "mint/p", RunID: "r", Project: "p", Item: "mint-3", From: "0.4.0", To: "0.5.0", At: t0, Outcome: MoveMoved}); err != nil {
		t.Fatal(err)
	}
	if ds, err := p.Decisions(ctx, "p", "mint-3"); err != nil || len(ds) != 1 || ds[0].WorkflowID != "mint/p" || ds[0].Record.Event != "build_moved" {
		t.Fatalf("mint log %+v, %v", ds, err)
	}
	if _, err := p.RecordMove(ctx, Move{WorkflowID: "plan/p/k", RunID: "r", Project: "p", From: "0.4.0", To: "0.5.0", At: t0, Outcome: MoveMoved}); err != nil {
		t.Fatal(err)
	}
	if ms, _ := p.Moves(ctx); len(ms) != 4 {
		t.Fatalf("moves %+v, want 4", ms)
	}
}

// TestFR12AC5_RefusedFromFindsTheRefusedRun: a refusal for the server's
// build names the build the run was refused from; another run, another
// server build or a move that went through finds nothing (work plan #530
// D8). A refusal of a workflow left pinned to the new build says so in
// its log.
func TestFR12AC5_RefusedFromFindsTheRefusedRun(t *testing.T) {
	p := openTest(t)
	ctx := context.Background()
	for _, m := range []Move{
		{WorkflowID: "item/p/7", RunID: "r1", Project: "p", Item: "7", From: "0.4.0", To: "0.5.0", At: t0, Outcome: MoveReplayFailed, Event: "e1", PinnedTo: "0.5.0"},
		{WorkflowID: "item/p/8", RunID: "r8", From: "0.4.0", To: "0.5.0", At: t0, Outcome: MoveMoved},
	} {
		if _, err := p.RecordMove(ctx, m); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		id, run, to string
		from        string
		ok          bool
	}{
		{"item/p/7", "r1", "0.5.0", "0.4.0", true},
		{"item/p/7", "r2", "0.5.0", "", false},
		{"item/p/7", "r1", "0.6.0", "", false},
		{"item/p/8", "r8", "0.5.0", "", false},
	} {
		from, ok, err := p.RefusedFrom(ctx, c.id, c.run, c.to)
		if err != nil || from != c.from || ok != c.ok {
			t.Errorf("%s %s on %s: %q %v %v, want %q %v", c.id, c.run, c.to, from, ok, err, c.from, c.ok)
		}
	}
	ds, err := p.Decisions(ctx, "p", "7")
	if err != nil || len(ds) != 1 || !reflect.DeepEqual(ds[0].Record.Actions, []string{"still pinned to build 0.5.0, which can't replay it, until it is moved back to 0.4.0: e1"}) {
		t.Fatalf("log %+v, %v", ds, err)
	}
}

// TestFR12AC5_RefusedRunsAreTheStuckOnes (#704): a run counts as stuck on a
// server build when the last move recorded to that build was refused. A
// refusal for another build doesn't count, and a later move that worked ends
// it, as with two development builds of one ID.
func TestFR12AC5_RefusedRunsAreTheStuckOnes(t *testing.T) {
	p := openTest(t)
	ctx := context.Background()
	rec := func(id, from, to string, after time.Duration, o MoveOutcome) {
		t.Helper()
		if _, err := p.RecordMove(ctx, Move{WorkflowID: id, RunID: "r1", From: from, To: to, At: t0.Add(after), Outcome: o}); err != nil {
			t.Fatal(err)
		}
	}
	rec("item/p/42", "0.5.0", "0.6.0", 0, MoveReplayFailed) // stuck since an earlier upgrade
	rec("item/p/42", "0.5.0", "0.7.0", time.Minute, MoveReplayFailed)
	rec("item/p/1", "0.5.0", "0.6.0", 0, MoveReplayFailed) // 0.7.0 could take it
	rec("item/p/1", "0.5.0", "0.7.0", time.Minute, MoveMoved)
	rec("item/p/2", "0.6.0", "0.7.0", 0, MoveReplayFailed)
	rec("item/p/2", "0.6.0", "0.7.0", time.Minute, MoveMoved)
	rec("item/p/3", "0.6.0", "0.7.0", 0, MoveReplayFailed) // refused again after a move that worked
	rec("item/p/3", "0.6.0", "0.7.0", time.Hour, MoveMoved)
	rec("item/p/3", "0.6.0", "0.7.0", 2*time.Hour, MoveReplayFailed)
	rec("item/p/4", "0.5.0", "0.7.0", 0, MoveReplayFailed) // moved to 0.6.0, and refused from there
	rec("item/p/4", "0.5.0", "0.6.0", time.Hour, MoveMoved)
	rec("item/p/4", "0.6.0", "0.7.0", 2*time.Hour, MoveReplayFailed)
	got, err := p.RefusedRuns(ctx, "0.7.0")
	if want := map[WorkflowRun]string{{"item/p/42", "r1"}: "0.5.0", {"item/p/3", "r1"}: "0.6.0", {"item/p/4", "r1"}: "0.6.0"}; err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("refused runs %v, %v, want %v", got, err, want)
	}
	// LastMoveRefused asks about every build (#717): 0.6.0 refused item 1, and
	// 0.7.0 took it over after that. Another run was never refused.
	for run, want := range map[WorkflowRun]bool{{"item/p/42", "r1"}: true, {"item/p/1", "r1"}: false, {"item/p/2", "r1"}: false,
		{"item/p/3", "r1"}: true, {"item/p/4", "r1"}: true, {"item/p/42", "r2"}: false, {"item/p/9", "r1"}: false} {
		if got, err := p.LastMoveRefused(ctx, run.WorkflowID, run.RunID); err != nil || got != want {
			t.Errorf("%v: last move refused %v, %v, want %v", run, got, err, want)
		}
	}
	for id, want := range map[string]string{"item/p/42": "0.5.0", "item/p/1": "", "item/p/2": "", "item/p/3": "0.6.0", "item/p/4": "0.6.0"} {
		if from, ok, err := p.RefusedFrom(ctx, id, "r1", "0.7.0"); err != nil || from != want || ok != (want != "") {
			t.Errorf("%s: refused from %q, %v, %v, want %q", id, from, ok, err, want)
		}
	}
	p.Close()
	if _, err := p.LastMoveRefused(ctx, "item/p/42", "r1"); err == nil {
		t.Error("a closed projection gave an answer")
	}
}
