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

// lagHost is a host whose feed shows the head move made by a base merge
// only after lag more reads, as GitHub's can (#572). Until then a read
// returns nothing and leaves the cursor where it was.
type lagHost struct {
	ports.CodeHost
	d   *mergeDriver
	lag int
}

func (h *lagHost) Changes(ctx context.Context, c ports.Cursor) ([]ports.ChangeEvent, ports.Cursor, error) {
	evs, next, err := h.CodeHost.Changes(ctx, c)
	for _, ev := range evs {
		if hm, ok := ev.Detail.(ports.HeadMoved); ok && hm.Commit == h.d.merge && h.lag > 0 {
			h.lag--
			return nil, c, nil
		}
	}
	return evs, next, err
}

// mergeDriver remembers the last base merge.
type mergeDriver struct {
	*fake.Fake
	merge ports.Commit
}

func (d *mergeDriver) MergeBaseInto(as ports.Actor, branch string) (ports.Commit, error) {
	c, err := d.Fake.MergeBaseInto(as, branch)
	d.merge = c
	return c, err
}

// C15: on a host that settles, the case waits for a head move the feed
// shows late (#572).
func TestC15_Issue572_WaitsForALateHeadMove(t *testing.T) {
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
			d := &mergeDriver{Fake: f}
			env.Driver, env.Host, env.Settle = d, &lagHost{CodeHost: f.Host(), d: d, lag: 3}, time.Millisecond
		}
		return env
	})
}
