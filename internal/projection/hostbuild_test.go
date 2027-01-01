package projection

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mayusuk/agent-loop/internal/core"
)

// claim04 is the heartbeat claim of a 0.4.0 worker, as 0.4.0 wrote it: it
// records no build (origin v0.4.0 internal/projection/runs.go ClaimHost).
func claim04(t *testing.T, p *DB, name string, caps string, at time.Time) {
	t.Helper()
	_, err := p.db.Exec(`INSERT INTO hosts (name, capabilities, last_seen, last_check)
		VALUES (?, ?, ?, '') ON CONFLICT (name) DO UPDATE SET capabilities = excluded.capabilities,
		last_seen = excluded.last_seen
		WHERE hosts.capabilities = excluded.capabilities OR hosts.last_seen = 0 OR hosts.last_seen < ?`,
		name, caps, at.UnixNano(), at.Add(-HostHealthWindow).UnixNano())
	if err != nil {
		t.Fatal(err)
	}
}

func hostNamed(t *testing.T, p *DB, name string) Host {
	t.Helper()
	hosts, err := p.Hosts(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range hosts {
		if h.Name == name {
			return h
		}
	}
	t.Fatalf("no host %s in %+v", name, hosts)
	return Host{}
}

// runsBuild reports whether a worker of build b heartbeated under h's name
// within HostHealthWindow of now.
func runsBuild(h Host, b string, now time.Time) bool {
	seen, ok := h.Builds[b]
	return ok && now.Sub(seen) <= HostHealthWindow
}

// unknownBuild reports whether a worker that records no build did.
func unknownBuild(h Host, now time.Time) bool {
	return !h.UnknownBuildSeen.IsZero() && now.Sub(h.UnknownBuildSeen) <= HostHealthWindow
}

func claimBuild(t *testing.T, p *DB, name, build string, at time.Time) {
	t.Helper()
	if ok, _, err := p.ClaimHost(context.Background(), Host{Name: name, Capabilities: []string{"agent"}, BuildID: build, LastSeen: at}, at); !ok || err != nil {
		t.Fatalf("claim %s %s: ok=%v err=%v", name, build, ok, err)
	}
}

// TestFR11AC4_HostsRecordEachBuildUnderAName: a heartbeat claim records
// the worker's build under its host name, with its own time. Two workers
// of different builds that share a name are both seen, and a build whose
// worker stopped heartbeating for over a minute isn't running any more
// (TECHNICAL-SPEC §6.4 "Build wait", work plan #529 D9).
func TestFR11AC4_HostsRecordEachBuildUnderAName(t *testing.T) {
	p := openTest(t)
	for i := range 4 {
		at := t0.Add(time.Duration(i) * 15 * time.Second)
		claimBuild(t, p, "mac", "0.5.0", at)
		claimBuild(t, p, "mac", "0.5.1", at.Add(7*time.Second))
	}
	now := t0.Add(60 * time.Second)
	h := hostNamed(t, p, "mac")
	if !runsBuild(h, "0.5.0", now) || !runsBuild(h, "0.5.1", now) || runsBuild(h, "0.4.0", now) || unknownBuild(h, now) {
		t.Fatalf("host %+v at %v: want 0.5.0 and 0.5.1 running, no unknown build", h, now)
	}
	for i := range 6 { // the 0.5.0 worker stops; 0.5.1 goes on
		claimBuild(t, p, "mac", "0.5.1", now.Add(time.Duration(i)*15*time.Second))
	}
	later := now.Add(80 * time.Second)
	h = hostNamed(t, p, "mac")
	if runsBuild(h, "0.5.0", later) || !runsBuild(h, "0.5.1", later) {
		t.Fatalf("host %+v at %v: want only 0.5.1 running", h, later)
	}
	// The builds live in the hosts table's build ID column, as TECHNICAL-SPEC
	// §6.4 and §10 say (work plan #529 D9, review R3).
	var stored string
	if err := p.db.QueryRow(`SELECT build_id FROM hosts WHERE name = 'mac'`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stored, `"0.5.0":`) || !strings.Contains(stored, `"0.5.1":`) {
		t.Fatalf("hosts.build_id %q, want both builds", stored)
	}
	if err := p.UpsertHost(context.Background(), Host{Name: "box", BuildID: "0.4.0", LastSeen: now}); err != nil {
		t.Fatal(err)
	}
	if h := hostNamed(t, p, "box"); !runsBuild(h, "0.4.0", now) || unknownBuild(h, now) {
		t.Fatalf("upserted host %+v: want 0.4.0 running", h)
	}
}

// TestFR11AC4_AnOldWorkerUnderTheSameNameIsAnUnknownBuild: review R1. A
// 0.5.0 worker and a 0.4.0 worker run under one name. The 0.4.0 worker's
// heartbeat records no build, so the host counts as running an unknown
// build while that worker heartbeats, even after a later 0.5.0 heartbeat,
// and stops counting a minute after the 0.4.0 worker's last heartbeat
// (work plan #529 D2, D9).
func TestFR11AC4_AnOldWorkerUnderTheSameNameIsAnUnknownBuild(t *testing.T) {
	p := openTest(t)
	claimBuild(t, p, "mac", "0.5.0", t0)
	claim04(t, p, "mac", `["agent"]`, t0.Add(5*time.Second))
	if h := hostNamed(t, p, "mac"); !unknownBuild(h, t0.Add(10*time.Second)) || !runsBuild(h, "0.5.0", t0.Add(10*time.Second)) {
		t.Fatalf("after the 0.4.0 heartbeat: %+v, want an unknown build beside 0.5.0", h)
	}
	claimBuild(t, p, "mac", "0.5.0", t0.Add(15*time.Second))
	if h := hostNamed(t, p, "mac"); !unknownBuild(h, t0.Add(20*time.Second)) {
		t.Fatalf("a 0.5.0 heartbeat after the 0.4.0 one: %+v, want the unknown build kept", h)
	}
	for i := 2; i <= 6; i++ { // the 0.4.0 worker stopped at t0+5s
		claimBuild(t, p, "mac", "0.5.0", t0.Add(time.Duration(i)*15*time.Second))
	}
	if h := hostNamed(t, p, "mac"); unknownBuild(h, t0.Add(90*time.Second)) {
		t.Fatalf("a minute after the 0.4.0 worker stopped: %+v, want no unknown build", h)
	}
}

// TestFR11AC4_OpenAddsBuildTrackingToAnOlderHostsTable: a projection
// written before 0.5.0 has a hosts table without the build columns.
// Opening it adds them, keeps the rows and the schema version, and a host
// only a 0.4.0 worker heartbeats is of unknown build (work plan #529 D3).
func TestFR11AC4_OpenAddsBuildTrackingToAnOlderHostsTable(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "projection.db")
	old, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	seen := t0.UnixNano()
	for _, s := range []string{
		`CREATE TABLE schema_version (version BIGINT NOT NULL)`,
		`INSERT INTO schema_version (version) VALUES (1)`,
		`CREATE TABLE hosts (name TEXT NOT NULL PRIMARY KEY, capabilities TEXT NOT NULL, last_seen BIGINT NOT NULL, last_check TEXT NOT NULL)`,
		fmt.Sprintf(`INSERT INTO hosts VALUES ('mac', '["agent"]', %d, 'ok')`, seen),
	} {
		if _, err := old.Exec(s); err != nil {
			t.Fatal(err)
		}
	}
	old.Close()
	for range 2 { // a second open finds the columns and adds nothing
		p, err := Open(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		h := hostNamed(t, p, "mac")
		if h.LastCheck != "ok" || len(h.Builds) != 0 || !unknownBuild(h, t0) {
			t.Fatalf("host %+v, want mac kept, no builds, an unknown build", h)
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

// TestFR11AC4_ABadBuildValueIsLoggedAndRepairedByTheNextHeartbeat: a
// hosts.build_id that isn't a JSON object of builds, after corruption or a
// hand edit, counts as empty. The host list still reads, the value is logged
// once, and the next heartbeat rewrites it (#555).
func TestFR11AC4_ABadBuildValueIsLoggedAndRepairedByTheNextHeartbeat(t *testing.T) {
	heartbeats := map[string]func(*testing.T, *DB, time.Time){
		"claim": func(t *testing.T, p *DB, at time.Time) { claimBuild(t, p, "mac", "0.5.1", at) },
		"upsert": func(t *testing.T, p *DB, at time.Time) {
			if err := p.UpsertHost(context.Background(), Host{Name: "mac", Capabilities: []string{"agent"}, BuildID: "0.5.1", LastSeen: at}); err != nil {
				t.Fatal(err)
			}
		},
	}
	for _, bad := range []string{`{"0.5.0":`, `0.5.0`, `[]`, `null`, `{"0.5.0":1,"0.5.2":"x"}`} {
		for name, beat := range heartbeats {
			t.Run(name+" "+bad, func(t *testing.T) {
				var logged bytes.Buffer
				old := slog.Default()
				slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
				t.Cleanup(func() { slog.SetDefault(old) })
				p := openTest(t)
				claimBuild(t, p, "mac", "0.5.0", t0)
				claimBuild(t, p, "box", "0.5.0", t0)
				if _, err := p.db.Exec(`UPDATE hosts SET build_id = ? WHERE name = 'mac'`, bad); err != nil {
					t.Fatal(err)
				}
				now := t0.Add(10 * time.Second)
				// Which builds run there is not known until they heartbeat.
				if h := hostNamed(t, p, "mac"); len(h.Builds) != 0 || !unknownBuild(h, now) {
					t.Errorf("host with a bad value: %+v, want no builds and an unknown one", h)
				}
				if h := hostNamed(t, p, "box"); !runsBuild(h, "0.5.0", now) {
					t.Errorf("the other host: %+v, want 0.5.0 running", h)
				}
				if got := logged.String(); strings.Count(got, "level=WARN") != 1 || !strings.Contains(got, "host=mac") {
					t.Errorf("logged %q, want one warning that names the host", got)
				}
				beat(t, p, now)
				if h := hostNamed(t, p, "mac"); !runsBuild(h, "0.5.1", now) || len(h.Builds) != 1 {
					t.Errorf("after a heartbeat: %+v, want 0.5.1 running", h)
				}
				var stored string
				if err := p.db.QueryRow(`SELECT build_id FROM hosts WHERE name = 'mac'`).Scan(&stored); err != nil {
					t.Fatal(err)
				}
				if want := fmt.Sprintf(`{"0.5.1":%d}`, now.UnixNano()); stored != want {
					t.Errorf("stored %q, want %q", stored, want)
				}
			})
		}
	}
}
