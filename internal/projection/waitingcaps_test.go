package projection

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/internal/ports"
)

// TestTECH64_WaitingCapsAreTheSetsOfRunsNoWorkerTook (#639): the project's
// runs that haven't ended and have no host, one of each set. A run recorded
// without a set waits on a queue of the profile and isn't listed.
func TestTECH64_WaitingCapsAreTheSetsOfRunsNoWorkerTook(t *testing.T) {
	ctx := context.Background()
	db, err := Open(ctx, filepath.Join(t.TempDir(), "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	now := time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC)
	for _, r := range []StageRun{
		{RunID: "a", Caps: []string{"agent"}},
		{RunID: "b", Caps: []string{"agent"}},
		{RunID: "c", Caps: []string{}},
		{RunID: "d"},
		{RunID: "e", Caps: []string{"taken"}},
		{RunID: "f", Caps: []string{"ended"}},
		{RunID: "g", Caps: []string{"other"}, Project: "q"},
	} {
		if r.Project == "" {
			r.Project = "p"
		}
		r.Item, r.Stage, r.Attempt, r.Started = r.RunID, contract.StageReview, 1, now
		if err := db.StartRun(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.SetRunHost(ctx, "e", "mac"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.db.ExecContext(ctx, `UPDATE stage_runs SET ended_at = 1 WHERE run_id = 'f'`); err != nil {
		t.Fatal(err)
	}
	got, err := db.WaitingCaps(ctx, "p")
	if want := [][]string{{"agent"}, {}}; err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("waiting sets %q, %v; want %q", got, err, want)
	}
}

// TestFR14AC5_ARunHandedBackWaitsWithItsNewSet (#650): the run keeps its row
// and its start, still has no host, and is listed with the set it was queued
// again with.
func TestFR14AC5_ARunHandedBackWaitsWithItsNewSet(t *testing.T) {
	ctx := context.Background()
	db, err := Open(ctx, filepath.Join(t.TempDir(), "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	now := time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC)
	for _, id := range []string{"a", "b"} {
		if err := db.StartRun(ctx, StageRun{RunID: id, Project: "p", Item: id, Stage: contract.StageReview, Attempt: 1, Started: now, Caps: []string{"agent"}}); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 { // the activity can run twice
		if err := db.SetRunCaps(ctx, "a", []string{"agent", "docker"}); err != nil {
			t.Fatal(err)
		}
	}
	got, err := db.WaitingCaps(ctx, "p")
	if want := [][]string{{"agent", "docker"}, {"agent"}}; err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("waiting sets %q, %v; want %q", got, err, want)
	}
	if q, err := db.RunQueued(ctx, "p", "a"); err != nil || !q.Queued || !reflect.DeepEqual(q.Caps, []string{"agent", "docker"}) {
		t.Errorf("the run is %+v, %v; want it queued with agent and docker", q, err)
	}
	if n, err := db.DailyCount(ctx, "p", now, time.UTC); err != nil || n != 2 {
		t.Errorf("daily count %d, %v; want the two runs", n, err)
	}
	if err := db.SetRunCaps(ctx, "nope", nil); !errors.Is(err, ports.ErrNotFound) {
		t.Errorf("a run that never started: %v, want ErrNotFound", err)
	}
}
