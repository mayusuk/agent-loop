package workflows

import (
	"context"
	"os"
	"testing"
	"time"

	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/worker"
)

// configHistories are project runs that take a config signal (TECHNICAL-SPEC
// §6.2 "Profile changes", work plan #524), recorded by
// TestFR12AC5_RecordConfigSignalHistory: the first by the code from before
// the project handled the signal, where it sits unhandled until the run
// continues as new. It must still replay (the GetVersion guard's old
// branch); it was recorded once, at the plan's step 1, and stays as it was.
// The second is the same run recorded since: the project takes the config,
// re-arms its timers and carries the config to the next run.
var configHistories = []string{"project_config_signal_pre_change.json", "project_config_signal.json"}

// TestFR12AC5_RecordConfigSignalHistory writes configHistories[1] (and
// once, before the change, configHistories[0]) from a run on a local
// Temporal dev server. It runs only with AGENT_LOOP_LIVE=1 and
// AGENT_LOOP_RECORD=1. AGENT_LOOP_RECORD_AS names another file.
func TestFR12AC5_RecordConfigSignalHistory(t *testing.T) {
	if os.Getenv("AGENT_LOOP_LIVE") != "1" || os.Getenv("AGENT_LOOP_RECORD") != "1" {
		t.Skip("set AGENT_LOOP_LIVE=1 AGENT_LOOP_RECORD=1 to record histories on a dev server")
	}
	name := configHistories[1]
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
	wk := worker.New(c, CoreQueue, worker.Options{Identity: historyIdentity})
	RegisterWorkflows(wk)
	RegisterActivities(wk, w.a)
	if err := wk.Start(); err != nil {
		t.Fatal(err)
	}
	defer wk.Stop()

	cfg := w.cfg
	cfg.PollInterval = time.Second
	cfg.Item.PollInterval = time.Second
	cfg.SupervisorInterval = 20 * time.Second
	run, err := c.ExecuteWorkflow(ctx, client.StartWorkflowOptions{ID: ProjectID("p"), TaskQueue: CoreQueue}, ProjectWorkflow, ProjectInput{Config: cfg})
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(3 * time.Second)
	next := cfg
	next.Pick.WIP = 3
	next.Item.Policy.MaxRounds = 5
	next.AgentRuns = 3
	next.PollInterval = 2 * time.Second
	next.SupervisorInterval = 15 * time.Second
	next.Timezone = "Europe/Berlin"
	if err := c.SignalWorkflow(ctx, ProjectID("p"), "", SignalConfig, ConfigSignal{Config: next}); err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(time.Minute); ; time.Sleep(200 * time.Millisecond) {
		d, err := c.DescribeWorkflowExecution(ctx, ProjectID("p"), "")
		if err == nil && d.WorkflowExecutionInfo.Execution.RunId != run.GetRunID() {
			break
		}
		if time.Now().After(end) {
			t.Fatal("the project did not continue as new within a minute")
		}
	}
	saveHistory(t, c, ProjectID("p"), run.GetRunID(), w.a.RunsDir, name)
	c.TerminateWorkflow(ctx, ProjectID("p"), "", "recorded")
}
