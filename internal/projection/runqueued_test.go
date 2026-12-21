package projection

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/mayusuk/agent-loop/contract"
)

// TestFR14AC2_RunQueuedLooksAtTheNamedRun: a run is queued when it is
// unended with no host in the project. Unknown runs, other projects' runs,
// runs with a host and ended runs are not (issue #262 D1).
func TestFR14AC2_RunQueuedLooksAtTheNamedRun(t *testing.T) {
	ctx := context.Background()
	db, err := Open(ctx, filepath.Join(t.TempDir(), "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	base := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	start := func(id, project, item string) {
		t.Helper()
		if err := db.StartRun(ctx, StageRun{RunID: id, Project: project, Item: item, Stage: contract.StageMint, Attempt: 1, Started: base}); err != nil {
			t.Fatal(err)
		}
	}
	queued := func(project, id string, want bool, why string) {
		t.Helper()
		q, err := db.RunQueued(ctx, project, id)
		if err != nil {
			t.Fatal(err)
		}
		if q.Queued != want {
			t.Errorf("%s: queued %v, want %v", why, q.Queued, want)
		}
	}
	queued("p", "m1", false, "no such run")
	start("m1", "p", "mint-1")
	queued("p", "m1", true, "unended host-less run")
	queued("q", "m1", false, "another project")
	start("m2", "p", "mint-2")
	if err := db.SetRunHost(ctx, "m2", "h"); err != nil {
		t.Fatal(err)
	}
	queued("p", "m2", false, "a worker took it")
	queued("p", "m1", true, "another run's host does not matter")
	if err := db.FinishRun(ctx, "m1", base.Add(time.Minute), "success", ""); err != nil {
		t.Fatal(err)
	}
	queued("p", "m1", false, "ended")
}
