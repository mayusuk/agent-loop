package workflows

import (
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/mock"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/workflow"

	"github.com/mayusuk/agent-loop/internal/core"
)

// standIn runs fn as the workflow type name, a child of the project. A
// stand-in registered by name, not a mock: the test environment resolves
// a mocked child's start only when the child ends.
func (w *wfHarness) standIn(name string, fn any) {
	w.env = w.suite.NewTestWorkflowEnvironment()
	w.env.SetStartTime(w.f.Now())
	w.env.SetTestTimeout(10 * time.Second)
	w.env.SetStartWorkflowOptions(client.StartWorkflowOptions{ID: ProjectID("p")})
	w.env.RegisterWorkflowWithOptions(ProjectWorkflow, workflow.RegisterOptions{Name: "ProjectWorkflow"})
	for _, n := range []string{"ItemWorkflow", "MintWorkflow"} {
		switch {
		case n == name:
			w.env.RegisterWorkflowWithOptions(fn, workflow.RegisterOptions{Name: n})
		case n == "ItemWorkflow":
			w.env.RegisterWorkflowWithOptions(ItemWorkflow, workflow.RegisterOptions{Name: n})
		default:
			w.env.RegisterWorkflowWithOptions(MintWorkflow, workflow.RegisterOptions{Name: n})
		}
	}
	RegisterActivities(w.env, w.a)
}

// slotThenEnd is a stage run that takes an agent-run slot, runs for ten
// minutes and ends the workflow with end, never telling the project.
func slotThenEnd(got *[]core.Admission, mu *sync.Mutex, end error, req func(workflow.Context) AdmitRequest) func(workflow.Context) error {
	return func(ctx workflow.Context) error {
		if err := workflow.SignalExternalWorkflow(ctx, ProjectID("p"), "", SignalAdmit, req(ctx)).Get(ctx, nil); err != nil {
			return err
		}
		var rep AdmissionReply
		workflow.GetSignalChannel(ctx, SignalAdmission).Receive(ctx, &rep)
		mu.Lock()
		*got = append(*got, rep.Admission)
		mu.Unlock()
		_ = workflow.Sleep(ctx, 10*time.Minute)
		return end
	}
}

func today(w *wfHarness) core.DailyCount {
	return core.DailyCount{Day: w.f.Now().UTC().Format(time.DateOnly)}
}

// FR-16 AC2, work plan #161 D12: an item workflow that fails or is
// terminated during a stage, so never signals item_ended, frees its
// agent-run slot and the deployment's when the project sees it end.
func TestFR16AC2_ItemEndingWithoutItemEndedFreesItsSlot(t *testing.T) {
	for name, end := range map[string]error{
		"failed":     temporal.NewApplicationError("boom", "test"),
		"terminated": &temporal.TerminatedError{},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWF(t)
			w.cfg.AgentRuns = 1
			w.item()
			var mu sync.Mutex
			var got []core.Admission
			w.standIn("ItemWorkflow", func(ctx workflow.Context, in ItemInput) error {
				if in.Missing {
					return nil // the run the full pass starts again (#705)
				}
				return slotThenEnd(&got, &mu, end, func(workflow.Context) AdmitRequest {
					return AdmitRequest{WorkflowID: in.WorkflowID, Item: in.Item, RunID: "r1", Agent: true, Slots: true}
				})(ctx)
			})
			var mid ProjectView
			w.env.RegisterDelayedCallback(func() { mid = w.projectView(t) }, 30*time.Second)
			st := w.runProject()
			if !slices.Equal(got, []core.Admission{core.AdmitGranted}) {
				t.Fatalf("admissions %v", got)
			}
			if len(mid.State.Slots.Held) != 1 || mid.State.Slots.Held[0].Token == "" {
				t.Fatalf("slots mid-stage %+v, want the item's slot held", mid.State.Slots)
			}
			noSlotLeak(t, st)
			w.dep.idle(t)
		})
	}
}

// FR-16 AC2, work plan #161 D12: a mint workflow that fails during its
// stage, so never signals mint_ended, frees its agent-run slot and the
// minter when the project sees it end.
func TestFR16AC2_MintEndingWithoutMintEndedFreesItsSlot(t *testing.T) {
	w := newMintWF(t)
	w.cfg.AgentRuns = 1
	var mu sync.Mutex
	var got []core.Admission
	w.standIn("MintWorkflow", func(ctx workflow.Context, in MintInput) error {
		return slotThenEnd(&got, &mu, temporal.NewApplicationError("boom", "test"), func(workflow.Context) AdmitRequest {
			return AdmitRequest{WorkflowID: in.WorkflowID, Item: "mint-1", RunID: "m1", Agent: true, Mint: true, Slots: true}
		})(ctx)
	})
	r := w.mintAt(time.Minute)
	var mid ProjectView
	w.env.RegisterDelayedCallback(func() { mid = w.projectView(t) }, 5*time.Minute)
	st := w.runProject()
	r.want(t, "")
	if !slices.Equal(got, []core.Admission{core.AdmitGranted}) {
		t.Fatalf("admissions %v", got)
	}
	if len(mid.State.Slots.Held) != 1 || !mid.State.Slots.Held[0].Mint {
		t.Fatalf("slots mid-stage %+v, want the mint's slot held", mid.State.Slots)
	}
	if m := mid.State.Minting; m == nil || m.MintID != "mint-1" {
		t.Fatalf("minting mid-stage %+v, want the mint's ID from its admission (work plan #254 D2)", m)
	}
	if st.Minting != nil {
		t.Fatalf("minting = %+v after the mint ended", st.Minting)
	}
	noSlotLeak(t, st)
	w.dep.idle(t)
}

// FR-16 AC2, work plan #161 D13: a project whose slot request the
// deployment no longer knows (its workflow was replaced) asks again on
// the full supervisor pass, as it does for the slots it holds, so its
// waiter is granted and the new deployment counts the held slot.
func TestFR16AC2_ProjectAsksAgainAfterTheDeploymentIsReplaced(t *testing.T) {
	w := newWF(t)
	w.cfg.AgentRuns = 2
	w.cfg.SupervisorInterval = 30 * time.Minute
	var a admissions
	a.watch(w)
	d := w.deployment() // the new deployment: it knows no token
	st := &ProjectState{
		Daily: core.DailyCount{Day: today(w).Day, Runs: 1},
		Slots: SlotState{
			Held:    []Slot{{WorkflowID: "fake/a", Item: "a", RunID: "a1", Token: "project/p#2"}},
			Waiting: []SlotWaiter{{AdmitRequest: agentReq("b", "b1"), Told: true}},
			Asking:  "project/p#3", Queued: true, Seq: 3,
		},
	}
	end := w.runProjectFrom(st)
	if got, want := a.list(), []string{"fake/b b1 granted"}; !slices.Equal(got, want) {
		t.Fatalf("admissions %v, want %v", got, want)
	}
	if end.Slots.Asking != "" || len(end.Slots.Waiting) != 0 || len(end.Slots.Held) != 2 || end.Slots.Held[1].Token != "project/p#3" {
		t.Fatalf("slots %+v", end.Slots)
	}
	want := []SlotToken{{Project: ProjectID("p"), Token: "project/p#2"}, {Project: ProjectID("p"), Token: "project/p#3"}}
	if !slices.Equal(d.held, want) {
		t.Fatalf("deployment holds %v, want %v", d.held, want)
	}
}

// FR-16 AC2, work plan #161 D13: when the deployment can't be asked again
// for the request in flight, the project grants on its own limit (D5).
func TestFR16AC2_ResyncWithNoDeploymentGrantsOnTheProjectLimit(t *testing.T) {
	w := newWF(t)
	w.cfg.AgentRuns = 1
	w.cfg.SupervisorInterval = 30 * time.Minute
	var a admissions
	a.watch(w)
	w.dep = &fakeDeployment{w: w}
	w.env.OnSignalExternalWorkflow(mock.Anything, DeploymentID, "", SignalSlotRequest, mock.Anything).Return(errors.New("no deployment"))
	st := &ProjectState{Daily: today(w), Slots: SlotState{
		Waiting: []SlotWaiter{{AdmitRequest: agentReq("b", "b1"), Told: true}},
		Asking:  "project/p#1", Queued: true, Seq: 1,
	}}
	end := w.runProjectFrom(st)
	if got, want := a.list(), []string{"fake/b b1 granted"}; !slices.Equal(got, want) {
		t.Fatalf("admissions %v, want %v", got, want)
	}
	if end.Slots.Asking != "" || len(end.Slots.Held) != 1 || end.Slots.Held[0].Token != "" {
		t.Fatalf("slots %+v", end.Slots)
	}
}

// FR-16 AC2, TECHNICAL-SPEC §6.3, work plan #161 D11: with the deployment
// at its limit (another project holds its one slot), the deployment queues
// the project's request and says so, and the only waiter is told wait_slot;
// it is granted when the other project gives its slot back.
func TestFR16AC2_QueuedDeploymentRequestTellsWaitSlot(t *testing.T) {
	w := newWF(t)
	w.cfg.AgentRuns = 2
	var a admissions
	a.watch(w)
	d := w.deployment()
	d.limit = 1
	other := SlotToken{Project: ProjectID("q"), Token: "project/q#1"}
	d.held = []SlotToken{other}
	w.signalAt(time.Minute, SignalAdmit, agentReq("a", "a1"))
	var mid ProjectView
	w.env.RegisterDelayedCallback(func() { mid = w.projectView(t) }, 2*time.Minute)
	d.freeAt(3*time.Minute, other)
	end := w.runProjectFrom(&ProjectState{Daily: today(w)})
	if got, want := a.list(), []string{"fake/a a1 wait_slot", "fake/a a1 granted"}; !slices.Equal(got, want) {
		t.Fatalf("admissions %v, want %v", got, want)
	}
	if !mid.State.Slots.Queued || !mid.State.SlotWaiting("a", false) {
		t.Fatalf("slots mid-way %+v, want the request queued", mid.State.Slots)
	}
	if len(end.Slots.Held) != 1 || end.Slots.Held[0].Token != "project/p#1" {
		t.Fatalf("slots %+v", end.Slots)
	}
}

// FR-16 AC2, work plan #161 D2: a grant that arrives while the project is
// paused goes back to the deployment and answers no waiter; on resume the
// project asks again and grants its waiter.
func TestFR16AC2_GrantWhilePausedGoesBack(t *testing.T) {
	w := newWF(t)
	w.cfg.AgentRuns = 1
	var a admissions
	a.watch(w)
	d := w.deployment()
	d.limit = 1
	other := SlotToken{Project: ProjectID("q"), Token: "project/q#1"}
	d.held = []SlotToken{other}
	w.signalAt(time.Minute, SignalAdmit, agentReq("a", "a1"))
	w.signalAt(2*time.Minute, SignalPause, PauseSignal{Paused: true})
	d.freeAt(3*time.Minute, other)
	var paused []string
	w.env.RegisterDelayedCallback(func() { paused = a.list() }, 4*time.Minute)
	w.signalAt(5*time.Minute, SignalPause, PauseSignal{Paused: false})
	end := w.runProjectFrom(&ProjectState{Daily: today(w)})
	if want := []string{"fake/a a1 wait_slot"}; !slices.Equal(paused, want) {
		t.Fatalf("admissions while paused %v, want %v", paused, want)
	}
	if got, want := a.list(), []string{"fake/a a1 wait_slot", "fake/a a1 granted"}; !slices.Equal(got, want) {
		t.Fatalf("admissions %v, want %v", got, want)
	}
	first := SlotToken{Project: ProjectID("p"), Token: "project/p#1"}
	// Three requests: the first, the one after the resume, and the
	// supervisor pass asking again for the held slot (D13).
	if !slices.Equal(d.released, []SlotToken{first}) || d.requests != 3 {
		t.Fatalf("deployment released %v after %d requests, want the paused grant back and a second request", d.released, d.requests)
	}
	if len(end.Slots.Held) != 1 || end.Slots.Held[0].Token != "project/p#2" {
		t.Fatalf("slots %+v", end.Slots)
	}
}

// FR-16 AC2, work plan #161 D4: lowering the deployment limit stops no
// running stage; a waiting request is granted only once the slots held
// are under the new limit.
func TestFR16AC2_LoweredDeploymentLimitStopsNoStage(t *testing.T) {
	d := newDeploymentEnv(t)
	d.at(time.Second, SignalLimits, LimitsSignal{AgentRuns: 3})
	d.at(2*time.Second, SignalSlotRequest, tok("a", 1))
	d.at(3*time.Second, SignalSlotRequest, tok("b", 1))
	d.at(4*time.Second, SignalSlotRequest, tok("a", 2))
	d.at(5*time.Second, SignalSlotRequest, tok("b", 2))
	d.at(6*time.Second, SignalLimits, LimitsSignal{AgentRuns: 1})
	d.at(7*time.Second, SignalSlotRelease, tok("a", 1))
	d.at(8*time.Second, SignalSlotRelease, tok("b", 1))
	var mid DeploymentState
	var midGrants []string
	d.env.RegisterDelayedCallback(func() {
		midGrants = d.list()
		v, err := d.env.QueryWorkflow(QueryState)
		if err == nil {
			err = v.Get(&mid)
		}
		if err != nil {
			t.Error(err)
		}
	}, 9*time.Second)
	d.at(10*time.Second, SignalSlotRelease, tok("a", 2))
	d.env.RegisterDelayedCallback(d.env.CancelWorkflow, 11*time.Second)
	d.env.ExecuteWorkflow(DeploymentWorkflow, DeploymentState{})
	if want := []string{"project/a#1", "project/b#1", "project/a#2"}; !slices.Equal(midGrants, want) {
		t.Fatalf("grants before the slots fell under the new limit %v, want %v", midGrants, want)
	}
	if !slices.Equal(mid.Slots, []SlotToken{tok("a", 2)}) || !slices.Equal(mid.Waiting, []SlotToken{tok("b", 2)}) || mid.Limit != 1 {
		t.Fatalf("mid-way %+v", mid)
	}
	if want := []string{"project/a#1", "project/b#1", "project/a#2", "project/b#2"}; !slices.Equal(d.list(), want) {
		t.Fatalf("grants %v, want %v", d.list(), want)
	}
}

// work plan #161 D6: a project started with no carried state registers
// with the deployment as fresh; one started from a carried state (after
// continue-as-new) doesn't register.
func TestFR16AC2_OnlyAFreshProjectRegistersFresh(t *testing.T) {
	for _, carried := range []bool{false, true} {
		w := newWF(t)
		var mu sync.Mutex
		var regs []RegisterSignal
		w.env.OnSignalExternalWorkflow(mock.Anything, DeploymentID, "", SignalRegister, mock.Anything).Return(
			func(_, _, _, _ string, arg any) error {
				mu.Lock()
				defer mu.Unlock()
				regs = append(regs, arg.(RegisterSignal))
				return nil
			})
		var want []RegisterSignal
		if carried {
			w.runProjectFrom(&ProjectState{Daily: today(w)})
		} else {
			w.runProject()
			want = []RegisterSignal{{WorkflowID: ProjectID("p"), Fresh: true}}
		}
		if !slices.Equal(regs, want) {
			t.Fatalf("carried %v: register signals %+v, want %+v", carried, regs, want)
		}
	}
}
