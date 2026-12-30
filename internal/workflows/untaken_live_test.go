package workflows

import (
	"context"
	"fmt"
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

// untakenRunHistory is an item whose implement run no worker takes in time, so
// it gives its slot back, waits for a host and asks for a slot again. It covers
// GetVersion("untaken-run") and GetVersion("release-slot-at-run-end"). The
// 0.6.0 corpus covers the old branch of the second. The first has none: no
// older code sets the limit that leads to it.
const untakenRunHistory = "item_untaken_run.json"

// shortTakeLimit makes the 5-minute limit d for a test on a real server. The
// test must stop its workers before it ends.
func shortTakeLimit(t *testing.T, d time.Duration) {
	takeLimit = d
	t.Cleanup(func() { takeLimit = DefaultTakeLimit })
}

func eventually(t *testing.T, within time.Duration, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(within); !ok(); time.Sleep(200 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("%s: not within %s", what, within)
		}
	}
}

// waitsForHost reports whether a WaitForHost of the workflow waits for a
// worker.
func waitsForHost(t *testing.T, c client.Client, id string) bool {
	d, err := c.DescribeWorkflowExecution(context.Background(), id, "")
	if err != nil {
		return false // not started yet
	}
	for _, pa := range d.GetPendingActivities() {
		if pa.GetActivityType().GetName() == "WaitForHost" {
			return true
		}
	}
	return false
}

// TestTECH63_RecordUntakenRunHistory writes untakenRunHistory from a run on a
// local Temporal dev server. It runs only with AGENT_LOOP_LIVE=1 and
// AGENT_LOOP_RECORD=1.
func TestTECH63_RecordUntakenRunHistory(t *testing.T) {
	if os.Getenv("AGENT_LOOP_LIVE") != "1" || os.Getenv("AGENT_LOOP_RECORD") != "1" {
		t.Skip("set AGENT_LOOP_LIVE=1 AGENT_LOOP_RECORD=1 to record histories on a dev server")
	}
	shortTakeLimit(t, 3*time.Second)
	ctx := context.Background()
	srv, err := testsuite.StartDevServer(ctx, testsuite.DevServerOptions{ClientOptions: &client.Options{Identity: historyIdentity}})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Stop()
	c := srv.Client()

	w, item := oneItem(t)
	w.a.Now = time.Now
	defer historyWorkers(t, c, w.a)() // the core queue only
	cfg := w.cfg
	cfg.PollInterval, cfg.Item.PollInterval = time.Second, time.Second
	cfg.SupervisorInterval = time.Hour
	if _, err := c.ExecuteWorkflow(ctx, client.StartWorkflowOptions{ID: ProjectID("p"), TaskQueue: CoreQueue}, ProjectWorkflow, ProjectInput{Config: cfg}); err != nil {
		t.Fatal(err)
	}
	itemID := core.ClaimFor("p", string(item), 0).WorkflowID
	eventually(t, time.Minute, "the run waits for a host", func() bool { return waitsForHost(t, c, itemID) })
	host := worker.New(c, ProjectQueue("p", CapabilityQueue(nil)), worker.Options{Identity: historyIdentity})
	RegisterActivities(host, w.a)
	if err := host.Start(); err != nil {
		t.Fatal(err)
	}
	defer host.Stop()
	eventually(t, time.Minute, "the item merges", func() bool { return w.itemState(item).CloseReason == ports.CloseCompleted })
	if err := c.GetWorkflow(ctx, itemID, "").Get(ctx, nil); err != nil {
		t.Fatal(err)
	}
	saveHistory(t, c, itemID, "", w.a.RunsDir, untakenRunHistory)
	c.TerminateWorkflow(ctx, ProjectID("p"), "", "recorded")
}

// TestLiveTemporal_FR15AC2_AProjectWithNoHostHoldsNoSlot: two projects share a
// deployment with one agent-run slot on a real Temporal server. No worker
// serves a's queues any more when its implement run is granted. After the
// limit its slot goes back, so b's item merges. When a worker serves a again,
// the same run goes on, and a's item merges with one run of each stage.
func TestLiveTemporal_FR15AC2_AProjectWithNoHostHoldsNoSlot(t *testing.T) {
	c := liveDevClient(t)
	shortTakeLimit(t, 5*time.Second)
	ctx := context.Background()
	stamp := time.Now().UnixNano()
	build := fmt.Sprintf("untaken-%d", stamp)
	type project struct {
		*wfHarness
		name string
		item ports.ItemRef
	}
	open := func(prefix string) project {
		w, item := oneItem(t)
		w.a.Now = time.Now
		w.a.Project = fmt.Sprintf("%s%d", prefix, stamp)
		return project{w, w.a.Project, item}
	}
	a, b := open("a"), open("b")
	merged := func(p project) func() bool {
		return func() bool { return p.itemState(p.item).CloseReason == ports.CloseCompleted }
	}

	defer liveServer(t, c, build)()
	h := c.WorkerDeploymentClient().GetHandle(DeploymentName)
	eventually(t, 30*time.Second, "the worker version is current", func() bool {
		_, err := h.SetCurrentVersion(ctx, client.WorkerDeploymentSetCurrentVersionOptions{BuildID: build, IgnoreMissingTaskQueues: true})
		return err == nil
	})
	if _, err := c.ExecuteWorkflow(ctx, client.StartWorkflowOptions{ID: DeploymentID, TaskQueue: CoreQueue}, DeploymentWorkflow, DeploymentState{Limit: 1}); err != nil {
		t.Fatal(err)
	}
	defer c.TerminateWorkflow(context.Background(), DeploymentID, "", "live test done")
	start := func(p project) {
		t.Helper()
		cfg := p.cfg
		cfg.Name, cfg.Item.Project = p.name, p.name
		cfg.PollInterval, cfg.Item.PollInterval = time.Second, time.Second
		cfg.SupervisorInterval = 10 * time.Minute
		if _, err := c.ExecuteWorkflow(ctx, client.StartWorkflowOptions{ID: ProjectID(p.name), TaskQueue: CoreQueue}, ProjectWorkflow, ProjectInput{Config: cfg}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.TerminateWorkflow(context.Background(), ProjectID(p.name), "", "live test done") })
	}

	core1 := liveActivities(t, c, a.a, build, ProjectQueue(a.name, CoreQueue))
	start(a)
	aItem := core.ClaimFor(a.name, string(a.item), 0).WorkflowID
	eventually(t, time.Minute, "a's run gives its slot back", func() bool { return waitsForHost(t, c, aItem) })
	core1() // now no worker serves a at all

	defer liveActivities(t, c, b.a, build, ProjectQueue(b.name, CoreQueue), ProjectQueue(b.name, CapabilityQueue(nil)))()
	start(b)
	eventually(t, time.Minute, "b's item merges", merged(b))
	if merged(a)() || a.runs(contract.StageImplement) != 0 {
		t.Fatalf("a's implement ran %d times with no host", a.runs(contract.StageImplement))
	}

	defer liveActivities(t, c, a.a, build, ProjectQueue(a.name, CoreQueue), ProjectQueue(a.name, CapabilityQueue(nil)))()
	eventually(t, 2*time.Minute, "a's item merges", merged(a))
	if stages, results := a.rec.stages(); len(stages) != 2 || a.runs(contract.StageImplement) != 1 || a.runs(contract.StageReview) != 1 || a.rec.starts[0].Attempt != 1 {
		t.Errorf("a's runs %v ended %v, want one of each stage", stages, results)
	}
	eventually(t, 10*time.Second, "every deployment slot is back", func() bool {
		v, err := c.QueryWorkflow(ctx, DeploymentID, "", QueryState)
		var st DeploymentState
		return err == nil && v.Get(&st) == nil && len(st.Slots) == 0 && len(st.Waiting) == 0
	})
}
