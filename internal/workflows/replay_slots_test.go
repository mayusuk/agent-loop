package workflows

import (
	"context"
	"os"
	"testing"
	"time"

	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/worker"
	"go.temporal.io/sdk/workflow"
)

// slotStub stands in for a stage run that is answered admissions: it
// waits until it is terminated.
func slotStub(ctx workflow.Context) error {
	return workflow.Await(ctx, func() bool { return false })
}

// TestT8_RecordSlotHistories writes the agent-run slot histories
// (histories[2:]) from a run on a local Temporal dev server (work plan
// #161). It runs only with AGENT_LOOP_LIVE=1 and AGENT_LOOP_RECORD=1.
//
// The deployment has a limit of 1 and continues as new after 5 signals;
// the project has a limit of 2. Stage run a is granted the one deployment
// slot; b's request is queued and b is told wait_slot. The project's full
// pass asks again for both (D13), which ends the deployment's run, and
// the project continues as new with a's slot held and b waiting. In the
// next run a's release gives b the slot, and b releases it.
func TestT8_RecordSlotHistories(t *testing.T) {
	if os.Getenv("AGENT_LOOP_LIVE") != "1" || os.Getenv("AGENT_LOOP_RECORD") != "1" {
		t.Skip("set AGENT_LOOP_LIVE=1 AGENT_LOOP_RECORD=1 to record histories on a dev server")
	}
	ctx := context.Background()
	srv, err := testsuite.StartDevServer(ctx, testsuite.DevServerOptions{ClientOptions: &client.Options{Identity: historyIdentity}})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Stop()
	c := srv.Client()

	w := newWF(t)
	w.a.Now = time.Now
	wk := worker.New(c, CoreQueue, worker.Options{Identity: historyIdentity})
	RegisterWorkflows(wk)
	wk.RegisterWorkflowWithOptions(slotStub, workflow.RegisterOptions{Name: "slotStub"})
	RegisterActivities(wk, w.a)
	if err := wk.Start(); err != nil {
		t.Fatal(err)
	}
	defer wk.Stop()

	dep, err := c.SignalWithStartWorkflow(ctx, DeploymentID, SignalLimits, LimitsSignal{AgentRuns: 1},
		client.StartWorkflowOptions{ID: DeploymentID, TaskQueue: CoreQueue}, DeploymentWorkflow, DeploymentState{EventLimit: 5})
	if err != nil {
		t.Fatal(err)
	}
	cfg := w.cfg
	cfg.AgentRuns = 2
	cfg.PollInterval = time.Minute
	cfg.SupervisorInterval = 15 * time.Second
	run, err := c.ExecuteWorkflow(ctx, client.StartWorkflowOptions{ID: ProjectID("p"), TaskQueue: CoreQueue}, ProjectWorkflow, ProjectInput{Config: cfg})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"fake/a", "fake/b"} {
		if _, err := c.ExecuteWorkflow(ctx, client.StartWorkflowOptions{ID: id, TaskQueue: CoreQueue}, "slotStub"); err != nil {
			t.Fatal(err)
		}
		defer c.TerminateWorkflow(ctx, id, "", "recorded")
	}
	signal := func(name string, arg any) {
		t.Helper()
		if err := c.SignalWorkflow(ctx, ProjectID("p"), "", name, arg); err != nil {
			t.Fatal(err)
		}
	}
	until := func(what string, ok func(ProjectState) bool) {
		t.Helper()
		for end := time.Now().Add(time.Minute); ; time.Sleep(200 * time.Millisecond) {
			var v ProjectView
			if q, err := c.QueryWorkflow(ctx, ProjectID("p"), "", QueryState); err == nil && q.Get(&v) == nil && ok(v.State) {
				return
			}
			if time.Now().After(end) {
				t.Fatalf("not reached within a minute: %s", what)
			}
		}
	}
	// nextRun waits for the workflow's run after prev and returns it.
	nextRun := func(id, prev string) string {
		t.Helper()
		for end := time.Now().Add(time.Minute); ; time.Sleep(200 * time.Millisecond) {
			d, err := c.DescribeWorkflowExecution(ctx, id, "")
			if err == nil {
				if r := d.WorkflowExecutionInfo.Execution.RunId; r != prev {
					return r
				}
			}
			if time.Now().After(end) {
				t.Fatalf("%s did not continue as new within a minute", id)
			}
		}
	}

	signal(SignalAdmit, agentReq("a", "a1"))
	until("a granted", func(s ProjectState) bool { return len(s.Slots.Held) == 1 })
	signal(SignalAdmit, agentReq("b", "b1"))
	until("b queued", func(s ProjectState) bool {
		return s.Slots.Queued && len(s.Slots.Waiting) == 1 && s.Slots.Waiting[0].Told
	})
	second := nextRun(ProjectID("p"), run.GetRunID())
	nextRun(DeploymentID, dep.GetRunID())
	signal(SignalSlotReleased, SlotReleased{WorkflowID: "fake/a", RunID: "a1"})
	until("b granted", func(s ProjectState) bool { return len(s.Slots.Held) == 1 && s.Slots.Held[0].RunID == "b1" })
	signal(SignalSlotReleased, SlotReleased{WorkflowID: "fake/b", RunID: "b1"})
	until("b released", func(s ProjectState) bool { return len(s.Slots.Held) == 0 && s.Slots.Asking == "" })
	nextRun(ProjectID("p"), second)

	saveHistory(t, c, ProjectID("p"), run.GetRunID(), w.a.RunsDir, histories[2])
	saveHistory(t, c, ProjectID("p"), second, w.a.RunsDir, histories[3])
	saveHistory(t, c, DeploymentID, dep.GetRunID(), w.a.RunsDir, histories[4])
	c.TerminateWorkflow(ctx, ProjectID("p"), "", "recorded")
	c.TerminateWorkflow(ctx, DeploymentID, "", "recorded")
}
