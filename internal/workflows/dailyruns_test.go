package workflows

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/internal/projection"
)

// Issue #392 (D9): the live test clock moves the day the DailyRuns activity
// rebuilds the count for, so a restart near the shifted 00:00 counts the
// shifted day's runs, not the zone's.
func TestIssue392_DailyRunsCountsTheShiftedDay(t *testing.T) {
	ctx := context.Background()
	db, err := projection.Open(ctx, filepath.Join(t.TempDir(), "agent-loop.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	// 22:30Z is 00:30 on 17 Dec with the 2h offset; 21:30Z is 23:30 on 16 Dec.
	for id, at := range map[string]time.Time{
		"today":     time.Date(2026, 12, 16, 22, 30, 0, 0, time.UTC),
		"yesterday": time.Date(2026, 12, 16, 21, 30, 0, 0, time.UTC),
	} {
		if err := db.StartRun(ctx, projection.StageRun{RunID: id, Project: "p", Item: "1", Stage: contract.StageImplement, Started: at}); err != nil {
			t.Fatal(err)
		}
	}
	a := &Activities{Config: Config{Project: "p"}, Projection: db}
	now := time.Date(2026, 12, 16, 23, 0, 0, 0, time.UTC) // 01:00 on 17 Dec, shifted
	if n, err := a.DailyRuns(ctx, DailyRequest{Day: now, Timezone: "Etc/UTC", ClockOffset: 2 * time.Hour}); err != nil || n != 1 {
		t.Fatalf("shifted count %d, %v; want 1", n, err)
	}
	// Without the offset both runs are on 16 Dec.
	if n, err := a.DailyRuns(ctx, DailyRequest{Day: now, Timezone: "Etc/UTC"}); err != nil || n != 2 {
		t.Fatalf("count %d, %v; want 2", n, err)
	}
}
