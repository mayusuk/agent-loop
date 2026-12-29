package projection

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"
)

// HostProject is what the workers under a host name last recorded of one
// project (hosts.projects, TECHNICAL-SPEC §6.4, §10). Two workers can share a
// name, so both what one serves and what another couldn't load are kept.
type HostProject struct {
	Served time.Time // a worker had loaded it and polled its queues
	Failed time.Time // a worker couldn't load it
	Reason string    // why, on one line and with no secret's value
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
	Served int64  `json:"served,omitempty"`
	Failed int64  `json:"failed,omitempty"`
	Reason string `json:"reason,omitempty"`
}

// nextProjects is what a heartbeat of h makes of the name's hosts.projects:
// h's projects over the ones stored, as nextBuilds does for the builds. It
// runs in the caller's write transaction.
func (p *DB) nextProjects(ctx context.Context, tx *sql.Tx, h Host) (string, error) {
	var stored string
	err := tx.QueryRowContext(ctx, `SELECT projects FROM hosts WHERE name = ?`, h.Name).Scan(&stored)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("projection: host: %w", err)
	}
	projects := p.hostProjects(h.Name, stored)
	for name, now := range h.Projects {
		next := projects[name]
		if !now.Served.IsZero() {
			next.Served = nanos(now.Served)
		}
		if !now.Failed.IsZero() {
			next.Failed, next.Reason = nanos(now.Failed), now.Reason
		}
		projects[name] = next
	}
	b, err := json.Marshal(projects)
	if err != nil {
		return "", fmt.Errorf("projection: host: %w", err)
	}
	return string(b), nil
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
