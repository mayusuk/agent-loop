package workflows

import (
	"context"
	"errors"
	"slices"
	"testing"

	"go.temporal.io/sdk/temporal"

	"github.com/mayusuk/agent-loop/internal/adapters/fake"
	"github.com/mayusuk/agent-loop/internal/core"
	"github.com/mayusuk/agent-loop/internal/ports"
)

// brokenTracker fails Item for the items in broken, like a tracker outage.
type brokenTracker struct {
	ports.WorkTracker
	broken map[ports.ItemRef]error
}

func (b brokenTracker) Item(ctx context.Context, ref ports.ItemRef) (ports.Item, error) {
	if err := b.broken[ref]; err != nil {
		return ports.Item{}, err
	}
	return b.WorkTracker.Item(ctx, ref)
}

func (h *harness) newItem(title string) ports.ItemRef {
	h.t.Helper()
	ref, err := h.f.NewItem(fake.Owner, title, "")
	if err != nil {
		h.t.Fatal(err)
	}
	return ref
}

func (h *harness) planTasks(items ...ports.ItemRef) (bool, error) {
	req := PlanTasksRequest{}
	for _, it := range items {
		req.Items = append(req.Items, string(it))
	}
	return h.a.PlanTasks(context.Background(), req)
}

// FR-17 AC10, work plan #160 D3, review R4: the task items count as closed
// however they were closed (completed or not planned); one open item, among
// closed ones, keeps the tracking item open.
func TestFR17AC10_PlanTasksCountsEveryCloseReason(t *testing.T) {
	h := newHarness(t)
	done, notPlanned, open := h.newItem("done"), h.newItem("not planned"), h.newItem("open")
	if err := h.f.CloseItem(fake.Owner, done, ports.CloseCompleted); err != nil {
		t.Fatal(err)
	}
	if err := h.f.CloseItem(fake.Owner, notPlanned, ports.CloseNotDone); err != nil {
		t.Fatal(err)
	}
	if all, err := h.planTasks(done, notPlanned); err != nil || !all {
		t.Fatalf("two closed items: %v, %v, want true", all, err)
	}
	if all, err := h.planTasks(done, open, notPlanned); err != nil || all {
		t.Fatalf("one open item: %v, %v, want false", all, err)
	}
	if all, err := h.planTasks(); err != nil || !all {
		t.Fatalf("no items: %v, %v", all, err)
	}
}

// FR-17 AC10, work plan #160 D3, review R4: an item the tracker can't read
// is an error, so the tracking item is not closed (the activity is retried).
func TestFR17AC10_PlanTasksTrackerErrorIsAnError(t *testing.T) {
	h := newHarness(t)
	done, other := h.newItem("done"), h.newItem("other")
	for _, it := range []ports.ItemRef{done, other} {
		if err := h.f.CloseItem(fake.Owner, it, ports.CloseCompleted); err != nil {
			t.Fatal(err)
		}
	}
	boom := ports.ErrPermission
	h.a.Tracker = brokenTracker{WorkTracker: h.a.Tracker, broken: map[ports.ItemRef]error{other: boom}}
	all, err := h.planTasks(done, other)
	if !errors.Is(err, boom) || all {
		t.Fatalf("PlanTasks = %v, %v, want the tracker's error", all, err)
	}
}

// FR-17 AC10, work plan #160 D7, review R7: a task item that no longer
// exists (deleted or moved) counts as closed, so one missing item can't
// stall the watch for good; the others still decide.
func TestFR17AC10_PlanTasksMissingItemCountsAsClosed(t *testing.T) {
	h := newHarness(t)
	done, open := h.newItem("done"), h.newItem("open")
	if err := h.f.CloseItem(fake.Owner, done, ports.CloseCompleted); err != nil {
		t.Fatal(err)
	}
	gone := ports.ItemRef("99999")
	if all, err := h.planTasks(done, gone); err != nil || !all {
		t.Fatalf("a missing item: %v, %v, want true", all, err)
	}
	if all, err := h.planTasks(gone, open); err != nil || all {
		t.Fatalf("a missing and an open item: %v, %v, want false", all, err)
	}
}

// FR-17 AC10: CloseTracking closes the tracking item as completed, and
// again with the same key changes nothing.
func TestFR17AC10_CloseTrackingClosesAsCompleted(t *testing.T) {
	h := newHarness(t)
	tr := h.newItem("tracking")
	req := CloseTrackingRequest{Action: core.CloseTracking{Key: "k", Tracking: string(tr)}}
	for i := 0; i < 2; i++ {
		if err := h.a.CloseTracking(context.Background(), req); err != nil {
			t.Fatal(err)
		}
	}
	it, err := h.a.Tracker.Item(context.Background(), tr)
	if err != nil || it.CloseReason != ports.CloseCompleted {
		t.Fatalf("tracking item = %+v, %v", it, err)
	}
}

// loopRecords counts the loop identity's records with key in a change's
// conversation.
func (h *harness) changeComments(ch ports.ChangeRef, key string) int {
	h.t.Helper()
	recs, err := h.f.Replies(ch, ports.ThreadRef(ch))
	if err != nil {
		h.t.Fatal(err)
	}
	n := 0
	for _, r := range recs {
		if string(r.Key) == key && r.Author.ID == fake.Loop.ID {
			n++
		}
	}
	return n
}

// FR-17 AC9, work plan #160 D2, D6: an abandon is recorded as a loop
// comment on the proposal and on the tracking item, once each however often
// it is retried; the tracking item stays open. A reject writes nothing.
func TestFR17AC9_CommentPlanRecordsTheAbandonOnProposalAndTracking(t *testing.T) {
	h := mintHarness(t)
	prop, tr := h.lostRun()
	plan := core.PlanState{PlanKey: "003-auth", Proposal: string(prop)}
	wf := PlanWorkflowID("p", "003-auth")
	act := core.RecordPlan{Key: "plan/p/003-auth:record:abandoned", Event: core.PlanRecordAbandoned, Proposal: string(prop)}
	for i := 0; i < 2; i++ {
		if err := h.a.CommentPlan(context.Background(), PlanCommentRequest{Plan: plan, Action: act, WorkflowID: wf}); err != nil {
			t.Fatal(err)
		}
	}
	if n := h.changeComments(prop, act.Key+":proposal"); n != 1 {
		t.Fatalf("loop comments on the proposal = %d, want 1", n)
	}
	recs, err := h.a.Tracker.FindRecords(context.Background(), tr, ports.RecordStatus)
	if err != nil || len(recs) != 1 || string(recs[0].Key) != act.Key+":tracking" {
		t.Fatalf("records on the tracking item = %+v, %v, want one", recs, err)
	}
	if it, err := h.a.Tracker.Item(context.Background(), tr); err != nil || it.CloseReason != ports.CloseOpen {
		t.Fatalf("tracking item = %+v, %v: it stays open", it, err)
	}

	rej := core.RecordPlan{Key: "k:rejected", Event: core.PlanRecordRejected, Proposal: string(prop)}
	if err := h.a.CommentPlan(context.Background(), PlanCommentRequest{Plan: plan, Action: rej}); err != nil {
		t.Fatal(err)
	}
	if n := h.changeComments(prop, "k:rejected:proposal"); n != 0 {
		t.Fatalf("a reject wrote %d comments", n)
	}
}

// FR-17 AC9: a plan with no tracking item is recorded on its proposal only.
func TestFR17AC9_CommentPlanWithoutTrackingItemCommentsOnProposal(t *testing.T) {
	h := mintHarness(t)
	prop := h.propose("003-auth", threeTaskPlan("plans/003-auth", "003-auth", string(h.newItem("ext"))))
	act := core.RecordPlan{Key: "k", Event: core.PlanRecordAbandoned, Proposal: string(prop)}
	if err := h.a.CommentPlan(context.Background(), PlanCommentRequest{Plan: core.PlanState{PlanKey: "003-auth"}, Action: act}); err != nil {
		t.Fatal(err)
	}
	if n := h.changeComments(prop, "k:proposal"); n != 1 {
		t.Fatalf("loop comments on the proposal = %d", n)
	}
	if err := h.a.CommentPlan(context.Background(), PlanCommentRequest{Plan: core.PlanState{PlanKey: "x"}, Action: core.RecordPlan{Key: "k2", Event: core.PlanRecordAbandoned, Proposal: "404404"}}); !errors.Is(err, ports.ErrNotFound) {
		t.Fatalf("an unknown proposal: %v, want ErrNotFound", err)
	}
}

// createFailsTracker creates the tracking item, then reports a failure.
type createFailsTracker struct{ ports.WorkTracker }

func (c createFailsTracker) CreateItem(ctx context.Context, n ports.NewItem, key ports.IdemKey) (ports.ItemRef, error) {
	ref, err := c.WorkTracker.CreateItem(ctx, n, key)
	if err == nil && slices.Contains(n.Markers, ports.MarkerPlan) {
		return ref, ports.ErrPermission
	}
	return ref, err
}

// lostRun is a materialise run that created the tracking item and then
// was lost, so nothing reported the item (work plan #160 D6, review R5).
func (h *harness) lostRun() (prop ports.ChangeRef, tracking ports.ItemRef) {
	h.t.Helper()
	prop = h.propose("003-auth", threeTaskPlan("plans/003-auth", "003-auth", string(h.newItem("ext"))))
	if err := h.f.MergeChange(fake.Owner, prop); err != nil {
		h.t.Fatal(err)
	}
	real := h.a.Tracker
	h.a.Tracker = createFailsTracker{real}
	if _, err := h.materialise("003-auth", prop); err == nil {
		h.t.Fatal("the run was not lost")
	}
	h.a.Tracker = real
	for _, it := range h.loopItems() {
		if slices.Contains(it.Markers, ports.MarkerPlan) {
			tracking = it.Ref
		}
	}
	if tracking == "" {
		h.t.Fatal("the lost run created no tracking item")
	}
	return prop, tracking
}

// FR-17 AC9, work plan #160 D6, review R5: a run lost after it created the
// tracking item reports nothing, and the abandon finds the item by the key
// the create used: it comments on it and leaves it open. One comment,
// however often it is retried.
func TestFR17AC9_AbandonFindsTheTrackingItemOfALostRunByKey(t *testing.T) {
	h := mintHarness(t)
	prop, tracking := h.lostRun()
	plan := core.PlanState{PlanKey: "003-auth", Proposal: string(prop)}
	act := core.RecordPlan{Key: "k", Event: core.PlanRecordAbandoned, Proposal: string(prop)}
	req := PlanCommentRequest{Plan: plan, Action: act, WorkflowID: PlanWorkflowID("p", "003-auth")}
	for i := 0; i < 2; i++ {
		if err := h.a.CommentPlan(context.Background(), req); err != nil {
			t.Fatal(err)
		}
	}
	recs, err := h.a.Tracker.FindRecords(context.Background(), tracking, ports.RecordStatus)
	if err != nil || len(recs) != 1 || string(recs[0].Key) != "k:tracking" {
		t.Fatalf("records on the tracking item = %+v, %v, want one", recs, err)
	}
	if it, err := h.a.Tracker.Item(context.Background(), tracking); err != nil || it.CloseReason != ports.CloseOpen {
		t.Fatalf("tracking item = %+v, %v: it stays open", it, err)
	}
	if n := h.changeComments(prop, "k:proposal"); n != 1 {
		t.Fatalf("loop comments on the proposal = %d, want 1", n)
	}
}

// FR-17 AC9, review R5: a plan whose run created no tracking item gets the
// comment on its proposal only, and the lookup creates nothing.
func TestFR17AC9_AbandonWithNoTrackingItemFoundCommentsOnProposalOnly(t *testing.T) {
	h := mintHarness(t)
	prop := h.propose("003-auth", threeTaskPlan("plans/003-auth", "003-auth", string(h.newItem("ext"))))
	before := len(h.loopItems())
	act := core.RecordPlan{Key: "k", Event: core.PlanRecordAbandoned, Proposal: string(prop)}
	req := PlanCommentRequest{Plan: core.PlanState{PlanKey: "003-auth"}, Action: act, WorkflowID: PlanWorkflowID("p", "003-auth")}
	if err := h.a.CommentPlan(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if n := h.changeComments(prop, "k:proposal"); n != 1 {
		t.Fatalf("loop comments on the proposal = %d, want 1", n)
	}
	if got := len(h.loopItems()); got != before {
		t.Fatalf("the abandon created %d items", got-before)
	}
}

// notFoundCommentTracker finds the item, then reports it gone when the loop
// comments on it: deleted or moved between the lookup and the comment.
type notFoundCommentTracker struct{ ports.WorkTracker }

func (n notFoundCommentTracker) Comment(context.Context, ports.ItemRef, ports.Record, ports.UntrustedText, ports.IdemKey) (ports.CommentRef, error) {
	return "", ports.ErrNotFound
}

// FR-17 AC9, review R11, #236 R2: a tracking item the lost-run lookup finds
// but the tracker then no longer has (deleted or moved) is nothing left to
// record on: the call succeeds, and the proposal still gets its comment, so
// the abandon is recorded and the workflow isn't held by an endless retry.
func TestFR17AC9_AbandonSkipsADeletedTrackingItem(t *testing.T) {
	h := mintHarness(t)
	prop, _ := h.lostRun()
	h.a.Tracker = notFoundCommentTracker{h.a.Tracker}
	act := core.RecordPlan{Key: "k", Event: core.PlanRecordAbandoned, Proposal: string(prop)}
	req := PlanCommentRequest{Plan: core.PlanState{PlanKey: "003-auth"}, Action: act, WorkflowID: PlanWorkflowID("p", "003-auth")}
	if err := h.a.CommentPlan(context.Background(), req); err != nil {
		t.Fatalf("CommentPlan with a tracking item the tracker lacks: %v, want nil", err)
	}
	if n := h.changeComments(prop, "k:proposal"); n != 1 {
		t.Fatalf("loop comments on the proposal = %d, want 1", n)
	}
}

// work plan #216 D1, #238 R6: a failure creating the tracking item stops the
// run after every task item is finished, so every one is in the details.
func TestFR17AC7_TrackingFailureReportsEveryTaskItem(t *testing.T) {
	h := mintHarness(t)
	prop := h.propose("004-pay", threeTaskPlan("plans/004-pay", "004-pay", string(h.newItem("ext2"))))
	if err := h.f.MergeChange(fake.Owner, prop); err != nil {
		t.Fatal(err)
	}
	h.a.Tracker = createFailsTracker{h.a.Tracker}
	_, err := h.materialise("004-pay", prop)
	var ae *temporal.ApplicationError
	var done []string
	if !errors.As(err, &ae) || ae.Type() != LabelledErrorType || ae.Details(&done) != nil {
		t.Fatalf("err = %v, want a %s error with details", err, LabelledErrorType)
	}
	if len(done) != 3 {
		t.Fatalf("details list %v, want all 3 task items", done)
	}
	for _, ref := range done {
		if _, err := h.a.Tracker.Item(context.Background(), ports.ItemRef(ref)); err != nil {
			t.Errorf("reported item %s: %v", ref, err)
		}
	}
}
