package workflows

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/mock"
	commonpb "go.temporal.io/api/common/v1"
	deploymentpb "go.temporal.io/api/deployment/v1"
	enumspb "go.temporal.io/api/enums/v1"
	historypb "go.temporal.io/api/history/v1"
	workflowpb "go.temporal.io/api/workflow/v1"
	"go.temporal.io/api/workflowservice/v1"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/converter"
	"go.temporal.io/sdk/mocks"

	"github.com/mayusuk/agent-loop/internal/ports"
	"github.com/mayusuk/agent-loop/internal/projection"
)

var moveNow = time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)

// fakeMover answers MovePinned from fixed lists, and records its checks
// and moves.
type fakeMover struct {
	pinned    []PinnedWorkflow
	failed    []PinnedFailure
	listErr   error
	checkErrs map[string]error  // by workflow ID
	items     map[string]string // log item by workflow ID, else the item key
	moveErrs  map[string]error  // by "<workflow ID>-><build>"
	recheck   map[string]error  // by workflow ID
	rechecked []string
	checked   []string
	moved     []string
}

func (f *fakeMover) ListPinned(context.Context) ([]PinnedWorkflow, []PinnedFailure, error) {
	return f.pinned, f.failed, f.listErr
}

func (f *fakeMover) Check(_ context.Context, w PinnedWorkflow) (Checked, error) {
	f.checked = append(f.checked, w.WorkflowID+"@"+w.RunID)
	item := f.items[w.WorkflowID]
	if item == "" {
		_, item = workflowOwner(w.WorkflowID)
	}
	return Checked{Events: 10, Item: item}, f.checkErrs[w.WorkflowID]
}

func (f *fakeMover) Move(_ context.Context, w PinnedWorkflow, build string) error {
	if err := f.moveErrs[w.WorkflowID+"->"+build]; err != nil {
		return err
	}
	f.moved = append(f.moved, w.WorkflowID+"@"+w.RunID+"->"+build)
	return nil
}

func (f *fakeMover) Recheck(_ context.Context, w PinnedWorkflow, _ Checked) (bool, error) {
	f.rechecked = append(f.rechecked, w.WorkflowID)
	err := f.recheck[w.WorkflowID]
	return err != nil, err
}

type recordingNotifier struct {
	sent []ports.Notification
	err  error
}

func (r *recordingNotifier) Notify(_ context.Context, n ports.Notification) error {
	if r.err != nil {
		return r.err
	}
	r.sent = append(r.sent, n)
	return nil
}

// failingLog fails every RecordMove.
type failingLog struct{}

func (failingLog) RecordMove(context.Context, projection.Move) (bool, error) {
	return false, errors.New("disk full")
}

func (failingLog) RefusedFrom(context.Context, string, string, string) (string, bool, error) {
	return "", false, errors.New("disk full")
}

func pinnedOn(id, typ, build string) PinnedWorkflow {
	return PinnedWorkflow{WorkflowID: id, Type: typ, BuildID: build, RunID: "run-" + id}
}

func openMoveDB(t *testing.T) *projection.DB {
	t.Helper()
	db, err := projection.Open(context.Background(), filepath.Join(t.TempDir(), "projection.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

// logLines is an item's decision log as "<event>: <actions>".
func logLines(t *testing.T, db *projection.DB, project, item string) []string {
	t.Helper()
	ds, err := db.Decisions(context.Background(), project, item)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, d := range ds {
		out = append(out, d.Record.Event+": "+strings.Join(d.Record.Actions, ", "))
	}
	return out
}

// TestFR12AC5_ServerStartMovesPinnedWorkflows: server start on 0.5.0
// moves the item, mint and materialise workflows pinned to 0.4.0 whose
// histories replay, prints each move, and logs it as a decision of the
// item or mint. One whose history doesn't replay stays on 0.4.0: start
// prints it with the event and the owner's options, logs it, and notifies
// the owner once. A workflow on 0.5.0 already, and any workflow type that
// isn't pinned (the auto-upgrade project and deployment workflows), is
// left alone. A second start moves, logs and notifies nothing new
// (TECHNICAL-SPEC §6.3 "Upgrades", work plan #530 D1, D2, D4).
func TestFR12AC5_ServerStartMovesPinnedWorkflows(t *testing.T) {
	db := openMoveDB(t)
	ctx := context.Background()
	refused := &ReplayError{Event: "history event ActivityTaskScheduled (activity Renamed), replay command ScheduleActivityTask (activity RecordDecision)"}
	m := &fakeMover{
		pinned: []PinnedWorkflow{
			pinnedOn("item/p/42", "ItemWorkflow", "0.4.0"),
			pinnedOn("item/p/7", "ItemWorkflow", "0.4.0"),
			pinnedOn("item/p/9", "ItemWorkflow", "0.5.0"),
			pinnedOn("mint/p", "MintWorkflow", "0.4.0"),
			pinnedOn("plan/p/003-auth", "MaterialiseWorkflow", "0.4.0"),
			pinnedOn("project/p", "ProjectWorkflow", "0.4.0"),
			pinnedOn("deployment", "DeploymentWorkflow", "0.4.0"),
		},
		items:     map[string]string{"mint/p": "mint-3", "plan/p/003-auth": "mint-2"},
		checkErrs: map[string]error{"item/p/7": refused},
	}
	n := &recordingNotifier{}
	var out, errOut bytes.Buffer
	if err := MovePinned(ctx, m, db, n, "0.5.0", func() time.Time { return moveNow }, &out, &errOut); err != nil {
		t.Fatal(err)
	}
	wantMoved := []string{"item/p/42@run-item/p/42->0.5.0", "mint/p@run-mint/p->0.5.0", "plan/p/003-auth@run-plan/p/003-auth->0.5.0"}
	if !reflect.DeepEqual(m.moved, wantMoved) {
		t.Fatalf("moved %v, want %v", m.moved, wantMoved)
	}
	wantOut := "moved item/p/42 from 0.4.0 to 0.5.0\n" +
		"can't move item/p/7 from build 0.4.0 to 0.5.0: its history doesn't replay on 0.5.0: " + refused.Event +
		". To continue the item from its last completed stage, run agent-loop restart item/p/7. To abort it, run agent-loop item abort --project p 7.\n" +
		"moved mint/p from 0.4.0 to 0.5.0\n" +
		"moved plan/p/003-auth from 0.4.0 to 0.5.0\n"
	if out.String() != wantOut || errOut.Len() != 0 {
		t.Fatalf("stdout:\n%s\nwant:\n%s\nstderr: %q", out.String(), wantOut, errOut.String())
	}
	if len(n.sent) != 1 {
		t.Fatalf("notifications %+v, want one", n.sent)
	}
	if got := n.sent[0]; got.Project != "p" || got.Item != "7" || got.Reason != "build_replay_failed" ||
		!strings.Contains(got.Message, refused.Event) || !strings.Contains(got.Message, "agent-loop restart item/p/7") || got.Key == "" {
		t.Fatalf("notification %+v", got)
	}
	for _, c := range []struct {
		item string
		want []string
	}{
		{"42", []string{"build_moved: moved from build 0.4.0 to 0.5.0"}},
		{"7", []string{"build_move_refused: stays on build 0.4.0: " + refused.Event}},
		{"mint-3", []string{"build_moved: moved from build 0.4.0 to 0.5.0"}},
		{"mint-2", []string{"build_moved: moved from build 0.4.0 to 0.5.0"}},
	} {
		if got := logLines(t, db, "p", c.item); !reflect.DeepEqual(got, c.want) {
			t.Errorf("log of %s: %q, want %q", c.item, got, c.want)
		}
	}

	// The second start: the moved workflows are on 0.5.0 now.
	m2 := &fakeMover{
		pinned: []PinnedWorkflow{
			pinnedOn("item/p/42", "ItemWorkflow", "0.5.0"),
			pinnedOn("item/p/7", "ItemWorkflow", "0.4.0"),
			pinnedOn("mint/p", "MintWorkflow", "0.5.0"),
		},
		checkErrs: map[string]error{"item/p/7": refused},
	}
	out.Reset()
	if err := MovePinned(ctx, m2, db, n, "0.5.0", func() time.Time { return moveNow.Add(time.Hour) }, &out, &errOut); err != nil {
		t.Fatal(err)
	}
	if len(m2.moved) != 0 || len(n.sent) != 1 {
		t.Fatalf("second start: moved %v, notifications %d, want none new", m2.moved, len(n.sent))
	}
	if !strings.Contains(out.String(), "can't move item/p/7") {
		t.Fatalf("second start still prints the refusal: %q", out.String())
	}
	if got := logLines(t, db, "p", "7"); len(got) != 1 {
		t.Fatalf("log of 7 after the second start: %q, want the one refusal", got)
	}
}

// TestFR12AC5_ServerStartLeavesAWorkflowItCantReachForTheNextStart: an
// error describing, reading or moving one workflow is a warning; that
// workflow stays, with no notification or log entry, and the others still
// move. An error listing the workflows stops the start (work plan #530
// D5).
func TestFR12AC5_ServerStartLeavesAWorkflowItCantReachForTheNextStart(t *testing.T) {
	db := openMoveDB(t)
	ctx := context.Background()
	m := &fakeMover{
		pinned: []PinnedWorkflow{
			pinnedOn("item/p/1", "ItemWorkflow", "0.4.0"),
			pinnedOn("item/p/2", "ItemWorkflow", "0.4.0"),
			pinnedOn("item/p/3", "ItemWorkflow", "0.4.0"),
		},
		failed:    []PinnedFailure{{WorkflowID: "item/p/4", RunID: "run-item/p/4", Err: errors.New("deadline exceeded")}},
		checkErrs: map[string]error{"item/p/1": errors.New("history unavailable")},
		moveErrs:  map[string]error{"item/p/2->0.5.0": errors.New("override denied")},
	}
	n := &recordingNotifier{}
	var out, errOut bytes.Buffer
	if err := MovePinned(ctx, m, db, n, "0.5.0", func() time.Time { return moveNow }, &out, &errOut); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(m.moved, []string{"item/p/3@run-item/p/3->0.5.0"}) || len(n.sent) != 0 {
		t.Fatalf("moved %v, notifications %+v", m.moved, n.sent)
	}
	for _, w := range []string{
		"agent-loop server start: warning: can't read item/p/4: deadline exceeded. If it is pinned to another build, it stays there; the next start tries again.",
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
	for _, item := range []string{"1", "2", "4"} {
		if got := logLines(t, db, "p", item); len(got) != 0 {
			t.Errorf("log of %s: %q, want nothing", item, got)
		}
	}
	if err := MovePinned(ctx, &fakeMover{listErr: errors.New("visibility down")}, db, n, "0.5.0", time.Now, &out, &errOut); err == nil || !strings.Contains(err.Error(), "visibility down") {
		t.Fatalf("list error: %v, want it returned", err)
	}
}

// TestFR12AC5_RefusalNamesTheWorkflowsProject: a refused mint or plan is
// notified under its project with no item, and its options leave out the
// item abort command (work plan #530 D4).
func TestFR12AC5_RefusalNamesTheWorkflowsProject(t *testing.T) {
	db := openMoveDB(t)
	m := &fakeMover{
		pinned:    []PinnedWorkflow{pinnedOn("mint/p", "MintWorkflow", "0.4.0"), pinnedOn("plan/q/003-auth", "MaterialiseWorkflow", "0.4.0")},
		checkErrs: map[string]error{"mint/p": &ReplayError{Event: "e1"}, "plan/q/003-auth": &ReplayError{Event: "e2"}},
	}
	n := &recordingNotifier{}
	var out, errOut bytes.Buffer
	if err := MovePinned(context.Background(), m, db, n, "0.5.0", func() time.Time { return moveNow }, &out, &errOut); err != nil {
		t.Fatal(err)
	}
	if len(n.sent) != 2 || n.sent[0].Project != "p" || n.sent[0].Item != "" || n.sent[1].Project != "q" || n.sent[1].Item != "" {
		t.Fatalf("notifications %+v", n.sent)
	}
	want := "can't move mint/p from build 0.4.0 to 0.5.0: its history doesn't replay on 0.5.0: e1. To end the mint, run agent-loop restart mint/p. To mint again after that, close its plan proposal if it opened one, and run agent-loop mint p.\n" +
		"can't move plan/q/003-auth from build 0.4.0 to 0.5.0: its history doesn't replay on 0.5.0: e2. To continue the plan from its saved state, run agent-loop restart plan/q/003-auth.\n"
	if out.String() != want {
		t.Fatalf("stdout %q, want %q", out.String(), want)
	}
}

// TestFR12AC5_FailedNotificationIsPrintedAndNotRetried: the refusal is
// recorded before the owner is notified, so a notification that fails is
// a warning, and the next start doesn't send it again (work plan #530 D2).
func TestFR12AC5_FailedNotificationIsPrintedAndNotRetried(t *testing.T) {
	db := openMoveDB(t)
	ctx := context.Background()
	m := &fakeMover{
		pinned:    []PinnedWorkflow{pinnedOn("item/p/7", "ItemWorkflow", "0.4.0")},
		checkErrs: map[string]error{"item/p/7": &ReplayError{Event: "e1"}},
	}
	var out, errOut bytes.Buffer
	if err := MovePinned(ctx, m, db, &recordingNotifier{err: errors.New("display down")}, "0.5.0", func() time.Time { return moveNow }, &out, &errOut); err != nil {
		t.Fatal(err)
	}
	if w := "agent-loop server start: warning: notifying the owner about item/p/7: display down"; !strings.Contains(errOut.String(), w) {
		t.Fatalf("stderr %q lacks %q", errOut.String(), w)
	}
	n := &recordingNotifier{}
	if err := MovePinned(ctx, m, db, n, "0.5.0", func() time.Time { return moveNow.Add(time.Hour) }, &out, &errOut); err != nil {
		t.Fatal(err)
	}
	if len(n.sent) != 0 {
		t.Fatalf("second start notified %+v, want nothing (at most once)", n.sent)
	}
}

// TestFR12AC5_FailedRecordIsAWarning: a refusal that can't be recorded is
// still printed, with a warning, and isn't notified (it couldn't be kept
// to once). A move that can't be recorded is still made and printed, with
// a warning, and server start goes on (work plan #530 D2, D5).
func TestFR12AC5_FailedRecordIsAWarning(t *testing.T) {
	ctx := context.Background()
	m := &fakeMover{
		pinned:    []PinnedWorkflow{pinnedOn("item/p/7", "ItemWorkflow", "0.4.0"), pinnedOn("item/p/42", "ItemWorkflow", "0.4.0")},
		checkErrs: map[string]error{"item/p/7": &ReplayError{Event: "e1"}},
	}
	n := &recordingNotifier{}
	var out, errOut bytes.Buffer
	if err := MovePinned(ctx, m, failingLog{}, n, "0.5.0", func() time.Time { return moveNow }, &out, &errOut); err != nil {
		t.Fatalf("a failed record stopped the start: %v", err)
	}
	if !strings.Contains(out.String(), "can't move item/p/7 from build 0.4.0 to 0.5.0") || !strings.Contains(out.String(), "moved item/p/42 from 0.4.0 to 0.5.0") {
		t.Fatalf("stdout %q", out.String())
	}
	for _, w := range []string{
		"agent-loop server start: warning: recording the refused move of item/p/7, so the owner isn't notified: disk full",
		"agent-loop server start: warning: recording the move of item/p/42: disk full",
	} {
		if !strings.Contains(errOut.String(), w) {
			t.Errorf("stderr %q lacks %q", errOut.String(), w)
		}
	}
	if len(n.sent) != 0 || !reflect.DeepEqual(m.moved, []string{"item/p/42@run-item/p/42->0.5.0"}) {
		t.Fatalf("notifications %+v, moved %v", n.sent, m.moved)
	}
}

// TestFR12AC5_WorkflowThatChangedOnItsOldBuildIsMovedBack: a worker of the
// old build that still runs can add to the history between the check and
// the override. The history is checked again after the override; when the
// added part doesn't replay, the workflow is moved back to its build and
// refused as if the first check had failed. When the move back fails too,
// it is refused all the same (printed, logged, notified once) and stays
// pinned to the new build, and every later start tries to move it back
// until that works. When it can't be checked again, the move stands, with
// a warning (work plan #530 D8).
func TestFR12AC5_WorkflowThatChangedOnItsOldBuildIsMovedBack(t *testing.T) {
	db := openMoveDB(t)
	ctx := context.Background()
	m := &fakeMover{
		pinned: []PinnedWorkflow{
			pinnedOn("item/p/7", "ItemWorkflow", "0.4.0"),
			pinnedOn("item/p/8", "ItemWorkflow", "0.4.0"),
			pinnedOn("item/p/9", "ItemWorkflow", "0.4.0"),
			pinnedOn("item/p/42", "ItemWorkflow", "0.4.0"),
		},
		recheck: map[string]error{
			"item/p/7": &ReplayError{Event: "e-late"},
			"item/p/8": &ReplayError{Event: "e-late"},
			"item/p/9": errors.New("history unavailable"),
		},
		moveErrs: map[string]error{"item/p/8->0.4.0": errors.New("override denied")},
	}
	n := &recordingNotifier{}
	var out, errOut bytes.Buffer
	if err := MovePinned(ctx, m, db, n, "0.5.0", func() time.Time { return moveNow }, &out, &errOut); err != nil {
		t.Fatal(err)
	}
	wantMoved := []string{
		"item/p/7@run-item/p/7->0.5.0", "item/p/7@run-item/p/7->0.4.0",
		"item/p/8@run-item/p/8->0.5.0",
		"item/p/9@run-item/p/9->0.5.0",
		"item/p/42@run-item/p/42->0.5.0",
	}
	if !reflect.DeepEqual(m.moved, wantMoved) || !reflect.DeepEqual(m.rechecked, []string{"item/p/7", "item/p/8", "item/p/9", "item/p/42"}) {
		t.Fatalf("moved %v, rechecked %v", m.moved, m.rechecked)
	}
	wantOut := "can't move item/p/7 from build 0.4.0 to 0.5.0: its history doesn't replay on 0.5.0: e-late. To continue the item from its last completed stage, run agent-loop restart item/p/7. To abort it, run agent-loop item abort --project p 7.\n" +
		"can't move item/p/8 from build 0.4.0 to 0.5.0: its history doesn't replay on 0.5.0: e-late. It is still pinned to 0.5.0, because moving it back to 0.4.0 failed (override denied); the next start tries again. To continue the item from its last completed stage, run agent-loop restart item/p/8. To abort it, run agent-loop item abort --project p 8.\n" +
		"moved item/p/9 from 0.4.0 to 0.5.0\n" +
		"moved item/p/42 from 0.4.0 to 0.5.0\n"
	if out.String() != wantOut {
		t.Fatalf("stdout:\n%s\nwant:\n%s", out.String(), wantOut)
	}
	if w := "agent-loop server start: warning: can't check item/p/9 again after moving it to build 0.5.0: history unavailable"; !strings.Contains(errOut.String(), w) {
		t.Errorf("stderr %q lacks %q", errOut.String(), w)
	}
	if len(n.sent) != 2 || n.sent[0].Item != "7" || n.sent[1].Item != "8" || !strings.Contains(n.sent[1].Message, "still pinned to 0.5.0") {
		t.Fatalf("notifications %+v, want one each for items 7 and 8", n.sent)
	}
	if got := logLines(t, db, "p", "7"); !reflect.DeepEqual(got, []string{"build_move_refused: stays on build 0.4.0: e-late"}) {
		t.Fatalf("log of 7: %q", got)
	}
	if got := logLines(t, db, "p", "8"); !reflect.DeepEqual(got, []string{"build_move_refused: still pinned to build 0.5.0, which can't replay it, until it is moved back to 0.4.0: e-late"}) {
		t.Fatalf("log of 8: %q", got)
	}

	// The next start lists item 8 on 0.5.0 and tries the move back again;
	// it fails once more, then works. Item 42, moved, stays.
	next := func(moveErr error) *fakeMover {
		return &fakeMover{
			pinned:   []PinnedWorkflow{pinnedOn("item/p/8", "ItemWorkflow", "0.5.0"), pinnedOn("item/p/42", "ItemWorkflow", "0.5.0")},
			moveErrs: map[string]error{"item/p/8->0.4.0": moveErr},
		}
	}
	m2 := next(errors.New("still denied"))
	out.Reset()
	errOut.Reset()
	if err := MovePinned(ctx, m2, db, n, "0.5.0", func() time.Time { return moveNow.Add(time.Hour) }, &out, &errOut); err != nil {
		t.Fatal(err)
	}
	if w := "agent-loop server start: warning: can't move item/p/8 back to build 0.4.0: still denied. It stays pinned to build 0.5.0, which can't replay it; the next start tries again."; !strings.Contains(errOut.String(), w) || out.Len() != 0 || len(m2.moved) != 0 {
		t.Fatalf("second start: stdout %q, stderr %q, moved %v", out.String(), errOut.String(), m2.moved)
	}
	m3 := next(nil)
	if err := MovePinned(ctx, m3, db, n, "0.5.0", func() time.Time { return moveNow.Add(2 * time.Hour) }, &out, &errOut); err != nil {
		t.Fatal(err)
	}
	if want := "moved item/p/8 back from 0.5.0 to 0.4.0, since its history doesn't replay on 0.5.0. To continue the item from its last completed stage, run agent-loop restart item/p/8. To abort it, run agent-loop item abort --project p 8.\n"; out.String() != want || !reflect.DeepEqual(m3.moved, []string{"item/p/8@run-item/p/8->0.4.0"}) {
		t.Fatalf("third start: stdout %q, moved %v", out.String(), m3.moved)
	}
	if len(n.sent) != 2 || len(logLines(t, db, "p", "8")) != 1 {
		t.Fatalf("the move back notified or logged again: %+v", n.sent)
	}
	// A run on the server's build whose refusals can't be read is a
	// warning.
	errOut.Reset()
	if err := MovePinned(ctx, next(nil), failingLog{}, n, "0.5.0", time.Now, &out, &errOut); err != nil {
		t.Fatal(err)
	}
	if w := "agent-loop server start: warning: can't read the refused moves of item/p/8: disk full"; !strings.Contains(errOut.String(), w) {
		t.Fatalf("stderr %q lacks %q", errOut.String(), w)
	}
}

// iterator is a mock history iterator over events.
func iterator(events []*historypb.HistoryEvent) *mocks.HistoryEventIterator {
	it := &mocks.HistoryEventIterator{}
	for _, e := range events {
		it.On("HasNext").Return(true).Once()
		it.On("Next").Return(e, nil).Once()
	}
	it.On("HasNext").Return(false).Once()
	return it
}

// optionsUpdated is the event an override adds to a history.
func optionsUpdated(id int64) *historypb.HistoryEvent {
	return &historypb.HistoryEvent{EventId: id, EventType: enumspb.EVENT_TYPE_WORKFLOW_EXECUTION_OPTIONS_UPDATED,
		Attributes: &historypb.HistoryEvent_WorkflowExecutionOptionsUpdatedEventAttributes{WorkflowExecutionOptionsUpdatedEventAttributes: &historypb.WorkflowExecutionOptionsUpdatedEventAttributes{}}}
}

// TestFR12AC5_TemporalMoverReplaysTheRunItMoves: the Temporal mover reads
// the listed run's history, replays it, names the item whose log the move
// goes in and the last event it checked, and moves that same run. After
// the override it reads the history again: with the override's event
// right after the checked ones nothing is replayed; with events between
// them (or no such event), the history is replayed again, and a part that
// doesn't replay is a ReplayError (work plan #530 D8).
func TestFR12AC5_TemporalMoverReplaysTheRunItMoves(t *testing.T) {
	ctx := context.Background()
	h := loadHistory(t, "item_claim_to_merge.json")
	checked := h.Events[:cutAtTask(t, h, 4)]
	last := checked[len(checked)-1].GetEventId()
	c := &mocks.Client{}
	c.On("GetWorkflowHistory", mock.Anything, "item/p/42", "run-item/p/42", false, mock.Anything).Return(iterator(checked)).Once()
	c.On("UpdateWorkflowExecutionOptions", mock.Anything, mock.MatchedBy(func(r client.UpdateWorkflowExecutionOptionsRequest) bool {
		return r.WorkflowId == "item/p/42" && r.RunId == "run-item/p/42"
	})).Return(client.WorkflowExecutionOptions{}, nil).Once()
	c.On("GetWorkflowHistory", mock.Anything, "item/p/42", "run-item/p/42", false, mock.Anything).
		Return(iterator(append(append([]*historypb.HistoryEvent{}, checked...), optionsUpdated(last+1)))).Once()
	m := TemporalMover{Client: c}
	w := pinnedOn("item/p/42", "ItemWorkflow", "0.4.0")
	ck, err := m.Check(ctx, w)
	if err != nil || ck != (Checked{Events: last, Item: "42"}) {
		t.Fatalf("check: %+v, %v", ck, err)
	}
	if err := m.Move(ctx, w, "0.5.0"); err != nil {
		t.Fatalf("move: %v", err)
	}
	if again, err := m.Recheck(ctx, w, ck); again || err != nil {
		t.Fatalf("recheck with nothing added: replayed %v, %v; want no replay", again, err)
	}
	c.AssertExpectations(t)

	// The old build ran two more tasks before the override.
	later := h.Events[:cutAtTask(t, h, 6)]
	c = &mocks.Client{}
	c.On("GetWorkflowHistory", mock.Anything, "item/p/42", "run-item/p/42", false, mock.Anything).Return(iterator(later)).Once()
	if again, err := (TemporalMover{Client: c}).Recheck(ctx, w, ck); !again || err != nil {
		t.Fatalf("recheck with events added: replayed %v, %v; want a passing replay", again, err)
	}
	renamed := loadHistory(t, "item_claim_to_merge.json")
	renamed.Events = renamed.Events[:cutAtTask(t, renamed, 6)]
	found := false
	for _, e := range renamed.Events[len(checked):] {
		if a := e.GetActivityTaskScheduledEventAttributes(); a != nil {
			a.ActivityType.Name = "Renamed"
			found = true
			break
		}
	}
	if !found {
		t.Fatal("no activity after the checked events")
	}
	c = &mocks.Client{}
	c.On("GetWorkflowHistory", mock.Anything, "item/p/42", "run-item/p/42", false, mock.Anything).Return(iterator(renamed.Events)).Once()
	var re *ReplayError
	if again, err := (TemporalMover{Client: c}).Recheck(ctx, w, ck); !again || !errors.As(err, &re) {
		t.Fatalf("recheck with a diverging part: replayed %v, %v; want a ReplayError", again, err)
	}

	bad := &mocks.HistoryEventIterator{}
	bad.On("HasNext").Return(true).Once()
	bad.On("Next").Return(nil, errors.New("unavailable")).Once()
	c = &mocks.Client{}
	c.On("GetWorkflowHistory", mock.Anything, "item/p/42", "run-item/p/42", false, mock.Anything).Return(bad).Once()
	if _, err := (TemporalMover{Client: c}).Check(ctx, w); err == nil || errors.As(err, &re) {
		t.Fatalf("history error: %v, want a plain error, not a replay refusal", err)
	}
}

// TestFR12AC5_MoveGoesInTheMintsLog: a mint's move goes in the log of the
// mint ID its NextMintID activity returned, and a materialise workflow's
// in the log of the mint ID in its input; with no mint ID in the history
// yet, the move names no log (work plan #530 D1).
func TestFR12AC5_MoveGoesInTheMintsLog(t *testing.T) {
	mint := loadHistory(t, "mint_run_id_per_execution.json")
	if got := logItem("MintWorkflow", "mint/p", mint); got != "mint-1" {
		t.Errorf("mint: %q, want mint-1", got)
	}
	if got := logItem("MintWorkflow", "mint/p", &historypb.History{Events: mint.Events[:6]}); got != "" {
		t.Errorf("mint before its ID: %q, want none", got)
	}
	plan := loadHistory(t, "plan_fix_to_done.json")
	var in MaterialiseInput
	if err := converter.GetDefaultDataConverter().FromPayloads(plan.Events[0].GetWorkflowExecutionStartedEventAttributes().GetInput(), &in); err != nil || in.Plan.MintID == "" {
		t.Fatalf("plan input %+v, %v", in, err)
	}
	if got := logItem("MaterialiseWorkflow", "plan/p/k", plan); got != in.Plan.MintID {
		t.Errorf("materialise: %q, want %q", got, in.Plan.MintID)
	}
	if got := logItem("ItemWorkflow", "item/p/42", nil); got != "42" {
		t.Errorf("item: %q, want 42", got)
	}
	if got := logItem("MaterialiseWorkflow", "plan/p/k", &historypb.History{}); got != "" {
		t.Errorf("empty history: %q", got)
	}
}

// TestFR12AC5_ListPinnedKeepsDescribeFailuresApart: a workflow that can't
// be described is returned as a failure next to the pinned ones, so
// server start can warn about it and move the others; a failed list is
// the error (work plan #530 D5).
func TestFR12AC5_ListPinnedKeepsDescribeFailuresApart(t *testing.T) {
	c := &mocks.Client{}
	c.On("ListWorkflow", mock.Anything, mock.Anything).Return(&workflowservice.ListWorkflowExecutionsResponse{
		Executions: []*workflowpb.WorkflowExecutionInfo{
			{Execution: &commonpb.WorkflowExecution{WorkflowId: "item/p/7", RunId: "r7"}, Type: &commonpb.WorkflowType{Name: "ItemWorkflow"}},
			{Execution: &commonpb.WorkflowExecution{WorkflowId: "item/p/8", RunId: "r8"}, Type: &commonpb.WorkflowType{Name: "ItemWorkflow"}},
		},
	}, nil).Once()
	c.On("DescribeWorkflowExecution", mock.Anything, "item/p/7", "r7").Return(nil, errors.New("deadline exceeded")).Once()
	c.On("DescribeWorkflowExecution", mock.Anything, "item/p/8", "r8").Return(&workflowservice.DescribeWorkflowExecutionResponse{
		WorkflowExecutionInfo: &workflowpb.WorkflowExecutionInfo{Status: enumspb.WORKFLOW_EXECUTION_STATUS_RUNNING,
			VersioningInfo: &workflowpb.WorkflowExecutionVersioningInfo{Behavior: enumspb.VERSIONING_BEHAVIOR_PINNED,
				DeploymentVersion: &deploymentpb.WorkerDeploymentVersion{DeploymentName: DeploymentName, BuildId: "0.4.0"}}},
	}, nil).Once()
	pinned, failed, err := ListPinned(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(pinned, []PinnedWorkflow{{WorkflowID: "item/p/8", Type: "ItemWorkflow", BuildID: "0.4.0", RunID: "r8"}}) {
		t.Fatalf("pinned %+v", pinned)
	}
	if len(failed) != 1 || failed[0].WorkflowID != "item/p/7" || failed[0].RunID != "r7" || failed[0].Err == nil {
		t.Fatalf("failed %+v", failed)
	}
	c = &mocks.Client{}
	c.On("ListWorkflow", mock.Anything, mock.Anything).Return(nil, errors.New("unavailable")).Once()
	if _, _, err := ListPinned(context.Background(), c); err == nil {
		t.Fatal("list error: want an error")
	}
}

// TestFR12AC5_EachRunIsRefusedOnItsOwn: a later run of the same workflow
// ID (a continue-as-new run, or a new claim or mint) refused for the same
// builds is a refusal of its own: printed, logged and notified once. When
// its move back fails, the next start finds that run's refusal and moves
// it back (work plan #530 D2, D8, review R8).
func TestFR12AC5_EachRunIsRefusedOnItsOwn(t *testing.T) {
	db := openMoveDB(t)
	ctx := context.Background()
	run := func(id string) PinnedWorkflow {
		return PinnedWorkflow{WorkflowID: "item/p/7", Type: "ItemWorkflow", BuildID: "0.4.0", RunID: id}
	}
	n := &recordingNotifier{}
	var out, errOut bytes.Buffer
	// The first run is refused at the check.
	m1 := &fakeMover{pinned: []PinnedWorkflow{run("r1")}, checkErrs: map[string]error{"item/p/7": &ReplayError{Event: "e1"}}}
	if err := MovePinned(ctx, m1, db, n, "0.5.0", func() time.Time { return moveNow }, &out, &errOut); err != nil {
		t.Fatal(err)
	}
	// The second run is moved, fails its recheck, and can't be moved back.
	m2 := &fakeMover{
		pinned:   []PinnedWorkflow{run("r2")},
		recheck:  map[string]error{"item/p/7": &ReplayError{Event: "e2"}},
		moveErrs: map[string]error{"item/p/7->0.4.0": errors.New("override denied")},
	}
	if err := MovePinned(ctx, m2, db, n, "0.5.0", func() time.Time { return moveNow.Add(time.Hour) }, &out, &errOut); err != nil {
		t.Fatal(err)
	}
	if len(n.sent) != 2 || n.sent[0].Key == n.sent[1].Key || !strings.Contains(n.sent[1].Message, "still pinned to 0.5.0") {
		t.Fatalf("notifications %+v, want one per run with keys of their own", n.sent)
	}
	want := []string{
		"build_move_refused: stays on build 0.4.0: e1",
		"build_move_refused: still pinned to build 0.5.0, which can't replay it, until it is moved back to 0.4.0: e2",
	}
	if got := logLines(t, db, "p", "7"); !reflect.DeepEqual(got, want) {
		t.Fatalf("log of 7: %q, want %q", got, want)
	}
	// The next start lists the second run on 0.5.0 and moves it back.
	on5 := run("r2")
	on5.BuildID = "0.5.0"
	m3 := &fakeMover{pinned: []PinnedWorkflow{on5}}
	out.Reset()
	if err := MovePinned(ctx, m3, db, n, "0.5.0", func() time.Time { return moveNow.Add(2 * time.Hour) }, &out, &errOut); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(m3.moved, []string{"item/p/7@r2->0.4.0"}) || !strings.HasPrefix(out.String(), "moved item/p/7 back from 0.5.0 to 0.4.0") || len(n.sent) != 2 {
		t.Fatalf("third start: moved %v, stdout %q, notifications %d", m3.moved, out.String(), len(n.sent))
	}
}
