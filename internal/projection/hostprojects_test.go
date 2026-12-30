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
)

func claimProjects(t *testing.T, p *DB, name string, at time.Time, projects map[string]HostProject) {
	t.Helper()
	if ok, _, err := p.ClaimHost(context.Background(), Host{Name: name, Capabilities: []string{"agent"}, BuildID: "0.7.0", LastSeen: at, Projects: projects}, at); !ok || err != nil {
		t.Fatalf("claim %s: ok=%v err=%v", name, ok, err)
	}
}

// TestFR11AC4_HostsRecordTheirProjects (TECHNICAL-SPEC §6.4, §10): a heartbeat
// records which projects the worker serves and why it couldn't load the
// others. Two workers under one name are both kept, and what no worker has
// recorded for over a minute no longer counts.
func TestFR11AC4_HostsRecordTheirProjects(t *testing.T) {
	p := openTest(t)
	claimProjects(t, p, "mac", t0, map[string]HostProject{"a": {Served: t0}, "b": {Failed: t0, Reason: "no key"}})
	h, now := hostNamed(t, p, "mac"), t0.Add(HostHealthWindow)
	reason, failed := h.NotLoaded("b", now)
	if !h.Serves("a", now) || h.Serves("b", now) || h.Serves("c", now) || !failed || reason != "no key" {
		t.Fatalf("host %+v: want a served and b not loaded", h)
	}
	if _, failed := h.NotLoaded("a", now); failed {
		t.Errorf("host %+v: a isn't loaded, want no reason for it", h)
	}

	// Another worker under the name serves b; the first one's failure stays
	// for a minute.
	at := t0.Add(7 * time.Second)
	claimProjects(t, p, "mac", at, map[string]HostProject{"b": {Served: at}})
	h = hostNamed(t, p, "mac")
	if _, failed := h.NotLoaded("b", at); !h.Serves("a", at) || !h.Serves("b", at) || !failed {
		t.Errorf("host %+v: want a and b served, and b's failure kept", h)
	}
	later := now.Add(time.Second)
	if _, failed := h.NotLoaded("b", later); h.Serves("a", later) || !h.Serves("b", later) || failed {
		t.Errorf("host %+v at %v: want only b served and nothing failed", h, later)
	}

	if err := p.UpsertHost(context.Background(), Host{Name: "box", LastSeen: t0, Projects: map[string]HostProject{"a": {Served: t0}}}); err != nil {
		t.Fatal(err)
	}
	if h := hostNamed(t, p, "box"); !h.Serves("a", t0) || h.Serves("b", t0) {
		t.Errorf("upserted host %+v: want a served", h)
	}
}

// TestFR11AC4_ARefusedClaimRecordsNoProjects: a worker that can't have the
// name leaves the holder's projects as they are.
func TestFR11AC4_ARefusedClaimRecordsNoProjects(t *testing.T) {
	p := openTest(t)
	claimProjects(t, p, "mac", t0, map[string]HostProject{"a": {Served: t0}})
	ok, _, err := p.ClaimHost(context.Background(), Host{Name: "mac", Capabilities: []string{"agent", "x"}, LastSeen: t0,
		Projects: map[string]HostProject{"b": {Served: t0}}}, t0)
	if ok || err != nil {
		t.Fatalf("claim: ok=%v err=%v, want a refusal", ok, err)
	}
	if h := hostNamed(t, p, "mac"); !h.Serves("a", t0) || h.Serves("b", t0) {
		t.Errorf("host %+v: want only a served", h)
	}
}

// TestFR11AC4_OpenAddsProjectsToA060HostsTable: opening a 0.6.0 projection
// adds hosts.projects and keeps the rows and the schema version. A host whose
// worker is still 0.6.0 serves no project, also after its next heartbeat.
func TestFR11AC4_OpenAddsProjectsToA060HostsTable(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "projection.db")
	old, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{
		`CREATE TABLE schema_version (version BIGINT NOT NULL)`,
		`INSERT INTO schema_version (version) VALUES (1)`,
		`CREATE TABLE hosts (name TEXT NOT NULL PRIMARY KEY, capabilities TEXT NOT NULL, last_seen BIGINT NOT NULL, last_check TEXT NOT NULL,
			build_id TEXT NOT NULL DEFAULT '{}', unknown_build_seen BIGINT NOT NULL DEFAULT 0)`,
		fmt.Sprintf(`INSERT INTO hosts VALUES ('mac', '["agent"]', %d, 'ok', '{"0.6.0":%d}', 0)`, t0.UnixNano(), t0.UnixNano()),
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
		h := hostNamed(t, p, "mac")
		if h.LastCheck != "ok" || !h.RunsBuild("0.6.0", t0) || len(h.Projects) != 0 || h.Serves("a", t0) {
			t.Errorf("host %+v: want mac kept, on 0.6.0, serving no project", h)
		}
		var v int
		if err := p.db.QueryRow(`SELECT version FROM schema_version`).Scan(&v); err != nil || v != SchemaVersion {
			t.Errorf("schema version %d (%v), want %d", v, err, SchemaVersion)
		}
		p.Close()
	}
	p, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	claimProjects(t, p, "mac", t0, map[string]HostProject{"a": {Served: t0}})
	claim04(t, p, "mac", `["agent"]`, t0.Add(5*time.Second)) // it writes no projects, like 0.6.0
	if h := hostNamed(t, p, "mac"); !h.Serves("a", t0.Add(5*time.Second)) || h.Serves("a", t0.Add(2*time.Minute)) {
		t.Errorf("host %+v: want a served only while the 0.7.0 worker's heartbeat is recent", h)
	}
}

// TestFR11AC4_ABadProjectsValueIsLoggedAndRepaired: as for the builds, a value
// that isn't an object of projects counts as empty, is logged once, and the
// next heartbeat rewrites it.
func TestFR11AC4_ABadProjectsValueIsLoggedAndRepaired(t *testing.T) {
	for _, bad := range []string{`{"a":`, `[]`, `null`, `{"a":1}`} {
		t.Run(bad, func(t *testing.T) {
			var logged bytes.Buffer
			old := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
			t.Cleanup(func() { slog.SetDefault(old) })
			p := openTest(t)
			claimProjects(t, p, "mac", t0, map[string]HostProject{"a": {Served: t0}})
			if _, err := p.db.Exec(`UPDATE hosts SET projects = ?`, bad); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				if h := hostNamed(t, p, "mac"); h.Serves("a", t0) || !h.RunsBuild("0.7.0", t0) {
					t.Errorf("host with a bad value: %+v, want no projects and the build kept", h)
				}
			}
			if got := logged.String(); strings.Count(got, "level=WARN") != 1 || !strings.Contains(got, "host=mac") {
				t.Errorf("logged %q, want one warning that names the host", got)
			}
			claimProjects(t, p, "mac", t0, map[string]HostProject{"b": {Served: t0}})
			if h := hostNamed(t, p, "mac"); !h.Serves("b", t0) || len(h.Projects) != 1 {
				t.Errorf("after a heartbeat: %+v, want b served", h)
			}
		})
	}
}
