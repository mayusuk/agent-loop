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

func claimProjects(t *testing.T, p *DB, name, worker string, at time.Time, projects map[string]HostProject) {
	t.Helper()
	if ok, _, err := p.ClaimHost(context.Background(), Host{Name: name, Worker: worker, Capabilities: []string{"agent"}, BuildID: "0.7.0", LastSeen: at, Projects: projects}, at); !ok || err != nil {
		t.Fatalf("claim %s: ok=%v err=%v", name, ok, err)
	}
}

// TestFR11AC4_HostsRecordTheirProjects (TECHNICAL-SPEC §6.4, §10): a heartbeat
// records which projects the worker serves and why it couldn't load the
// others. Two workers under one name are both kept, and what no worker has
// recorded for over a minute no longer counts.
func TestFR11AC4_HostsRecordTheirProjects(t *testing.T) {
	p := openTest(t)
	claimProjects(t, p, "mac", "w1", t0, map[string]HostProject{"a": {Served: t0}, "b": {Failed: t0, Reason: "no key"}})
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
	claimProjects(t, p, "mac", "w2", at, map[string]HostProject{"b": {Served: at}})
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

// TestFR15AC6_EachWorkerUnderANameKeepsItsSettings (R18 of #677): two workers
// that share a name serve a project with different settings. Whichever wrote
// last, the older settings are seen. A worker's own next heartbeat replaces its
// settings, also for a project it no longer serves, and one that stopped, or
// left, no longer counts.
func TestFR15AC6_EachWorkerUnderANameKeepsItsSettings(t *testing.T) {
	p := openTest(t)
	ctx := context.Background()
	beat := func(worker string, at time.Time, settings map[string]string) {
		t.Helper()
		h := Host{Name: "mac", Worker: worker, LastSeen: at, Projects: map[string]HostProject{}}
		for project, hash := range settings {
			h.Projects[project] = HostProject{Served: at, Settings: hash}
		}
		if ok, _, err := p.ClaimHost(ctx, h, at); !ok || err != nil {
			t.Fatalf("claim: ok=%v err=%v", ok, err)
		}
	}
	older := func(project string, at time.Time) bool {
		t.Helper()
		return hostNamed(t, p, "mac").OlderSettings(project, "new", at)
	}
	for i, order := range [][2]string{{"w1", "w2"}, {"w2", "w1"}} {
		at := t0.Add(time.Duration(i) * 15 * time.Second)
		for _, w := range order {
			beat(w, at, map[string]string{"a": map[string]string{"w1": "old", "w2": "new"}[w]})
		}
		if !older("a", at) || older("b", at) {
			t.Errorf("order %v: want older settings of a only: %+v", order, hostNamed(t, p, "mac"))
		}
	}
	at := t0.Add(30 * time.Second)
	beat("w1", at, map[string]string{"a": "new"})
	if older("a", at) {
		t.Errorf("w1 has the new settings: %+v", hostNamed(t, p, "mac"))
	}
	beat("w1", at, map[string]string{"a": "old", "b": "old"})
	beat("w1", at, map[string]string{"a": "old"})
	if older("b", at) || !older("a", at) {
		t.Errorf("w1 serves a only: %+v", hostNamed(t, p, "mac"))
	}
	if err := p.LeaveHost(ctx, "mac", "w1", at); err != nil {
		t.Fatal(err)
	}
	if h := hostNamed(t, p, "mac"); h.OlderSettings("a", "new", at) || !h.OlderSettings("a", "other", at) || !h.Serves("a", at) || !h.LastSeen.Equal(at) {
		t.Errorf("w1 left: %+v; want only w2's settings, and the host as it was", h)
	}
	if err := p.LeaveHost(ctx, "nobody", "w1", at); err != nil {
		t.Errorf("a host that was never seen: %v", err)
	}
	beat("w1", at, map[string]string{"a": "old"})
	later := at.Add(HostHealthWindow + time.Second)
	if older("a", later) {
		t.Error("w1 wasn't seen for over a minute, want its settings ignored")
	}
	beat("w2", later, map[string]string{"a": "new"})
	if w := hostNamed(t, p, "mac").Projects["a"].Workers; len(w) != 1 {
		t.Errorf("workers %+v, want only w2 kept", w)
	}
}

// TestFR15AC6_ALoadedProjectHasNoOldFailure (review R5 of #693): the next
// heartbeat of the worker that couldn't load a project replaces the reason, so
// the board doesn't keep it beside a project that the worker serves. Another
// worker's failure stays, the newest first, until that worker stops.
func TestFR15AC6_ALoadedProjectHasNoOldFailure(t *testing.T) {
	p := openTest(t)
	failure := func(at time.Time, why string) map[string]HostProject {
		return map[string]HostProject{"b": {Failed: at, Reason: why}}
	}
	reason := func(at time.Time) string {
		t.Helper()
		r, failed := hostNamed(t, p, "mac").NotLoaded("b", at)
		if failed != (r != "") {
			t.Fatalf("reason %q, failed %v", r, failed)
		}
		return r
	}
	at := t0.Add(15 * time.Second)
	claimProjects(t, p, "mac", "w1", t0, failure(t0, "no key"))
	claimProjects(t, p, "mac", "w1", at, map[string]HostProject{"b": {Served: at, Settings: "x"}})
	if r := reason(at); r != "" || !hostNamed(t, p, "mac").Serves("b", at) {
		t.Errorf("reason %q after the worker loaded b, want none", r)
	}
	claimProjects(t, p, "mac", "w2", at, failure(at, "of w2"))
	next := at.Add(time.Second)
	claimProjects(t, p, "mac", "w1", next, failure(next, "of w1"))
	if r := reason(next); r != "of w1" {
		t.Errorf("reason %q, want the newest", r)
	}
	if hostNamed(t, p, "mac").OlderSettings("b", "x", next) {
		t.Error("a worker that serves nothing has older settings")
	}
	if err := p.LeaveHost(context.Background(), "mac", "w1", next); err != nil {
		t.Fatal(err)
	}
	if r := reason(next); r != "of w2" {
		t.Errorf("reason %q after w1 stopped, want w2's", r)
	}
}

// TestFR11AC4_ARefusedClaimRecordsNoProjects: a worker that can't have the
// name leaves the holder's projects as they are.
func TestFR11AC4_ARefusedClaimRecordsNoProjects(t *testing.T) {
	p := openTest(t)
	claimProjects(t, p, "mac", "w1", t0, map[string]HostProject{"a": {Served: t0}})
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
		if h.LastCheck != "ok" || !runsBuild(h, "0.6.0", t0) || len(h.Projects) != 0 || h.Serves("a", t0) {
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
	claimProjects(t, p, "mac", "w1", t0, map[string]HostProject{"a": {Served: t0}})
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
			claimProjects(t, p, "mac", "w1", t0, map[string]HostProject{"a": {Served: t0}})
			if _, err := p.db.Exec(`UPDATE hosts SET projects = ?`, bad); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				if h := hostNamed(t, p, "mac"); h.Serves("a", t0) || !runsBuild(h, "0.7.0", t0) {
					t.Errorf("host with a bad value: %+v, want no projects and the build kept", h)
				}
			}
			if got := logged.String(); strings.Count(got, "level=WARN") != 1 || !strings.Contains(got, "host=mac") {
				t.Errorf("logged %q, want one warning that names the host", got)
			}
			claimProjects(t, p, "mac", "w1", t0, map[string]HostProject{"b": {Served: t0}})
			if h := hostNamed(t, p, "mac"); !h.Serves("b", t0) || len(h.Projects) != 1 {
				t.Errorf("after a heartbeat: %+v, want b served", h)
			}
		})
	}
}
