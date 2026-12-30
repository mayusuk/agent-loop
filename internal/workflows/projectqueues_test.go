package workflows

import (
	"context"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/interceptor"
	"go.temporal.io/sdk/workflow"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/internal/adapters/fake"
	"github.com/mayusuk/agent-loop/internal/core"
)

// queueLog is a worker interceptor that records the task queue of every
// activity, by type. One that isn't on a queue of its workflow's project
// fails the test, in every test that runs the workflows (FR-15 AC4). It also
// records how long each scheduled activity may wait for a worker.
type queueLog struct {
	interceptor.WorkerInterceptorBase
	t  *testing.T
	mu sync.Mutex
	on map[string]map[string]bool
	// waits holds the schedule-to-start timeouts of the scheduled activities by
	// type and queue, then PostStatus by its event and a run's start by its
	// stage.
	waits map[string][]time.Duration
}

func (l *queueLog) InterceptWorkflow(_ workflow.Context, next interceptor.WorkflowInboundInterceptor) interceptor.WorkflowInboundInterceptor {
	i := &waitLogInbound{log: l}
	i.Next = next
	return i
}

type waitLogInbound struct {
	interceptor.WorkflowInboundInterceptorBase
	log *queueLog
}

func (i *waitLogInbound) Init(out interceptor.WorkflowOutboundInterceptor) error {
	o := &waitLogOutbound{log: i.log}
	o.Next = out
	return i.Next.Init(o)
}

type waitLogOutbound struct {
	interceptor.WorkflowOutboundInterceptorBase
	log *queueLog
}

func (o *waitLogOutbound) ExecuteActivity(ctx workflow.Context, typ string, args ...any) workflow.Future {
	opts := workflow.GetActivityOptions(ctx)
	key := typ + " " + opts.TaskQueue
	for _, a := range args {
		switch a := a.(type) {
		case StatusRequest:
			key += " " + string(a.Action.Event)
		case RunStartRequest:
			key += " " + string(a.Run.Stage)
		}
	}
	o.log.mu.Lock()
	o.log.waits[key] = append(o.log.waits[key], opts.ScheduleToStartTimeout)
	o.log.mu.Unlock()
	return o.Next.ExecuteActivity(ctx, typ, args...)
}

func (l *queueLog) InterceptActivity(_ context.Context, next interceptor.ActivityInboundInterceptor) interceptor.ActivityInboundInterceptor {
	i := &queueLogInbound{log: l}
	i.Next = next
	return i
}

type queueLogInbound struct {
	interceptor.ActivityInboundInterceptorBase
	log *queueLog
}

func (i *queueLogInbound) ExecuteActivity(ctx context.Context, in *interceptor.ExecuteActivityInput) (any, error) {
	info := activity.GetInfo(ctx)
	i.log.add(info.ActivityType.Name, info.WorkflowExecution.ID, info.TaskQueue)
	return i.Next.ExecuteActivity(ctx, in)
}

func (l *queueLog) add(typ, workflowID, queue string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if p, ok := ProjectOfWorkflow(workflowID); ok && !strings.HasPrefix(queue, ProjectQueue(p, "")) {
		l.t.Errorf("activity %s of %s is on queue %s, want one of project %s", typ, workflowID, queue, p)
	}
	if l.on[typ] == nil {
		l.on[typ] = map[string]bool{}
	}
	l.on[typ][queue] = true
}

// TestFR15AC4_EveryActivityRunsOnItsProjectsQueue: the activities of the
// project, item, mint and materialise workflows run on the project's core
// queue, and stages and environment checks on its queue for the capabilities
// they need (TECHNICAL-SPEC §6.4).
func TestFR15AC4_EveryActivityRunsOnItsProjectsQueue(t *testing.T) {
	const coreQ, agent, docker = "project/p/core", "project/p/cap:agent", "project/p/cap:agent+docker"
	check := func(t *testing.T, w *wfHarness, want map[string][]string) {
		t.Helper()
		w.queues.mu.Lock()
		defer w.queues.mu.Unlock()
		for typ, qs := range want {
			if got := slices.Sorted(maps.Keys(w.queues.on[typ])); !slices.Equal(got, qs) {
				t.Errorf("%s ran on %v, want %v", typ, got, qs)
			}
		}
	}
	t.Run("project, item, stages and the environment check", func(t *testing.T) {
		w, item, _ := envWF(t)
		w.handle(contract.StageReview, findingThenAddressed())
		w.handle(contract.StageAddress, fixing("agent/"+string(item)))
		w.cfg.Item.StageCaps = map[contract.Stage][]string{contract.StageReview: {"agent", "x"}}
		w.runProject()
		check(t, w, map[string][]string{
			"DailyRuns": {coreQ}, "Poll": {coreQ}, "Candidates": {coreQ}, "PlanClaim": {coreQ}, "Claim": {coreQ}, // project
			"LoadItem": {coreQ}, "RecordDecision": {coreQ}, "RunFinished": {coreQ}, "CheckGates": {coreQ}, "Merge": {coreQ}, // item
			"TrustedHead": {coreQ}, "PostHeld": {coreQ},
			"RunStage":         {agent, "project/p/cap:agent+x"},
			"CheckEnvironment": {docker},
		})
	})
	t.Run("mint and materialise", func(t *testing.T) {
		w := newMaterialiseWF(t)
		w.handle(contract.StageMint, minter("003-auth", twoTaskPlan("plans/003-auth", "003-auth")))
		w.mintAt(time.Minute)
		w.at(20*time.Minute, func() { w.merge(fake.Owner, w.proposal()) })
		w.runProject()
		if st := w.planStates(); !slices.Contains(st, core.StateMaterialised) {
			t.Fatalf("plan states %v", st)
		}
		check(t, w, map[string][]string{
			"NextMintID": {coreQ}, "RunStage": {agent}, "RecordPlanDecision": {coreQ}, // mint
			"PlanVersion": {coreQ}, "Materialise": {coreQ}, // materialise
		})
	})
}

// TestFR15AC4_QueueNames: a project's queue is named from its workflow ID,
// and beside it is the queue that 0.6.0 used (TECHNICAL-SPEC §6.4).
func TestFR15AC4_QueueNames(t *testing.T) {
	stages := map[contract.Stage][]string{contract.StageReview: {"x", "agent"}}
	a, b := WorkerQueues("a", []string{"agent", "x"}, stages, false), WorkerQueues("a/b", []string{"agent", "x"}, stages, false)
	if !slices.Equal(a, []string{"project/a/core", "project/a/cap:agent+x"}) || !slices.Equal(b, []string{"project/a/b/core", "project/a/b/cap:agent+x"}) {
		t.Errorf("queues %v and %v", a, b)
	}
	for p, qs := range map[string][]string{"a": a, "a/b": b} {
		if got := SharedQueues(p, qs); !slices.Equal(got, []string{"core", "cap:agent+x"}) {
			t.Errorf("shared queues of %s: %v", p, got)
		}
	}
}
