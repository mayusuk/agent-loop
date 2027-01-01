package workflows

import (
	"context"
	"maps"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/mock"
	enumspb "go.temporal.io/api/enums/v1"
	"go.temporal.io/sdk/temporal"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/internal/adapters/fake"
	"github.com/mayusuk/agent-loop/internal/core"
	"github.com/mayusuk/agent-loop/internal/ports"
)

// noTaker stands in for a queue that no worker polls for a while. Temporal
// ends the first left activities of each type in left untaken. WaitForHost is
// taken after hostAfter of the workflow's time.
type noTaker struct {
	w    *wfHarness
	mu   sync.Mutex
	left map[string]int
	// slotsAtWait is the number of deployment slots held each time the run
	// began to wait for a host.
	slotsAtWait []int
	requests    []StageRequest
	// only, when set, says which RunStage activities left counts.
	only func(StageRequest) bool
}

func untakenErr() error { return temporal.NewTimeoutError(enumspb.TIMEOUT_TYPE_SCHEDULE_TO_START, nil) }

func (n *noTaker) skip(name string) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.left[name] == 0 {
		return false
	}
	n.left[name]--
	return true
}

func (w *wfHarness) slotsHeld() int {
	d := w.deployment()
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.held)
}

func noTakerFor(w *wfHarness, left map[string]int, hostAfter time.Duration) *noTaker {
	n := &noTaker{w: w, left: left}
	w.env.OnActivity("RunStage", mock.Anything, mock.Anything).Return(func(ctx context.Context, req StageRequest) (StageReport, error) {
		n.mu.Lock()
		n.requests = append(n.requests, req)
		n.mu.Unlock()
		if (n.only == nil || n.only(req)) && n.skip("RunStage") {
			return StageReport{}, untakenErr()
		}
		return w.a.RunStage(ctx, req)
	})
	w.env.OnActivity("RunStartedWithDecision", mock.Anything, mock.Anything).Return(func(ctx context.Context, req RunStartRequest) error {
		if n.skip("RunStartedWithDecision") {
			return untakenErr()
		}
		return w.a.RunStartedWithDecision(ctx, req)
	}).Maybe()
	w.env.OnActivity("PostStatus", mock.Anything, mock.Anything).Return(func(ctx context.Context, req StatusRequest) (string, error) {
		if (req.Action.Event == contract.EventGateFix || req.Action.Event == contract.EventEnvironmentFix) && n.skip("PostStatus") {
			return "", untakenErr()
		}
		return w.a.PostStatus(ctx, req)
	}).Maybe()
	w.env.OnActivity("WaitForHost", mock.Anything).After(hostAfter).Return(func(context.Context) error {
		n.mu.Lock()
		defer n.mu.Unlock()
		n.slotsAtWait = append(n.slotsAtWait, w.slotsHeld())
		return nil
	}).Maybe()
	return n
}

// oneItem is a harness with one item whose stages all pass.
func oneItem(t *testing.T) (*wfHarness, ports.ItemRef) {
	w := newWF(t)
	w.cfg.AgentRuns = 1
	item := w.item()
	w.handle(contract.StageImplement, passing("agent/"+string(item)))
	w.handle(contract.StageReview, approving())
	return w, item
}

// gateFixItem is oneItem with a change whose gate fails until one gate fix.
func gateFixItem(t *testing.T) (*wfHarness, ports.ItemRef) {
	w, item := oneItem(t)
	branch := "agent/" + string(item)
	w.handle(contract.StageImplement, failingCI(branch))
	var got []contract.FailedGate
	fix := gateFixer(&got, branch)
	w.handle(contract.StageAddress, func(h *harness, in contract.Input, out string) string {
		res := fix(h, in, out)
		if err := h.f.SetGate(h.head(branch), "ci", ports.GatePass); err != nil {
			h.t.Error(err)
		}
		return res
	})
	return w, item
}

// FR-15 AC2, TECHNICAL-SPEC §6.3 "A run that no worker takes": a granted run
// that no worker takes gives its slot back, waits for a host without one, and
// then the same run asks for a slot again: one run ID, one attempt, one row
// and one daily-limit unit. That holds for RunStage and for the record of the
// run's start.
func TestFR15AC2_ARunThatNoWorkerTakesGivesItsSlotBack(t *testing.T) {
	for _, name := range []string{"RunStage", "RunStartedWithDecision"} {
		t.Run(name, func(t *testing.T) {
			w, item := oneItem(t)
			n := noTakerFor(w, map[string]int{name: 2}, 20*time.Minute)
			st := w.runProject()
			if got := w.itemState(item).CloseReason; got != ports.CloseCompleted {
				t.Fatalf("the item is %q, want it merged", got)
			}
			if !slices.Equal(n.slotsAtWait, []int{0, 0}) {
				t.Errorf("slots held while the run waited for a host = %v, want none", n.slotsAtWait)
			}
			if w.runs(contract.StageImplement) != 1 || w.runs(contract.StageReview) != 1 {
				t.Errorf("implement ran %d times, review %d, want once each", w.runs(contract.StageImplement), w.runs(contract.StageReview))
			}
			first := n.requests[0].Run
			for _, r := range n.requests {
				if r.Run.Stage == contract.StageImplement && (r.Run.RunID != first.RunID || r.Run.Attempt != 1) {
					t.Errorf("run %s attempt %d, want the same run %s", r.Run.RunID, r.Run.Attempt, first.RunID)
				}
			}
			if stages, results := w.rec.stages(); len(stages) != 2 || !slices.Equal(results, []string{"done", "done"}) {
				t.Errorf("runs %v ended %v, want one row for each stage", stages, results)
			}
			if st.Daily.Runs != 2 {
				t.Errorf("daily-limit units = %d, want one for each stage", st.Daily.Runs)
			}
			if w.dep.requests != 4 {
				t.Errorf("slot requests = %d, want three for the implement run and one for the review", w.dep.requests)
			}
			noSlotLeak(t, st)
			w.dep.idle(t)
		})
	}
}

// TECHNICAL-SPEC §6.3 "Waiting for a host": a wait that fails was taken by a
// worker, so a host is there, and the run asks for its slot again.
func TestFR15AC2_AFailedWaitForAHostStillShowsOne(t *testing.T) {
	w, item := oneItem(t)
	w.env.OnActivity("WaitForHost", mock.Anything).Return(temporal.NewNonRetryableApplicationError("the worker is shutting down", "test", nil)).Once()
	n := noTakerFor(w, map[string]int{"RunStage": 1}, 0)
	st := w.runProject()
	if got := w.itemState(item).CloseReason; got != ports.CloseCompleted {
		t.Errorf("the item is %q, want it merged", got)
	}
	if len(n.slotsAtWait) != 0 || w.runs(contract.StageImplement) != 1 || w.dep.requests != 3 {
		t.Errorf("%d waits passed, implement ran %d times, %d slot requests; want 0, 1 and 3", len(n.slotsAtWait), w.runs(contract.StageImplement), w.dep.requests)
	}
	noSlotLeak(t, st)
	w.dep.idle(t)
}

// FR-14 AC2, FR-15 AC2, TECHNICAL-SPEC §6.3 "Five minutes": a worker must take
// RunStage, and each activity between the grant and it, within 5 minutes. No
// other activity has such a limit, the wait for a host least of all.
func TestFR14AC2_AGrantedRunIsTakenWithinFiveMinutes(t *testing.T) {
	const coreQ, agentQ, dockerQ = " project/p/core", " project/p/cap:agent", " project/p/cap:agent+docker"
	const started = "RunStartedWithDecision" + coreQ + " "
	for _, c := range []struct {
		name    string
		run     func(t *testing.T) *wfHarness
		limited map[string]int // how often each activity with the limit is scheduled
		free    []string       // some that have none
	}{
		{"an environment fix", func(t *testing.T) *wfHarness {
			w, _, _ := envWF(t, 2)
			return w
		}, map[string]int{"RunStage" + agentQ: 3, started + "implement": 2, started + "review": 1, "PostStatus" + coreQ + " environment_fix": 1},
			[]string{"CheckEnvironment" + dockerQ, started + "environment_check", "RunFinished" + coreQ}},
		{"a gate fix", func(t *testing.T) *wfHarness {
			w, _ := gateFixItem(t)
			return w
		}, map[string]int{"RunStage" + agentQ: 3, started + "implement": 1, started + "address": 1, started + "review": 1, "PostStatus" + coreQ + " gate_fix": 1},
			[]string{"CheckGates" + coreQ, "RunFinished" + coreQ}},
		{"a run that is handed back", func(t *testing.T) *wfHarness {
			w, _ := oneItem(t)
			twoHosts(w, contract.StageImplement)
			return w
		}, map[string]int{"RunStage" + agentQ: 2, "RunStage" + dockerQ: 1, "RunHandedBack" + coreQ: 1, started + "implement": 1, started + "review": 1},
			[]string{"RunFinished" + coreQ}},
		{"a run that no worker takes", func(t *testing.T) *wfHarness {
			w, _ := oneItem(t)
			noTakerFor(w, map[string]int{"RunStage": 1}, 20*time.Minute)
			return w
		}, map[string]int{"RunStage" + agentQ: 3, started + "implement": 1, started + "review": 1},
			[]string{"WaitForHost" + agentQ, "RunFinished" + coreQ}},
		{"a mint", func(t *testing.T) *wfHarness {
			w := newMintWF(t)
			w.handle(contract.StageMint, minter("003-auth", validPlan("plans/003-auth", "003-auth")))
			w.mintAt(time.Minute)
			return w
		}, map[string]int{"RunStage" + agentQ: 1, "RunStarted" + coreQ: 1},
			[]string{"RunFinished" + coreQ}},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := c.run(t)
			w.runProject()
			w.queues.mu.Lock()
			defer w.queues.mu.Unlock()
			for key, waits := range w.queues.waits {
				want := make([]time.Duration, len(waits))
				if n := c.limited[key]; n > 0 {
					want = slices.Repeat([]time.Duration{5 * time.Minute}, n)
				}
				if !slices.Equal(waits, want) {
					t.Errorf("%s: schedule-to-start timeouts %v, want %v", key, waits, want)
				}
			}
			for _, key := range append(slices.Collect(maps.Keys(c.limited)), c.free...) {
				if len(w.queues.waits[key]) == 0 {
					t.Errorf("%s wasn't scheduled; got %v", key, slices.Sorted(maps.Keys(w.queues.waits)))
				}
			}
		})
	}
}

// FR-15 AC2: the record of a gate fix is posted between the grant and the run.
// When no worker takes it, the run gives its slot back too, and the record is
// posted once.
func TestFR15AC2_AFixRecordThatNoWorkerTakesGivesTheSlotBack(t *testing.T) {
	w, item, _ := envWF(t, 2)
	w.cfg.AgentRuns = 1
	n := noTakerFor(w, map[string]int{"PostStatus": 1}, 20*time.Minute)
	st := w.runProject()
	if !slices.Equal(n.slotsAtWait, []int{0}) {
		t.Errorf("slots held while the run waited for a host = %v, want one wait with none", n.slotsAtWait)
	}
	if got := len(eventsOf(statusRecords(t, w.harness, item), contract.EventEnvironmentFix)); got != 1 {
		t.Errorf("%d environment_fix records, want 1", got)
	}
	noSlotLeak(t, st)
	w.dep.idle(t)
}

// FR-15 AC2: a mint run that no worker takes gives its slot back too.
func TestFR15AC2_AMintThatNoWorkerTakesGivesItsSlotBack(t *testing.T) {
	w := newMintWF(t)
	w.cfg.AgentRuns = 1
	w.handle(contract.StageMint, minter("003-auth", validPlan("plans/003-auth", "003-auth")))
	n := noTakerFor(w, map[string]int{"RunStage": 1}, 10*time.Minute)
	r := w.mintAt(time.Minute)
	st := w.runProject()
	r.want(t, "")
	if !slices.Equal(n.slotsAtWait, []int{0}) || w.runs(contract.StageMint) != 1 || len(w.mintRuns()) != 1 {
		t.Errorf("slots at each wait %v, mint runs %d, rows %v", n.slotsAtWait, w.runs(contract.StageMint), w.mintRuns())
	}
	if st.Daily.Runs != 1 {
		t.Errorf("daily-limit units = %d, want 1", st.Daily.Runs)
	}
	noSlotLeak(t, st)
	w.dep.idle(t)
}

// TECHNICAL-SPEC §6.3 "Waiting for a host": the run has its daily-limit unit,
// so a limit reached meanwhile doesn't refuse it.
func TestFR16AC3_TheSecondRequestIsNotRefusedByTheDailyLimit(t *testing.T) {
	w, item := oneItem(t)
	w.cfg.DailyRuns = 1
	w.env.RegisterDelayedCallback(func() { _ = w.f.CloseItem(fake.Owner, item, ports.CloseNotDone) }, time.Hour)
	noTakerFor(w, map[string]int{"RunStage": 1}, 20*time.Minute)
	st := w.runProject()
	if w.dep.requests != 2 {
		t.Errorf("slot requests = %d, want 2: the run takes a slot again", w.dep.requests)
	}
	if w.runs(contract.StageImplement) != 1 || w.runs(contract.StageReview) != 0 || st.Daily.Runs != 1 {
		t.Errorf("implement ran %d times, review %d, units %d; want the implement run only", w.runs(contract.StageImplement), w.runs(contract.StageReview), st.Daily.Runs)
	}
	noSlotLeak(t, st)
	w.dep.idle(t)
}

// TECHNICAL-SPEC §6.3 "Waiting for a host": a pause holds the second request.
func TestFR10AC3_APauseHoldsTheSecondRequest(t *testing.T) {
	w, _ := oneItem(t)
	w.cfg.SupervisorInterval = 5 * time.Hour
	noTakerFor(w, map[string]int{"RunStage": 1}, 20*time.Minute)
	w.signalAt(10*time.Minute, SignalPause, PauseSignal{Paused: true})
	var paused int
	w.env.RegisterDelayedCallback(func() { paused = w.runs(contract.StageImplement) }, 2*time.Hour)
	w.signalAt(2*time.Hour+time.Minute, SignalPause, PauseSignal{Paused: false})
	st := w.runProject()
	if paused != 0 || w.runs(contract.StageImplement) != 1 {
		t.Errorf("implement ran %d times while paused and %d in all, want 0 and 1", paused, w.runs(contract.StageImplement))
	}
	noSlotLeak(t, st)
	w.dep.idle(t)
}

// TECHNICAL-SPEC §6.3 "Waiting for a host", #677 R19: a provider hold refuses
// the second request. That ends the run's row with the result provider_limit,
// without an attempt. The run after the hold is a new one with the same
// attempt, and it takes a daily-limit unit of its own.
func TestFR16AC5_AHoldThatRefusesTheSecondRequestEndsTheRun(t *testing.T) {
	t.Run("before its start is recorded", func(t *testing.T) {
		w, item := oneItem(t)
		w.cfg.SupervisorInterval = 5 * time.Hour
		n := noTakerFor(w, map[string]int{"RunStartedWithDecision": 1}, 20*time.Minute)
		holdAt(w, contract.StageImplement, 10*time.Minute)
		st := w.runProject()
		if got := w.itemState(item).CloseReason; got != ports.CloseCompleted {
			t.Fatalf("the item is %q, want it merged after the hold", got)
		}
		if stages, _ := w.rec.stages(); len(stages) != 2 || len(n.requests) != 2 {
			t.Errorf("rows %v and %d runs, want none for the refused run", stages, len(n.requests))
		}
		noSlotLeak(t, st)
		w.dep.idle(t)
	})
	w, item := oneItem(t)
	w.cfg.SupervisorInterval = 5 * time.Hour
	n := noTakerFor(w, map[string]int{"RunStage": 1}, 20*time.Minute)
	holdAt(w, contract.StageImplement, 10*time.Minute)
	st := w.runProject()
	if got := w.itemState(item).CloseReason; got != ports.CloseCompleted {
		t.Fatalf("the item is %q, want it merged after the hold", got)
	}
	if !slices.Contains(w.rec.states(), core.StateWaitingLimit) {
		t.Errorf("states %v, want waiting_limit", w.rec.states())
	}
	a, b := n.requests[0].Run, n.requests[1].Run
	if b.Stage != contract.StageImplement || a.RunID == b.RunID || a.Attempt != 1 || b.Attempt != 1 {
		t.Errorf("runs %s attempt %d and %s attempt %d, want a new run with the same attempt", a.RunID, a.Attempt, b.RunID, b.Attempt)
	}
	if stages, results := w.rec.stages(); len(stages) != 3 || !slices.Equal(results, []string{core.WaitProviderLimit, "done", "done"}) || w.rec.ends[0].RunID != a.RunID {
		t.Errorf("runs %v ended %v, want the refused run's row ended", stages, results)
	}
	if st.Daily.Runs != 3 {
		t.Errorf("daily-limit units = %d, want 3: the new run takes one", st.Daily.Runs)
	}
	noSlotLeak(t, st)
	w.dep.idle(t)
}

// TECHNICAL-SPEC §6.3 "Waiting for a host", §8.4, §8.5: a provider hold
// refuses the second request of a gate or environment fix. Before the fix's
// record, the refused run posts none and doesn't count; after it, the run that
// follows the hold is the same fix: no second record and no second count. So
// one fix is enough for the item either way.
func TestFR16AC5_AHoldThatRefusesAFixsSecondRequest(t *testing.T) {
	envFix := func(t *testing.T) (*wfHarness, ports.ItemRef) {
		w, item, _ := envWF(t, 2, 2) // the check runs again after the hold
		w.cfg.Item.Policy.MaxEnvironmentFixes = 1
		return w, item
	}
	gateFix := func(t *testing.T) (*wfHarness, ports.ItemRef) {
		w, item := gateFixItem(t)
		w.cfg.Item.Policy.MaxGateFixes = 1
		return w, item
	}
	isFix := func(req StageRequest) bool {
		return req.Run.EnvironmentCheck != nil || req.Run.Address != nil && req.Run.Address.Mode == contract.ModeGateFailed
	}
	for _, c := range []struct {
		name, untaken string
		setup         func(*testing.T) (*wfHarness, ports.ItemRef)
		stage         contract.Stage
		event         contract.StatusEvent
		runs          int // the fix's RunStage activities, the untaken one too
	}{
		{"environment fix before its record", "PostStatus", envFix, contract.StageImplement, contract.EventEnvironmentFix, 1},
		{"environment fix after its record", "RunStage", envFix, contract.StageImplement, contract.EventEnvironmentFix, 2},
		{"gate fix before its record", "PostStatus", gateFix, contract.StageAddress, contract.EventGateFix, 1},
		{"gate fix after its record", "RunStage", gateFix, contract.StageAddress, contract.EventGateFix, 2},
	} {
		t.Run(c.name, func(t *testing.T) {
			w, item := c.setup(t)
			w.cfg.AgentRuns = 1
			w.cfg.SupervisorInterval = 5 * time.Hour
			n := noTakerFor(w, map[string]int{c.untaken: 1}, 20*time.Minute)
			n.only = isFix
			holdAt(w, c.stage, 10*time.Minute)
			w.env.RegisterDelayedCallback(func() { _ = w.f.CloseItem(fake.Owner, item, ports.CloseNotDone) }, 4*time.Hour)
			st := w.runProject()
			if got := w.itemState(item).CloseReason; got != ports.CloseCompleted {
				t.Errorf("the item is %q, want it merged after its one fix; states %v", got, w.rec.states())
			}
			if !slices.Contains(w.rec.states(), core.StateWaitingLimit) {
				t.Errorf("states %v, want waiting_limit", w.rec.states())
			}
			if recs := eventsOf(statusRecords(t, w.harness, item), c.event); len(recs) != 1 || recs[0].Attempt != 1 {
				t.Errorf("records %+v, want one for fix 1", recs)
			}
			var fixes []core.RunStage
			for _, r := range n.requests {
				if isFix(r) {
					fixes = append(fixes, r.Run)
				}
			}
			if len(fixes) != c.runs || fixes[len(fixes)-1].Attempt != 1 || c.runs == 2 && fixes[0].RunID == fixes[1].RunID {
				t.Errorf("fix runs %+v, want %d, each a run of its own on attempt 1", fixes, c.runs)
			}
			noSlotLeak(t, st)
			w.dep.idle(t)
		})
	}
}

// FR-16 AC5, TECHNICAL-SPEC §6.3: a provider hold refuses a mint's second
// request. That run ends with provider_limit, and the mint goes on after the
// hold with a new run on the same attempt.
func TestFR16AC5_AHoldThatRefusesAMintsSecondRequest(t *testing.T) {
	w := newMintWF(t)
	w.cfg.AgentRuns = 1
	w.cfg.SupervisorInterval = 5 * time.Hour
	w.handle(contract.StageMint, minter("003-auth", validPlan("plans/003-auth", "003-auth")))
	n := noTakerFor(w, map[string]int{"RunStage": 1}, 20*time.Minute)
	r := w.mintAt(time.Minute)
	holdAt(w, contract.StageMint, 10*time.Minute)
	st := w.runProject()
	r.want(t, "")
	runs := w.mintRuns()
	if len(runs) != 2 || runs[0].ID == runs[1].ID || runs[0].Attempt != 1 || runs[1].Attempt != 1 {
		t.Errorf("rows %+v, want two runs, both attempt 1", runs)
	}
	if _, results := w.rec.stages(); !slices.Equal(results, []string{core.WaitProviderLimit, "done"}) {
		t.Errorf("results %v, want provider_limit and done", results)
	}
	if !slices.Equal(n.slotsAtWait, []int{0}) || w.runs(contract.StageMint) != 1 || len(w.proposals()) != 1 {
		t.Errorf("slots at each wait %v, %d handler runs, %d proposals", n.slotsAtWait, w.runs(contract.StageMint), len(w.proposals()))
	}
	if st.Daily.Runs != 2 {
		t.Errorf("daily-limit units = %d, want 2: the new run takes one", st.Daily.Runs)
	}
	noSlotLeak(t, st)
	w.dep.idle(t)
}

// holdAt starts a provider hold of an hour, as another item's run of the
// stage reports it.
func holdAt(w *wfHarness, stage contract.Stage, at time.Duration) {
	w.env.RegisterDelayedCallback(func() { w.holdNow(stage) }, at)
}

func (w *wfHarness) holdNow(stage contract.Stage) {
	w.env.SignalWorkflow(SignalProviderWait, ProviderWaitSignal{WorkflowID: "fake/other", Item: "other",
		Stage: stage, Scope: "claude:me", Until: w.env.Now().Add(time.Hour)})
}

// FR-15 AC2: an item that is closed while its run waits for a host, or for a
// slot after that, stops the run and leaves no slot or wait behind.
func TestFR15AC2_AnItemClosedWhileItsRunWaits(t *testing.T) {
	for name, hostAfter := range map[string]time.Duration{"for a host": 6 * time.Hour, "for a slot": 10 * time.Minute} {
		t.Run(name, func(t *testing.T) {
			w, item := oneItem(t)
			w.cfg.SupervisorInterval = 4 * time.Hour
			noTakerFor(w, map[string]int{"RunStage": 1}, hostAfter)
			if name == "for a slot" {
				// Another run takes the project's only slot meanwhile.
				var a admissions
				a.watch(w)
				w.signalAt(5*time.Minute, SignalAdmit, agentReq("other", "o1"))
				w.signalAt(2*time.Hour, SignalSlotReleased, SlotReleased{"fake/other", "o1"})
			}
			w.env.RegisterDelayedCallback(func() { _ = w.f.CloseItem(fake.Owner, item, ports.CloseNotDone) }, time.Hour)
			st := w.runProject()
			if w.runs(contract.StageImplement) != 0 {
				t.Error("the handler ran")
			}
			if _, results := w.rec.stages(); !slices.Equal(results, []string{"stopped"}) {
				t.Errorf("results %v, want the run stopped", results)
			}
			noSlotLeak(t, st)
			w.dep.idle(t)
		})
	}
}

// TECHNICAL-SPEC §6.3 "The end of a run": the slot goes back before the end is
// recorded, because that record can itself wait for a host.
func TestFR15AC2_TheSlotIsFreeBeforeTheRunsEndIsRecorded(t *testing.T) {
	w, _ := oneItem(t)
	// Longer than the poll below: a slot that stays held must fail the
	// assertion, not panic at the environment's idle time-out.
	w.env.SetTestTimeout(time.Minute)
	var mu sync.Mutex
	var held []int
	w.env.OnActivity("RunFinished", mock.Anything, mock.Anything).Return(func(ctx context.Context, r RunEnd) error {
		// The project hears of the release on a goroutine of its own.
		n := w.slotsHeld()
		for end := time.Now().Add(30 * time.Second); n > 0 && time.Now().Before(end); n = w.slotsHeld() {
			time.Sleep(10 * time.Millisecond)
		}
		mu.Lock()
		defer mu.Unlock()
		held = append(held, n)
		return w.a.RunFinished(ctx, r)
	})
	w.runProject()
	if !slices.Equal(held, []int{0, 0}) {
		t.Errorf("slots held when each run's end was recorded = %v, want none", held)
	}
}

// TECHNICAL-SPEC §6.3: with no worker for the project at all, the release and
// the second request reach the project's workflow together. The release counts
// first, so it doesn't take away the slot the run gets next.
func TestFR15AC2_AReleaseThatArrivesWithTheSecondRequestCountsFirst(t *testing.T) {
	w := newWF(t)
	w.cfg.AgentRuns = 1
	var a admissions
	a.watch(w)
	again := agentReq("a", "a1")
	again.Again = true
	st := &ProjectState{Daily: today(w), Slots: SlotState{Held: []Slot{{WorkflowID: "fake/a", Item: "a", RunID: "a1", Token: "t1"}}}}
	// Both signals are there before the project's first task.
	w.signalAt(0, SignalSlotReleased, SlotReleased{"fake/a", "a1"})
	w.signalAt(0, SignalAdmit, again)
	end := w.runProjectFrom(st)
	if got := a.list(); !slices.Equal(got, []string{"fake/a a1 granted"}) {
		t.Fatalf("admissions %v", got)
	}
	if h := end.Slots.Held; len(h) != 1 || h[0].RunID != "a1" || h[0].Token == "t1" {
		t.Errorf("slots held %+v, want a1's new one", h)
	}
	if end.Daily.Runs != 0 {
		t.Errorf("units = %d, want none for a second request", end.Daily.Runs)
	}
}
