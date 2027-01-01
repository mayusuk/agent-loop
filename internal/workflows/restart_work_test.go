package workflows

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/mock"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/workflow"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/internal/adapters/fake"
	"github.com/mayusuk/agent-loop/internal/core"
	"github.com/mayusuk/agent-loop/internal/ports"
)

// The project's side of a restart of an item or plan (FR-12 AC5,
// TECHNICAL-SPEC §6.3 "Restart", #704): the API ended the stuck run and sends
// SignalRestart.

// stuckItem is the state of a project whose item's run is stuck in a stage,
// with an agent-run slot, and the signal that its owner restarted it.
func (w *wfHarness) stuckItem(item ports.ItemRef) (*ProjectState, RestartSignal) {
	w.t.Helper()
	id := "item/p/" + string(item)
	// The stuck run takes signals and never reads them.
	w.env.OnSignalExternalWorkflow(mock.Anything, id, "", SignalEvent, mock.Anything).Return(nil).Maybe()
	// It polled until now, so it hears of what people do from here on.
	_, tracker, err := w.a.Tracker.Changes(context.Background(), "")
	w.must(err)
	_, host, err := w.a.Host.Changes(context.Background(), "")
	w.must(err)
	return &ProjectState{
		Cursors: Cursors{Tracker: tracker, Host: host},
		Daily:   core.DailyCount{Day: w.f.Now().UTC().Format(time.DateOnly)},
		Items:   map[string]RunningItem{string(item): {WorkflowID: id, Claim: 1}},
		Slots:   SlotState{Held: []Slot{{WorkflowID: id, Item: string(item), RunID: "r1", Token: "project/p#1"}}},
	}, RestartSignal{WorkflowID: id, RunID: "stuck"}
}

func (w *wfHarness) gaveBack(token string) bool {
	w.dep.mu.Lock()
	defer w.dep.mu.Unlock()
	return slices.ContainsFunc(w.dep.released, func(s SlotToken) bool { return s.Token == token })
}

// A restarted item continues from its last completed stage on the change it
// has: here it is implemented, so only its review runs before the merge. The
// lost run's slot is free at once, and nothing of the item runs for two minutes.
func TestFR12AC5_ARestartedItemContinuesOnItsChange(t *testing.T) {
	w := newWF(t)
	item := w.item()
	w.claimed(item)
	next := w.next
	ch := w.implemented(item)
	w.next = next // the workflow's handlers again
	w.must(w.f.SetGate(ch.Head, "ci", ports.GatePass))
	w.handle(contract.StageReview, approving())
	runs := len(w.rec.startTimes())
	st, sig := w.stuckItem(item)
	w.signalAt(time.Minute, SignalRestart, sig)
	w.at(time.Minute+time.Second, func() {
		pv := w.projectView(t)
		if len(pv.State.Slots.Held) != 0 || !w.gaveBack("project/p#1") || len(pv.State.Restarts) != 0 {
			t.Errorf("after the restart: slots %+v, restarts %+v", pv.State.Slots, pv.State.Restarts)
		}
		if _, ok := pv.State.Items[string(item)]; !ok {
			t.Error("the item's WIP slot is free while it runs again")
		}
	})
	w.at(time.Minute+heartbeatTimeout-time.Second, func() {
		if got := w.status(item); !slices.Equal(got, []string{"1:claim"}) {
			t.Errorf("records %v while the old handler can still live", got)
		}
	})
	end := w.runProjectFrom(st)
	if started, _ := w.rec.stages(); !slices.Equal(started[runs:], []contract.Stage{contract.StageReview}) {
		t.Errorf("stages started %v, want the review alone", started[runs:])
	}
	if got := w.status(item); !slices.Equal(got, []string{"1:claim", "2:claim:taken_up"}) {
		t.Errorf("records %v", got)
	}
	now, err := w.f.Host().Change(context.Background(), ch.Ref)
	if err != nil || now.State != ports.ChangeStateMerged || len(end.Items) != 0 {
		t.Errorf("change %+v, %v, project items %v; want it merged and the WIP free", now, err, end.Items)
	}
}

// An abort of a stuck item reaches its new run, which sets it aborted and
// starts nothing. Removing the label releases it, as after any abort.
func TestFR10AC7_AStuckItemIsAborted(t *testing.T) {
	w := newWF(t)
	item := w.item()
	w.claimed(item)
	w.reviewedChange(item)
	runs := len(w.rec.startTimes())
	st, sig := w.stuckItem(item)
	sig.Abort = true
	posted := w.comments()
	w.signalAt(time.Minute, SignalRestart, sig)
	w.at(20*time.Minute, func() {
		if got := w.status(item); !slices.Equal(got, []string{"1:claim", "2:claim:taken_up", "2:abort"}) {
			t.Errorf("records %v", got)
		}
		if !hasMarker(w.itemState(item), ports.MarkerAborted) || !hasMarker(w.itemState(item), ports.MarkerInProgress) {
			t.Errorf("markers %v", w.itemState(item).Markers)
		}
		w.must(w.f.SetMarker(fake.Owner, item, ports.MarkerAborted, false))
	})
	end := w.runProjectFrom(st)
	if got := posted.takenUp(t); !strings.Contains(got, "remove `aborted`") {
		t.Errorf("comment %q", got)
	}
	if s := w.rec.states(); s[len(s)-1] != core.StateReleased || len(w.rec.startTimes()) != runs || len(end.Items) != 0 {
		t.Errorf("states %v, %d new runs, items %v", s, len(w.rec.startTimes())-runs, end.Items)
	}
}

// A full pass can take the item up between the end of the stuck run and the
// signal. The newer run keeps what it holds, and gets the abort.
func TestFR12AC5_ALateRestartLeavesTheNewerRunAlone(t *testing.T) {
	for _, abort := range []bool{false, true} {
		w := newWF(t)
		item := w.item()
		plan := w.claimed(item)
		got := 0
		var after ProjectState
		w.standIn("ItemWorkflow", func(ctx workflow.Context, _ ItemInput) error {
			var s ItemSignal
			ok, _ := workflow.GetSignalChannel(ctx, SignalEvent).ReceiveWithTimeout(ctx, time.Hour, &s)
			if c, is := s.Event().(core.OwnerCommand); ok && is && c.Command == core.CommandAbort {
				got++
			}
			return nil
		})
		var st *ProjectState
		var sig RestartSignal
		w.env.RegisterWorkflowWithOptions(func(ctx workflow.Context) error {
			p := &projectWF{ctx: ctx, cfg: w.cfg, st: *st, childEnded: workflow.NewChannel(ctx)}
			if err := p.startItem(plan); err != nil {
				return err
			}
			p.restart(sig)
			after = p.st
			return workflow.Sleep(ctx, 2*time.Hour)
		}, workflow.RegisterOptions{Name: "late"})
		st, sig = w.stuckItem(item)
		sig.Abort = abort
		w.deployment()
		w.env.ExecuteWorkflow("late")
		w.must(w.env.GetWorkflowError())
		if len(after.Slots.Held) != 1 || len(after.Items) != 1 || len(after.Restarts) != 0 {
			t.Errorf("abort %v: state %+v, want the newer run's slot and item kept", abort, after)
		}
		if (got == 1) != abort {
			t.Errorf("abort %v: the newer run got %d aborts", abort, got)
		}
	}
}

// An item that was released while it was stuck has no claim to continue. Its
// WIP slot, its agent-run slot and its board row go, and nothing is written.
func TestFR12AC5_ARestartedItemWithNoClaimIsLetGo(t *testing.T) {
	w := newWF(t)
	item := w.item()
	w.claimed(item)
	_, err := w.a.PostStatus(context.Background(), StatusRequest{Item: string(item), Claim: 1, Action: core.PostStatus{
		Key: "item/p/" + string(item) + "#1:release:2", Event: contract.EventRelease, Reason: core.ReasonReleased}})
	w.must(err)
	w.must(w.f.SetMarker(fake.Loop, item, ports.MarkerInProgress, false))
	w.onBoard(item, core.StateInReview)
	before := w.itemState(item)
	st, sig := w.stuckItem(item)
	w.signalAt(time.Minute, SignalRestart, sig)
	w.at(time.Minute+time.Second, func() {
		pv := w.projectView(t)
		if len(pv.State.Items) != 0 || len(pv.State.Slots.Held) != 0 || len(pv.State.Restarts) != 0 || !w.gaveBack("project/p#1") || len(w.board()) != 0 {
			t.Errorf("state %+v, board %v", pv.State, w.board())
		}
	})
	w.runProjectFrom(st)
	if a := w.itemState(item); a.Version != before.Version {
		t.Errorf("the item was written: %+v", a)
	}
}

// A restarted item is looked at by name: one that was closed while it was stuck
// is in no list, and when the projection was deleted it has no board row
// either. Its claim still ends, and its labels go.
func TestFR12AC5_ARestartedItemIsFoundWithoutABoardRow(t *testing.T) {
	w := newWF(t)
	item := w.item()
	w.claimed(item)
	w.must(w.f.CloseItem(fake.Owner, item, ports.CloseNotDone))
	st, sig := w.stuckItem(item)
	w.signalAt(time.Minute, SignalRestart, sig)
	end := w.runProjectFrom(st)
	if got := w.status(item); !slices.Equal(got, []string{"1:claim", "2:claim:taken_up", "2:manual_action:item_closed"}) || hasMarker(w.itemState(item), ports.MarkerInProgress) || len(end.Items) != 0 {
		t.Errorf("records %v, markers %v, project items %v", got, w.itemState(item).Markers, end.Items)
	}
}

// While GitHub can't be read, the restart waits in the project's state, abort
// included, and a later pass finishes it.
func TestFR12AC5_ARestartOutlastsGitHubBeingDown(t *testing.T) {
	w := newWF(t)
	item := w.item()
	w.claimed(item)
	w.a.Tracker = &flakyTracker{WorkTracker: w.a.Tracker, failed: map[string]int{}, fails: 12}
	st, sig := w.stuckItem(item)
	sig.Abort = true
	w.signalAt(time.Second, SignalRestart, sig)
	w.at(100*time.Minute, func() {
		if got := w.status(item); !slices.Equal(got, []string{"1:claim", "2:claim:taken_up", "2:abort"}) {
			t.Errorf("records %v", got)
		}
		w.must(w.f.CloseItem(fake.Owner, item, ports.CloseNotDone)) // ends the workflow, and the test
	})
	w.runProjectFrom(st)
}

// stuckPlan materialises a plan as far as its first task, as a run that was
// stuck in state s did, and returns the project's state.
func stuckPlan(t *testing.T, s core.State, reason string) (*wfHarness, *ProjectState, RestartSignal) {
	t.Helper()
	w := newMaterialiseWF(t)
	w.handle(contract.StageMint, minter("003-auth", twoTaskPlan("plans/003-auth", "003-auth")))
	w.mintAt(time.Minute)
	st := w.runProject()
	prop := w.proposal()
	w.again()
	w.merge(fake.Owner, prop)
	down := true
	tr := w.a.Tracker
	w.a.Tracker = failTask{WorkTracker: tr, key: "login-ui", on: &down}
	_, _ = w.materialise("003-auth", prop) // stops at the second task
	w.a.Tracker = tr
	if n := len(w.loopItems()); n != 1 {
		t.Fatalf("loop items %d, want the first task alone", n)
	}
	w.planLeft(s, reason)
	p := st.Plans[0]
	p.State, p.Run = s, nil
	p.Labelled = []string{string(w.loopItems()[0].Ref)}
	st.Plans = []core.PlanState{p}
	return w, &st, RestartSignal{WorkflowID: "plan/p/003-auth", RunID: "stuck"}
}

// A stuck plan goes on from its saved state: the items it has aren't created
// again, a `ready` the owner took off one stays off, and materialise waits
// until the lost run can't write any more.
func TestFR12AC5_ARestartedPlanCreatesNothingTwice(t *testing.T) {
	w, st, sig := stuckPlan(t, core.StateMaterialising, "")
	held := w.loopItems()[0].Ref
	w.must(w.f.SetMarker(fake.Owner, held, ports.MarkerReady, false))
	at := w.recordMaterialise(nil)
	w.signalAt(time.Minute, SignalRestart, sig)
	w.at(time.Minute+heartbeatTimeout-time.Second, func() {
		if got := at.list(); len(got) != 0 {
			t.Errorf("materialise ran while the lost run could still write")
		}
		if pv := w.projectView(t); len(pv.State.Plans) != 1 || len(pv.State.Restarts) != 0 {
			t.Errorf("plans %v, restarts %v", planList(pv.State), pv.State.Restarts)
		}
	})
	end := w.runProjectFrom(st)
	if got := at.list(); !slices.Equal(got, []int{1}) {
		t.Errorf("materialise attempts %v, want one", got)
	}
	if its := w.loopItems(); len(its) != 3 || its[0].Ref != held || hasMarker(w.itemState(held), ports.MarkerReady) {
		t.Errorf("loop items %+v, want the first task as the owner left it, the second and the tracking item", its)
	}
	if len(end.Plans) != 0 {
		t.Errorf("plans %v, want the plan done", planList(end))
	}
}

// A stuck plan that waits for the owner's fix waits again, and hears of a fix
// that was merged while it was stuck, though the project had sent it.
func TestFR12AC5_ARestartedPlanHearsOfTheFix(t *testing.T) {
	w, st, sig := stuckPlan(t, core.StateMaterialiseEscalated, core.ReasonInvalidTaskList)
	files := twoTaskPlan("plans/003-auth", "003-auth")
	files["plans/003-auth/plan.md"] = "# Plan, fixed\n"
	w.newEnv()
	w.env.SetDetachedChildWait(false)
	at := w.recordMaterialise(nil)
	w.at(5*time.Minute, func() { w.fix(fake.Owner, "fix-1", files) })
	w.signalAt(20*time.Minute, SignalRestart, sig)
	w.runProjectFrom(st)
	if got := at.list(); !slices.Equal(got, []int{1}) {
		t.Errorf("materialise attempts %v, want one after the fix", got)
	}
	if n := len(w.loopItems()); n != 3 {
		t.Errorf("loop items %d, want 3", n)
	}
}

// What a restart does for each pair of a plan's row and the project's copy, of
// which the one with the later decision counts (TECHNICAL-SPEC §6.3 "Restart",
// work plan #704 D8). runs is how often materialise runs, and blocked whether
// mint is refused an hour later: by a plan that still waits for the owner, and
// by no other (FR-9 AC1).
func TestFR12AC5_ARestartedPlanUsesWhatIsNewest(t *testing.T) {
	const (
		none = core.State("")
		mat  = core.StateMaterialising
		esc  = core.StateMaterialiseEscalated
		done = core.StateMaterialised
		gone = core.StatePlanAbandoned
	)
	for _, tc := range []struct {
		row, own  core.State
		ownLater  bool
		runs      int
		blocked   bool
		untracked bool // the row is done and its tracking item is closed
	}{
		// The row is later, or as late: the lost run records each decision
		// before it tells the project.
		{row: mat, own: mat, runs: 1},
		{row: mat, own: esc, runs: 1}, // the fix was decided, the copy still waits
		{row: esc, own: mat, blocked: true},
		{row: esc, own: esc, blocked: true},
		{row: done, own: mat},
		{row: done, own: esc},
		{row: done, own: mat, untracked: true},
		{row: gone, own: mat},
		{row: gone, own: esc},
		// The project has no copy: a plan whose tasks are left, or a project
		// that lost its state.
		{row: mat, own: none, runs: 1},
		{row: esc, own: none, blocked: true},
		{row: done, own: none},
		{row: gone, own: none},
		// The row is behind, because a decision couldn't be written.
		{row: mat, own: mat, ownLater: true, runs: 1},
		{row: mat, own: esc, ownLater: true, blocked: true},
		{row: esc, own: mat, ownLater: true, runs: 1},
		{row: esc, own: esc, ownLater: true, blocked: true},
		{row: done, own: mat, ownLater: true, runs: 1},
		{row: gone, own: mat, ownLater: true, runs: 1},
		{row: gone, own: esc, ownLater: true, blocked: true},
		// The projection was deleted.
		{row: none, own: mat, runs: 1},
		{row: none, own: esc, blocked: true},
		{row: none, own: none},
	} {
		name := fmt.Sprintf("row %q, copy %q, copy later %v, tracking closed %v", tc.row, tc.own, tc.ownLater, tc.untracked)
		t.Run(name, func(t *testing.T) {
			w, st, sig := stuckPlan(t, tc.row, core.ReasonInvalidTaskList)
			prop := ports.ChangeRef(st.Plans[0].Proposal)
			if tc.row == done {
				rep, err := w.materialise("003-auth", prop)
				w.must(err)
				w.rec.mu.Lock()
				w.rec.plans[len(w.rec.plans)-1].Plan.Items = rep.Items
				w.rec.mu.Unlock()
				if tc.untracked {
					w.must(w.f.CloseItem(fake.Loop, ports.ItemRef(rep.Tracking), ports.CloseCompleted))
				}
			}
			w.rec.mu.Lock()
			last := w.rec.plans[len(w.rec.plans)-1].Record.Seq
			if tc.row == none {
				w.rec.plans = nil
			}
			w.rec.mu.Unlock()
			st.Plans[0].State, st.Plans[0].Seq = tc.own, last-1
			if tc.own == esc {
				st.Plans[0].Escalation = &core.PlanEscalation{Reason: core.ReasonInvalidTaskList, Stage: core.StageMaterialise}
			}
			if tc.ownLater {
				st.Plans[0].Seq = last + 1
			}
			if tc.own == none {
				st.Plans = nil
			}
			w.newEnv()
			w.env.SetDetachedChildWait(false)
			at := w.recordMaterialise(nil)
			w.handle(contract.StageMint, minter("004-billing", validPlan("plans/004-billing", "004-billing")))
			w.signalAt(time.Minute, SignalRestart, sig)
			mint := w.mintAt(time.Hour)
			end := w.runProjectFrom(st)
			if got := len(at.list()); got != tc.runs || len(end.Restarts) != 0 {
				t.Errorf("materialise ran %d times, want %d; restarts left %v", got, tc.runs, end.Restarts)
			}
			want := core.Reason("")
			if tc.blocked {
				want = core.ReasonMaterialiseUnfinished
			}
			mint.want(t, want)
			titles := map[string]int{}
			for _, it := range w.loopItems() {
				if titles[it.Title]++; titles[it.Title] > 1 {
					t.Errorf("item %q was created twice", it.Title)
				}
			}
			if len(titles) != 3 && tc.runs > 0 {
				t.Errorf("items %v, want both tasks and the tracking item", titles)
			}
		})
	}
}

// While the plan's row can't be read, the restart and the plan stay in the
// project's state, and a later pass finishes it.
func TestFR12AC5_ARestartedPlanOutlastsTheProjectionBeingAway(t *testing.T) {
	w, st, sig := stuckPlan(t, core.StateMaterialising, "")
	w.newEnv()
	w.env.SetDetachedChildWait(false)
	fails := 2
	w.env.OnActivity(acts.PlanLeft, mock.Anything, mock.Anything).Return(func(ctx context.Context, key string) (PlanLeft, error) {
		if fails--; fails >= 0 {
			return PlanLeft{}, temporal.NewNonRetryableApplicationError("database is locked", "test", nil)
		}
		return w.a.PlanLeft(ctx, key)
	})
	at := w.recordMaterialise(nil)
	w.signalAt(time.Second, SignalRestart, sig)
	w.at(2*time.Second, func() {
		if pv := w.projectView(t); len(pv.State.Restarts) != 1 || len(pv.State.Plans) != 1 {
			t.Errorf("restarts %v, plans %v, want both kept", pv.State.Restarts, planList(pv.State))
		}
	})
	end := w.runProjectFrom(st)
	if got := at.list(); len(got) != 1 || len(end.Restarts) != 0 || fails >= 0 {
		t.Errorf("materialise attempts %v, restarts %v, failures left %d", got, end.Restarts, fails)
	}
}

// A repeat of the signal that arrives once the plan's new run exists takes
// nothing from it, such as the admission it waits for while the project is
// paused.
func TestFR12AC5_ALateRestartLeavesTheNewerPlanRunAlone(t *testing.T) {
	w, st, sig := stuckPlan(t, core.StateMaterialising, "")
	w.standIn("", nil)
	w.env.RegisterWorkflowWithOptions(func(ctx workflow.Context, _ MaterialiseInput) error {
		return workflow.Sleep(ctx, time.Hour)
	}, workflow.RegisterOptions{Name: "MaterialiseWorkflow"})
	var after ProjectState
	w.env.RegisterWorkflowWithOptions(func(ctx workflow.Context) error {
		p := &projectWF{ctx: ctx, cfg: w.cfg, st: *st, childEnded: workflow.NewChannel(ctx)}
		if started, err := p.startPlan(st.Plans[0], nil, PlanSeen{}); err != nil || !started {
			t.Errorf("the newer run: %v, %v", started, err)
		}
		p.st.Held = []AdmitRequest{{WorkflowID: sig.WorkflowID}}
		p.restart(sig)
		after = p.st
		return workflow.Sleep(ctx, 2*time.Hour)
	}, workflow.RegisterOptions{Name: "late"})
	w.deployment()
	w.env.ExecuteWorkflow("late")
	w.must(w.env.GetWorkflowError())
	if len(after.Held) != 1 || len(after.Restarts) != 0 || len(after.Plans) != 1 {
		t.Errorf("held %v, restarts %v, plans %v, want what the newer run has", after.Held, after.Restarts, planList(after))
	}
}

// FR-7 AC9, FR-12 AC4 (manual review), FR-13 AC5: a person's comment left while
// the item was stuck blocks its merge until it is cleared, and a commit that
// neither the coder nor the owner pushed escalates it. The new run reads both
// from the change.
func TestFR12AC4_ARestartedItemReadsItsChangeAgain(t *testing.T) {
	stuck := func(t *testing.T) (*wfHarness, ports.ItemRef, ports.Change, *ProjectState) {
		w := newWF(t)
		item := w.item()
		w.claimed(item)
		next := w.next
		ch := w.implemented(item)
		w.next = next
		w.must(w.f.SetGate(ch.Head, "ci", ports.GatePass))
		w.handle(contract.StageReview, approving())
		st, sig := w.stuckItem(item)
		w.signalAt(5*time.Minute, SignalRestart, sig)
		return w, item, ch, st
	}
	t.Run("manual comment", func(t *testing.T) {
		w, item, ch, st := stuck(t)
		var thread ports.ThreadRef
		w.at(time.Minute, func() {
			var err error
			thread, err = w.f.ReviewComment(fake.Owner, ch.Ref, "a.go", 1, "Why this way?")
			w.must(err)
		})
		asked := 0
		w.handle(contract.StageAddress, func(h *harness, in contract.Input, out string) string {
			asked++
			w.closeIfOpen(item) // ends the test
			return resultJSON(in, "failed", map[string]any{"reason": "stop"})
		})
		w.runProjectFrom(st)
		now, err := w.f.Host().Change(context.Background(), ch.Ref)
		if err != nil || now.State != ports.ChangeStateOpen || asked == 0 || thread == "" {
			t.Errorf("change %s, %v, %d address runs; want it open and the comment answered", now.State, err, asked)
		}
	})
	t.Run("untrusted commit", func(t *testing.T) {
		w, item, ch, st := stuck(t)
		w.a.Host = untrustedChanges{w.a.Host}
		w.at(30*time.Minute, func() {
			if got := w.status(item); !slices.Equal(got, []string{"1:claim", "2:claim:taken_up", "2:escalate:untrusted_commit"}) {
				t.Errorf("records %v", got)
			}
			w.closeIfOpen(item)
		})
		w.runProjectFrom(st)
		if now, err := w.f.Host().Change(context.Background(), ch.Ref); err != nil || now.State != ports.ChangeStateOpen {
			t.Errorf("change %s, %v, want it unmerged", now.State, err)
		}
	})
}

// FR-12 AC4, FR-10: what people did on GitHub while the item was stuck, whose
// run heard of it and never read it, counts once the item is restarted. The
// same holds for what they do in the two minutes before the new run reads the
// item, which the project also sends it, so each counts once.
func TestFR12AC4_ActionsWhileTheItemWasStuckCount(t *testing.T) {
	mark := func(m ports.Marker, on bool) func(*wfHarness, ports.ItemRef, ports.Change) {
		return func(w *wfHarness, item ports.ItemRef, _ ports.Change) { w.must(w.f.SetMarker(fake.Owner, item, m, on)) }
	}
	hold := func(m ports.Marker, e contract.StatusEvent, reason string) func(*wfHarness, ports.ItemRef) {
		return func(w *wfHarness, item ports.ItemRef) {
			w.must(w.f.SetMarker(fake.Loop, item, m, true))
			_, err := w.a.PostStatus(context.Background(), StatusRequest{Item: string(item), Claim: 1, Action: core.PostStatus{
				Key: "item/p/" + string(item) + "#1:" + string(e) + ":2", Event: e, Reason: reason}})
			w.must(err)
		}
	}
	paused := hold(ports.MarkerPaused, contract.EventPause, "")
	escalated := hold(ports.MarkerNeedsOwner, contract.EventEscalate, core.ReasonTimeLimit)
	aborted := hold(ports.MarkerAborted, contract.EventAbort, "")
	var blocker ports.ItemRef
	blocked := func(w *wfHarness, item ports.ItemRef) {
		var err error
		blocker, err = w.f.NewItem(fake.Owner, "blocker", "body")
		w.must(err)
		w.must(w.f.Tracker().AddDependency(context.Background(), item, blocker, "d"))
		hold(ports.MarkerBlocked, contract.EventBlocked, "")(w, item)
	}
	for _, tc := range []struct {
		name   string
		before func(*wfHarness, ports.ItemRef) // the hold the item was in
		act    func(*wfHarness, ports.ItemRef, ports.Change)
		// stuck is the state and the records of claim 2 when it happened
		// while the item was stuck, and waiting those when it happened in
		// the two minutes' wait, if they differ.
		stuck, waiting []string
	}{
		{"change merged", nil, func(w *wfHarness, _ ports.ItemRef, ch ports.Change) { w.must(w.f.MergeChange(fake.Owner, ch.Ref)) },
			[]string{"merged", "manual_action:merged_by_hand"}, nil},
		{"change merged, item paused", paused, func(w *wfHarness, _ ports.ItemRef, ch ports.Change) { w.must(w.f.MergeChange(fake.Owner, ch.Ref)) },
			[]string{"merged", "manual_action:merged_by_hand"}, nil},
		{"item closed", nil, func(w *wfHarness, item ports.ItemRef, _ ports.Change) {
			w.must(w.f.CloseItem(fake.Owner, item, ports.CloseNotDone))
		}, []string{"closed", "manual_action:item_closed"}, nil},
		{"change closed", nil, func(w *wfHarness, _ ports.ItemRef, ch ports.Change) { w.must(w.f.CloseChange(fake.Owner, ch.Ref)) },
			[]string{"escalated", "escalate:change_closed"}, nil},
		{"change closed, item aborted", aborted, func(w *wfHarness, _ ports.ItemRef, ch ports.Change) {
			w.must(w.f.CloseChange(fake.Owner, ch.Ref))
		}, []string{"aborted"}, nil},
		{"in-progress removed", nil, mark(ports.MarkerInProgress, false), []string{"released", "release:released"}, nil},
		{"assigned to a person", escalated, func(w *wfHarness, item ports.ItemRef, _ ports.Change) {
			w.must(w.f.Assign(fake.Owner, item, &fake.Owner))
		}, []string{"released", "release:released"}, nil},
		{"ready added", nil, mark(ports.MarkerReady, true), []string{"merged"}, nil},
		{"needs-owner added", nil, mark(ports.MarkerNeedsOwner, true), []string{"escalated", "escalate:owner_escalated"}, nil},
		{"paused added", nil, mark(ports.MarkerPaused, true), []string{"paused", "pause"}, nil},
		{"aborted added", paused, mark(ports.MarkerAborted, true), []string{"aborted", "abort"}, nil},
		// Who removed a label isn't known afterwards (#705 D5), so the hold
		// stays. Within the wait the project heard the owner do it.
		{"paused removed", paused, mark(ports.MarkerPaused, false), []string{"paused"}, []string{"merged", "resume:paused"}},
		{"needs-owner removed", escalated, mark(ports.MarkerNeedsOwner, false), []string{"escalated"}, []string{"merged", "resume:time_limit"}},
		{"nothing, item blocked", blocked, func(*wfHarness, ports.ItemRef, ports.Change) {}, []string{"blocked"}, nil},
		{"blocker closed", blocked, func(w *wfHarness, _ ports.ItemRef, _ ports.Change) {
			w.must(w.f.CloseItem(fake.Owner, blocker, ports.CloseCompleted))
		}, []string{"merged"}, nil},
		{"blocked removed", blocked, mark(ports.MarkerBlocked, false), []string{"merged"}, nil},
		{"aborted removed", aborted, mark(ports.MarkerAborted, false), []string{"aborted"}, []string{"released", "release:released"}},
	} {
		for _, when := range []string{"stuck", "waiting"} {
			want := tc.stuck
			if when == "waiting" && tc.waiting != nil {
				want = tc.waiting
			}
			t.Run(tc.name+", "+when, func(t *testing.T) {
				w := newWF(t)
				item := w.item()
				w.claimed(item)
				if tc.before != nil {
					tc.before(w, item)
				}
				n := len(w.status(item))
				next := w.next
				ch := w.implemented(item)
				w.next = next
				w.must(w.f.SetGate(ch.Head, "ci", ports.GatePass))
				w.handle(contract.StageReview, approving())
				w.onBoard(item, core.StateChecking)
				st, sig := w.stuckItem(item)
				if when == "stuck" {
					w.signalAt(5*time.Minute, SignalRestart, sig)
					w.at(time.Minute, func() { tc.act(w, item, ch) })
				} else {
					w.signalAt(time.Second, SignalRestart, sig)
					w.at(30*time.Second, func() { tc.act(w, item, ch) })
				}
				check := func() {
					s := w.rec.states()
					got := append([]string{string(s[len(s)-1])}, w.status(item)[n:]...)
					for i := range got[1:] {
						got[i+1] = strings.TrimPrefix(got[i+1], "2:")
					}
					if got = slices.DeleteFunc(got, func(r string) bool { return r == "claim:taken_up" }); !slices.Equal(got, want) {
						t.Errorf("state and records %v, want %v", got, want)
					}
				}
				w.at(30*time.Minute, func() {
					check()
					w.closeIfOpen(item) // ends the workflow, and the test
				})
				w.runProjectFrom(st)
			})
		}
	}
}
