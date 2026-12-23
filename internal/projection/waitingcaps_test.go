package projection

import (
	"context"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/mayusuk/agent-loop/contract"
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
