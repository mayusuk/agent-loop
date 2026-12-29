package workflows

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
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
	"github.com/mayusuk/agent-loop/internal/core"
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
func foreignProjectRun(t *testing.T, wf string, served []string, logs io.Writer) (*wfHarness, *countingTracker, []error) {
	t.Helper()
	w := newWFLogging(t, logs)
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
// deployment schedules Poll. A worker built for
// the one registered project (mayusuk-focus) refuses it, non-retryably,
// and never reads that project's tracker or claims its items with the
// stale workflow.
func TestFR15AC3_WorkerRefusesForeignProjectActivity(t *testing.T) {
	var logs bytes.Buffer
	w, tr, polls := foreignProjectRun(t, "mdtoc-e2e", []string{"mayusuk-focus"}, &logs)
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
	// The worker logs the refusal at error level, with the project and the
	// workflow (TECHNICAL-SPEC §6.1, work plan #477 D3, review R1).
	var refused []string
	for _, l := range strings.Split(logs.String(), "\n") {
		if strings.Contains(l, `msg="Refused another project's activity"`) {
			refused = append(refused, l)
		}
	}
	if len(refused) == 0 {
		t.Fatalf("no refusal logged:\n%s", logs.String())
	}
	for _, want := range []string{"level=ERROR", "Project=mdtoc-e2e", "Served=mayusuk-focus", "WorkflowID=project/mdtoc-e2e", "ActivityType="} {
		if !strings.Contains(refused[0], want) {
			t.Errorf("refusal log %q doesn't have %q", refused[0], want)
		}
	}
}

// FR-15 AC3: the same workflow on a worker that serves its project runs as
// before.
func TestFR15AC3_WorkerRunsItsOwnProjectsActivities(t *testing.T) {
	var logs bytes.Buffer
	_, tr, polls := foreignProjectRun(t, "mdtoc-e2e", []string{"mdtoc-e2e"}, &logs)
	if tr.changes.Load() == 0 {
		t.Fatal("the worker didn't read the change feed for its own project")
	}
	for _, err := range polls {
		if err != nil {
			t.Fatalf("Poll failed: %v", err)
		}
	}
	if strings.Contains(logs.String(), "Refused another project's activity") {
		t.Fatal("the worker logged a refusal of its own project's activity")
	}
}

// TECHNICAL-SPEC §6.1, work plan #477 D2: the project a workflow ID names.
func TestFR15AC3_ProjectOfWorkflow(t *testing.T) {
	for id, want := range map[string]string{
		"project/mdtoc-e2e": "mdtoc-e2e", "item/p/3": "p", "mint/p": "p", "plan/p/plan-1": "p",
		"deployment": "", "project/": "", "item/p": "", "item/acme/web/3": "acme/web", "plan/acme/web/plan-1": "acme/web", "item/p/": "", "plan//x": "", "mint/a/b": "a/b", "project/acme/web": "acme/web", "other/p": "",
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
		{&ProjectInput{Config: ProjectConfig{Name: "a2"}}, "a2"},
		{ItemInput{Settings: ItemSettings{Project: "b2"}}, "b2"},
		{&MintInput{Settings: ItemSettings{Project: "c2"}}, "c2"},
		{&MaterialiseInput{Settings: ItemSettings{Project: "d2"}}, "d2"},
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

// scopedItemHistory is an item from claim to merge recorded with the
// project scope: every activity it schedules carries ProjectHeader (work
// plan #477). The histories recorded before carry none, and both replay.
const scopedItemHistory = "item_claim_to_merge_scoped.json"

// TestFR15AC3_RecordScopedHistory writes scopedItemHistory from a run on a
// local Temporal dev server, with the workers scoped as cmd/agent-loop
// scopes them. It runs only with AGENT_LOOP_LIVE=1 and AGENT_LOOP_RECORD=1.
func TestFR15AC3_RecordScopedHistory(t *testing.T) {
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
	for _, q := range []string{CoreQueue, ProjectQueue("p", CoreQueue), ProjectQueue("p", CapabilityQueue(nil))} {
		wk := worker.New(c, q, ServeOnly(worker.Options{Identity: historyIdentity, Interceptors: ScopeInterceptors()}, []string{"p"}))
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
	deadline := time.Now().Add(time.Minute)
	for {
		it, err := w.f.Tracker().Item(ctx, item)
		if err != nil {
			t.Fatal(err)
		}
		if it.CloseReason == ports.CloseCompleted {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the item did not merge within a minute")
		}
		time.Sleep(200 * time.Millisecond)
	}
	if err := c.GetWorkflow(ctx, itemID, "").Get(ctx, nil); err != nil {
		t.Fatal(err)
	}
	saveHistory(t, c, itemID, "", w.a.RunsDir, scopedItemHistory)
	c.TerminateWorkflow(ctx, ProjectID("p"), "", "recorded")
}

// TestFR15AC3_ScopedHistoryCarriesTheProject: every activity in the scoped
// history names project p in its header, so the replay test covers it.
func TestFR15AC3_ScopedHistoryCarriesTheProject(t *testing.T) {
	f, err := os.Open(filepath.Join("testdata", "histories", scopedItemHistory))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	h, err := client.HistoryFromJSON(f, client.HistoryJSONOptions{})
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, e := range h.Events {
		a := e.GetActivityTaskScheduledEventAttributes()
		if a == nil {
			continue
		}
		n++
		if got, ok := activityProject(a.GetHeader().GetFields(), ""); !ok || got != "p" {
			t.Errorf("activity %s names project %q", a.GetActivityType().GetName(), got)
		}
	}
	if n == 0 {
		t.Fatal("the history schedules no activity")
	}
}

// Work plan #477 D1, D2: the activity side reads the header the workflow
// side set, and prefers it to the workflow ID; a worker built without
// ServeOnly (the server's, and the replayer) refuses nothing.
func TestFR15AC3_HeaderReachesTheWorker(t *testing.T) {
	for _, c := range []struct {
		name    string
		opts    worker.Options
		project string
		refused bool
	}{
		{"header names a served project, the ID another", ServeOnly(worker.Options{}, []string{"new"}), "new", false},
		{"header names another project, the ID a served one", ServeOnly(worker.Options{}, []string{"old"}), "new", true},
		{"unscoped worker", worker.Options{Interceptors: ScopeInterceptors()}, "old", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			var s testsuite.WorkflowTestSuite
			env := s.NewTestWorkflowEnvironment()
			ran := false
			env.RegisterWorkflowWithOptions(func(ctx workflow.Context, _ ItemInput) error { return probeWorkflow(ctx) }, workflow.RegisterOptions{Name: "Item"})
			env.RegisterActivityWithOptions(func(context.Context) error { ran = true; return nil }, activity.RegisterOptions{Name: "Probe"})
			env.SetWorkerOptions(c.opts)
			env.SetStartWorkflowOptions(client.StartWorkflowOptions{ID: "item/old/3"})
			env.ExecuteWorkflow("Item", ItemInput{Settings: ItemSettings{Project: c.project}})
			err := env.GetWorkflowError()
			var app *temporal.ApplicationError
			if refused := errors.As(err, &app) && app.Type() == ForeignProjectError; refused != c.refused || ran == c.refused {
				t.Fatalf("error %v, ran %v, want refused %v", err, ran, c.refused)
			}
		})
	}
}

// ServeOnly keeps the other options and leaves one project scope, the
// served one, in place of WorkerOptions' own.
func TestFR15AC3_ServeOnlyReplacesTheScope(t *testing.T) {
	opts := ServeOnly(WorkerOptions("b1"), []string{"x"})
	if opts.DeploymentOptions.Version.BuildID != "b1" {
		t.Errorf("options lost: %+v", opts.DeploymentOptions)
	}
	var scopes []*projectScope
	for _, i := range opts.Interceptors {
		if p, ok := i.(*projectScope); ok {
			scopes = append(scopes, p)
		}
	}
	if len(scopes) != 1 || len(scopes[0].served) != 1 || scopes[0].served[0] != "x" {
		t.Fatalf("scopes %+v", scopes)
	}
	if len(WorkerOptions("b1").Interceptors) != 1 {
		t.Fatal("ServeOnly changed WorkerOptions' interceptors")
	}
}
