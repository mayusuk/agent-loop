package workflows

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/converter"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/worker"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/internal/ports"
)

// countingTracker counts the reads of the change feed, which Poll makes
// first.
type countingTracker struct {
	ports.WorkTracker
	changes atomic.Int32
}

func (c *countingTracker) Changes(ctx context.Context, cur ports.Cursor) ([]ports.ItemEvent, ports.Cursor, error) {
	c.changes.Add(1)
	return c.WorkTracker.Changes(ctx, cur)
}

// foreignProjectRun runs a ProjectWorkflow for project wf on a worker that
// serves only served, with a ready item, and returns the tracker's feed
// reads and the error each Poll ended with.
func foreignProjectRun(t *testing.T, wf string, served []string) (*wfHarness, *countingTracker, []error) {
	t.Helper()
	w := newWF(t)
	item := w.item()
	w.handle(contract.StageImplement, passing("agent/"+string(item)))
	w.handle(contract.StageReview, approving())
	tr := &countingTracker{WorkTracker: w.a.Tracker}
	w.a.Tracker = tr
	w.cfg.Name = wf
	w.env.SetStartWorkflowOptions(client.StartWorkflowOptions{ID: ProjectID(wf)})
	w.env.SetWorkerOptions(ServeOnly(worker.Options{}, served))
	var polls []error
	w.env.SetOnActivityCompletedListener(func(info *activity.Info, _ converter.EncodedValue, err error) {
		if info.ActivityType.Name == "Poll" {
			polls = append(polls, err)
		}
	})
	w.runProject()
	return w, tr, polls
}

// FR-15 AC3, TECHNICAL-SPEC §6.1 "Project scoping", #477: a ProjectWorkflow
// left running after its project (mdtoc-e2e) was removed from the
// deployment schedules Poll on the shared core queue. A worker built for
// the one registered project (mayusuk-focus) refuses it, non-retryably,
// and never reads that project's tracker or claims its items with the
// stale workflow.
func TestFR15AC3_WorkerRefusesForeignProjectActivity(t *testing.T) {
	w, tr, polls := foreignProjectRun(t, "mdtoc-e2e", []string{"mayusuk-focus"})
	if n := tr.changes.Load(); n != 0 {
		t.Errorf("the worker read mayusuk-focus's change feed %d times for mdtoc-e2e's workflow", n)
	}
	if len(polls) == 0 {
		t.Fatal("no Poll ran")
	}
	for _, err := range polls {
		var app *temporal.ApplicationError
		if !errors.As(err, &app) || app.Type() != ForeignProjectError || !app.NonRetryable() {
			t.Fatalf("Poll ended with %v, want a non-retryable %s error", err, ForeignProjectError)
		}
	}
	if claimed := w.rec.states(); len(claimed) != 0 {
		t.Fatalf("the stale workflow moved items through %v", claimed)
	}
}

// FR-15 AC3: the same workflow on a worker that serves its project runs as
// before.
func TestFR15AC3_WorkerRunsItsOwnProjectsActivities(t *testing.T) {
	_, tr, polls := foreignProjectRun(t, "mdtoc-e2e", []string{"mdtoc-e2e"})
	if tr.changes.Load() == 0 {
		t.Fatal("the worker didn't read the change feed for its own project")
	}
	for _, err := range polls {
		if err != nil {
			t.Fatalf("Poll failed: %v", err)
		}
	}
}
