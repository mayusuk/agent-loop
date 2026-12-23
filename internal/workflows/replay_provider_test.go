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

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/internal/core"
	"github.com/mayusuk/agent-loop/internal/ports"
)

// providerHistories are the provider-wait histories (work plan #178 R4,
// TestT15_RecordProviderWaitHistories): an item whose implement run is
// limited, which waits on its timer and runs the same attempt again to the
// merge; and a project run that takes a provider_wait signal (the hold),
// refuses an admission with provider_limit, then takes the owner's bypass
// and grants the bypassed item's next admission, up to its continue-as-new.
var providerHistories = []string{"item_provider_wait_to_merge.json", "project_provider_hold_run.json"}

// TestT15_RecordProviderWaitHistories writes providerHistories from a run
// on a local Temporal dev server. It runs only with AGENT_LOOP_LIVE=1 and
// AGENT_LOOP_RECORD=1. The item's wait is the shortest one, a minute.
func TestT15_RecordProviderWaitHistories(t *testing.T) {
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
	item := w.item()
	w.handle(contract.StageImplement, limitedThen(1, time.Second, "claude:me", passing("agent/"+string(item))))
	w.handle(contract.StageReview, approving())
	for _, q := range []string{CoreQueue, CapabilityQueue(nil)} {
		wk := worker.New(c, q, worker.Options{Identity: historyIdentity})
		if q == CoreQueue {
			RegisterWorkflows(wk)
			wk.RegisterWorkflowWithOptions(slotStub, workflow.RegisterOptions{Name: "slotStub"})
		}
		RegisterActivities(wk, w.a)
		if err := wk.Start(); err != nil {
			t.Fatal(err)
		}
		defer wk.Stop()
	}

	// The item's history.
	cfg := w.cfg
	cfg.PollInterval = time.Second
	cfg.Item.PollInterval = time.Second
	cfg.SupervisorInterval = time.Hour
	if _, err := c.ExecuteWorkflow(ctx, client.StartWorkflowOptions{ID: ProjectID("p"), TaskQueue: CoreQueue}, ProjectWorkflow, ProjectInput{Config: cfg}); err != nil {
		t.Fatal(err)
	}
	itemID := core.ClaimFor("p", string(item), 0).WorkflowID
	deadline := time.Now().Add(3 * time.Minute)
	for {
		it, err := w.f.Tracker().Item(ctx, item)
		if err != nil {
			t.Fatal(err)
		}
		if it.CloseReason == ports.CloseCompleted {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the item did not merge within three minutes")
		}
		time.Sleep(500 * time.Millisecond)
	}
	if err := c.GetWorkflow(ctx, itemID, "").Get(ctx, nil); err != nil {
		t.Fatal(err)
	}
	saveHistory(t, c, itemID, "", w.a.RunsDir, providerHistories[0])
	c.TerminateWorkflow(ctx, ProjectID("p"), "", "recorded")

	// The project's history.
	cfg.SupervisorInterval = 15 * time.Second
	cfg.AgentRuns = 0
	run, err := c.ExecuteWorkflow(ctx, client.StartWorkflowOptions{ID: ProjectID("q"), TaskQueue: CoreQueue,
		WorkflowIDReusePolicy: 1}, ProjectWorkflow, ProjectInput{Config: renamed(cfg, "q")})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"fake/b"} {
		if _, err := c.ExecuteWorkflow(ctx, client.StartWorkflowOptions{ID: id, TaskQueue: CoreQueue}, "slotStub"); err != nil {
			t.Fatal(err)
		}
		defer c.TerminateWorkflow(ctx, id, "", "recorded")
	}
	signal := func(name string, arg any) {
		t.Helper()
		if err := c.SignalWorkflow(ctx, ProjectID("q"), "", name, arg); err != nil {
			t.Fatal(err)
		}
	}
	signal(SignalProviderWait, ProviderWaitSignal{WorkflowID: "fake/a", Item: "a", Stage: contract.StageImplement, Scope: "claude:me", Until: time.Now().Add(10 * time.Minute)})
	signal(SignalAdmit, implementReq("b", "b1", false))
	signal(SignalProviderWait, ProviderWaitSignal{WorkflowID: "fake/b", Item: "b", Bypass: true})
	signal(SignalAdmit, implementReq("b", "b2", false))
	for end := time.Now().Add(time.Minute); ; time.Sleep(200 * time.Millisecond) {
		d, err := c.DescribeWorkflowExecution(ctx, ProjectID("q"), "")
		if err == nil && d.WorkflowExecutionInfo.Execution.RunId != run.GetRunID() {
			break
		}
		if time.Now().After(end) {
			t.Fatal("the project did not continue as new within a minute")
		}
	}
	saveHistory(t, c, ProjectID("q"), run.GetRunID(), w.a.RunsDir, providerHistories[1])
	c.TerminateWorkflow(ctx, ProjectID("q"), "", "recorded")
}

// renamed is cfg for another project.
func renamed(cfg ProjectConfig, name string) ProjectConfig {
	cfg.Name = name
	return cfg
}

// resumedReviewHistories are an item whose review is limited and which the
// owner resumes, so a gate check comes before the review. The first was
// recorded by the code from before issue #637, which told the project of the
// bypass at the resume. It was recorded once and stays as it was: it covers
// the old branch of GetVersion("provider-bypass-at-stage"), and the second,
// which TestFR16AC5_RecordResumedReviewHistory writes, the new one.
var resumedReviewHistories = []string{"item_resumed_review_pre_change.json", "item_resumed_review.json"}

// TestFR16AC5_RecordResumedReviewHistory writes resumedReviewHistories[1] from
// a run on a local Temporal dev server. It runs only with AGENT_LOOP_LIVE=1
// and AGENT_LOOP_RECORD=1.
func TestFR16AC5_RecordResumedReviewHistory(t *testing.T) {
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
	item := w.item()
	w.handle(contract.StageImplement, passing("agent/"+string(item)))
	w.handle(contract.StageReview, limitedThen(1, time.Second, "claude:me", approving()))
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
	cfg.PollInterval = time.Second
	cfg.Item.PollInterval = time.Second
	cfg.SupervisorInterval = time.Hour
	if _, err := c.ExecuteWorkflow(ctx, client.StartWorkflowOptions{ID: ProjectID("p"), TaskQueue: CoreQueue}, ProjectWorkflow, ProjectInput{Config: cfg}); err != nil {
		t.Fatal(err)
	}
	itemID := core.ClaimFor("p", string(item), 0).WorkflowID
	until := func(what string, ok func() bool) {
		t.Helper()
		for end := time.Now().Add(2 * time.Minute); !ok(); time.Sleep(200 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("%s: not within two minutes", what)
			}
		}
	}
	until("the review is limited", func() bool {
		var v ItemView
		r, err := c.QueryWorkflow(ctx, itemID, "", QueryState)
		return err == nil && r.Get(&v) == nil && v.State.State == core.StateWaitingLimit
	})
	if err := c.SignalWorkflow(ctx, itemID, "", SignalEvent, MustSignal(core.OwnerCommand{At: core.At{Time: time.Now()}, Command: core.CommandResume})); err != nil {
		t.Fatal(err)
	}
	until("the item merges", func() bool {
		it, err := w.f.Tracker().Item(ctx, item)
		return err == nil && it.CloseReason == ports.CloseCompleted
	})
	if err := c.GetWorkflow(ctx, itemID, "").Get(ctx, nil); err != nil {
		t.Fatal(err)
	}
	saveHistory(t, c, itemID, "", w.a.RunsDir, resumedReviewHistories[1])
	c.TerminateWorkflow(ctx, ProjectID("p"), "", "recorded")
}
