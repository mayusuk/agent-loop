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

// cutShortHistories are an item in a project with an environment whose
// address run pushes and then stops at its provider's limit. The first was
// recorded by the code from before issue #640, which reviewed the pushed head
// with no environment check. It was recorded once and stays as it was: it
// covers the old branch of GetVersion("coder-push-read"), and the second,
// which TestTECH85_RecordCutShortHistory writes, the new one.
var cutShortHistories = []string{"item_cut_short_push_pre_change.json", "item_cut_short_push.json"}

// TestTECH85_RecordCutShortHistory writes cutShortHistories[1] from a run on a
// local Temporal dev server. It runs only with AGENT_LOOP_LIVE=1 and
// AGENT_LOOP_RECORD=1.
func TestTECH85_RecordCutShortHistory(t *testing.T) {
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

	w, item, _ := envWF(t)
	w.a.Now = time.Now
	branch := "agent/" + string(item)
	w.handle(contract.StageReview, findingThenAddressed())
	w.handle(contract.StageAddress, pushThenLimited(branch))
	for _, q := range []string{CoreQueue, CapabilityQueue(nil), CapabilityQueue([]string{"agent", "docker"})} {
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
	for end := time.Now().Add(3 * time.Minute); ; time.Sleep(200 * time.Millisecond) {
		it, err := w.f.Tracker().Item(ctx, item)
		if err == nil && it.CloseReason == ports.CloseCompleted {
			break
		}
		if time.Now().After(end) {
			t.Fatal("the item did not merge within three minutes")
		}
	}
	if err := c.GetWorkflow(ctx, itemID, "").Get(ctx, nil); err != nil {
		t.Fatal(err)
	}
	saveHistory(t, c, itemID, "", w.a.RunsDir, cutShortHistories[1])
	c.TerminateWorkflow(ctx, ProjectID("p"), "", "recorded")
}

// findingThenAddressed is a review with one blocking finding, then reviews
// that rule every finding addressed.
func findingThenAddressed() handler {
	reviews := 0
	return func(h *harness, in contract.Input, out string) string {
		if reviews++; reviews == 1 {
			return reviewer(nil, []newF{{score: 4}})(h, in, out)
		}
		st := map[string]contract.FindingStatus{}
		for _, id := range in.Review.RuleFindings {
			st[id] = contract.StatusAddressed
		}
		return reviewer(st, nil)(h, in, out)
	}
}

// pushThenLimited is an address run that pushes a commit whose gate passes
// and then stops at its provider's limit.
func pushThenLimited(branch string) handler {
	return func(h *harness, in contract.Input, out string) string {
		if err := h.f.SetGate(h.push(branch), "ci", ports.GatePass); err != nil {
			h.t.Errorf("gate: %v", err)
		}
		return limitedThen(1, time.Second, "claude:me", nil)(h, in, out)
	}
}
