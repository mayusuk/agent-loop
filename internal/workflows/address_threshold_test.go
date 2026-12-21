package workflows

import (
	"slices"
	"testing"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/internal/core"
	"go.temporal.io/sdk/workflow"
)

// addressThresholdRun runs one item whose round 1 leaves only a score-2
// finding, and returns its stages and whether a follow-up was filed.
func addressThresholdRun(t *testing.T, setup func(*scen)) ([]contract.Stage, int) {
	t.Helper()
	s := newScenario(t)
	setup(s)
	it := s.newItem("A")
	s.on(it, contract.StageImplement, s.impl())
	s.on(it, contract.StageReview, s.rev(review{add: []newF{{score: 2}}}))
	s.runProject()
	if !slices.Contains(s.itemStates(it), core.StateMerged) {
		t.Fatalf("states %v", s.itemStates(it))
	}
	return s.stagesOf(it), len(s.posted.items)
}

// TestFR6AC2_AddressThresholdFromTheProfile: with address_threshold equal
// to blocking_threshold, a score-2 finding merges at once with a follow-up
// (D50).
func TestFR6AC2_AddressThresholdFromTheProfile(t *testing.T) {
	stages, fus := addressThresholdRun(t, func(s *scen) { s.cfg.Item.Policy.AddressThreshold = 4 })
	if !slices.Equal(stages, []contract.Stage{contract.StageImplement, contract.StageReview}) || fus != 1 {
		t.Fatalf("stages %v, follow-ups %d", stages, fus)
	}
}

// TestFR6AC2_ItemStartedBeforeAddressThresholdKeepsTheOldRule: an item
// workflow that started before address_threshold (no version marker)
// addresses only blocking findings, so its history replays (work plan
// #564 D7).
func TestFR6AC2_ItemStartedBeforeAddressThresholdKeepsTheOldRule(t *testing.T) {
	stages, fus := addressThresholdRun(t, func(s *scen) {
		s.env.OnGetVersion(addressThresholdVersion, workflow.DefaultVersion, 1).Return(workflow.DefaultVersion)
	})
	if !slices.Equal(stages, []contract.Stage{contract.StageImplement, contract.StageReview}) || fus != 1 {
		t.Fatalf("stages %v, follow-ups %d", stages, fus)
	}
}
