package workflows

import (
	"context"
	"os"
	"slices"
	"testing"
	"time"

	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/worker"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/internal/adapters/fake"
	"github.com/mayusuk/agent-loop/internal/core"
	"github.com/mayusuk/agent-loop/internal/ports"
)

// handBackHistories are an item whose review stage moved to Docker after it
// started, taken by a worker without Docker. The first was recorded by the
// code from before issue #650: the review fails until the item escalates, and
// the owner closes it. It was recorded once and stays as it was. In the second,
// which TestFR14AC5_RecordHandBackHistory writes, the review is handed back, so
// it covers GetVersion("docker-hand-back").
var handBackHistories = []string{"item_docker_hand_back_pre_change.json", "item_docker_hand_back.json"}

// TestFR14AC5_RecordHandBackHistory writes handBackHistories[1] from a run on a
// local Temporal dev server, with a worker for each host. It runs only with
// AGENT_LOOP_LIVE=1 and AGENT_LOOP_RECORD=1.
func TestFR14AC5_RecordHandBackHistory(t *testing.T) {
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
	w.handle(contract.StageReview, approving())
	h := twoHosts(w, contract.StageReview)
	defer historyWorkers(t, c, h.linux, CapabilityQueue([]string{"agent", dockerCap}))()
	mac := worker.New(c, ProjectQueue("p", CapabilityQueue(nil)), worker.Options{Identity: historyIdentity})
	RegisterActivities(mac, h.mac)
	if err := mac.Start(); err != nil {
		t.Fatal(err)
	}
	defer mac.Stop()

	cfg := w.cfg
	cfg.PollInterval = time.Second
	cfg.Item.PollInterval = time.Second
	cfg.SupervisorInterval = time.Hour
	if _, err := c.ExecuteWorkflow(ctx, client.StartWorkflowOptions{ID: ProjectID("p"), TaskQueue: CoreQueue}, ProjectWorkflow, ProjectInput{Config: cfg}); err != nil {
		t.Fatal(err)
	}
	itemID := core.ClaimFor("p", string(item), 0).WorkflowID
	for end := time.Now().Add(3 * time.Minute); w.itemState(item).CloseReason == ports.CloseOpen; time.Sleep(200 * time.Millisecond) {
		if slices.Contains(w.rec.states(), core.StateEscalated) {
			if err := w.f.CloseItem(fake.Owner, item, ports.CloseNotDone); err != nil {
				t.Fatal(err)
			}
		}
		if time.Now().After(end) {
			t.Fatal("the item did not end within three minutes")
		}
	}
	if err := c.GetWorkflow(ctx, itemID, "").Get(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if got := w.itemState(item).CloseReason; got != ports.CloseCompleted {
		t.Errorf("the item closed as %s, want it merged", got)
	}
	saveHistory(t, c, itemID, "", w.a.RunsDir, handBackHistories[1])
	c.TerminateWorkflow(ctx, ProjectID("p"), "", "recorded")
}
