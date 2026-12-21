package projection

import (
	"context"
	"reflect"
	"testing"
	"time"
)

// TestFR12AC5_RecordMoveLogsEachMoveOnce: a move or refused move is
// recorded with its run, builds, time and diverging event. Recording the
// same workflow, builds and outcome again reports it isn't new and keeps
// the first row; another server build or outcome is a new row (work plan
// #530 D1, D2).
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
	again.RunID, again.At, again.Event = "r2", t0.Add(time.Hour), "history event Y"
	if record(again) {
		t.Fatal("same workflow, builds and outcome: want not new")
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
	want := []Move{failed, moved, next}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("moves:\n got %+v\nwant %+v", got, want)
	}
	for _, bad := range []Move{{RunID: "r", From: "a", To: "b", At: t0, Outcome: MoveMoved}, {WorkflowID: "w", From: "a", To: "b", At: t0}} {
		if _, err := p.RecordMove(ctx, bad); err == nil {
			t.Errorf("%+v: want an error", bad)
		}
	}
}
