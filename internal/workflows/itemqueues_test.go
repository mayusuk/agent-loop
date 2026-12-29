package workflows

import (
	"context"
	"slices"
	"testing"

	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/converter"

	"github.com/mayusuk/agent-loop/contract"
)

// TestTECH64_WorkersPollTheQueuesItemsInProgressUse (#639): a worker also
// polls the queue of a waiting run that no stage of the profile names any
// more, when its own capabilities cover the set. It runs the stage as the
// profile says now, so a profile with a docker stage needs docker as well.
func TestTECH64_WorkersPollTheQueuesItemsInProgressUse(t *testing.T) {
	docker := map[contract.Stage][]string{contract.StageImplement: {"agent", "docker"}, contract.StageReview: {"agent", "docker"}}
	local := map[contract.Stage][]string{contract.StageImplement: {"agent"}, contract.StageReview: {"agent", "x"}}
	for _, c := range []struct {
		name    string
		caps    []string
		stages  map[contract.Stage][]string
		waiting [][]string
		want    []string
	}{
		{"moved to docker", []string{"agent", "docker"}, docker, [][]string{{"agent"}}, []string{"project/p/cap:agent"}},
		{"no set recorded as agent", []string{"agent", "docker"}, docker, [][]string{{}}, []string{"project/p/cap:agent"}},
		{"moved to docker, no daemon here", []string{"agent"}, docker, [][]string{{"agent"}}, nil},
		{"not covered", []string{"agent", "docker"}, docker, [][]string{{"agent", "gpu"}}, nil},
		{"two items, one set", []string{"agent", "docker", "x"}, docker, [][]string{{"x", "agent"}, {"agent", "x"}, {"agent"}}, []string{"project/p/cap:agent", "project/p/cap:agent+x"}},
		{"a current set is the profile's", []string{"agent", "x"}, local, [][]string{{"agent"}, {"x", "agent"}}, nil},
		{"no docker stage", []string{"agent", "y"}, local, [][]string{{"agent", "y"}}, []string{"project/p/cap:agent+y"}},
		{"moved back from docker", []string{"agent"}, local, [][]string{{"agent", "docker"}}, nil},
	} {
		if got := ItemQueues("p", c.caps, c.stages, c.waiting); !slices.Equal(got, c.want) {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

// TestTECH64_ARunFromAnOldQueueUsesTheProfilesRunner (#639): the item started
// when its review stage needed only agent, so the review waits on the project's cap:agent. The
// worker that takes it has a profile whose review stage uses docker by now, and
// the run gets that runner and image, not the runner of the item's start.
func TestTECH64_ARunFromAnOldQueueUsesTheProfilesRunner(t *testing.T) {
	const image = "ghcr.io/o/r-agent:1"
	w := newWF(t)
	w.cfg.Item.StageCaps = map[contract.Stage][]string{contract.StageReview: {"agent"}}
	sc := w.a.Stages[contract.StageReview]
	sc.Runner, sc.Image = "docker", image
	w.a.Stages[contract.StageReview] = sc
	item := w.item()
	w.handle(contract.StageImplement, passing("agent/"+string(item)))
	w.handle(contract.StageReview, approving())
	var queues []string
	w.env.SetOnActivityStartedListener(func(info *activity.Info, _ context.Context, args converter.EncodedValues) {
		var req StageRequest
		if info.ActivityType.Name == "RunStage" && args.Get(&req) == nil && req.Run.Stage == contract.StageReview {
			w.mu.Lock()
			defer w.mu.Unlock()
			queues = append(queues, info.TaskQueue)
		}
	})
	w.runProject()
	if !slices.Equal(queues, []string{"project/p/cap:agent"}) {
		t.Errorf("the review ran from %v, want project/p/cap:agent", queues)
	}
	if len(w.harness.runs) != 2 {
		t.Fatalf("%d runs, want an implement and a review", len(w.harness.runs))
	}
	if r := w.harness.runs[1]; r.Runner != "docker" || r.Image != image {
		t.Errorf("the review ran with runner %q and image %q, want the profile's docker and %s", r.Runner, r.Image, image)
	}
}
