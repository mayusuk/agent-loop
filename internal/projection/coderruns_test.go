package projection

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/mayusuk/agent-loop/internal/ports"
)

// I11: each coder run's start, end and head are recorded, and a retried
// start changes nothing.
func TestI11_CoderRunsRecorded(t *testing.T) {
	ctx := context.Background()
	db := openTest(t)
	runs := CoderRuns{DB: db, Project: "p"}
	t0 := time.Date(2026, 11, 17, 9, 0, 0, 0, time.UTC)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(runs.Started(ctx, "1", "r1", t0))
	must(runs.Started(ctx, "1", "r1", t0.Add(time.Hour))) // a retry changes nothing
	must(runs.Ended(ctx, "1", "r1", t0.Add(10*time.Minute), "abc"))
	must(runs.Started(ctx, "2", "r2", t0.Add(20*time.Minute))) // still running
	must(CoderRuns{DB: db, Project: "other"}.Started(ctx, "1", "r3", t0))

	var item, head string
	var start, end int64
	must(db.db.QueryRowContext(ctx, `SELECT item, started_at, ended_at, head FROM coder_runs WHERE run_id = 'r1' AND project = 'p'`).Scan(&item, &start, &end, &head))
	if item != "1" || head != "abc" || !fromNanos(start).Equal(t0) || !fromNanos(end).Equal(t0.Add(10*time.Minute)) {
		t.Errorf("r1 = %s %s %v %v", item, head, fromNanos(start), fromNanos(end))
	}
	must(db.db.QueryRowContext(ctx, `SELECT ended_at FROM coder_runs WHERE run_id = 'r2'`).Scan(&end))
	if end != 0 {
		t.Errorf("r2 has an end: %d", end)
	}
	var n int
	must(db.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM coder_runs WHERE project = 'p'`).Scan(&n))
	if n != 2 {
		t.Errorf("project p has %d runs, want 2", n)
	}
}

func TestI11_CoderRunEndWithoutStartIsNotFound(t *testing.T) {
	db := openTest(t)
	err := CoderRuns{DB: db, Project: "p"}.Ended(context.Background(), "1", "nope", time.Now(), "")
	if !errors.Is(err, ports.ErrNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
	if err := (CoderRuns{DB: db}).Started(context.Background(), "1", "r", time.Now()); err == nil {
		t.Fatal("a run with no project was recorded")
	}
}
