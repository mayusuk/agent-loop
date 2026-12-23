package conformance_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/mayusuk/agent-loop/conformance"
	"github.com/mayusuk/agent-loop/internal/adapters/fake"
	"github.com/mayusuk/agent-loop/internal/ports"
)

// lagReads is how many reads of the feed each head move is late.
const lagReads = 3

// lagHost is a host whose feed shows each head move only after lagReads more
// reads, as GitHub's can (#572). Until then a read returns nothing and leaves
// the cursor where it was. left holds the reads each move is still late by.
type lagHost struct {
	ports.CodeHost
	left map[ports.Commit]int
}

func (h *lagHost) Changes(ctx context.Context, c ports.Cursor) ([]ports.ChangeEvent, ports.Cursor, error) {
	evs, next, err := h.CodeHost.Changes(ctx, c)
	for _, ev := range evs {
		hm, ok := ev.Detail.(ports.HeadMoved)
		if !ok {
			continue
		}
		if _, seen := h.left[hm.Commit]; !seen {
			h.left[hm.Commit] = lagReads
		}
		if h.left[hm.Commit] > 0 {
			h.left[hm.Commit]--
			return nil, c, nil
		}
	}
	return evs, next, err
}

// C15: on a host that settles, the case waits for each of its three head
// moves (a coder push, a base merge, an owner push) when the feed shows them
// late (#572).
func TestC15_Issue572_WaitsForALateHeadMove(t *testing.T) {
	var lag *lagHost
	t.Cleanup(func() {
		if lag == nil {
			t.Fatal("no case ran on the late feed: C15's name has changed")
		}
		if len(lag.left) != 3 {
			t.Errorf("%d head moves were late, want C15's three", len(lag.left))
		}
		for c, n := range lag.left {
			if n != 0 {
				t.Errorf("head move %s: %d of its %d late reads weren't used", c, n, lagReads)
			}
		}
	})
	conformance.Run(t, func(t *testing.T) conformance.Env {
		cfg := fake.DefaultConfig()
		cfg.PageSize = 5
		f := fake.New(cfg)
		env := conformance.Env{
			Tracker: f.Tracker(), Host: f.Host(), Driver: f, Jobs: f,
			Owner: fake.Owner, Human: fake.Human, Bot: fake.Bot,
			Coder: cfg.Coder, Reviewer: cfg.Reviewer, Loop: cfg.Loop,
			BaseBranch: cfg.BaseBranch, BranchPrefix: cfg.BranchPrefix,
			Gates: cfg.Gates, FeedPage: cfg.PageSize,
		}
		if strings.Contains(t.Name(), "TestC15_HeadMoved") {
			lag = &lagHost{CodeHost: f.Host(), left: map[ports.Commit]int{}}
			env.Host, env.Settle = lag, time.Millisecond
		}
		return env
	})
}
