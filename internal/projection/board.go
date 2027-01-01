package projection

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/internal/core"
)

// BoardRow is one item on the board (FR-11 AC1).
type BoardRow struct {
	ItemRow
	// WorkflowID is the workflow that runs the item's claim, to match the
	// row to the workflow's pinned build (TECHNICAL-SPEC §6.4 "Build wait").
	WorkflowID string
	// Claim is the number of that claim.
	Claim int
	// TimeInState is how long the item has been in State at the board's
	// time, never negative.
	TimeInState time.Duration
	// QueuedStage is the stage of the item's newest stage run that hasn't
	// ended, while no worker has started it (no host recorded): the stage
	// waits on its capability queue (work plan #162 D3). Empty otherwise.
	QueuedStage contract.Stage
	// QueuedCaps are the queued run's capabilities from the item's own
	// settings, when QueuedCapsRecorded; a run recorded without them
	// leaves the board to the project's set (work plan #525 D9).
	QueuedCaps         []string
	QueuedCapsRecorded bool
}

// Board returns the items of a project, or of every project when project
// is empty, that are still on the board: every item whose last state is not
// merged or closed and whose claim was not released (work plan D5). Rows are ordered by project, then by the
// time they entered their state, oldest first, then by item key. An
// item's host is the host of its stage run that hasn't ended, if any
// (FR-11 AC1, work plan #105 D3).
func (p *DB) Board(ctx context.Context, project string, now time.Time) ([]BoardRow, error) {
	rows, err := p.db.QueryContext(ctx, `SELECT project, item, state, round, rounds_allowed, blocking,
		COALESCE((SELECT r.host FROM stage_runs r WHERE r.project = items.project AND r.item = items.item
			AND r.ended_at = 0 AND r.host != '' ORDER BY r.started_at DESC LIMIT 1), host),
		entered_at, next_action, wait_reason,
		COALESCE((SELECT CASE WHEN r.host = '' THEN r.stage ELSE '' END FROM stage_runs r
			WHERE r.project = items.project AND r.item = items.item AND r.ended_at = 0
			ORDER BY r.started_at DESC LIMIT 1), ''),
		(SELECT CASE WHEN r.host = '' THEN r.caps END FROM stage_runs r
			WHERE r.project = items.project AND r.item = items.item AND r.ended_at = 0
			ORDER BY r.started_at DESC LIMIT 1), workflow_id, claim FROM items
		WHERE (? = '' OR project = ?) AND state NOT IN (?, ?) AND released = 0
		ORDER BY project, entered_at, item`,
		project, project, string(core.StateMerged), string(core.StateClosed))
	if err != nil {
		return nil, fmt.Errorf("projection: board: %w", err)
	}
	defer rows.Close()
	var out []BoardRow
	for rows.Next() {
		var (
			r       BoardRow
			state   string
			entered int64
			queued  string
			caps    sql.NullString
		)
		if err := rows.Scan(&r.Project, &r.Item, &state, &r.Round, &r.RoundsAllowed, &r.Blocking,
			&r.Host, &entered, &r.NextAction, &r.WaitReason, &queued, &caps, &r.WorkflowID, &r.Claim); err != nil {
			return nil, fmt.Errorf("projection: board: %w", err)
		}
		var err error
		if r.QueuedCaps, r.QueuedCapsRecorded, err = readCaps(caps); err != nil {
			return nil, fmt.Errorf("projection: board: %w", err)
		}
		r.State = core.State(state)
		r.QueuedStage = contract.Stage(queued)
		r.EnteredAt = fromNanos(entered)
		r.TimeInState = max(now.Sub(r.EnteredAt), 0)
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("projection: board: %w", err)
	}
	return out, nil
}

// Release is the owner releasing an item's claim (PRODUCT-SPEC §6, FR-12
// AC4): removing in-progress or aborted, or assigning the item to a human.
type Release struct {
	Project string
	Item    string
	Claim   int // the claim that was released
	At      time.Time
}

// RecordRelease takes a released claim off the board (FR-11 AC1, work plan
// D5). It marks the item's row released if the row belongs to that claim or
// an earlier one; a later claim's row is left alone, so a stale release
// never hides a new claim. A decision of a later claim puts the item back
// on the board. A retry, or an item with no row, changes nothing.
func (p *DB) RecordRelease(ctx context.Context, r Release) error {
	switch {
	case r.Project == "" || r.Item == "":
		return errors.New("projection: record release: no project or item")
	case r.Claim <= 0:
		return errors.New("projection: record release: no claim")
	case r.At.IsZero():
		return errors.New("projection: record release: no time")
	}
	_, err := p.db.ExecContext(ctx, `UPDATE items SET released = 1, updated_at = ?
		WHERE project = ? AND item = ? AND claim <= ? AND released = 0`,
		nanos(r.At), r.Project, r.Item, r.Claim)
	if err != nil {
		return fmt.Errorf("projection: record release: %w", err)
	}
	return nil
}

// BoardItem is an item on the board with the workflow that runs its claim.
type BoardItem struct {
	Project    string
	Item       string
	WorkflowID string
}

// FindOnBoard returns the board items with key item, in project or in
// every project when project is empty, ordered by project. An item
// command uses it to find the workflow to signal (work plan #22 D3).
func (p *DB) FindOnBoard(ctx context.Context, project, item string) ([]BoardItem, error) {
	rows, err := p.db.QueryContext(ctx, `SELECT project, item, workflow_id FROM items
		WHERE (? = '' OR project = ?) AND item = ? AND state NOT IN (?, ?) AND released = 0
		ORDER BY project`,
		project, project, item, string(core.StateMerged), string(core.StateClosed))
	if err != nil {
		return nil, fmt.Errorf("projection: find on board: %w", err)
	}
	defer rows.Close()
	var out []BoardItem
	for rows.Next() {
		var b BoardItem
		if err := rows.Scan(&b.Project, &b.Item, &b.WorkflowID); err != nil {
			return nil, fmt.Errorf("projection: find on board: %w", err)
		}
		out = append(out, b)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("projection: find on board: %w", err)
	}
	return out, nil
}

// RunQueue is a run's place on its capability queue: whether it waits
// there, and the capabilities recorded with it (work plan #525 D9).
type RunQueue struct {
	Queued       bool
	Caps         []string
	CapsRecorded bool
}

// RunQueued reports whether the run runID in project has started without
// ending and no worker has taken it (no host recorded): it waits on its
// capability queue. The board names the running mint's admitted run, so a
// run a terminated earlier mint left unended is ignored (issue #262 D1,
// #254 D2). The run's recorded capabilities come with it.
func (p *DB) RunQueued(ctx context.Context, project, runID string) (RunQueue, error) {
	var (
		ended int64
		host  string
		caps  sql.NullString
	)
	err := p.db.QueryRowContext(ctx, `SELECT ended_at, host, caps FROM stage_runs
		WHERE project = ? AND run_id = ?`, project, runID).Scan(&ended, &host, &caps)
	if errors.Is(err, sql.ErrNoRows) {
		return RunQueue{}, nil
	}
	if err != nil {
		return RunQueue{}, fmt.Errorf("projection: run queued: %w", err)
	}
	q := RunQueue{Queued: ended == 0 && host == ""}
	if q.Caps, q.CapsRecorded, err = readCaps(caps); err != nil {
		return RunQueue{}, fmt.Errorf("projection: run queued: %w", err)
	}
	return q, nil
}
