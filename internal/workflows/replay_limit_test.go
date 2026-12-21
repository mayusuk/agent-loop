package workflows

import (
	"context"
	"os"
	"testing"
	"time"

	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/worker"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/internal/core"
	"github.com/mayusuk/agent-loop/internal/ports"
)

// limitRaiseHistories are project runs whose config signal raises the
// daily agent-run limit while an item waits for it (TECHNICAL-SPEC §6.5,
// work plan #532), recorded by TestFR16AC4_RecordLimitRaiseHistory: the
// first by the code from before the project woke the item on a raise,
// where the item waits until the run continues as new. It must still
// replay (the GetVersion guard's old branch); it was recorded once, at the
// plan's step 1, and stays as it was. The second is the same run recorded
// since: the raise wakes the item, which reviews and merges.
var limitRaiseHistories = []string{"project_limit_raise_pre_change.json", "project_limit_raise.json"}

// TestFR16AC4_RecordLimitRaiseHistory writes limitRaiseHistories[1] (and
// once, before the change, limitRaiseHistories[0]) from a run on a local
// Temporal dev server. It runs only with AGENT_LOOP_LIVE=1 and
// AGENT_LOOP_RECORD=1. AGENT_LOOP_RECORD_AS names another file.
func TestFR16AC4_RecordLimitRaiseHistory(t *testing.T) {
	if os.Getenv("AGENT_LOOP_LIVE") != "1" || os.Getenv("AGENT_LOOP_RECORD") != "1" {
		t.Skip("set AGENT_LOOP_LIVE=1 AGENT_LOOP_RECORD=1 to record histories on a dev server")
	}
	name := limitRaiseHistories[1]
	if as := os.Getenv("AGENT_LOOP_RECORD_AS"); as != "" {
		name = as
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
	item := w.item()
	w.handle(contract.StageImplement, passing("agent/"+string(item)))
	w.handle(contract.StageReview, approving())
	for _, q := range []string{CoreQueue, CapabilityQueue(nil)} {
		wk := worker.New(c, q, worker.Options{Identity: historyIdentity})
		if q == CoreQueue {
			RegisterWorkflows(wk)
		}
		RegisterActivities(wk, w.a)
		if err := wk.Start(); err != nil {
			t.Fatal(err)
		}
		defer wk.Stop()
	}
	cfg := w.cfg
	cfg.DailyRuns = 1
	cfg.PollInterval = time.Second
	cfg.Item.PollInterval = time.Second
	cfg.SupervisorInterval = 40 * time.Second
	run, err := c.ExecuteWorkflow(ctx, client.StartWorkflowOptions{ID: ProjectID("p"), TaskQueue: CoreQueue}, ProjectWorkflow, ProjectInput{Config: cfg})
	if err != nil {
		t.Fatal(err)
	}
	until := func(what string, ok func() bool) {
		t.Helper()
		for end := time.Now().Add(time.Minute); !ok(); time.Sleep(200 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("%s: not within a minute", what)
			}
		}
	}
	until("the review waits for the daily limit", func() bool {
		v, err := c.QueryWorkflow(ctx, ProjectID("p"), "", QueryState)
		if err != nil {
			return false
		}
		var pv ProjectView
		return v.Get(&pv) == nil && len(pv.State.Waiting) == 1
	})
	next := cfg
	next.DailyRuns = 5
	if err := c.SignalWorkflow(ctx, ProjectID("p"), "", SignalConfig, ConfigSignal{Config: next}); err != nil {
		t.Fatal(err)
	}
	if name == limitRaiseHistories[1] {
		until("the item merges", func() bool {
			it, err := w.f.Tracker().Item(ctx, item)
			return err == nil && it.CloseReason == ports.CloseCompleted
		})
	}
	until("the project continues as new", func() bool {
		d, err := c.DescribeWorkflowExecution(ctx, ProjectID("p"), "")
		return err == nil && d.WorkflowExecutionInfo.Execution.RunId != run.GetRunID()
	})
	saveHistory(t, c, ProjectID("p"), run.GetRunID(), w.a.RunsDir, name)
	c.TerminateWorkflow(ctx, core.ClaimFor("p", string(item), 0).WorkflowID, "", "recorded")
	c.TerminateWorkflow(ctx, ProjectID("p"), "", "recorded")
}
