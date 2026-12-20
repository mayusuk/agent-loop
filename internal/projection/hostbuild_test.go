package projection

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/mayusuk/agent-loop/internal/core"
)

// TestFR11AC4_HostsRecordTheWorkersBuild: a worker's heartbeat claim
// records its build ID, a later claim replaces it, and UpsertHost and Hosts
// carry it (TECHNICAL-SPEC §6.4 "Build wait", §10 hosts).
func TestFR11AC4_HostsRecordTheWorkersBuild(t *testing.T) {
	p := openTest(t)
	ctx := context.Background()
	if ok, _, err := p.ClaimHost(ctx, Host{Name: "mac", Capabilities: []string{"agent"}, BuildID: "0.4.0", LastSeen: t0}, t0); !ok || err != nil {
		t.Fatalf("claim: ok=%v err=%v", ok, err)
	}
	if ok, _, err := p.ClaimHost(ctx, Host{Name: "mac", Capabilities: []string{"agent"}, BuildID: "0.5.0", LastSeen: t0}, t0); !ok || err != nil {
		t.Fatalf("renew: ok=%v err=%v", ok, err)
	}
	if err := p.UpsertHost(ctx, Host{Name: "box", BuildID: "0.4.0"}); err != nil {
		t.Fatal(err)
	}
	hosts, err := p.Hosts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, h := range hosts {
		got[h.Name] = h.BuildID
	}
	if got["mac"] != "0.5.0" || got["box"] != "0.4.0" {
		t.Fatalf("builds %v, want mac 0.5.0 and box 0.4.0", got)
	}
}

// TestFR11AC4_OpenAddsBuildIDToAnOlderHostsTable: a projection written
// before 0.5.0 has a hosts table without build_id. Opening it adds the
// column, keeps the rows with an empty build, and keeps the schema version
// (work plan #529 D3).
func TestFR11AC4_OpenAddsBuildIDToAnOlderHostsTable(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "projection.db")
	old, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{
		`CREATE TABLE schema_version (version BIGINT NOT NULL)`,
		`INSERT INTO schema_version (version) VALUES (1)`,
		`CREATE TABLE hosts (name TEXT NOT NULL PRIMARY KEY, capabilities TEXT NOT NULL, last_seen BIGINT NOT NULL, last_check TEXT NOT NULL)`,
		`INSERT INTO hosts VALUES ('mac', '["agent"]', 5, 'ok')`,
	} {
		if _, err := old.Exec(s); err != nil {
			t.Fatal(err)
		}
	}
	old.Close()
	for range 2 { // a second open finds the column and adds nothing
		p, err := Open(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		hosts, err := p.Hosts(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(hosts) != 1 || hosts[0].Name != "mac" || hosts[0].BuildID != "" || hosts[0].LastCheck != "ok" {
			t.Fatalf("hosts %+v, want mac kept with no build", hosts)
		}
		var v int
		if err := p.db.QueryRow(`SELECT version FROM schema_version`).Scan(&v); err != nil || v != SchemaVersion {
			t.Fatalf("schema version %d (%v), want %d", v, err, SchemaVersion)
		}
		p.Close()
	}
}

// TestFR11AC4_BoardRowCarriesTheItemsWorkflow: a board row names the
// workflow that runs the item's claim, so the board can match it to the
// workflow's pinned build (TECHNICAL-SPEC §6.4 "Build wait").
func TestFR11AC4_BoardRowCarriesTheItemsWorkflow(t *testing.T) {
	p := openTest(t)
	ctx := context.Background()
	if err := p.RecordDecision(ctx, decision(1, t0, core.StateInReview)); err != nil {
		t.Fatal(err)
	}
	rows, err := p.Board(ctx, "p", t0)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].WorkflowID == "" {
		t.Fatalf("rows %+v, want one with a workflow ID", rows)
	}
	items, _ := p.FindOnBoard(ctx, "p", rows[0].Item)
	if len(items) != 1 || items[0].WorkflowID != rows[0].WorkflowID {
		t.Fatalf("workflow %q, want %+v", rows[0].WorkflowID, items)
	}
}
