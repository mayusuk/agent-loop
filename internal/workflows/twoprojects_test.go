package workflows

import (
	"fmt"
	"slices"
	"testing"
	"time"

	enumspb "go.temporal.io/api/enums/v1"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/worker"
	"go.temporal.io/sdk/workflow"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/internal/core"
)

// twoProjects runs DeploymentWorkflow and the ProjectWorkflows of projects a
// and b beside each other. script stands in for their stage runs: it asks the
// projects for admission and gets their answers.
type twoProjects struct {
	t   *testing.T
	ctx workflow.Context
	in  workflow.ReceiveChannel
	// got are the last answers, by run ID.
	got map[string]AdmissionReply
}

const stagesID = "fake/stages"

func runTwoProjects(t *testing.T, limit int, a, b ProjectConfig, script func(*twoProjects)) {
	t.Helper()
	w := newWF(t) // no items, so the projects' polls find nothing
	w.env.SetStartWorkflowOptions(client.StartWorkflowOptions{ID: stagesID})
	w.env.SetWorkerOptions(ServeOnly(worker.Options{}, []string{"a", "b"}))
	run := func(ctx workflow.Context) error {
		tp := &twoProjects{t: t, ctx: ctx, in: workflow.GetSignalChannel(ctx, SignalAdmission), got: map[string]AdmissionReply{}}
		start := func(id string, wf, in any) {
			cctx := workflow.WithChildOptions(ctx, workflow.ChildWorkflowOptions{WorkflowID: id, ParentClosePolicy: enumspb.PARENT_CLOSE_POLICY_TERMINATE})
			if err := workflow.ExecuteChildWorkflow(cctx, wf, in).GetChildWorkflowExecution().Get(ctx, nil); err != nil {
				t.Error(err)
			}
		}
		start(DeploymentID, DeploymentWorkflow, DeploymentState{Limit: limit})
		for name, cfg := range map[string]ProjectConfig{"a": a, "b": b} {
			c := w.cfg
			c.Name, c.Item.Project, c.SupervisorInterval = name, name, 12*time.Hour
			c.AgentRuns, c.DailyRuns = cfg.AgentRuns, cfg.DailyRuns
			start(ProjectID(name), ProjectWorkflow, ProjectInput{Config: c})
		}
		tp.settle()
		script(tp)
		return nil
	}
	w.env.RegisterWorkflowWithOptions(run, workflow.RegisterOptions{Name: "twoProjects"})
	w.env.ExecuteWorkflow("twoProjects")
	if err := w.env.GetWorkflowError(); err != nil {
		t.Fatal(err)
	}
}

// settle lets the workflows handle what they were sent.
func (tp *twoProjects) settle() {
	_ = workflow.Sleep(tp.ctx, 5*time.Second)
	for r := (AdmissionReply{}); tp.in.ReceiveAsync(&r); r = (AdmissionReply{}) {
		tp.got[r.RunID] = r
	}
}

func (tp *twoProjects) send(id, signal string, arg any) {
	tp.t.Helper()
	if err := workflow.SignalExternalWorkflow(tp.ctx, id, "", signal, arg).Get(tp.ctx, nil); err != nil {
		tp.t.Errorf("signal %s to %s: %v", signal, id, err)
	}
	tp.settle()
}

// ask is a stage run of the project that asks for its slot.
func (tp *twoProjects) ask(project, run string) {
	tp.t.Helper()
	tp.send(ProjectID(project), SignalAdmit, AdmitRequest{WorkflowID: stagesID, Item: project + "-item", RunID: run,
		Agent: true, Slots: true, Stage: contract.StageImplement})
}

func (tp *twoProjects) end(project, run string) {
	tp.t.Helper()
	tp.send(ProjectID(project), SignalSlotReleased, SlotReleased{WorkflowID: stagesID, RunID: run})
}

func (tp *twoProjects) want(run string, adm core.Admission, reason string) {
	tp.t.Helper()
	if r := tp.got[run]; r.Admission != adm || r.Reason != reason {
		tp.t.Errorf("run %s: answered %q %q, want %q %q", run, r.Admission, r.Reason, adm, reason)
	}
}

// FR-15 AC2: a pause, a daily limit, a provider limit and full agent-run slots
// of one project leave the other project working.
func TestFR15AC2_AProjectsLimitsLeaveTheOtherWorking(t *testing.T) {
	for name, tc := range map[string]struct {
		a      ProjectConfig
		before func(*twoProjects)
		want   core.Admission
		reason string
	}{
		"pause": {before: func(tp *twoProjects) { tp.send(ProjectID("a"), SignalPause, PauseSignal{Paused: true}) }},
		"daily limit": {a: ProjectConfig{DailyRuns: 1}, before: func(tp *twoProjects) { tp.ask("a", "a0"); tp.end("a", "a0") },
			want: core.AdmitWaitingLimit},
		"provider limit": {before: func(tp *twoProjects) {
			tp.send(ProjectID("a"), SignalProviderWait, ProviderWaitSignal{WorkflowID: stagesID, Item: "a-item",
				Stage: contract.StageImplement, Scope: "claude:me", Until: workflow.Now(tp.ctx).Add(time.Hour)})
		}, want: core.AdmitWaitingLimit, reason: core.WaitProviderLimit},
		"agent-run slots": {a: ProjectConfig{AgentRuns: 1}, before: func(tp *twoProjects) { tp.ask("a", "a0") }, want: AdmitWaitSlot},
	} {
		t.Run(name, func(t *testing.T) {
			runTwoProjects(t, 4, tc.a, ProjectConfig{}, func(tp *twoProjects) {
				tc.before(tp)
				tp.ask("a", "a1")
				tp.want("a1", tc.want, tc.reason)
				tp.ask("b", "b1")
				tp.want("b1", core.AdmitGranted, "")
			})
		})
	}
}

// FR-16 AC2, FR-15 AC2: the deployment's agent_runs limit holds across both
// projects, and a project that waits gets the next free slot, however many
// runs the other project has waiting.
func TestFR16AC2_BothProjectsGetTheDeploymentsSlots(t *testing.T) {
	runTwoProjects(t, 2, ProjectConfig{AgentRuns: 2}, ProjectConfig{AgentRuns: 2}, func(tp *twoProjects) {
		granted := func() (runs []string) {
			for run, r := range tp.got {
				if r.Admission == core.AdmitGranted {
					runs = append(runs, run)
				}
			}
			slices.Sort(runs)
			return runs
		}
		step := func(what string, want ...string) {
			t.Helper()
			if got := granted(); !slices.Equal(got, want) {
				t.Errorf("%s: granted %v, want %v", what, got, want)
			}
		}
		for i := range 4 {
			tp.ask("a", fmt.Sprintf("a%d", i))
		}
		tp.ask("b", "b0")
		step("a took both slots", "a0", "a1")
		tp.end("a", "a0")
		step("a's first run ended", "a0", "a1", "b0")
		tp.end("a", "a1")
		step("a's second run ended", "a0", "a1", "a2", "b0")
	})
}
