package workflows

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	commonpb "go.temporal.io/api/common/v1"

	"github.com/stretchr/testify/mock"
	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/converter"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/worker"
	"go.temporal.io/sdk/workflow"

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
	if served[0] == wf {
		w.runProject()
		return w, tr, polls
	}
	// A refused activity fails the stale workflow (its first refusal may
	// come from any activity it runs before Poll).
	w.env.OnSignalExternalWorkflow(mock.Anything, DeploymentID, "", SignalRegister, mock.Anything).Return(nil).Maybe()
	w.deployment()
	w.env.ExecuteWorkflow(ProjectWorkflow, ProjectInput{Config: w.cfg})
	var app *temporal.ApplicationError
	if err := w.env.GetWorkflowError(); !errors.As(err, &app) || app.Type() != ForeignProjectError || !app.NonRetryable() {
		t.Fatalf("the stale workflow ended with %v, want a non-retryable %s error", err, ForeignProjectError)
	}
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

// TECHNICAL-SPEC §6.1, work plan #477 D2: the project a workflow ID names.
func TestFR15AC3_ProjectOfWorkflow(t *testing.T) {
	for id, want := range map[string]string{
		"project/mdtoc-e2e": "mdtoc-e2e", "item/p/3": "p", "mint/p": "p", "plan/p/plan-1": "p",
		"deployment": "", "project/": "", "item/p": "", "plan//x": "", "mint/a/b": "", "other/p": "",
	} {
		got, ok := ProjectOfWorkflow(id)
		if got != want || ok != (want != "") {
			t.Errorf("%q: %q %v, want %q", id, got, ok, want)
		}
	}
}

// probeWorkflow runs the probe activity with no project in its input, as
// an earlier build's workflow did: its activity has no project header.
func probeWorkflow(ctx workflow.Context) error {
	ctx = workflow.WithActivityOptions(ctx, workflow.ActivityOptions{StartToCloseTimeout: time.Minute})
	return workflow.ExecuteActivity(ctx, "Probe").Get(ctx, nil)
}

// FR-15 AC3, work plan #477 D2: an activity scheduled without the project
// header is scoped by its workflow ID; one of a workflow that names no
// project runs.
func TestFR15AC3_HeaderlessActivityScopedByWorkflowID(t *testing.T) {
	for id, refused := range map[string]bool{"item/old/3": true, "project/new": false, "deployment": false} {
		t.Run(id, func(t *testing.T) {
			var s testsuite.WorkflowTestSuite
			env := s.NewTestWorkflowEnvironment()
			ran := false
			env.RegisterWorkflowWithOptions(probeWorkflow, workflow.RegisterOptions{Name: "Probe"})
			env.RegisterActivityWithOptions(func(context.Context) error { ran = true; return nil }, activity.RegisterOptions{Name: "Probe"})
			env.SetWorkerOptions(ServeOnly(worker.Options{}, []string{"new"}))
			env.SetStartWorkflowOptions(client.StartWorkflowOptions{ID: id})
			env.ExecuteWorkflow("Probe")
			err := env.GetWorkflowError()
			var app *temporal.ApplicationError
			if refused != (errors.As(err, &app) && app.Type() == ForeignProjectError) || ran == refused {
				t.Fatalf("refused %v: error %v, ran %v", refused, err, ran)
			}
		})
	}
}

// FR-15 AC3, work plan #477 D1: the workflow side names the project in the
// header from the workflow's input, and the activity side prefers it to
// the workflow ID.
func TestFR15AC3_HeaderNamesTheInputsProject(t *testing.T) {
	for _, c := range []struct {
		in   any
		want string
	}{
		{ProjectInput{Config: ProjectConfig{Name: "a"}}, "a"},
		{&ItemInput{Settings: ItemSettings{Project: "b"}}, "b"},
		{MintInput{Settings: ItemSettings{Project: "c"}}, "c"},
		{MaterialiseInput{Settings: ItemSettings{Project: "d"}}, "d"},
		{DeploymentState{}, ""},
	} {
		if got := inputProject([]any{c.in}); got != c.want {
			t.Errorf("%T: %q, want %q", c.in, got, c.want)
		}
	}
	p, _ := converter.GetDefaultDataConverter().ToPayload("hdr")
	if got, ok := activityProject(map[string]*commonpb.Payload{ProjectHeader: p}, "item/other/1"); got != "hdr" || !ok {
		t.Errorf("header ignored: %q %v", got, ok)
	}
}
