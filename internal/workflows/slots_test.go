package workflows

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/mock"
	enumspb "go.temporal.io/api/enums/v1"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/converter"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/workflow"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/internal/adapters/fake"
	"github.com/mayusuk/agent-loop/internal/core"
	"github.com/mayusuk/agent-loop/internal/ports"
)

// fakeDeployment stands in for DeploymentWorkflow in the project tests: it
// grants slot requests up to limit (zero is no limit) and queues the rest.
// Like the deployment, it grants a held token again and queues a token
// once. released records the tokens given back.
type fakeDeployment struct {
	mu       sync.Mutex
	w        *wfHarness
	limit    int
	held     []SlotToken
	waiting  []SlotToken
	requests int
	released []SlotToken
}

// deployment registers the stand-in deployment's slot signals.
func (w *wfHarness) deployment() *fakeDeployment {
	if w.dep != nil {
		return w.dep
	}
	d := &fakeDeployment{w: w}
	w.dep = d
	w.env.OnSignalExternalWorkflow(mock.Anything, DeploymentID, "", SignalSlotRequest, mock.Anything).Return(
		func(_, _, _, _ string, arg any) error {
			d.mu.Lock()
			defer d.mu.Unlock()
			t := arg.(SlotToken)
			d.requests++
			switch {
			case slices.Contains(d.held, t):
				d.grant(t)
			case slices.Contains(d.waiting, t):
				w.env.SignalWorkflow(SignalSlotQueued, t)
			case d.limit > 0 && len(d.held) >= d.limit:
				d.waiting = append(d.waiting, t)
				w.env.SignalWorkflow(SignalSlotQueued, t)
			default:
				d.held = append(d.held, t)
				d.grant(t)
			}
			return nil
		}).Maybe()
	w.env.OnSignalExternalWorkflow(mock.Anything, DeploymentID, "", SignalSlotRelease, mock.Anything).Return(
		func(_, _, _, _ string, arg any) error {
			d.mu.Lock()
			defer d.mu.Unlock()
			d.released = append(d.released, arg.(SlotToken))
			d.free(arg.(SlotToken))
			return nil
		}).Maybe()
	return d
}

func (d *fakeDeployment) grant(t SlotToken) { d.w.env.SignalWorkflow(SignalSlotGrant, t) }

// free gives t back and grants the waiting requests the limit allows;
// d.mu is held.
func (d *fakeDeployment) free(t SlotToken) {
	d.held = slices.DeleteFunc(d.held, func(x SlotToken) bool { return x == t })
	d.waiting = slices.DeleteFunc(d.waiting, func(x SlotToken) bool { return x == t })
	for len(d.waiting) > 0 && (d.limit == 0 || len(d.held) < d.limit) {
		n := d.waiting[0]
		d.waiting = d.waiting[1:]
		d.held = append(d.held, n)
		d.grant(n)
	}
}

// freeAt gives t back at d into the run, as another project would.
func (d *fakeDeployment) freeAt(at time.Duration, t SlotToken) {
	d.w.env.RegisterDelayedCallback(func() {
		d.mu.Lock()
		defer d.mu.Unlock()
		d.free(t)
	}, at)
}

func (d *fakeDeployment) idle(t *testing.T) {
	t.Helper()
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.held) != 0 || len(d.waiting) != 0 {
		t.Fatalf("deployment slots held %v, waiting %v; want every slot given back", d.held, d.waiting)
	}
}

func noSlotLeak(t *testing.T, st ProjectState) {
	t.Helper()
	if len(st.Slots.Held) != 0 || len(st.Slots.Waiting) != 0 || st.Slots.Asking != "" {
		t.Fatalf("project slots = %+v, want none held or waiting", st.Slots)
	}
}

// concurrency wraps the RunStage activity: it counts the stage runs in
// flight and holds each run until limit runs are in flight (or a second
// passes), so a run over the limit would be seen.
type concurrency struct {
	mu        sync.Mutex
	now, most int
	stages    []contract.Stage
}

func (c *concurrency) wrap(w *wfHarness, limit int) {
	w.env.OnActivity("RunStage", mock.Anything, mock.Anything).Return(func(ctx context.Context, req StageRequest) (StageReport, error) {
		c.mu.Lock()
		c.now++
		c.most = max(c.most, c.now)
		c.stages = append(c.stages, req.Run.Stage)
		c.mu.Unlock()
		for end := time.Now().Add(time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
			c.mu.Lock()
			n := c.now
			c.mu.Unlock()
			if n >= limit {
				break
			}
		}
		time.Sleep(50 * time.Millisecond)
		c.mu.Lock()
		c.now--
		c.mu.Unlock()
		return w.a.RunStage(ctx, req)
	})
}

// FR-16 AC2: with a project limit of 2, three claimed items run at most two
// agent stages at once; the third waits in its state and starts when a
// slot frees. No slot is left held once the owner closes the items.
func TestFR16AC2_ProjectLimitHoldsAThirdStage(t *testing.T) {
	w := newWF(t)
	w.env.SetTestTimeout(30 * time.Second)
	w.cfg.Pick.WIP = 3
	w.cfg.AgentRuns = 2
	var items []ports.ItemRef
	for range 3 {
		items = append(items, w.item())
	}
	w.handle(contract.StageImplement, func(h *harness, in contract.Input, out string) string {
		return implementer("agent/"+in.Item.Ref)(h, in, out)
	})
	w.handle(contract.StageReview, approving())
	var c concurrency
	c.wrap(w, 2)
	w.env.RegisterDelayedCallback(func() {
		for _, it := range items {
			_ = w.f.CloseItem(fake.Owner, it, ports.CloseCompleted)
		}
	}, time.Hour)
	st := w.runProject()
	if c.most != 2 {
		t.Fatalf("most stages at once = %d, want 2", c.most)
	}
	if n := w.runs(contract.StageImplement); n != 3 {
		t.Fatalf("implement runs = %d, want 3", n)
	}
	if len(st.Items) != 0 {
		t.Fatalf("items left %v, want all closed", st.Items)
	}
	noSlotLeak(t, st)
	w.dep.idle(t)
}

// FR-16 AC2: a mint run takes an agent-run slot and no WIP slot. With the
// WIP full, the mint still runs, takes a slot through the deployment and
// gives it back; while a stage holds the only slot, a mint waits for it.
func TestFR16AC2_MintTakesASlotAndNoWIP(t *testing.T) {
	t.Run("WIP full", func(t *testing.T) {
		w := newMintWF(t)
		w.cfg.Pick.WIP = 1
		w.cfg.AgentRuns = 1
		w.handle(contract.StageMint, minter("003-auth", validPlan("plans/003-auth", "003-auth")))
		r := w.mintAt(time.Minute)
		day := w.f.Now().UTC().Format(time.DateOnly)
		st := w.runProjectFrom(&ProjectState{Daily: core.DailyCount{Day: day},
			Items: map[string]RunningItem{"x": {WorkflowID: "fake/x"}}})
		r.want(t, "")
		if w.runs(contract.StageMint) != 1 || len(st.Plans) != 1 || len(st.Items) != 1 {
			t.Fatalf("mint runs %d, plans %+v, items %v", w.runs(contract.StageMint), st.Plans, st.Items)
		}
		if w.dep.requests != 1 {
			t.Fatalf("deployment requests = %d, want the mint's", w.dep.requests)
		}
		noSlotLeak(t, st)
		w.dep.idle(t)
	})
	t.Run("slot held", func(t *testing.T) {
		w := newWF(t)
		w.cfg.AgentRuns = 1
		var a admissions
		a.watch(w)
		st := &ProjectState{Daily: core.DailyCount{Day: w.f.Now().UTC().Format(time.DateOnly)}}
		mint := AdmitRequest{WorkflowID: "fake/mint", Item: "mint-1", RunID: "m1", Agent: true, Mint: true, Slots: true}
		w.signalAt(time.Minute, SignalAdmit, agentReq("a", "a1"))
		w.signalAt(2*time.Minute, SignalAdmit, mint)
		w.signalAt(3*time.Minute, SignalSlotReleased, SlotReleased{"fake/a", "a1"})
		w.signalAt(4*time.Minute, SignalSlotReleased, SlotReleased{"fake/mint", "m1"})
		end := w.runProjectFrom(st)
		want := []string{"fake/a a1 granted", "fake/mint m1 wait_slot", "fake/mint m1 granted"}
		if got := a.list(); !slices.Equal(got, want) {
			t.Fatalf("admissions %v, want %v", got, want)
		}
		if len(end.Items) != 0 || len(end.Waiting) != 0 {
			t.Fatalf("items %v, waiting %v: a mint takes no WIP", end.Items, end.Waiting)
		}
		noSlotLeak(t, end)
		w.dep.idle(t)
	})
}

// FR-16 AC2, FR-16 AC1, D42: a stage whose worker is lost gives its slot
// back, and its rerun takes one again; a stage that reaches its time limit
// gives its slot back too. Nothing is left held.
func TestFR16AC2_SlotReleasedOnCrashAndTimeout(t *testing.T) {
	cases := map[string]func(*wfHarness) func(context.Context, StageRequest) (StageReport, error){
		"lost worker, rerun": func(w *wfHarness) func(context.Context, StageRequest) (StageReport, error) {
			crashed := false
			return func(ctx context.Context, req StageRequest) (StageReport, error) {
				if !crashed {
					crashed = true
					return StageReport{}, errKilled
				}
				return w.a.RunStage(ctx, req)
			}
		},
		"time limit": func(*wfHarness) func(context.Context, StageRequest) (StageReport, error) {
			return func(context.Context, StageRequest) (StageReport, error) {
				return StageReport{}, temporal.NewTimeoutError(enumspb.TIMEOUT_TYPE_START_TO_CLOSE, nil)
			}
		},
	}
	for name, run := range cases {
		t.Run(name, func(t *testing.T) {
			w := newWF(t)
			w.cfg.AgentRuns = 1
			item := w.item()
			w.handle(contract.StageImplement, passing("agent/"+string(item)))
			w.handle(contract.StageReview, approving())
			w.env.OnActivity("RunStage", mock.Anything, mock.Anything).Return(run(w))
			// An escalated item is closed by the owner, which ends it.
			w.env.RegisterDelayedCallback(func() { _ = w.f.CloseItem(fake.Owner, item, ports.CloseCompleted) }, time.Hour)
			st := w.runProject()
			noSlotLeak(t, st)
			w.dep.idle(t)
			if want := map[bool]int{true: 3, false: 1}[name == "lost worker, rerun"]; w.dep.requests < want {
				t.Fatalf("deployment requests = %d, want %d: one per stage run", w.dep.requests, want)
			}
		})
	}
}

// admissions records the project's admission replies to stand-in stage
// runs (workflow IDs under fake/).
type admissions struct {
	mu  sync.Mutex
	got []string // "<workflow> <run> <admission>"
}

func (a *admissions) watch(w *wfHarness) {
	w.env.OnSignalExternalWorkflow(mock.Anything, mock.MatchedBy(func(id string) bool { return strings.HasPrefix(id, "fake/") }), "", SignalAdmission, mock.Anything).Return(
		func(_, id, _, _ string, arg any) error {
			a.mu.Lock()
			defer a.mu.Unlock()
			r := arg.(AdmissionReply)
			a.got = append(a.got, fmt.Sprintf("%s %s %s", id, r.RunID, r.Admission))
			return nil
		}).Maybe()
}

func (a *admissions) list() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.got)
}

func (w *wfHarness) signalAt(d time.Duration, name string, arg any) {
	w.env.RegisterDelayedCallback(func() { w.env.SignalWorkflow(name, arg) }, d)
}

func agentReq(item, run string) AdmitRequest {
	return AdmitRequest{WorkflowID: "fake/" + item, Item: item, RunID: run, Agent: true, Slots: true}
}

// FR-16 AC2, work plan #161 D2: a stage over the project limit is told
// wait_slot; when a slot frees, the waiter first in pick-priority order
// (a bug before a feature, then the oldest; mints last) gets it, whatever
// the order they asked in.
func TestFR16AC2_WaitersGrantedInPickPriorityOrder(t *testing.T) {
	w := newWF(t)
	w.cfg.AgentRuns = 1
	var a admissions
	a.watch(w)
	old := w.f.Now().Add(-time.Hour)
	st := &ProjectState{
		Daily: core.DailyCount{Day: w.f.Now().UTC().Format(time.DateOnly)},
		Items: map[string]RunningItem{
			"run":    {WorkflowID: "fake/run"},
			"feat":   {WorkflowID: "fake/feat", Types: []string{"feature"}, Created: old},
			"newbug": {WorkflowID: "fake/newbug", Types: []string{"bug"}, Created: w.f.Now()},
			"oldbug": {WorkflowID: "fake/oldbug", Types: []string{"bug"}, Created: old},
		},
	}
	w.signalAt(time.Minute, SignalAdmit, agentReq("run", "r0"))
	mint := AdmitRequest{WorkflowID: "fake/mint", Item: "mint-1", RunID: "m1", Agent: true, Mint: true, Slots: true}
	for i, r := range []AdmitRequest{mint, agentReq("feat", "f1"), agentReq("newbug", "n1"), agentReq("oldbug", "o1")} {
		w.signalAt(2*time.Minute+time.Duration(i)*time.Second, SignalAdmit, r)
	}
	for i, r := range []SlotReleased{{"fake/run", "r0"}, {"fake/oldbug", "o1"}, {"fake/newbug", "n1"}, {"fake/feat", "f1"}} {
		w.signalAt(10*time.Minute+time.Duration(i)*time.Minute, SignalSlotReleased, r)
	}
	var mid ProjectView
	w.env.RegisterDelayedCallback(func() { mid = w.projectView(t) }, 5*time.Minute)
	end := w.runProjectFrom(st)

	want := []string{
		"fake/run r0 granted",
		"fake/mint m1 wait_slot", "fake/feat f1 wait_slot", "fake/newbug n1 wait_slot", "fake/oldbug o1 wait_slot",
		"fake/oldbug o1 granted", "fake/newbug n1 granted", "fake/feat f1 granted", "fake/mint m1 granted",
	}
	if got := a.list(); !slices.Equal(got, want) {
		t.Fatalf("admissions\n got %v\nwant %v", got, want)
	}
	if !mid.State.SlotWaiting("feat", false) || !mid.State.SlotWaiting("", true) || mid.State.SlotWaiting("run", false) {
		t.Fatalf("slot waits mid-way = %+v", mid.State.Slots.Waiting)
	}
	// Each granted stage took its daily unit when granted; the mint's
	// slot is still held at the end.
	if end.Daily.Runs != 5 || len(end.Slots.Held) != 1 || !end.Slots.Held[0].Mint || len(end.Slots.Waiting) != 0 {
		t.Fatalf("daily runs %d, slots %+v", end.Daily.Runs, end.Slots)
	}
}

// FR-16 AC2, AC3, work plan #161 D3: a waiter takes its daily-limit unit
// when it is granted, so one that finds the limit reached by then gets
// waiting_limit, and the slot goes to the next waiter. A request when the
// limit is reached waits for no slot.
func TestFR16AC3_SlotWaiterAtTheDailyLimit(t *testing.T) {
	w := newWF(t)
	w.cfg.AgentRuns = 1
	w.cfg.DailyRuns = 2
	var a admissions
	a.watch(w)
	day := w.f.Now().UTC().Format(time.DateOnly)
	st := &ProjectState{Daily: core.DailyCount{Day: day}}
	mint := AdmitRequest{WorkflowID: "fake/mint", Item: "mint-1", RunID: "m1", Agent: true, Mint: true, Slots: true}
	w.signalAt(time.Minute, SignalAdmit, agentReq("a", "a1"))
	w.signalAt(time.Minute+time.Second, SignalAdmit, agentReq("b", "b1"))
	w.signalAt(time.Minute+2*time.Second, SignalAdmit, mint)
	w.signalAt(2*time.Minute, SignalSlotReleased, SlotReleased{"fake/a", "a1"})
	w.signalAt(3*time.Minute, SignalSlotReleased, SlotReleased{"fake/b", "b1"})
	w.signalAt(4*time.Minute, SignalAdmit, agentReq("c", "c1"))
	end := w.runProjectFrom(st)
	want := []string{
		"fake/a a1 granted", "fake/b b1 wait_slot", "fake/mint m1 wait_slot",
		"fake/b b1 granted", "fake/mint m1 waiting_limit", "fake/c c1 waiting_limit",
	}
	if got := a.list(); !slices.Equal(got, want) {
		t.Fatalf("admissions\n got %v\nwant %v", got, want)
	}
	noSlotLeak(t, end)
	w.dep.idle(t)
	if end.Daily.Runs != 2 || end.Waiting["c"] != "fake/c" || end.Waiting["mint-1"] != "" {
		t.Fatalf("daily %+v, waiting %v", end.Daily, end.Waiting)
	}
}

// FR-16 AC2: a stage stopped while it waits drops its wait, and an item
// that ends frees every slot it holds; a grant nobody can use goes back to
// the deployment.
func TestFR16AC2_StoppedWaitAndEndedItemFreeSlots(t *testing.T) {
	w := newWF(t)
	w.cfg.AgentRuns = 1
	var a admissions
	a.watch(w)
	st := &ProjectState{Daily: core.DailyCount{Day: w.f.Now().UTC().Format(time.DateOnly)}}
	w.signalAt(time.Minute, SignalAdmit, agentReq("a", "a1"))
	w.signalAt(time.Minute+time.Second, SignalAdmit, agentReq("b", "b1"))
	w.signalAt(2*time.Minute, SignalSlotReleased, SlotReleased{"fake/b", "b1"}) // b stopped while waiting
	w.signalAt(3*time.Minute, SignalItemEnded, ItemEnded{WorkflowID: "fake/a", Item: "a"})
	end := w.runProjectFrom(st)
	if got, want := a.list(), []string{"fake/a a1 granted", "fake/b b1 wait_slot"}; !slices.Equal(got, want) {
		t.Fatalf("admissions %v, want %v", got, want)
	}
	noSlotLeak(t, end)
	w.dep.idle(t)
}

// FR-16 AC2: the slots held and waited for survive ProjectWorkflow's
// continue-as-new: the new run frees the held slot when its stage ends and
// grants it to the carried waiter.
func TestFR16AC2_SlotsSurviveProjectContinueAsNew(t *testing.T) {
	w := newWF(t)
	w.cfg.AgentRuns = 1
	var a admissions
	a.watch(w)
	d := w.deployment()
	d.limit = 1
	// The first run's state: a holds the slot (with the deployment's
	// token), b waits.
	d.held = []SlotToken{{Project: ProjectID("p"), Token: "project/p#1"}}
	st := &ProjectState{
		Daily: core.DailyCount{Day: w.f.Now().UTC().Format(time.DateOnly), Runs: 1},
		Slots: SlotState{
			Held:    []Slot{{WorkflowID: "fake/a", Item: "a", RunID: "a1", Token: "project/p#1"}},
			Waiting: []SlotWaiter{{AdmitRequest: agentReq("b", "b1"), Told: true}},
			Seq:     1,
		},
	}
	w.signalAt(time.Minute, SignalSlotReleased, SlotReleased{"fake/a", "a1"})
	end := w.runProjectFrom(st)
	if got, want := a.list(), []string{"fake/b b1 granted"}; !slices.Equal(got, want) {
		t.Fatalf("admissions %v, want %v", got, want)
	}
	if len(end.Slots.Held) != 1 || end.Slots.Held[0].RunID != "b1" || end.Slots.Held[0].Token != "project/p#2" || end.Daily.Runs != 2 {
		t.Fatalf("slots %+v, daily %+v", end.Slots, end.Daily)
	}
}

// work plan #161 D5: with no deployment workflow to ask, the project grants
// slots on its own limit.
func TestFR16AC2_NoDeploymentGrantsOnTheProjectLimit(t *testing.T) {
	w := newWF(t)
	w.cfg.AgentRuns = 1
	var a admissions
	a.watch(w)
	w.dep = &fakeDeployment{}
	w.env.OnSignalExternalWorkflow(mock.Anything, DeploymentID, "", SignalSlotRequest, mock.Anything).Return(fmt.Errorf("no deployment"))
	st := &ProjectState{Daily: core.DailyCount{Day: w.f.Now().UTC().Format(time.DateOnly)}}
	w.signalAt(time.Minute, SignalAdmit, agentReq("a", "a1"))
	w.signalAt(time.Minute+time.Second, SignalAdmit, agentReq("b", "b1"))
	w.signalAt(2*time.Minute, SignalSlotReleased, SlotReleased{"fake/a", "a1"})
	end := w.runProjectFrom(st)
	want := []string{"fake/a a1 granted", "fake/b b1 wait_slot", "fake/b b1 granted"}
	if got := a.list(); !slices.Equal(got, want) {
		t.Fatalf("admissions %v, want %v", got, want)
	}
	if len(end.Slots.Held) != 1 || end.Slots.Held[0].Token != "" {
		t.Fatalf("slots %+v", end.Slots)
	}
}

// deploymentEnv runs DeploymentWorkflow with its grants to projects
// recorded.
type deploymentEnv struct {
	env    *testsuite.TestWorkflowEnvironment
	mu     sync.Mutex
	grants []string
}

func newDeploymentEnv(t *testing.T) *deploymentEnv {
	var s testsuite.WorkflowTestSuite
	d := &deploymentEnv{env: s.NewTestWorkflowEnvironment()}
	d.env.RegisterWorkflow(DeploymentWorkflow)
	d.env.SetStartWorkflowOptions(client.StartWorkflowOptions{ID: DeploymentID})
	d.env.OnSignalExternalWorkflow(mock.Anything, mock.Anything, "", SignalDeploymentPause, mock.Anything).Return(nil).Maybe()
	d.env.OnSignalExternalWorkflow(mock.Anything, mock.Anything, "", SignalSlotQueued, mock.Anything).Return(nil).Maybe()
	d.env.OnSignalExternalWorkflow(mock.Anything, mock.Anything, "", SignalSlotGrant, mock.Anything).Return(
		func(_, id, _, _ string, arg any) error {
			d.mu.Lock()
			defer d.mu.Unlock()
			d.grants = append(d.grants, arg.(SlotToken).Token)
			return nil
		}).Maybe()
	return d
}

func (d *deploymentEnv) at(dur time.Duration, name string, arg any) {
	d.env.RegisterDelayedCallback(func() { d.env.SignalWorkflow(name, arg) }, dur)
}

func (d *deploymentEnv) list() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.grants)
}

func tok(project string, n int) SlotToken {
	return SlotToken{Project: ProjectID(project), Token: fmt.Sprintf("%s#%d", ProjectID(project), n)}
}

// FR-16 AC2: with a deployment limit of 3, slot requests from two
// projects' workflows are granted three at once; the fourth waits until a
// slot is given back. A repeated request for a granted slot is granted
// again and takes no second slot.
func TestFR16AC2_DeploymentLimitAcrossProjects(t *testing.T) {
	d := newDeploymentEnv(t)
	d.at(time.Second, SignalLimits, LimitsSignal{AgentRuns: 3})
	d.at(2*time.Second, SignalSlotRequest, tok("a", 1))
	d.at(3*time.Second, SignalSlotRequest, tok("b", 1))
	d.at(4*time.Second, SignalSlotRequest, tok("a", 2))
	d.at(5*time.Second, SignalSlotRequest, tok("b", 2))
	d.at(6*time.Second, SignalSlotRequest, tok("a", 1))
	var mid DeploymentState
	d.env.RegisterDelayedCallback(func() {
		v, err := d.env.QueryWorkflow(QueryState)
		if err == nil {
			err = v.Get(&mid)
		}
		if err != nil {
			t.Error(err)
		}
	}, 7*time.Second)
	d.at(8*time.Second, SignalSlotRelease, tok("a", 2))
	d.env.RegisterDelayedCallback(d.env.CancelWorkflow, 9*time.Second)
	d.env.ExecuteWorkflow(DeploymentWorkflow, DeploymentState{})
	want := []string{"project/a#1", "project/b#1", "project/a#2", "project/a#1", "project/b#2"}
	if got := d.list(); !slices.Equal(got, want) {
		t.Fatalf("grants %v, want %v", got, want)
	}
	if len(mid.Slots) != 3 || !slices.Equal(mid.Waiting, []SlotToken{tok("b", 2)}) {
		t.Fatalf("mid-way slots %v, waiting %v", mid.Slots, mid.Waiting)
	}
}

// FR-16 AC2, work plan #161 D6, D9: the deployment's slots and waits
// survive its continue-as-new, and a project that registers fresh loses
// the slots of its lost run, which go to the next waiter.
func TestFR16AC2_DeploymentSlotsSurviveContinueAsNew(t *testing.T) {
	d := newDeploymentEnv(t)
	d.at(time.Second, SignalSlotRequest, tok("a", 1))
	d.at(2*time.Second, SignalSlotRequest, tok("b", 1))
	d.env.ExecuteWorkflow(DeploymentWorkflow, DeploymentState{Limit: 1, EventLimit: 2})
	var can *workflow.ContinueAsNewError
	if err := d.env.GetWorkflowError(); !errors.As(err, &can) {
		t.Fatalf("deployment ended with %v, want continue-as-new", err)
	}
	var st DeploymentState
	if err := converter.GetDefaultDataConverter().FromPayloads(can.Input, &st); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(st.Slots, []SlotToken{tok("a", 1)}) || !slices.Equal(st.Waiting, []SlotToken{tok("b", 1)}) || st.Limit != 1 {
		t.Fatalf("carried state %+v", st)
	}

	next := newDeploymentEnv(t)
	next.at(time.Second, SignalRegister, RegisterSignal{WorkflowID: ProjectID("a"), Fresh: true})
	next.env.RegisterDelayedCallback(next.env.CancelWorkflow, 2*time.Second)
	next.env.ExecuteWorkflow(DeploymentWorkflow, st)
	if got := next.list(); !slices.Equal(got, []string{"project/b#1"}) {
		t.Fatalf("grants after the fresh register %v, want b's waiting request", got)
	}
}

// #695, FR-15 AC3: the signal that project remove sends frees the removed
// project's slot and waiting request, and nobody else's, also not those of a
// project whose name extends its name. Sent again, or for a project the
// deployment never heard of, it changes no slot.
func TestFR15AC3_FreeingARemovedProjectsSlotsCanBeRepeated(t *testing.T) {
	d := newDeploymentEnv(t)
	d.at(time.Second, SignalLimits, LimitsSignal{AgentRuns: 2})
	for i, r := range []SlotToken{tok("b", 1), tok("b/web", 1), tok("b", 2), tok("a", 1), tok("a", 2)} {
		d.at(time.Duration(i+2)*time.Second, SignalSlotRequest, r)
	}
	state := func(at time.Duration, st *DeploymentState) {
		d.env.RegisterDelayedCallback(func() {
			v, err := d.env.QueryWorkflow(QueryState)
			if err == nil {
				err = v.Get(st)
			}
			if err != nil {
				t.Error(err)
			}
		}, at)
	}
	var before, once, again DeploymentState
	state(10*time.Second, &before)
	d.at(11*time.Second, SignalRegister, RegisterSignal{WorkflowID: ProjectID("b"), Fresh: true})
	state(12*time.Second, &once)
	d.at(13*time.Second, SignalRegister, RegisterSignal{WorkflowID: ProjectID("b"), Fresh: true})
	d.at(14*time.Second, SignalRegister, RegisterSignal{WorkflowID: ProjectID("nope"), Fresh: true})
	state(15*time.Second, &again)
	d.env.RegisterDelayedCallback(d.env.CancelWorkflow, 16*time.Second)
	d.env.ExecuteWorkflow(DeploymentWorkflow, DeploymentState{})
	for _, c := range []struct {
		when           string
		st             DeploymentState
		slots, waiting []SlotToken
	}{
		{"before", before, []SlotToken{tok("b", 1), tok("b/web", 1)}, []SlotToken{tok("b", 2), tok("a", 1), tok("a", 2)}},
		{"after the signal", once, []SlotToken{tok("b/web", 1), tok("a", 1)}, []SlotToken{tok("a", 2)}},
		{"after the repeat", again, []SlotToken{tok("b/web", 1), tok("a", 1)}, []SlotToken{tok("a", 2)}},
	} {
		if !slices.Equal(c.st.Slots, c.slots) || !slices.Equal(c.st.Waiting, c.waiting) {
			t.Errorf("%s: slots %v, waiting %v; want %v and %v", c.when, c.st.Slots, c.st.Waiting, c.slots, c.waiting)
		}
	}
}

// FR-14 AC2, work plan #262 D1: the project records the mint's run ID in
// RunningMint.StageRunID when it grants the mint run, on each of the three
// ways a grant is made, and not before or when the run waits at the limit.
func TestFR14AC2_GrantingTheMintRunRecordsItsRunID(t *testing.T) {
	mint := func(slots bool) AdmitRequest {
		return AdmitRequest{WorkflowID: "fake/mint", Item: "mint-1", RunID: "mint/p#mint-1:mint:1:1@x", Agent: true, Mint: true, Slots: slots, Stage: contract.StageMint}
	}
	// run sends the mint's request at a minute, reads StageRunID at each of
	// the minutes in at and returns what it read and the replies.
	run := func(t *testing.T, w *wfHarness, st *ProjectState, at ...time.Duration) ([]string, []string) {
		var a admissions
		a.watch(w)
		var got []string
		for _, d := range at {
			w.env.RegisterDelayedCallback(func() {
				m := w.projectView(t).State.Minting
				if m == nil {
					t.Errorf("no running mint")
					got = append(got, "<none>")
					return
				}
				got = append(got, m.StageRunID)
			}, d)
		}
		st.Minting = &RunningMint{WorkflowID: "fake/mint"}
		w.runProjectFrom(st)
		return got, a.list()
	}
	const id = "mint/p#mint-1:mint:1:1@x"
	t.Run("granted at once", func(t *testing.T) {
		w := newWF(t)
		w.signalAt(time.Minute, SignalAdmit, mint(false))
		got, adm := run(t, w, &ProjectState{Daily: today(w)}, 30*time.Second, 2*time.Minute)
		if !slices.Equal(got, []string{"", id}) || !slices.Equal(adm, []string{"fake/mint " + id + " granted"}) {
			t.Fatalf("StageRunID before and after %q, admissions %v", got, adm)
		}
	})
	t.Run("granted again while it holds its slot", func(t *testing.T) {
		w := newWF(t)
		w.cfg.AgentRuns = 1
		w.signalAt(time.Minute, SignalAdmit, mint(true))
		st := &ProjectState{Daily: today(w), Slots: SlotState{Held: []Slot{{WorkflowID: "fake/mint", Item: "mint-1", RunID: id, Mint: true, Token: "project/p#1"}}}}
		got, adm := run(t, w, st, 30*time.Second, 2*time.Minute)
		if !slices.Equal(got, []string{"", id}) || !slices.Equal(adm, []string{"fake/mint " + id + " granted"}) {
			t.Fatalf("StageRunID before and after %q, admissions %v", got, adm)
		}
	})
	t.Run("granted when a slot is given", func(t *testing.T) {
		w := newWF(t)
		w.cfg.AgentRuns = 1
		w.signalAt(time.Minute, SignalAdmit, agentReq("a", "a1"))
		w.signalAt(2*time.Minute, SignalAdmit, mint(true))
		w.signalAt(4*time.Minute, SignalSlotReleased, SlotReleased{"fake/a", "a1"})
		got, adm := run(t, w, &ProjectState{Daily: today(w)}, 3*time.Minute, 5*time.Minute)
		if !slices.Equal(got, []string{"", id}) {
			t.Fatalf("StageRunID while waiting and after the slot was given %q, want empty then the run ID", got)
		}
		if want := []string{"fake/a a1 granted", "fake/mint " + id + " wait_slot", "fake/mint " + id + " granted"}; !slices.Equal(adm, want) {
			t.Fatalf("admissions %v, want %v", adm, want)
		}
	})
	t.Run("not recorded at the daily limit", func(t *testing.T) {
		w := newWF(t)
		w.cfg.DailyRuns = 1
		w.signalAt(time.Minute, SignalAdmit, mint(false))
		d := today(w)
		d.Runs = 1
		got, adm := run(t, w, &ProjectState{Daily: d}, 2*time.Minute)
		if !slices.Equal(got, []string{""}) || !slices.Equal(adm, []string{"fake/mint " + id + " waiting_limit"}) {
			t.Fatalf("StageRunID %q, admissions %v; want none and waiting_limit", got, adm)
		}
	})
}
