package workflows

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/mock"
	enumspb "go.temporal.io/api/enums/v1"
	"go.temporal.io/sdk/converter"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/workflow"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/internal/core"
)

// planEnv runs MaterialiseWorkflow on its own, with every activity mocked
// and the project's side (admission, plan state) answered by the test.
type planEnv struct {
	t   *testing.T
	env *testsuite.TestWorkflowEnvironment

	mu       sync.Mutex
	versions []PlanVersionReport // PlanVersion answers in order; the last repeats
	reports  []MaterialiseReport // Materialise answers in order; the last repeats
	block    bool                // Materialise runs past its time limit
	runs     []int               // the attempt of each Materialise run
	notes    []NotifyRequest
	states   []core.State // plan states sent to the project

	closedAt time.Duration // PlanTasks says every task item is closed from this time on; zero: never
	started  time.Time
	checks   int      // PlanTasks calls
	closes   []string // tracking items closed
	decided  []string // events of the decision records written
	items    [][]string

	admitDelay time.Duration        // the project grants admission this long after the request
	comments   []PlanCommentRequest // abandon comments written
	onNotify   func(n int)          // called with the count of notifications after each one
}

func newPlanEnv(t *testing.T) *planEnv {
	s := &testsuite.WorkflowTestSuite{}
	p := &planEnv{t: t, env: s.NewTestWorkflowEnvironment()}
	p.started = p.env.Now()
	p.env.SetTestTimeout(10 * time.Second)
	RegisterWorkflows(p.env)
	RegisterActivities(p.env, &Activities{})
	p.env.OnActivity("PlanVersion", mock.Anything, mock.Anything).Return(func(context.Context, string) (PlanVersionReport, error) {
		p.mu.Lock()
		defer p.mu.Unlock()
		if len(p.versions) == 0 {
			return PlanVersionReport{}, nil
		}
		v := p.versions[0]
		if len(p.versions) > 1 {
			p.versions = p.versions[1:]
		}
		return v, nil
	})
	p.env.OnActivity("Materialise", mock.Anything, mock.Anything).Return(func(_ context.Context, req MaterialiseRequest) (MaterialiseReport, error) {
		p.mu.Lock()
		p.runs = append(p.runs, req.Action.Attempt)
		block := p.block
		var r MaterialiseReport
		if len(p.reports) > 0 {
			r = p.reports[0]
			if len(p.reports) > 1 {
				p.reports = p.reports[1:]
			}
		}
		p.mu.Unlock()
		if block {
			return MaterialiseReport{}, temporal.NewTimeoutError(enumspb.TIMEOUT_TYPE_START_TO_CLOSE, nil)
		}
		if r.Reason == "timeout" {
			return MaterialiseReport{}, temporal.NewTimeoutError(enumspb.TIMEOUT_TYPE_START_TO_CLOSE, nil)
		}
		if r.Reason == "crash" {
			// A crash with no details: another error type.
			return MaterialiseReport{}, temporal.NewApplicationError("worker lost", "SomethingElse")
		}
		if r.Outcome == "" && len(r.Labelled) > 0 {
			// A stopped run: the error again, with the items it finished.
			return MaterialiseReport{}, temporal.NewApplicationError("tracker down", LabelledErrorType, r.Labelled)
		}
		return r, nil
	})
	p.env.OnActivity("Notify", mock.Anything, mock.Anything).Return(func(_ context.Context, req NotifyRequest) error {
		p.mu.Lock()
		defer p.mu.Unlock()
		p.notes = append(p.notes, req)
		if p.onNotify != nil {
			p.onNotify(len(p.notes))
		}
		return nil
	})
	p.env.OnActivity("SetMarker", mock.Anything, mock.Anything).Return(nil)
	p.env.OnActivity("RecordPlanDecision", mock.Anything, mock.Anything).Return(func(_ context.Context, req PlanDecisionRequest) error {
		p.mu.Lock()
		defer p.mu.Unlock()
		p.decided = append(p.decided, req.Record.Event)
		return nil
	})
	p.env.OnActivity("PlanTasks", mock.Anything, mock.Anything).Return(func(_ context.Context, req PlanTasksRequest) (bool, error) {
		p.mu.Lock()
		defer p.mu.Unlock()
		p.checks++
		p.items = append(p.items, req.Items)
		return p.closedAt > 0 && p.env.Now().Sub(p.started) >= p.closedAt, nil
	})
	p.env.OnActivity("CommentPlan", mock.Anything, mock.Anything).Return(func(_ context.Context, req PlanCommentRequest) error {
		p.mu.Lock()
		defer p.mu.Unlock()
		p.comments = append(p.comments, req)
		return nil
	})
	p.env.OnActivity("CloseTracking", mock.Anything, mock.Anything).Return(func(_ context.Context, req CloseTrackingRequest) error {
		p.mu.Lock()
		defer p.mu.Unlock()
		p.closes = append(p.closes, req.Action.Tracking)
		return nil
	})
	p.env.OnSignalExternalWorkflow(mock.Anything, ProjectID("p"), "", SignalAdmit, mock.Anything).Return(
		func(_, _, _, _ string, arg interface{}) error {
			req := arg.(AdmitRequest)
			p.env.RegisterDelayedCallback(func() {
				p.env.SignalWorkflow(SignalAdmission, AdmissionReply{RunID: req.RunID, Admission: core.AdmitGranted})
			}, p.admitDelay)
			return nil
		})
	p.env.OnSignalExternalWorkflow(mock.Anything, ProjectID("p"), "", SignalPlanState, mock.Anything).Return(
		func(_, _, _, _ string, arg interface{}) error {
			p.mu.Lock()
			defer p.mu.Unlock()
			p.states = append(p.states, arg.(PlanUpdate).Plan.State)
			return nil
		})
	return p
}

// start is the input the project gives the plan workflow after deciding
// the proposal's merge by by.
func (p *planEnv) start(by core.Role) MaterialiseInput {
	s := core.PlanState{State: core.StatePlanProposed, WorkflowID: "mint/p", MintID: "mint-1", PlanKey: "003-auth", Proposal: "57"}
	s, actions := core.DecidePlan(s, core.ChangeMerged{At: core.At{Time: p.env.Now()}, By: by, Change: "57"}, core.Policy{})
	in := MaterialiseInput{Settings: ItemSettings{Project: "p"}, WorkflowID: PlanWorkflowID("p", "003-auth"), Plan: s, Seen: PlanSeen{Change: "57"}}
	for _, a := range actions {
		if m, ok := a.(core.Materialise); ok {
			in.Run = &m
		}
	}
	return in
}

// version sends the plan's latest version at d, as the project's poll does.
func (p *planEnv) version(d time.Duration, v PlanVersionReport) {
	p.env.RegisterDelayedCallback(func() { p.env.SignalWorkflow(SignalPlanVersion, v) }, d)
}

// at merged at commit by by, through change ch.
func at(commit, ch string, by core.Role) PlanVersionReport {
	return PlanVersionReport{Found: true, Commit: commit, Change: ch, Fix: &core.PlanFixMerged{By: by, Change: ch}}
}

// run runs the workflow until it ends or, while it waits for the owner,
// until the test cancels it at d.
func (p *planEnv) run(in MaterialiseInput, d time.Duration) (core.PlanState, error) {
	p.t.Helper()
	var view PlanView
	p.env.RegisterDelayedCallback(func() {
		v, err := p.env.QueryWorkflow(QueryState)
		if err == nil {
			_ = v.Get(&view)
		}
		p.env.CancelWorkflow()
	}, d)
	p.env.ExecuteWorkflow(MaterialiseWorkflow, in)
	if !p.env.IsWorkflowCompleted() {
		p.t.Fatal("plan workflow did not finish")
	}
	return view.State, p.env.GetWorkflowError()
}

func (p *planEnv) attempts() []int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.runs)
}

func (p *planEnv) reasons() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []string
	for _, n := range p.notes {
		out = append(out, string(n.Action.Reason))
	}
	return out
}

var (
	failedRun = MaterialiseReport{Outcome: contract.OutcomeFailed, Reason: "plans/003-auth/ is not on the base branch"}
	doneRun   = MaterialiseReport{Outcome: contract.OutcomeDone, Items: []string{"10", "11"}, Tracking: "12", Commit: "c2"}
)

// FR-17 AC8, work plan #159 D1, D2, review R1: the plan directory isn't on
// the base, so no run ever reads the plan and it escalates with
// retries_exhausted. The workflow stays and waits. The owner's merge that
// adds the directory is a version it hasn't seen, so it restarts
// materialise with attempt 1, and the plan is materialised.
func TestFR17AC8_FixAfterMissingPlanRestarts(t *testing.T) {
	p := newPlanEnv(t)
	p.versions = []PlanVersionReport{{}}
	p.reports = []MaterialiseReport{failedRun, failedRun, doneRun}
	p.version(time.Hour, at("c2", "60", core.RoleOwner))
	s, err := p.run(p.start(core.RoleOwner), 24*time.Hour)

	if err != nil {
		t.Fatal(err)
	}
	if got := p.attempts(); !slices.Equal(got, []int{1, 2, 1}) {
		t.Fatalf("materialise attempts = %v, want 1, 2, then 1 after the fix", got)
	}
	if !slices.Equal(p.states, []core.State{core.StateMaterialiseEscalated, core.StateMaterialising, core.StateMaterialised}) {
		t.Fatalf("plan states sent = %v", p.states)
	}
	if s.State != core.StateMaterialised {
		t.Fatalf("the workflow ended, or answered %+v: it stays until its task items close (FR-17 AC10)", s)
	}
}

// FR-17 AC8, FR-18 AC4, work plan #159 D2, review R1: a run outlives its
// time limit, so its result is lost. The version read before it is the one
// seen: the same version sent again starts nothing, and a later owner
// merge restarts materialise with attempt 1.
func TestFR17AC8_FixAfterTimeoutRestarts(t *testing.T) {
	p := newPlanEnv(t)
	p.versions = []PlanVersionReport{at("c1", "57", core.RoleOwner)}
	p.block = true
	p.version(2*time.Hour, at("c1", "57", core.RoleOwner))
	p.env.RegisterDelayedCallback(func() {
		p.mu.Lock()
		p.block, p.reports = false, []MaterialiseReport{doneRun}
		p.mu.Unlock()
	}, 3*time.Hour)
	p.version(4*time.Hour, at("c2", "60", core.RoleOwner))
	if _, err := p.run(p.start(core.RoleOwner), 24*time.Hour); err != nil {
		t.Fatal(err)
	}
	if got := p.attempts(); !slices.Equal(got, []int{1, 1}) {
		t.Fatalf("materialise attempts = %v, want the timed-out run and one after the fix", got)
	}
	if !slices.Contains(p.reasons(), core.ReasonTimeLimit) || p.states[len(p.states)-1] != core.StateMaterialised {
		t.Fatalf("notices %v, states %v", p.reasons(), p.states)
	}
}

// FR-17 AC8, FR-12 AC4, work plan #159 D1, D2, D4: a proposal a non-owner
// merged starts the workflow waiting. The proposal's own version starts
// nothing; a change pushed straight to the base (no merged change, so the
// commit names it) escalates again, naming the commit, with no run; the
// owner's merged fix then restarts materialise.
func TestFR17AC8_DirectPushEscalatesOwnerFixRestarts(t *testing.T) {
	p := newPlanEnv(t)
	p.reports = []MaterialiseReport{doneRun}
	p.versions = []PlanVersionReport{at("c3", "61", core.RoleOwner)}
	p.version(time.Hour, at("c1", "57", core.RoleOther))
	p.version(2*time.Hour, PlanVersionReport{Found: true, Commit: "c2sha", Fix: &core.PlanFixMerged{By: core.RoleOther, Change: "c2sha"}})
	var before []int
	p.env.RegisterDelayedCallback(func() { before = p.attempts() }, 3*time.Hour)
	p.version(4*time.Hour, at("c3", "61", core.RoleOwner))
	in := p.start(core.RoleOther)
	if in.Run != nil || in.Plan.State != core.StateMaterialiseEscalated {
		t.Fatalf("non-owner merge start = %+v", in)
	}
	if _, err := p.run(in, 24*time.Hour); err != nil {
		t.Fatal(err)
	}
	if len(before) != 0 {
		t.Fatalf("runs before the owner's fix = %v", before)
	}
	p.mu.Lock()
	notes := slices.Clone(p.notes)
	p.mu.Unlock()
	if len(notes) != 1 || notes[0].Action.Reason != core.ReasonMergedByNonOwner || notes[0].Merge != "c2sha" {
		t.Fatalf("notices = %+v, want one naming the pushed commit", notes)
	}
	if got := p.attempts(); !slices.Equal(got, []int{1}) {
		t.Fatalf("materialise attempts = %v", got)
	}
}

// work plan #159 D1, TECHNICAL-SPEC §6.1: a plan that waits for the owner
// continues as new after PlanEventLimit versions and decisions, carrying
// its state and the version it saw, so its history stays bounded; the
// carried state still treats that version as seen.
func TestFR17AC8_WaitingPlanContinuesAsNew(t *testing.T) {
	p := newPlanEnv(t)
	p.versions = []PlanVersionReport{at("c1", "57", core.RoleOwner)}
	p.reports = []MaterialiseReport{failedRun}
	for i := 1; i <= 3; i++ {
		p.version(time.Duration(i)*time.Hour, at("c1", "57", core.RoleOwner))
	}
	in := p.start(core.RoleOwner)
	in.Settings.EventLimit = 4
	_, err := p.run(in, 24*time.Hour)
	var can *workflow.ContinueAsNewError
	if !errors.As(err, &can) {
		t.Fatalf("workflow ended with %v, want continue-as-new", err)
	}
	var next MaterialiseInput
	if err := converter.GetDefaultDataConverter().FromPayloads(can.Input, &next); err != nil {
		t.Fatal(err)
	}
	if next.Run != nil || next.Plan.State != core.StateMaterialiseEscalated || next.Seen != (PlanSeen{Commit: "c1"}) || next.WorkflowID != in.WorkflowID {
		t.Fatalf("carried input = %+v", next)
	}
	if got := p.attempts(); !slices.Equal(got, []int{1, 2}) {
		t.Fatalf("materialise attempts = %v, want only the two before the wait", got)
	}
}

// work plan #216 D1: the items an escalated run reports are merged into
// the plan's Labelled across runs, and continue-as-new carries them.
func TestFR17AC8_LabelledAccumulatesAndContinuesAsNew(t *testing.T) {
	p := newPlanEnv(t)
	p.versions = []PlanVersionReport{at("c1", "57", core.RoleOwner)}
	p.reports = []MaterialiseReport{
		{Labelled: []string{"10"}},
		{Labelled: []string{"10", "11"}},
	}
	for i := 1; i <= 3; i++ {
		p.version(time.Duration(i)*time.Hour, at("c1", "57", core.RoleOwner))
	}
	in := p.start(core.RoleOwner)
	in.Settings.EventLimit = 4
	_, err := p.run(in, 24*time.Hour)
	var can *workflow.ContinueAsNewError
	if !errors.As(err, &can) {
		t.Fatalf("workflow ended with %v, want continue-as-new", err)
	}
	var next MaterialiseInput
	if err := converter.GetDefaultDataConverter().FromPayloads(can.Input, &next); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(next.Plan.Labelled, []string{"10", "11"}) {
		t.Fatalf("carried Labelled = %v, want [10 11]", next.Plan.Labelled)
	}
}

// work plan #216 D1, #238 R6: a crash that carries no finished items (an
// error of another type, or an activity timeout) leaves the plan's Labelled
// as it was.
func TestFR17AC8_CrashWithoutDetailsLeavesLabelledUnchanged(t *testing.T) {
	for _, reason := range []string{"crash", "timeout"} {
		t.Run(reason, func(t *testing.T) {
			p := newPlanEnv(t)
			p.versions = []PlanVersionReport{at("c1", "57", core.RoleOwner)}
			p.reports = []MaterialiseReport{
				{Labelled: []string{"10"}},
				{Reason: reason},
			}
			for i := 1; i <= 3; i++ {
				p.version(time.Duration(i)*time.Hour, at("c1", "57", core.RoleOwner))
			}
			in := p.start(core.RoleOwner)
			in.Settings.EventLimit = 4
			_, err := p.run(in, 24*time.Hour)
			var can *workflow.ContinueAsNewError
			if !errors.As(err, &can) {
				t.Fatalf("workflow ended with %v, want continue-as-new", err)
			}
			var next MaterialiseInput
			if err := converter.GetDefaultDataConverter().FromPayloads(can.Input, &next); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(next.Plan.Labelled, []string{"10"}) {
				t.Fatalf("carried Labelled = %v, want [10]", next.Plan.Labelled)
			}
			p.mu.Lock()
			runs := len(p.runs)
			p.mu.Unlock()
			if runs < 2 {
				t.Fatalf("%d materialise runs, want the failing one too", runs)
			}
		})
	}
}

// work plan #159 D2: which plan versions count as a fix.
func TestFR17AC8_PlanSeenFix(t *testing.T) {
	v := at("c2", "60", core.RoleOwner)
	cases := []struct {
		name string
		seen PlanSeen
		v    PlanVersionReport
		want bool
	}{
		{"same commit", PlanSeen{Commit: "c2"}, v, false},
		{"new commit", PlanSeen{Commit: "c1"}, v, true},
		{"the proposal's own version", PlanSeen{Change: "60"}, v, false},
		{"a change after the proposal", PlanSeen{Change: "57"}, v, true},
		{"the directory appears", PlanSeen{Absent: true}, v, true},
		{"the directory is still missing", PlanSeen{Absent: true}, PlanVersionReport{}, false},
		{"the directory is gone", PlanSeen{Commit: "c1"}, PlanVersionReport{}, false},
		{"unknown takes the version as seen", PlanSeen{}, v, false},
	}
	for _, c := range cases {
		if got := c.seen.fix(c.v); got != c.want {
			t.Errorf("%s: fix = %v, want %v", c.name, got, c.want)
		}
	}
	if (PlanVersionReport{}).seen() != (PlanSeen{Absent: true}) || v.seen() != (PlanSeen{Commit: "c2"}) {
		t.Fatal("seen() maps a version wrongly")
	}
}
