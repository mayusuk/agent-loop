package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/mock"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/mocks"

	"github.com/mayusuk/agent-loop/internal/api"
	"github.com/mayusuk/agent-loop/internal/ports"
	"github.com/mayusuk/agent-loop/internal/projection"
	"github.com/mayusuk/agent-loop/internal/workflows"
)

// fakeMover answers movePinned from fixed lists, and records its checks
// and moves.
type fakeMover struct {
	pinned    []api.PinnedWorkflow
	listErr   error
	checkErrs map[string]error // by workflow ID
	moveErrs  map[string]error
	checked   []string
	moved     []string
}

func (f *fakeMover) Pinned(context.Context) ([]api.PinnedWorkflow, error) { return f.pinned, f.listErr }

func (f *fakeMover) Check(_ context.Context, w api.PinnedWorkflow) error {
	f.checked = append(f.checked, w.WorkflowID+"@"+w.RunID)
	return f.checkErrs[w.WorkflowID]
}

func (f *fakeMover) Move(_ context.Context, w api.PinnedWorkflow, build string) error {
	if err := f.moveErrs[w.WorkflowID]; err != nil {
		return err
	}
	f.moved = append(f.moved, w.WorkflowID+"@"+w.RunID+"->"+build)
	return nil
}

type recordingNotifier struct{ sent []ports.Notification }

func (r *recordingNotifier) Notify(_ context.Context, n ports.Notification) error {
	r.sent = append(r.sent, n)
	return nil
}

func pinnedOn(id, typ, build string) api.PinnedWorkflow {
	return api.PinnedWorkflow{WorkflowID: id, Type: typ, BuildID: build, RunID: "run-" + id}
}

// TestFR12AC5_ServerStartMovesPinnedWorkflows: server start on 0.5.0
// moves the item, mint and materialise workflows pinned to 0.4.0 whose
// histories replay, and prints each move. One whose history doesn't replay
// stays on 0.4.0: start prints it with the event and the owner's options,
// and notifies the owner once. A workflow on 0.5.0 already, and any
// workflow type that isn't pinned (the auto-upgrade project and deployment
// workflows), is left alone. A second start moves and notifies nothing,
// and the refused item still waits for build 0.4.0 on the board
// (TECHNICAL-SPEC §6.3 "Upgrades", work plan #530 D2, D4).
func TestFR12AC5_ServerStartMovesPinnedWorkflows(t *testing.T) {
	_, _, db := testServer(t, "p")
	ctx := context.Background()
	refused := &workflows.ReplayError{Event: "history event ActivityTaskScheduled (activity Renamed), replay command ScheduleActivityTask (activity RecordDecision)"}
	m := &fakeMover{
		pinned: []api.PinnedWorkflow{
			pinnedOn("item/p/42", "ItemWorkflow", "0.4.0"),
			pinnedOn("item/p/7", "ItemWorkflow", "0.4.0"),
			pinnedOn("item/p/9", "ItemWorkflow", "0.5.0"),
			pinnedOn("mint/p", "MintWorkflow", "0.4.0"),
			pinnedOn("plan/p/003-auth", "MaterialiseWorkflow", "0.4.0"),
			pinnedOn("project/p", "ProjectWorkflow", "0.4.0"),
			pinnedOn("deployment", "DeploymentWorkflow", "0.4.0"),
		},
		checkErrs: map[string]error{"item/p/7": refused},
	}
	n := &recordingNotifier{}
	var out, errOut bytes.Buffer
	if err := movePinned(ctx, m, db, n, "0.5.0", func() time.Time { return testNow }, &out, &errOut); err != nil {
		t.Fatal(err)
	}
	wantMoved := []string{"item/p/42@run-item/p/42->0.5.0", "mint/p@run-mint/p->0.5.0", "plan/p/003-auth@run-plan/p/003-auth->0.5.0"}
	if !reflect.DeepEqual(m.moved, wantMoved) {
		t.Fatalf("moved %v, want %v", m.moved, wantMoved)
	}
	wantOut := "moved item/p/42 from 0.4.0 to 0.5.0\n" +
		"can't move item/p/7 from build 0.4.0 to 0.5.0: its history doesn't replay on 0.5.0: " + refused.Event +
		". Run an agent-loop 0.4.0 worker until it ends, or abort it (agent-loop item abort 7).\n" +
		"moved mint/p from 0.4.0 to 0.5.0\n" +
		"moved plan/p/003-auth from 0.4.0 to 0.5.0\n"
	if out.String() != wantOut || errOut.Len() != 0 {
		t.Fatalf("stdout:\n%s\nwant:\n%s\nstderr: %q", out.String(), wantOut, errOut.String())
	}
	if len(n.sent) != 1 {
		t.Fatalf("notifications %+v, want one", n.sent)
	}
	if got := n.sent[0]; got.Project != "p" || got.Item != "7" || got.Reason != "build_replay_failed" ||
		!strings.Contains(got.Message, refused.Event) || !strings.Contains(got.Message, "agent-loop item abort 7") || got.Key == "" {
		t.Fatalf("notification %+v", got)
	}
	moves, err := db.Moves(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var log []string
	for _, mv := range moves {
		log = append(log, mv.WorkflowID+" "+string(mv.Outcome)+" "+mv.From+"->"+mv.To)
	}
	wantLog := []string{"item/p/42 moved 0.4.0->0.5.0", "item/p/7 replay_failed 0.4.0->0.5.0", "mint/p moved 0.4.0->0.5.0", "plan/p/003-auth moved 0.4.0->0.5.0"}
	if !reflect.DeepEqual(log, wantLog) {
		t.Fatalf("move log %v, want %v", log, wantLog)
	}

	// The second start: the moved workflows are on 0.5.0 now.
	m2 := &fakeMover{
		pinned: []api.PinnedWorkflow{
			pinnedOn("item/p/42", "ItemWorkflow", "0.5.0"),
			pinnedOn("item/p/7", "ItemWorkflow", "0.4.0"),
			pinnedOn("mint/p", "MintWorkflow", "0.5.0"),
		},
		checkErrs: map[string]error{"item/p/7": refused},
	}
	out.Reset()
	if err := movePinned(ctx, m2, db, n, "0.5.0", func() time.Time { return testNow.Add(time.Hour) }, &out, &errOut); err != nil {
		t.Fatal(err)
	}
	if len(m2.moved) != 0 || len(n.sent) != 1 {
		t.Fatalf("second start: moved %v, notifications %d, want none new", m2.moved, len(n.sent))
	}
	if !strings.Contains(out.String(), "can't move item/p/7") {
		t.Fatalf("second start still prints the refusal: %q", out.String())
	}
	hosts := []projection.Host{{Name: "mac", LastSeen: testNow, Builds: map[string]time.Time{"0.5.0": testNow}}}
	if s := api.Stranded(m2.pinned, hosts, "0.5.0", testNow); len(s) != 1 || s[0].WorkflowID != "item/p/7" || api.BuildWait(s[0].BuildID) != "build 0.4.0" {
		t.Fatalf("stranded %+v, want item/p/7 waiting for build 0.4.0", s)
	}
}

// TestFR12AC5_ServerStartLeavesAWorkflowItCantReachForTheNextStart: an
// error reading or moving one workflow is a warning; that workflow stays,
// with no notification, and the others still move. An error listing the
// workflows stops the start (work plan #530 D5).
func TestFR12AC5_ServerStartLeavesAWorkflowItCantReachForTheNextStart(t *testing.T) {
	_, _, db := testServer(t, "p")
	ctx := context.Background()
	m := &fakeMover{
		pinned: []api.PinnedWorkflow{
			pinnedOn("item/p/1", "ItemWorkflow", "0.4.0"),
			pinnedOn("item/p/2", "ItemWorkflow", "0.4.0"),
			pinnedOn("item/p/3", "ItemWorkflow", "0.4.0"),
		},
		checkErrs: map[string]error{"item/p/1": errors.New("history unavailable")},
		moveErrs:  map[string]error{"item/p/2": errors.New("override denied")},
	}
	n := &recordingNotifier{}
	var out, errOut bytes.Buffer
	if err := movePinned(ctx, m, db, n, "0.5.0", func() time.Time { return testNow }, &out, &errOut); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(m.moved, []string{"item/p/3@run-item/p/3->0.5.0"}) || len(n.sent) != 0 {
		t.Fatalf("moved %v, notifications %+v", m.moved, n.sent)
	}
	for _, w := range []string{
		"agent-loop server start: warning: can't check item/p/1 on build 0.5.0: history unavailable. It stays on build 0.4.0; the next start tries again.",
		"agent-loop server start: warning: can't move item/p/2 to build 0.5.0: override denied. It stays on build 0.4.0; the next start tries again.",
	} {
		if !strings.Contains(errOut.String(), w) {
			t.Errorf("stderr %q lacks %q", errOut.String(), w)
		}
	}
	if out.String() != "moved item/p/3 from 0.4.0 to 0.5.0\n" {
		t.Fatalf("stdout %q", out.String())
	}
	if err := movePinned(ctx, &fakeMover{listErr: errors.New("visibility down")}, db, n, "0.5.0", time.Now, &out, &errOut); err == nil || !strings.Contains(err.Error(), "visibility down") {
		t.Fatalf("list error: %v, want it returned", err)
	}
}

// TestFR12AC5_RefusalNamesTheWorkflowsProject: a refused mint or plan is
// notified under its project with no item, and its options leave out the
// item abort command (work plan #530 D4).
func TestFR12AC5_RefusalNamesTheWorkflowsProject(t *testing.T) {
	_, _, db := testServer(t, "p")
	m := &fakeMover{
		pinned:    []api.PinnedWorkflow{pinnedOn("mint/p", "MintWorkflow", "0.4.0"), pinnedOn("plan/q/003-auth", "MaterialiseWorkflow", "0.4.0")},
		checkErrs: map[string]error{"mint/p": &workflows.ReplayError{Event: "e1"}, "plan/q/003-auth": &workflows.ReplayError{Event: "e2"}},
	}
	n := &recordingNotifier{}
	var out, errOut bytes.Buffer
	if err := movePinned(context.Background(), m, db, n, "0.5.0", func() time.Time { return testNow }, &out, &errOut); err != nil {
		t.Fatal(err)
	}
	if len(n.sent) != 2 || n.sent[0].Project != "p" || n.sent[0].Item != "" || n.sent[1].Project != "q" || n.sent[1].Item != "" {
		t.Fatalf("notifications %+v", n.sent)
	}
	want := "can't move mint/p from build 0.4.0 to 0.5.0: its history doesn't replay on 0.5.0: e1. Run an agent-loop 0.4.0 worker until it ends.\n"
	if !strings.HasPrefix(out.String(), want) {
		t.Fatalf("stdout %q, want it to start %q", out.String(), want)
	}
}

// TestFR12AC5_TemporalMoverReplaysTheRunItMoves: the Temporal mover reads
// the listed run's history and replays it, and moves that same run.
func TestFR12AC5_TemporalMoverReplaysTheRunItMoves(t *testing.T) {
	f, err := os.Open(filepath.Join("..", "..", "internal", "workflows", "testdata", "histories", "item_claim_to_merge.json"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	h, err := client.HistoryFromJSON(f, client.HistoryJSONOptions{})
	if err != nil {
		t.Fatal(err)
	}
	it := &mocks.HistoryEventIterator{}
	for _, e := range h.Events {
		it.On("HasNext").Return(true).Once()
		it.On("Next").Return(e, nil).Once()
	}
	it.On("HasNext").Return(false).Once()
	c := &mocks.Client{}
	c.On("GetWorkflowHistory", mock.Anything, "item/p/42", "run-item/p/42", false, mock.Anything).Return(it).Once()
	c.On("UpdateWorkflowExecutionOptions", mock.Anything, mock.MatchedBy(func(r client.UpdateWorkflowExecutionOptionsRequest) bool {
		return r.WorkflowId == "item/p/42" && r.RunId == "run-item/p/42"
	})).Return(client.WorkflowExecutionOptions{}, nil).Once()
	m := temporalMover{api.TemporalWorkflows{Client: c}}
	w := pinnedOn("item/p/42", "ItemWorkflow", "0.4.0")
	if err := m.Check(context.Background(), w); err != nil {
		t.Fatalf("check: %v", err)
	}
	if err := m.Move(context.Background(), w, "0.5.0"); err != nil {
		t.Fatalf("move: %v", err)
	}
	c.AssertExpectations(t)
	bad := &mocks.HistoryEventIterator{}
	bad.On("HasNext").Return(true).Once()
	bad.On("Next").Return(nil, errors.New("unavailable")).Once()
	c = &mocks.Client{}
	c.On("GetWorkflowHistory", mock.Anything, "item/p/42", "run-item/p/42", false, mock.Anything).Return(bad).Once()
	var re *workflows.ReplayError
	if err := (temporalMover{api.TemporalWorkflows{Client: c}}).Check(context.Background(), w); err == nil || errors.As(err, &re) {
		t.Fatalf("history error: %v, want a plain error, not a replay refusal", err)
	}
}
