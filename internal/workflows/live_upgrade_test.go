package workflows

import (
	"context"
	"fmt"
	"testing"
	"time"

	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/workflow"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/internal/core"
	"github.com/mayusuk/agent-loop/internal/ports"
)

// setCurrentBuild makes build the deployment's current version, retrying
// while its workers register.
func setCurrentBuild(t *testing.T, c client.Client, build string) {
	t.Helper()
	h := c.WorkerDeploymentClient().GetHandle(DeploymentName)
	var err error
	for range 30 {
		if _, err = h.SetCurrentVersion(context.Background(), client.WorkerDeploymentSetCurrentVersionOptions{BuildID: build}); err == nil {
			return
		}
		time.Sleep(time.Second)
	}
	t.Fatalf("setting the current worker version to %s: %v", build, err)
}

// TestLiveTemporal_FR12AC5_MovedItemRunsOnTheNewBuild runs on a real
// Temporal server (skipped unless AGENT_LOOP_LIVE=1). An item claimed on
// build A is paused by the owner and waits for the resume signal. A's
// workers stop and B's start and become current: the item, pinned to A,
// gets no workflow task, so the owner's resume waits. Its history passes
// the replay check on this code, it is moved to B with a pinned override
// (what server start does, TECHNICAL-SPEC §6.3 "Upgrades"), and then B's
// workers take its workflow tasks: the waiting resume reaches it, the
// review runs, and it merges.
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
	if b := desc.GetWorkflowExecutionInfo().GetVersioningInfo().GetDeploymentVersion().GetBuildId(); b != buildA {
		t.Fatalf("the paused item is on build %q, want %s", b, buildA)
	}
	run := desc.GetWorkflowExecutionInfo().GetExecution().GetRunId()
	// Not moved, it gets no workflow task: the owner's resume waits.
	owner(core.CommandResume)
	time.Sleep(5 * time.Second)
	if st := w.rec.states(); st[len(st)-1] != core.StatePaused || w.runs(contract.StageReview) != 0 {
		t.Fatalf("the item pinned to %s moved on with no worker of it: states %v", buildA, st)
	}

	h, err := FetchHistory(ctx, c, itemID, run)
	if err != nil {
		t.Fatal(err)
	}
	if err := ReplayCheck(h, workflow.Execution{ID: itemID, RunID: run}); err != nil {
		t.Fatalf("replay check: %v", err)
	}
	if err := MoveToBuild(ctx, c, itemID, run, buildB); err != nil {
		t.Fatal(err)
	}
	desc, err = c.DescribeWorkflowExecution(ctx, itemID, run)
	if err != nil {
		t.Fatal(err)
	}
	if o := desc.GetWorkflowExecutionInfo().GetVersioningInfo().GetVersioningOverride(); o.GetPinned().GetVersion().GetBuildId() != buildB {
		t.Fatalf("override %v, want pinned to %s", o, buildB)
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
