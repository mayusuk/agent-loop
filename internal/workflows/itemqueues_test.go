package workflows

import (
	"slices"
	"testing"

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
		{"moved to docker", []string{"agent", "docker"}, docker, [][]string{{"agent"}}, []string{"cap:agent"}},
		{"no set recorded as agent", []string{"agent", "docker"}, docker, [][]string{{}}, []string{"cap:agent"}},
		{"moved to docker, no daemon here", []string{"agent"}, docker, [][]string{{"agent"}}, nil},
		{"not covered", []string{"agent", "docker"}, docker, [][]string{{"agent", "gpu"}}, nil},
		{"two items, one set", []string{"agent", "docker", "x"}, docker, [][]string{{"x", "agent"}, {"agent", "x"}, {"agent"}}, []string{"cap:agent", "cap:agent+x"}},
		{"a current set is the profile's", []string{"agent", "x"}, local, [][]string{{"agent"}, {"x", "agent"}}, nil},
		{"no docker stage", []string{"agent", "y"}, local, [][]string{{"agent", "y"}}, []string{"cap:agent+y"}},
		{"moved back from docker", []string{"agent"}, local, [][]string{{"agent", "docker"}}, nil},
	} {
		if got := ItemQueues(c.caps, c.stages, c.waiting); !slices.Equal(got, c.want) {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}
