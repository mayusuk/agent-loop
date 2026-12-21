package projection

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/internal/core"
)

// TestFR14AC2_QueuedRunCarriesItsOwnCapabilities: a stage run records the
// capabilities in its item's own settings, and the board row and the
// mint's queue read them back, so the board judges the wait against them
// and not the project's current set (TECHNICAL-SPEC §6.4, work plan #525
// D9). An empty set is recorded as such; a run recorded without one (by a
// build before 0.5.0) says so.
func TestFR14AC2_QueuedRunCarriesItsOwnCapabilities(t *testing.T) {
	ctx := context.Background()
	db, err := Open(ctx, filepath.Join(t.TempDir(), "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	base := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	for _, it := range []string{"42", "7", "9"} {
		err := db.RecordDecision(ctx, Decision{
			WorkflowID: "item/p/" + it, Claim: 1,
			Record: core.DecisionRecord{Seq: 1, At: base, Event: "started", To: core.StateInReview},
			Item:   ItemRow{Project: "p", Item: it, State: core.StateInReview, RoundsAllowed: 3},
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, r := range []StageRun{
		{RunID: "r42", Item: "42", Caps: []string{"x", "agent"}},
		{RunID: "r7", Item: "7", Caps: []string{}},
		{RunID: "r9", Item: "9"},
		{RunID: "m1", Item: "mint-1", Stage: contract.StageMint, Caps: []string{"gpu"}},
		{RunID: "m2", Item: "mint-2", Stage: contract.StageMint},
	} {
		r.Project, r.Attempt, r.Started = "p", 1, base
		if r.Stage == "" {
			r.Stage = contract.StageReview
		}
		if err := db.StartRun(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := db.Board(ctx, "p", base)
	if err != nil {
		t.Fatal(err)
	}
	type caps struct {
		caps     []string
		recorded bool
	}
	got := map[string]caps{}
	for _, r := range rows {
		got[r.Item] = caps{r.QueuedCaps, r.QueuedCapsRecorded}
	}
	want := map[string]caps{"42": {[]string{"x", "agent"}, true}, "7": {[]string{}, true}, "9": {nil, false}}
	for it, w := range want {
		g := got[it]
		if !slices.Equal(g.caps, w.caps) || g.recorded != w.recorded {
			t.Errorf("item %s: caps %q recorded %v, want %q %v", it, g.caps, g.recorded, w.caps, w.recorded)
		}
	}
	for _, tc := range []struct {
		run  string
		want RunQueue
	}{
		{"m1", RunQueue{Queued: true, Caps: []string{"gpu"}, CapsRecorded: true}},
		{"m2", RunQueue{Queued: true}},
		{"none", RunQueue{}},
	} {
		q, err := db.RunQueued(ctx, "p", tc.run)
		if err != nil {
			t.Fatal(err)
		}
		if q.Queued != tc.want.Queued || !slices.Equal(q.Caps, tc.want.Caps) || q.CapsRecorded != tc.want.CapsRecorded {
			t.Errorf("run %s: %+v, want %+v", tc.run, q, tc.want)
		}
	}
}

// TestFR14AC2_OpenAddsRunCapabilitiesToAnOlderTable: a projection written
// before 0.5.0 has a stage_runs table without the caps column. Opening it
// adds the column, keeps the runs (as recorded without capabilities) and
// the schema version, and a second open adds nothing (work plan #525 D9).
func TestFR14AC2_OpenAddsRunCapabilitiesToAnOlderTable(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "projection.db")
	old, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{
		`CREATE TABLE schema_version (version BIGINT NOT NULL)`,
		`INSERT INTO schema_version (version) VALUES (1)`,
		`CREATE TABLE stage_runs (run_id TEXT NOT NULL PRIMARY KEY, project TEXT NOT NULL, item TEXT NOT NULL,
			stage TEXT NOT NULL, kind TEXT NOT NULL, attempt BIGINT NOT NULL, host TEXT NOT NULL,
			started_at BIGINT NOT NULL, ended_at BIGINT NOT NULL, result TEXT NOT NULL, log_path TEXT NOT NULL)`,
		fmt.Sprintf(`INSERT INTO stage_runs VALUES ('m1', 'p', 'mint-1', 'mint', '', 1, '', %d, 0, '', '')`, t0.UnixNano()),
	} {
		if _, err := old.Exec(s); err != nil {
			t.Fatal(err)
		}
	}
	old.Close()
	for range 2 {
		p, err := Open(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		q, err := p.RunQueued(ctx, "p", "m1")
		if err != nil || !q.Queued || q.CapsRecorded {
			t.Fatalf("run m1: %+v (%v), want queued with no recorded capabilities", q, err)
		}
		var v int
		if err := p.db.QueryRow(`SELECT version FROM schema_version`).Scan(&v); err != nil || v != SchemaVersion {
			t.Fatalf("schema version %d (%v), want %d", v, err, SchemaVersion)
		}
		p.Close()
	}
}
