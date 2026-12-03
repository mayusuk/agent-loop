package projection

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/mayusuk/agent-loop/contract"
)

// TestFR14AC2_StageQueuedLooksAtTheNewestRun: a stage is queued when its
// newest run in the project is unended with no host. Ended runs, runs
// with a host, other stages, other projects and an older unended run left
// by a terminated mint do not count (issue #254 D2).
func TestFR14AC2_StageQueuedLooksAtTheNewestRun(t *testing.T) {
	ctx := context.Background()
	db, err := Open(ctx, filepath.Join(t.TempDir(), "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	base := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	start := func(id, project, item string, st contract.Stage, at time.Duration) {
		t.Helper()
		if err := db.StartRun(ctx, StageRun{RunID: id, Project: project, Item: item, Stage: st, Attempt: 1, Started: base.Add(at)}); err != nil {
			t.Fatal(err)
		}
	}
	queued := func(project string, want bool, why string) {
		t.Helper()
		got, err := db.StageQueued(ctx, project, contract.StageMint)
		if err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("%s: queued %v, want %v", why, got, want)
		}
	}
	queued("p", false, "no runs")
	start("o1", "p", "7", contract.StageImplement, 0)
	start("q1", "q", "mint-9", contract.StageMint, 0)
	queued("p", false, "other stage and other project only")
	start("m1", "p", "mint-1", contract.StageMint, time.Minute)
	queued("p", true, "unended host-less mint run")
	start("m2", "p", "mint-2", contract.StageMint, 2*time.Minute)
	if err := db.SetRunHost(ctx, "m2", "h2"); err != nil {
		t.Fatal(err)
	}
	queued("p", false, "newest run has a host; the older unended one is stale")
	if err := db.FinishRun(ctx, "m2", base.Add(3*time.Minute), "success", ""); err != nil {
		t.Fatal(err)
	}
	queued("p", false, "newest run ended")
	start("m3", "p", "mint-3", contract.StageMint, 4*time.Minute)
	queued("p", true, "a new unended host-less run")
	if err := db.FinishRun(ctx, "m3", base.Add(5*time.Minute), "success", ""); err != nil {
		t.Fatal(err)
	}
	queued("p", false, "finished run")
}
