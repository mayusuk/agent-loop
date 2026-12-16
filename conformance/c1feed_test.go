package conformance_test

import (
	"context"
	"strings"
	"testing"

	"github.com/mayusuk/agent-loop/conformance"
	"github.com/mayusuk/agent-loop/internal/adapters/fake"
	"github.com/mayusuk/agent-loop/internal/ports"
)

// lateTracker adds, to the first non-empty feed read, an in_progress event
// for another item, as GitHub's repository-wide events feed does when an
// earlier case's event arrives late (#383).
type lateTracker struct {
	ports.WorkTracker
	done bool
	on   bool
}

func (l *lateTracker) Changes(ctx context.Context, c ports.Cursor) ([]ports.ItemEvent, ports.Cursor, error) {
	evs, next, err := l.WorkTracker.Changes(ctx, c)
	if err == nil && len(evs) > 0 && !l.done && l.on {
		l.done = true
		evs = append(evs, ports.ItemEvent{Item: "other-item", Detail: ports.MarkerChanged{Marker: ports.MarkerInProgress, On: true}})
	}
	return evs, next, err
}

// C1: the events of a repeated Claim are counted for the claimed item only.
func TestC1_Issue383_OtherItemsEventsAreNotCounted(t *testing.T) {
	conformance.RunTracker(t, func(t *testing.T) conformance.Env {
		cfg := fake.DefaultConfig()
		cfg.PageSize = 5
		f := fake.New(cfg)
		return conformance.Env{
			Tracker: &lateTracker{WorkTracker: f.Tracker(), on: strings.Contains(t.Name(), "TestC1_Repeated")}, Host: f.Host(), Driver: f,
			Owner: fake.Owner, Human: fake.Human, Bot: fake.Bot,
			Coder: cfg.Coder, Reviewer: cfg.Reviewer, Loop: cfg.Loop,
			BaseBranch: cfg.BaseBranch, BranchPrefix: cfg.BranchPrefix,
			Gates: cfg.Gates, FeedPage: cfg.PageSize,
		}
	})
}
