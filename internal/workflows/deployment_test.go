package workflows

import (
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/mock"
	"go.temporal.io/sdk/testsuite"

	"github.com/mayusuk/agent-loop/contract"
)

// FR-10 AC3, work plan D6: a registered project hears the deployment pause
// at once and every change after it; a repeated pause sends nothing.
func TestFR10AC3_DeploymentPauseReachesProjects(t *testing.T) {
	var s testsuite.WorkflowTestSuite
	env := s.NewTestWorkflowEnvironment()
	env.RegisterWorkflow(DeploymentWorkflow)
	var mu sync.Mutex
	got := map[string][]bool{}
	env.OnSignalExternalWorkflow(mock.Anything, mock.Anything, "", SignalDeploymentPause, mock.Anything).Return(
		func(_, id, _, _ string, arg any) error {
			mu.Lock()
			defer mu.Unlock()
			got[id] = append(got[id], arg.(PauseSignal).Paused)
			return nil
		})
	env.RegisterDelayedCallback(func() { env.SignalWorkflow(SignalRegister, RegisterSignal{WorkflowID: "project/a"}) }, time.Second)
	env.RegisterDelayedCallback(func() { env.SignalWorkflow(SignalPause, PauseSignal{Paused: true}) }, 2*time.Second)
	env.RegisterDelayedCallback(func() { env.SignalWorkflow(SignalPause, PauseSignal{Paused: true}) }, 3*time.Second)
	env.RegisterDelayedCallback(func() { env.SignalWorkflow(SignalRegister, RegisterSignal{WorkflowID: "project/b"}) }, 4*time.Second)
	env.RegisterDelayedCallback(func() { env.SignalWorkflow(SignalPause, PauseSignal{Paused: false}) }, 5*time.Second)
	env.RegisterDelayedCallback(func() {
		v, err := env.QueryWorkflow(QueryState)
		if err != nil {
			t.Error(err)
			return
		}
		var st DeploymentState
		if err := v.Get(&st); err != nil || st.Paused || len(st.Projects) != 2 {
			t.Errorf("state %+v %v", st, err)
		}
		env.CancelWorkflow()
	}, 6*time.Second)
	env.ExecuteWorkflow(DeploymentWorkflow, DeploymentState{})

	mu.Lock()
	defer mu.Unlock()
	if a := got["project/a"]; len(a) != 3 || a[0] || !a[1] || a[2] {
		t.Errorf("project/a heard %v, want [false true false]", a)
	}
	if b := got["project/b"]; len(b) != 2 || !b[0] || b[1] {
		t.Errorf("project/b heard %v, want [true false]", b)
	}
}

// TECHNICAL-SPEC §6.4: a queue is named from its project and the sorted
// capability set, and a worker polls the project's core queue and every stage
// queue its capabilities cover.
func TestFR14AC1_TaskQueues(t *testing.T) {
	if q := CapabilityQueue(nil); q != "cap:agent" {
		t.Errorf("default queue %q", q)
	}
	if q := CapabilityQueue([]string{"x", "agent", "x"}); q != "cap:agent+x" {
		t.Errorf("queue %q", q)
	}
	stages := map[contract.Stage][]string{contract.StageImplement: nil, contract.StageReview: {"agent", "gpu"}}
	if q := WorkerQueues("p", []string{"agent"}, stages, false); !slices.Equal(q, []string{"project/p/core", "project/p/cap:agent"}) {
		t.Errorf("agent worker polls %v", q)
	}
	if q := WorkerQueues("p", []string{"gpu", "agent"}, stages, false); !slices.Equal(q, []string{"project/p/core", "project/p/cap:agent", "project/p/cap:agent+gpu"}) {
		t.Errorf("gpu worker polls %v", q)
	}
	if q := WorkerQueues("p", nil, stages, false); !slices.Equal(q, []string{"project/p/core"}) {
		t.Errorf("worker with no capabilities polls %v", q)
	}
}

// FR-16 AC2 (agent-run limit), work plan #161 D13: a slot request repeated while it waits
// is queued once, and one repeated after its grant is granted again without
// taking a second slot. A full supervisor pass can therefore re-send every
// pending request safely.
func TestFR16AC2_RepeatedSlotRequestQueuedAndGrantedOnce(t *testing.T) {
	var s testsuite.WorkflowTestSuite
	env := s.NewTestWorkflowEnvironment()
	env.RegisterWorkflow(DeploymentWorkflow)
	var mu sync.Mutex
	var granted, queued []SlotToken
	env.OnSignalExternalWorkflow(mock.Anything, mock.Anything, "", SignalDeploymentPause, mock.Anything).Return(nil)
	env.OnSignalExternalWorkflow(mock.Anything, mock.Anything, "", SignalSlotGrant, mock.Anything).Return(
		func(_, _, _, _ string, arg any) error {
			mu.Lock()
			defer mu.Unlock()
			granted = append(granted, arg.(SlotToken))
			return nil
		})
	env.OnSignalExternalWorkflow(mock.Anything, mock.Anything, "", SignalSlotQueued, mock.Anything).Return(
		func(_, _, _, _ string, arg any) error {
			mu.Lock()
			defer mu.Unlock()
			queued = append(queued, arg.(SlotToken))
			return nil
		})
	a := SlotToken{Project: "project/a", Token: "1"}
	b := SlotToken{Project: "project/b", Token: "1"}
	state := func(step string, slots, waiting []SlotToken) {
		v, err := env.QueryWorkflow(QueryState)
		if err != nil {
			t.Error(err)
			return
		}
		var st DeploymentState
		if err := v.Get(&st); err != nil {
			t.Error(err)
			return
		}
		if !slices.Equal(st.Slots, slots) || !slices.Equal(st.Waiting, waiting) {
			t.Errorf("%s: slots %v waiting %v, want %v and %v", step, st.Slots, st.Waiting, slots, waiting)
		}
	}
	at := func(d time.Duration, f func()) { env.RegisterDelayedCallback(f, d) }
	send := func(tok SlotToken) func() { return func() { env.SignalWorkflow(SignalSlotRequest, tok) } }
	at(time.Second, func() { env.SignalWorkflow(SignalLimits, LimitsSignal{AgentRuns: 1}) })
	at(2*time.Second, send(a))
	at(3*time.Second, send(b))
	at(4*time.Second, send(b)) // repeated while queued
	at(5*time.Second, func() { state("b waiting twice requested", []SlotToken{a}, []SlotToken{b}) })
	at(6*time.Second, func() { env.SignalWorkflow(SignalSlotRelease, a) })
	at(7*time.Second, func() { state("b granted", []SlotToken{b}, nil) })
	at(8*time.Second, send(b)) // repeated after its grant
	at(9*time.Second, func() {
		state("b requested after grant", []SlotToken{b}, nil)
		env.CancelWorkflow()
	})
	env.ExecuteWorkflow(DeploymentWorkflow, DeploymentState{})

	mu.Lock()
	defer mu.Unlock()
	count := func(l []SlotToken, tok SlotToken) int {
		n := 0
		for _, x := range l {
			if x == tok {
				n++
			}
		}
		return n
	}
	// The grant of b is sent when a releases, and once more for the repeat
	// after it; the repeat while it waited produced no grant.
	if n := count(granted, b); n != 2 {
		t.Errorf("b granted %d times, want 2 (once from the queue, once re-sent)", n)
	}
	if n := count(granted, a); n != 1 {
		t.Errorf("a granted %d times, want 1", n)
	}
	// The queued notice is re-sent to a waiting request (the first request
	// and the repeat while it waited); the queue holds it once. a was granted
	// at once and is never told it waits.
	if n := count(queued, b); n != 2 {
		t.Errorf("b told it waits %d times, want 2: %v", n, queued)
	}
	if n := count(queued, a); n != 0 {
		t.Errorf("a told it waits %d times, want 0: %v", n, queued)
	}
}
