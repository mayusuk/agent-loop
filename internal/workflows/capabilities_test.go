package workflows

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/converter"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/internal/core"
	"github.com/mayusuk/agent-loop/internal/projection"
)

// TestFR14AC2_StageRunsOnItsCapabilityQueue: each stage's RunStage is
// scheduled on the queue of the capabilities it requires, so a stage that
// needs x runs only where a worker with x polls the project's cap:agent+x, and it starts
// with its first attempt (TECHNICAL-SPEC §6.4). That it can wait there
// without a timeout is TestFR14AC2_QueuedStageHasNoScheduleTimeout.
func TestFR14AC2_StageRunsOnItsCapabilityQueue(t *testing.T) {
	w := newWF(t)
	item := w.item()
	w.handle(contract.StageImplement, passing("agent/"+string(item)))
	w.handle(contract.StageReview, approving())
	w.cfg.Item.StageCaps = map[contract.Stage][]string{contract.StageReview: {"x", "agent"}}

	type run struct {
		queue   string
		attempt int32
	}
	var mu sync.Mutex
	var runs []run
	w.env.SetOnActivityStartedListener(func(info *activity.Info, ctx context.Context, _ converter.EncodedValues) {
		if info.ActivityType.Name != "RunStage" {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		runs = append(runs, run{info.TaskQueue, info.Attempt})
	})
	w.runProject()

	mu.Lock()
	defer mu.Unlock()
	want := []run{{"project/p/cap:agent", 1}, {"project/p/cap:agent+x", 1}}
	if !slices.Equal(runs, want) {
		t.Fatalf("RunStage calls %+v, want %+v", runs, want)
	}
}

// TestFR14AC2_StageRunRecordsItsCapabilities: each stage run's start is
// recorded with the capabilities in the item's own settings, the ones its
// queue is named from, so the board judges its wait against them after a
// reload or restart changes the project's (TECHNICAL-SPEC §6.4, work plan
// #525 D9). A stage that needs none records an empty set, not "unknown".
func TestFR14AC2_StageRunRecordsItsCapabilities(t *testing.T) {
	w := newWF(t)
	item := w.item()
	w.handle(contract.StageImplement, passing("agent/"+string(item)))
	w.handle(contract.StageReview, approving())
	w.cfg.Item.StageCaps = map[contract.Stage][]string{contract.StageReview: {"x", "agent"}}

	var mu sync.Mutex
	got := map[contract.Stage][]string{}
	w.env.SetOnActivityStartedListener(func(info *activity.Info, ctx context.Context, args converter.EncodedValues) {
		var run projection.StageRun
		switch info.ActivityType.Name {
		case "RunStarted":
			if err := args.Get(&run); err != nil {
				t.Error(err)
			}
		case "RunStartedWithDecision":
			var req RunStartRequest
			if err := args.Get(&req); err != nil {
				t.Error(err)
			}
			run = req.Run
		default:
			return
		}
		mu.Lock()
		defer mu.Unlock()
		got[run.Stage] = run.Caps
	})
	w.runProject()

	mu.Lock()
	defer mu.Unlock()
	if c, ok := got[contract.StageImplement]; !ok || c == nil || len(c) != 0 {
		t.Errorf("implement run caps %#v, want an empty set", c)
	}
	if c := got[contract.StageReview]; !slices.Equal(c, []string{"x", "agent"}) {
		t.Errorf("review run caps %q, want x,agent", c)
	}
}

// TestFR14AC2_QueuedStageHasNoScheduleTimeout: a stage's own options, on its
// capability queue, set no schedule-to-start or schedule-to-close timeout and
// allow one attempt; its time limit applies from the start (FR-14 AC2, work
// plan #162 D3). The 5 minutes a granted run has to be taken in are set when it
// is queued, and after them it waits for a host without a limit or an attempt
// (TECHNICAL-SPEC §6.3): TestFR14AC2_AGrantedRunIsTakenWithinFiveMinutes.
func TestFR14AC2_QueuedStageHasNoScheduleTimeout(t *testing.T) {
	s := ItemSettings{
		Project:   "p",
		Policy:    core.Policy{Stages: map[contract.Stage]core.StageLimits{contract.StageReview: {TimeLimit: 7 * time.Minute}}},
		StageCaps: map[contract.Stage][]string{contract.StageReview: {"x", "agent"}},
	}
	for _, tc := range []struct {
		stage contract.Stage
		queue string
		limit time.Duration
	}{
		{contract.StageReview, "project/p/cap:agent+x", 7 * time.Minute},
		{contract.StageImplement, "project/p/cap:agent", core.DefaultTimeLimit}, // no caps, no limit: the defaults
	} {
		o := stageOptions(s, tc.stage)
		if o.TaskQueue != tc.queue {
			t.Errorf("%s: queue %q, want %q", tc.stage, o.TaskQueue, tc.queue)
		}
		if o.ScheduleToStartTimeout != 0 || o.ScheduleToCloseTimeout != 0 {
			t.Errorf("%s: schedule-to-start %v, schedule-to-close %v, want neither", tc.stage, o.ScheduleToStartTimeout, o.ScheduleToCloseTimeout)
		}
		if o.StartToCloseTimeout != tc.limit {
			t.Errorf("%s: start-to-close %v, want %v", tc.stage, o.StartToCloseTimeout, tc.limit)
		}
		if o.RetryPolicy == nil || o.RetryPolicy.MaximumAttempts != 1 {
			t.Errorf("%s: retry policy %+v, want one attempt", tc.stage, o.RetryPolicy)
		}
	}
}
