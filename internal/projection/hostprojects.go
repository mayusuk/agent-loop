package projection

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"time"
)

// HostProject is what the workers under a host name last recorded of one
// project (hosts.projects, TECHNICAL-SPEC §6.4, §10). Two workers can share a
// name, so both what one serves and what another couldn't load are kept.
type HostProject struct {
	Served time.Time // a worker had loaded it and polled its queues
	Failed time.Time // a worker couldn't load it
	Reason string    // why, on one line and with no secret's value
	// Settings is the SettingsHash of the profile that the worker of a
	// heartbeat serves the project with. Hosts leaves it empty and fills
	// Workers instead.
	Settings string
	// Workers is what each worker under the name last recorded, by
	// Host.Worker, so that two of them never hide each other's. Hosts gives
	// Failed and Reason from the newest failure among them.
	Workers map[string]WorkerLoad
}

// WorkerLoad is how one worker loaded a project at its last heartbeat: the hash
// of the worker settings it serves the project with, or why it couldn't.
type WorkerLoad struct {
	Hash   string    `json:"hash,omitempty"`
	Reason string    `json:"reason,omitempty"`
	Seen   time.Time `json:"seen"`
}

// SettingsHash is the hash of a profile's worker settings, by key, which a
// worker records with its heartbeat (TECHNICAL-SPEC §6.4 "Older settings").
func SettingsHash(settings map[string]string) string {
	h := sha256.New()
	for _, k := range slices.Sorted(maps.Keys(settings)) {
		fmt.Fprintf(h, "%q=%q\n", k, settings[k])
	}
	return hex.EncodeToString(h.Sum(nil))[:12]
}

// OlderSettings reports whether a worker under this name recorded within
// HostHealthWindow of now that it serves the project with other worker
// settings than those with the hash (FR-15 AC6).
func (h Host) OlderSettings(project, hash string, now time.Time) bool {
	for _, w := range h.Projects[project].Workers {
		if w.Hash != "" && w.Hash != hash && within(w.Seen, now) {
			return true
		}
	}
	return false
}

// Serves reports whether a worker under this name recorded within
// HostHealthWindow of now that it serves the project. A host that records no
// projects, one whose workers are older than 0.7.0, serves none: they poll no
// project's own queues.
func (h Host) Serves(project string, now time.Time) bool {
	return within(h.Projects[project].Served, now)
}

// NotLoaded is why a worker under this name couldn't load the project, when
// one recorded so within HostHealthWindow of now.
func (h Host) NotLoaded(project string, now time.Time) (reason string, failed bool) {
	p := h.Projects[project]
	return p.Reason, within(p.Failed, now)
}

func within(seen, now time.Time) bool {
	return !seen.IsZero() && now.Sub(seen) <= HostHealthWindow
}

// storedHostProject is a HostProject in hosts.projects, with its times in
// Unix nanoseconds.
type storedHostProject struct {
	Served int64 `json:"served,omitempty"`
	// Workers is each worker's load, by its ID.
	Workers map[string]WorkerLoad `json:"workers,omitempty"`
}

// failure is the newest one among the workers.
func (hp storedHostProject) failure() (at time.Time, reason string) {
	for _, id := range slices.Sorted(maps.Keys(hp.Workers)) {
		if w := hp.Workers[id]; w.Reason != "" && w.Seen.After(at) {
			at, reason = w.Seen, w.Reason
		}
	}
	return at, reason
}

// nextProjects is what a heartbeat of h makes of the name's hosts.projects:
// h's projects over the ones stored, as nextBuilds does for the builds. The
// settings and failures that h's worker recorded before are replaced, also for
// a project it no longer has, and those of a worker that hasn't been seen for
// HostHealthWindow are dropped. It runs in the caller's write transaction.
func (p *DB) nextProjects(ctx context.Context, tx *sql.Tx, h Host) (string, error) {
	var stored string
	err := tx.QueryRowContext(ctx, `SELECT projects FROM hosts WHERE name = ?`, h.Name).Scan(&stored)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("projection: host: %w", err)
	}
	projects := p.hostProjects(h.Name, stored)
	forgetWorker(projects, h.Worker, h.LastSeen)
	for name, now := range h.Projects {
		next := projects[name]
		load := WorkerLoad{Hash: now.Settings, Seen: h.LastSeen.UTC()}
		if !now.Failed.IsZero() {
			load = WorkerLoad{Reason: now.Reason, Seen: now.Failed.UTC()}
		}
		if load.Hash != "" || load.Reason != "" {
			if next.Workers == nil {
				next.Workers = map[string]WorkerLoad{}
			}
			next.Workers[h.Worker] = load
		}
		if !now.Served.IsZero() {
			next.Served = nanos(now.Served)
		}
		projects[name] = next
	}
	b, err := json.Marshal(projects)
	if err != nil {
		return "", fmt.Errorf("projection: host: %w", err)
	}
	return string(b), nil
}

// forgetWorker drops the loads that the worker recorded, and those of the
// workers not seen within HostHealthWindow of now.
func forgetWorker(projects map[string]storedHostProject, worker string, now time.Time) {
	for _, hp := range projects {
		maps.DeleteFunc(hp.Workers, func(id string, w WorkerLoad) bool { return id == worker || !within(w.Seen, now) })
	}
}

// LeaveHost drops the settings and failures that the worker recorded under the
// host's name, when it stops, so that a reload doesn't ask to restart a worker that
// has just been restarted. The host turns unhealthy by itself.
func (p *DB) LeaveHost(ctx context.Context, host, worker string, now time.Time) error {
	tx, err := p.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("projection: host: %w", err)
	}
	defer tx.Rollback()
	projects, err := p.nextProjects(ctx, tx, Host{Name: host, Worker: worker, LastSeen: now})
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE hosts SET projects = ? WHERE name = ?`, projects, host); err != nil {
		return fmt.Errorf("projection: host: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("projection: host: %w", err)
	}
	return nil
}

// hostProjects reads host's stored hosts.projects. A row that an older build
// wrote holds the column's default, an empty object. An unreadable value
// counts as empty and is logged once, as for the builds (hostBuilds).
func (p *DB) hostProjects(host, stored string) map[string]storedHostProject {
	if stored == "" {
		return map[string]storedHostProject{}
	}
	var out map[string]storedHostProject
	err := json.Unmarshal([]byte(stored), &out)
	if err == nil && out != nil {
		return out
	}
	if err == nil {
		err = errors.New("not an object")
	}
	if old, seen := p.badProjects.Swap(host, stored); !seen || old != stored {
		slog.Warn("projection: ignoring a bad hosts.projects; the host's next heartbeat rewrites it", "host", host, "value", stored, "error", err)
	}
	return map[string]storedHostProject{}
}
