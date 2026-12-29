package workflows

import (
	"bytes"
	"context"
	"fmt"
	"testing"
	"time"

	enumspb "go.temporal.io/api/enums/v1"
	"go.temporal.io/sdk/client"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/internal/core"
	"github.com/mayusuk/agent-loop/internal/ports"
)

// setCurrentBuild makes build the deployment's current version, retrying
// while its workers register.
func setCurrentBuild(t *testing.T, c client.Client, build string) {
	t.Helper()
	setCurrentBuildWith(t, c, client.WorkerDeploymentSetCurrentVersionOptions{BuildID: build})
}

func setCurrentBuildWith(t *testing.T, c client.Client, opts client.WorkerDeploymentSetCurrentVersionOptions) {
	t.Helper()
	h := c.WorkerDeploymentClient().GetHandle(DeploymentName)
	var err error
	for range 30 {
		if _, err = h.SetCurrentVersion(context.Background(), opts); err == nil {
			return
		}
		time.Sleep(time.Second)
	}
	t.Fatalf("setting the current worker version to %s: %v", opts.BuildID, err)
}

// TestLiveTemporal_FR12AC5_MovedItemRunsOnTheNewBuild runs on a real
// Temporal server (skipped unless AGENT_LOOP_LIVE=1). An item claimed on
// build A is paused by the owner and waits for the resume signal. A's
// workers stop and B's start and become current: the item, pinned to A,
// gets no workflow task, so the owner's resume waits. Server start's
// listing finds it on A with its run, and server start's move on B
// (MovePinned with the Temporal mover: replay check, pinned override,
// recheck) moves it and logs the move in its log (TECHNICAL-SPEC §6.3
// "Upgrades"). Then B's workers take its workflow tasks: the waiting
// resume reaches it, the review runs, and it merges. A second start lists
// it on B and does nothing.
func TestLiveTemporal_FR12AC5_MovedItemRunsOnTheNewBuild(t *testing.T) {
	c := liveDevClient(t)
	ctx := context.Background()
	w := newWF(t)
	w.a.Now = time.Now
	name := fmt.Sprintf("upg%d", time.Now().UnixNano())
	w.a.Project = name
	item := w.item()
	started, release := make(chan struct{}), make(chan struct{})
	impl := passing("agent/" + string(item))
	w.handle(contract.StageImplement, func(h *harness, in contract.Input, out string) string {
		close(started)
		<-release
		return impl(h, in, out)
	})
	w.handle(contract.StageReview, approving())

	buildA, buildB := "live-a-"+name, "live-b-"+name
	stopA := liveWorkers(t, c, w.a, buildA)
	setCurrentBuild(t, c, buildA)
	cfg := w.cfg
	cfg.Name, cfg.Item.Project = name, name
	cfg.PollInterval, cfg.Item.PollInterval = time.Second, time.Second
	cfg.SupervisorInterval = 10 * time.Minute
	pid := ProjectID(name)
	if _, err := c.ExecuteWorkflow(ctx, client.StartWorkflowOptions{ID: pid, TaskQueue: CoreQueue}, ProjectWorkflow, ProjectInput{Config: cfg}); err != nil {
		stopA()
		t.Fatal(err)
	}
	defer c.TerminateWorkflow(context.Background(), pid, "", "live test done")
	itemID := core.ClaimFor(name, string(item), 0).WorkflowID

	select {
	case <-started:
	case <-time.After(time.Minute):
		stopA()
		t.Fatal("implement didn't start within a minute")
	}
	owner := func(cmd core.Command) {
		t.Helper()
		if err := c.SignalWorkflow(ctx, itemID, "", SignalEvent, MustSignal(core.OwnerCommand{At: core.At{Time: time.Now()}, Command: cmd})); err != nil {
			t.Fatal(err)
		}
	}
	owner(core.CommandPause)
	close(release)
	waitState := func(want core.State, within time.Duration) {
		t.Helper()
		deadline := time.Now().Add(within)
		for {
			if st := w.rec.states(); len(st) > 0 && st[len(st)-1] == want {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("the item didn't reach %s within %v: states %v", want, within, w.rec.states())
			}
			time.Sleep(500 * time.Millisecond)
		}
	}
	waitState(core.StatePaused, time.Minute)

	// The upgrade: A's workers go, B's come and become current.
	stopA()
	stopB := liveWorkers(t, c, w.a, buildB)
	defer stopB()
	setCurrentBuild(t, c, buildB)
	desc, err := c.DescribeWorkflowExecution(ctx, itemID, "")
	if err != nil {
		t.Fatal(err)
	}
	run := desc.GetWorkflowExecutionInfo().GetExecution().GetRunId()
	// Not moved, it gets no workflow task: the owner's resume waits.
	owner(core.CommandResume)
	time.Sleep(5 * time.Second)
	if st := w.rec.states(); st[len(st)-1] != core.StatePaused || w.runs(contract.StageReview) != 0 {
		t.Fatalf("the item pinned to %s moved on with no worker of it: states %v", buildA, st)
	}

	// Server start's listing finds the item on build A with its run.
	listed := func(want string) PinnedWorkflow {
		t.Helper()
		deadline := time.Now().Add(30 * time.Second)
		for {
			pinned, failed, err := ListPinned(ctx, c)
			if err != nil {
				t.Fatal(err)
			}
			for _, p := range pinned {
				if p.WorkflowID == itemID && p.BuildID == want {
					return p
				}
			}
			if time.Now().After(deadline) {
				t.Fatalf("the item isn't listed on build %s: pinned %+v, failed %+v", want, pinned, failed)
			}
			time.Sleep(500 * time.Millisecond)
		}
	}
	if p := listed(buildA); p != (PinnedWorkflow{WorkflowID: itemID, Type: "ItemWorkflow", BuildID: buildA, RunID: run}) {
		t.Fatalf("listed %+v, want the item's run on %s", p, buildA)
	}

	// Server start on B moves it, and logs the move in the item's log.
	db := openMoveDB(t)
	n := &recordingNotifier{}
	var out, errOut bytes.Buffer
	if err := MovePinned(ctx, TemporalMover{Client: c}, db, n, buildB, time.Now, &out, &errOut); err != nil {
		t.Fatal(err)
	}
	if want := fmt.Sprintf("moved %s from %s to %s\n", itemID, buildA, buildB); out.String() != want || errOut.Len() != 0 || len(n.sent) != 0 {
		t.Fatalf("server start: stdout %q (want %q), stderr %q, notifications %+v", out.String(), want, errOut.String(), n.sent)
	}
	desc, err = c.DescribeWorkflowExecution(ctx, itemID, run)
	if err != nil {
		t.Fatal(err)
	}
	if o := desc.GetWorkflowExecutionInfo().GetVersioningInfo().GetVersioningOverride(); o.GetPinned().GetVersion().GetBuildId() != buildB {
		t.Fatalf("override %v, want pinned to %s", o, buildB)
	}
	if got := logLines(t, db, name, string(item)); len(got) != 1 || got[0] != fmt.Sprintf("build_moved: moved from build %s to %s", buildA, buildB) {
		t.Fatalf("item log %q, want the move", got)
	}
	// The override is an event of its own, which the check after the move
	// looks for (work plan #530 D8).
	h, err := FetchHistory(ctx, c, itemID, run)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range h.Events {
		found = found || e.GetEventType() == enumspb.EVENT_TYPE_WORKFLOW_EXECUTION_OPTIONS_UPDATED
	}
	if !found {
		t.Fatal("the override added no WorkflowExecutionOptionsUpdated event")
	}

	// A second start lists it on B and leaves it.
	listed(buildB)
	out.Reset()
	if err := MovePinned(ctx, TemporalMover{Client: c}, db, n, buildB, time.Now, &out, &errOut); err != nil {
		t.Fatal(err)
	}
	if out.Len() != 0 || errOut.Len() != 0 || len(n.sent) != 0 || len(logLines(t, db, name, string(item))) != 1 {
		t.Fatalf("second start: stdout %q, stderr %q, notifications %+v", out.String(), errOut.String(), n.sent)
	}

	deadline := time.Now().Add(2 * time.Minute)
	for {
		it, err := w.f.Tracker().Item(ctx, item)
		if err != nil {
			t.Fatal(err)
		}
		if it.CloseReason == ports.CloseCompleted {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the moved item didn't merge within two minutes of the move: states %v", w.rec.states())
		}
		time.Sleep(500 * time.Millisecond)
	}
	if w.runs(contract.StageImplement) != 1 || w.runs(contract.StageReview) != 1 {
		t.Fatalf("handler runs: implement %d, review %d; want 1 each", w.runs(contract.StageImplement), w.runs(contract.StageReview))
	}
}
