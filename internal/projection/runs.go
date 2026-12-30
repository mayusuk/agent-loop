package projection

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/internal/ports"
)

// StageRun is one handler run (stage_runs, FR-11 AC2). Ended is zero and
// Result empty while it runs.
type StageRun struct {
	RunID   string
	Project string
	Item    string
	Stage   contract.Stage
	Kind    string // the review kind or address mode, if any
	Attempt int
	Host    string
	Started time.Time
	Ended   time.Time
	// Result is the run's outcome (contract.Outcome), or how it ended
	// without one, for example "timed_out" or "crashed".
	Result  string
	LogPath string // the redacted log
	// Caps are the stage's required capabilities in the item's own
	// settings, which the run's capability queue is named from, so the
	// board judges its capable-host wait against them (TECHNICAL-SPEC
	// §6.4, work plan #525 D9). Nil is not recorded, as by a build before
	// 0.5.0; a stage that needs none records an empty set, so the field
	// has no omitempty. A run handed back for want of Docker gets docker
	// added (SetRunCaps).
	Caps []string
}

// StartRun records a run's start. A retry with the same run ID changes
// nothing.
func (p *DB) StartRun(ctx context.Context, r StageRun) error {
	if err := r.validate(); err != nil {
		return err
	}
	return insertRun(ctx, p.db, r)
}

func (r StageRun) validate() error {
	switch {
	case r.RunID == "" || r.Project == "" || r.Item == "" || r.Stage == "":
		return errors.New("projection: start run: needs a run ID, project, item and stage")
	case r.Started.IsZero():
		return errors.New("projection: start run: no start time")
	}
	return nil
}

// insertRun writes a run's start on db, a connection or a transaction.
func insertRun(ctx context.Context, db interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}, r StageRun) error {
	var caps any // NULL: not recorded
	if r.Caps != nil {
		b, err := json.Marshal(r.Caps)
		if err != nil {
			return fmt.Errorf("projection: start run: %w", err)
		}
		caps = string(b)
	}
	_, err := db.ExecContext(ctx, `INSERT INTO stage_runs
		(run_id, project, item, stage, kind, attempt, host, started_at, ended_at, result, log_path, caps)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, 0, '', ?, ?)
		ON CONFLICT (run_id) DO NOTHING`,
		r.RunID, r.Project, r.Item, string(r.Stage), r.Kind, r.Attempt, r.Host, nanos(r.Started), r.LogPath, caps)
	if err != nil {
		return fmt.Errorf("projection: start run: %w", err)
	}
	return nil
}

// readCaps reads a run's recorded capabilities: NULL is not recorded.
func readCaps(caps sql.NullString) ([]string, bool, error) {
	if !caps.Valid {
		return nil, false, nil
	}
	out := []string{}
	if err := json.Unmarshal([]byte(caps.String), &out); err != nil {
		return nil, false, err
	}
	return out, true, nil
}

// WaitingCaps are the capability sets of the project's runs that no worker has
// taken: they haven't ended and have no host. Environment checks and mints are
// among them. A run recorded without its set isn't (TECHNICAL-SPEC §6.4, #639).
func (p *DB) WaitingCaps(ctx context.Context, project string) ([][]string, error) {
	rows, err := p.db.QueryContext(ctx, `SELECT DISTINCT caps FROM stage_runs
		WHERE project = ? AND ended_at = 0 AND host = '' AND caps IS NOT NULL ORDER BY caps`, project)
	if err != nil {
		return nil, fmt.Errorf("projection: waiting runs: %w", err)
	}
	defer rows.Close()
	var out [][]string
	for rows.Next() {
		var raw sql.NullString
		if err := rows.Scan(&raw); err != nil {
			return nil, fmt.Errorf("projection: waiting runs: %w", err)
		}
		caps, _, err := readCaps(raw)
		if err != nil {
			return nil, fmt.Errorf("projection: waiting runs: %w", err)
		}
		out = append(out, caps)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("projection: waiting runs: %w", err)
	}
	return out, nil
}

// SetRunHost records the host running a started run (FR-11 AC1, work
// plan #105 D3). A run that was never started is ports.ErrNotFound.
func (p *DB) SetRunHost(ctx context.Context, runID, host string) error {
	if host == "" {
		return errors.New("projection: run host: no host")
	}
	res, err := p.db.ExecContext(ctx, `UPDATE stage_runs SET host = ? WHERE run_id = ?`, host, runID)
	if err != nil {
		return fmt.Errorf("projection: run host: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("projection: run host %s: %w", runID, ports.ErrNotFound)
	}
	return nil
}

// SetRunCaps records the capabilities a started run waits for from now on,
// after a worker handed it back (TECHNICAL-SPEC §6.4, #650). A run that was
// never started is ports.ErrNotFound.
func (p *DB) SetRunCaps(ctx context.Context, runID string, caps []string) error {
	b, err := json.Marshal(orEmpty(caps))
	if err != nil {
		return fmt.Errorf("projection: run capabilities: %w", err)
	}
	res, err := p.db.ExecContext(ctx, `UPDATE stage_runs SET caps = ? WHERE run_id = ?`, string(b), runID)
	if err != nil {
		return fmt.Errorf("projection: run capabilities: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("projection: run capabilities %s: %w", runID, ports.ErrNotFound)
	}
	return nil
}

// FinishRun records a run's end, its result and its log. Finishing a run
// again overwrites the end. A run that was never started is ports.ErrNotFound.
func (p *DB) FinishRun(ctx context.Context, runID string, ended time.Time, result, logPath string) error {
	if ended.IsZero() || result == "" {
		return errors.New("projection: finish run: needs an end time and a result")
	}
	res, err := p.db.ExecContext(ctx, `UPDATE stage_runs SET ended_at = ?, result = ?,
		log_path = CASE WHEN ? = '' THEN log_path ELSE ? END WHERE run_id = ?`,
		nanos(ended), result, logPath, logPath, runID)
	if err != nil {
		return fmt.Errorf("projection: finish run: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("projection: finish run %s: %w", runID, ports.ErrNotFound)
	}
	return nil
}

// Runs returns an item's runs, oldest first.
func (p *DB) Runs(ctx context.Context, project, item string) ([]StageRun, error) {
	rows, err := p.db.QueryContext(ctx, `SELECT run_id, stage, kind, attempt, host, started_at,
		ended_at, result, log_path FROM stage_runs WHERE project = ? AND item = ?
		ORDER BY started_at, run_id`, project, item)
	if err != nil {
		return nil, fmt.Errorf("projection: runs: %w", err)
	}
	defer rows.Close()
	var out []StageRun
	for rows.Next() {
		r := StageRun{Project: project, Item: item}
		var stage string
		var start, end int64
		if err := rows.Scan(&r.RunID, &stage, &r.Kind, &r.Attempt, &r.Host, &start, &end, &r.Result, &r.LogPath); err != nil {
			return nil, fmt.Errorf("projection: runs: %w", err)
		}
		r.Stage, r.Started, r.Ended = contract.Stage(stage), fromNanos(start), fromNanos(end)
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("projection: runs: %w", err)
	}
	return out, nil
}

// agentStages are the stages whose runs count toward the daily limit
// (FR-16 AC3): every handler stage. A base update with no agent and the
// merge stage don't count, even if a caller records them (work plan D7).
var agentStages = []contract.Stage{contract.StageImplement, contract.StageReview, contract.StageAddress, contract.StageMint}

// DailyCount rebuilds a project's daily agent-run count from stage_runs
// (TECHNICAL-SPEC §10): the agent runs started on day's date in loc, from
// 00:00 to the next 00:00 in loc (FR-16 AC4). A nil loc is the server's
// local time zone.
func (p *DB) DailyCount(ctx context.Context, project string, day time.Time, loc *time.Location) (int, error) {
	if loc == nil {
		loc = time.Local
	}
	d := day.In(loc)
	start := time.Date(d.Year(), d.Month(), d.Day(), 0, 0, 0, 0, loc)
	end := start.AddDate(0, 0, 1)
	var n int
	err := p.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM stage_runs
		WHERE project = ? AND started_at >= ? AND started_at < ? AND stage IN (?, ?, ?, ?)`,
		project, start.UnixNano(), end.UnixNano(),
		string(agentStages[0]), string(agentStages[1]), string(agentStages[2]), string(agentStages[3])).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("projection: daily count: %w", err)
	}
	return n, nil
}

// LogEntry is one line of an item's log: a decision, a run start or a run
// end (FR-11 AC2).
type LogEntry struct {
	At       time.Time
	Decision *DecisionRow // set for a decision
	Run      *StageRun    // set for a run start or end
	RunEnd   bool         // the entry is Run's end, not its start
}

// ItemLog returns an item's decisions and run starts and ends merged in
// time order (FR-11 AC2). Escalations, merges and retries are the
// decisions that made them. Entries at the same time keep the order run
// start, decision, run end.
func (p *DB) ItemLog(ctx context.Context, project, item string) ([]LogEntry, error) {
	ds, err := p.Decisions(ctx, project, item)
	if err != nil {
		return nil, err
	}
	rs, err := p.Runs(ctx, project, item)
	if err != nil {
		return nil, err
	}
	var out []LogEntry
	for _, r := range rs {
		out = append(out, LogEntry{At: r.Started, Run: &r})
		if !r.Ended.IsZero() {
			out = append(out, LogEntry{At: r.Ended, Run: &r, RunEnd: true})
		}
	}
	for _, d := range ds {
		out = append(out, LogEntry{At: d.Record.At, Decision: &d})
	}
	rank := func(e LogEntry) int {
		switch {
		case e.Decision != nil:
			return 1
		case e.RunEnd:
			return 2
		}
		return 0
	}
	slices.SortStableFunc(out, func(a, b LogEntry) int {
		if c := a.At.Compare(b.At); c != 0 {
			return c
		}
		return rank(a) - rank(b)
	})
	return out, nil
}

// Host is a worker host (hosts table, FR-11 AC4).
type Host struct {
	Name         string
	Capabilities []string
	LastSeen     time.Time
	LastCheck    string // the last host check's result
	// BuildID is the release version of the worker that ClaimHost or
	// UpsertHost records, for the build wait (TECHNICAL-SPEC §6.4). Hosts
	// leaves it empty and fills Builds instead.
	BuildID string
	// Builds is each build's last heartbeat under this name: workers of
	// two builds can share a name (work plan #529 D9).
	Builds map[string]time.Time
	// UnknownBuildSeen is the last heartbeat under this name from a
	// worker that records no build, one older than 0.5.0 (work plan #529
	// D2, D9). Zero when there was none.
	UnknownBuildSeen time.Time
	// Worker is the ID of the worker that ClaimHost records, one for each
	// worker process, since two workers can share a name. Hosts leaves it
	// empty.
	Worker string
	// Projects is what workers under this name last recorded of each project.
	// A heartbeat gives only the projects it has something to record of, and
	// the others are kept.
	Projects map[string]HostProject
}

// RunsBuild reports whether a worker of build b heartbeated under this
// name within HostHealthWindow of now.
func (h Host) RunsBuild(b string, now time.Time) bool {
	seen, ok := h.Builds[b]
	return ok && now.Sub(seen) <= HostHealthWindow
}

// UnknownBuild reports whether a worker that records no build heartbeated
// under this name within HostHealthWindow of now. Such a worker may run any
// build (work plan #529 D2).
func (h Host) UnknownBuild(now time.Time) bool {
	return !h.UnknownBuildSeen.IsZero() && now.Sub(h.UnknownBuildSeen) <= HostHealthWindow
}

// HostHealthWindow is how recently a host must have been seen to be
// healthy (TECHNICAL-SPEC §6.4, work plan #162 D2).
const HostHealthWindow = time.Minute

// Healthy reports whether the host was seen within HostHealthWindow of
// now. The last host check doesn't count in v0.2 (plan D4, work plan #162
// D6).
func (h Host) Healthy(now time.Time) bool {
	return !h.LastSeen.IsZero() && now.Sub(h.LastSeen) <= HostHealthWindow
}

// Covers reports whether the host has every capability in caps. No caps
// means the default, agent (TECHNICAL-SPEC §6.4).
func (h Host) Covers(caps []string) bool {
	if len(caps) == 0 {
		caps = []string{"agent"}
	}
	for _, c := range caps {
		if !slices.Contains(h.Capabilities, c) {
			return false
		}
	}
	return true
}

// UpsertHost records a host's capabilities, last-seen time and last check,
// and its build as seen at the last-seen time when it has one.
func (p *DB) UpsertHost(ctx context.Context, h Host) error {
	if h.Name == "" {
		return errors.New("projection: host: no name")
	}
	caps, err := json.Marshal(orEmpty(h.Capabilities))
	if err != nil {
		return fmt.Errorf("projection: host: %w", err)
	}
	tx, err := p.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("projection: host: %w", err)
	}
	defer tx.Rollback()
	builds, unknown, err := p.nextBuilds(ctx, tx, h)
	if err != nil {
		return err
	}
	projects, err := p.nextProjects(ctx, tx, h)
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO hosts (name, capabilities, last_seen, last_check, build_id, unknown_build_seen, projects)
		VALUES (?, ?, ?, ?, ?, ?, ?) ON CONFLICT (name) DO UPDATE SET capabilities = excluded.capabilities,
		last_seen = excluded.last_seen, last_check = excluded.last_check, build_id = excluded.build_id,
		unknown_build_seen = excluded.unknown_build_seen, projects = excluded.projects`,
		h.Name, string(caps), nanos(h.LastSeen), h.LastCheck, builds, unknown, projects); err != nil {
		return fmt.Errorf("projection: host: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("projection: host: %w", err)
	}
	return nil
}

// nextBuilds is what a heartbeat of h at h.LastSeen makes of the name's
// hosts.build_id and hosts.unknown_build_seen. build_id holds each build
// heartbeating under the name with its last heartbeat, as a JSON object of
// build to Unix nanoseconds, since workers of two builds can share a name
// (work plan #529 D9). A worker older than 0.5.0 moves last_seen and
// records no build, so when the stored last_seen is newer than every
// build's heartbeat, the last heartbeat came from such a worker, and its
// time goes to unknown_build_seen before last_seen moves on. It runs in the
// caller's write transaction, so the read and the write are one step.
func (p *DB) nextBuilds(ctx context.Context, tx *sql.Tx, h Host) (string, int64, error) {
	var (
		stored        string
		seen, unknown int64
		builds        = map[string]int64{}
	)
	err := tx.QueryRowContext(ctx, `SELECT build_id, last_seen, unknown_build_seen FROM hosts WHERE name = ?`, h.Name).Scan(&stored, &seen, &unknown)
	switch {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return "", 0, fmt.Errorf("projection: host: %w", err)
	default:
		builds = p.hostBuilds(h.Name, stored)
		if seen > newestBuild(builds) {
			unknown = max(unknown, seen)
		}
	}
	if h.BuildID != "" {
		builds[h.BuildID] = nanos(h.LastSeen)
	}
	b, err := json.Marshal(builds)
	if err != nil {
		return "", 0, fmt.Errorf("projection: host: %w", err)
	}
	return string(b), unknown, nil
}

// hostBuilds reads host's stored hosts.build_id. A row written before 0.5.0
// holds the column's default, an empty object. A value that isn't an object
// of builds, after corruption or a hand edit, counts as empty, so that the
// next heartbeat rewrites it (work plan #596 D4). It is logged once for each
// process, since the board reads the hosts over and over.
func (p *DB) hostBuilds(host, stored string) map[string]int64 {
	var out map[string]int64
	if stored == "" {
		return map[string]int64{}
	}
	err := json.Unmarshal([]byte(stored), &out)
	if err == nil && out != nil {
		return out
	}
	if err == nil {
		err = errors.New("not an object")
	}
	if old, seen := p.badBuilds.Swap(host, stored); !seen || old != stored {
		slog.Warn("projection: ignoring a bad hosts.build_id; the host's next heartbeat rewrites it", "host", host, "value", stored, "error", err)
	}
	return map[string]int64{}
}

func newestBuild(builds map[string]int64) int64 {
	var n int64
	for _, t := range builds {
		n = max(n, t)
	}
	return n
}

// ClaimHost records h.Name as seen at now with h's capabilities and
// build, keeping its last check, unless a healthy host already holds the
// name with other capabilities. The check and the write are one
// conditional write in one write transaction, so of two workers that
// claim one name at the same moment with different capabilities, only the
// first wins (work plan #162 D7). When the claim fails, it returns false
// and the host that holds the name. The build is kept beside the builds of
// other workers under the name (nextBuilds, work plan #529 D9), and so are
// the projects (nextProjects).
func (p *DB) ClaimHost(ctx context.Context, h Host, now time.Time) (bool, Host, error) {
	if h.Name == "" {
		return false, Host{}, errors.New("projection: host: no name")
	}
	caps, err := json.Marshal(orEmpty(h.Capabilities))
	if err != nil {
		return false, Host{}, fmt.Errorf("projection: host: %w", err)
	}
	tx, err := p.db.BeginTx(ctx, nil)
	if err != nil {
		return false, Host{}, fmt.Errorf("projection: host: %w", err)
	}
	defer tx.Rollback()
	builds, unknown, err := p.nextBuilds(ctx, tx, h)
	if err != nil {
		return false, Host{}, err
	}
	projects, err := p.nextProjects(ctx, tx, h)
	if err != nil {
		return false, Host{}, err
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO hosts (name, capabilities, last_seen, last_check, build_id, unknown_build_seen, projects)
		VALUES (?, ?, ?, '', ?, ?, ?) ON CONFLICT (name) DO UPDATE SET capabilities = excluded.capabilities,
		last_seen = excluded.last_seen, build_id = excluded.build_id, unknown_build_seen = excluded.unknown_build_seen,
		projects = excluded.projects
		WHERE hosts.capabilities = excluded.capabilities OR hosts.last_seen = 0 OR hosts.last_seen < ?`,
		h.Name, string(caps), nanos(h.LastSeen), builds, unknown, projects, now.Add(-HostHealthWindow).UnixNano())
	if err != nil {
		return false, Host{}, fmt.Errorf("projection: host: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, Host{}, fmt.Errorf("projection: host: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return false, Host{}, fmt.Errorf("projection: host: %w", err)
	}
	if n > 0 {
		return true, Host{}, nil
	}
	all, err := p.Hosts(ctx)
	if err != nil {
		return false, Host{}, err
	}
	for _, old := range all {
		if old.Name == h.Name {
			return false, old, nil
		}
	}
	return false, Host{}, fmt.Errorf("projection: host %s: claim refused but no row", h.Name)
}

// Hosts returns every host, by name, with the builds heartbeating under
// it. A host whose last_seen is newer than every build's heartbeat was
// last seen by a worker that records no build, so UnknownBuildSeen is at
// least that last_seen (work plan #529 D9).
func (p *DB) Hosts(ctx context.Context) ([]Host, error) {
	rows, err := p.db.QueryContext(ctx, `SELECT name, capabilities, last_seen, last_check, build_id, unknown_build_seen, projects FROM hosts ORDER BY name`)
	if err != nil {
		return nil, fmt.Errorf("projection: hosts: %w", err)
	}
	defer rows.Close()
	var out []Host
	for rows.Next() {
		var h Host
		var caps, stored, projects string
		var seen, unknown int64
		if err := rows.Scan(&h.Name, &caps, &seen, &h.LastCheck, &stored, &unknown, &projects); err != nil {
			return nil, fmt.Errorf("projection: hosts: %w", err)
		}
		if err := json.Unmarshal([]byte(caps), &h.Capabilities); err != nil {
			return nil, fmt.Errorf("projection: hosts: %w", err)
		}
		h.Capabilities = orNil(h.Capabilities)
		h.LastSeen = fromNanos(seen)
		builds := p.hostBuilds(h.Name, stored)
		for b, t := range builds {
			if h.Builds == nil {
				h.Builds = map[string]time.Time{}
			}
			h.Builds[b] = fromNanos(t)
		}
		if seen > newestBuild(builds) {
			unknown = max(unknown, seen)
		}
		h.UnknownBuildSeen = fromNanos(unknown)
		for name, hp := range p.hostProjects(h.Name, projects) {
			if h.Projects == nil {
				h.Projects = map[string]HostProject{}
			}
			failed, reason := hp.failure()
			h.Projects[name] = HostProject{Served: fromNanos(hp.Served), Failed: failed, Reason: reason, Workers: hp.Workers}
		}
		out = append(out, h)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("projection: hosts: %w", err)
	}
	return out, nil
}
