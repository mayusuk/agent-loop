package projection

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/mayusuk/agent-loop/internal/core"
)

// MoveOutcome is what server start did with a workflow pinned to another
// build (TECHNICAL-SPEC §6.3 "Upgrades").
type MoveOutcome string

// The move outcomes.
const (
	MoveMoved        MoveOutcome = "moved"
	MoveReplayFailed MoveOutcome = "replay_failed"
)

// The decision log events of a move and a refused move (work plan #530
// D1).
const (
	EventBuildMoved       = "build_moved"
	EventBuildMoveRefused = "build_move_refused"
)

// Move is one move of a workflow to the server's build, or one refused
// because its history didn't replay (work plan #530 D1).
type Move struct {
	WorkflowID string
	RunID      string
	// Project and Item name the decision log the move goes in: the item
	// key of an item workflow, the mint ID of a mint or materialise
	// workflow. With no item, only the move is recorded.
	Project, Item string
	From, To      string // the workflow's build and the server's
	At            time.Time
	Outcome       MoveOutcome
	Event         string // the diverging event of a refused move
	// PinnedTo is set on a refused move whose workflow was moved to the
	// server's build and couldn't be moved back: the build it is still
	// pinned to. It only words the decision; it isn't stored (work plan
	// #530 D8).
	PinnedTo string
}

// RecordMove records m, and reports whether it is new: no move with the
// same workflow run, builds and outcome was recorded before. A repeat
// only updates that row's time and event, so a refusal is notified once per
// workflow run, its build and the server's build (work plan #530 D2), while
// the last move of a run stays known (#704 D1). A new move that names an item
// is also a decision in that item's log, in the same transaction
// (TECHNICAL-SPEC §6.3 "Upgrades", work plan #530 D1): event build_moved
// or build_move_refused, the item's last recorded state as both states,
// and what happened as its action. Its claim is 0, which no workflow uses
// (claims and mint numbers start at 1), numbered after the workflow's
// earlier claim-0 decisions, so it never takes a number the workflow
// writes; the item's board row is left as the workflow wrote it.
func (p *DB) RecordMove(ctx context.Context, m Move) (bool, error) {
	switch {
	case m.WorkflowID == "" || m.From == "" || m.To == "":
		return false, errors.New("projection: record move: no workflow or build")
	case m.At.IsZero():
		return false, errors.New("projection: record move: no time")
	case m.Outcome != MoveMoved && m.Outcome != MoveReplayFailed:
		return false, fmt.Errorf("projection: record move: outcome %q", m.Outcome)
	case m.Item != "" && m.Project == "":
		return false, errors.New("projection: record move: an item with no project")
	}
	fail := func(err error) (bool, error) { return false, fmt.Errorf("projection: record move: %w", err) }
	tx, err := p.db.BeginTx(ctx, nil)
	if err != nil {
		return fail(err)
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `UPDATE workflow_moves SET at = max(at, ?), event = ?
		WHERE workflow_id = ? AND run_id = ? AND from_build = ? AND to_build = ? AND outcome = ?`,
		nanos(m.At), m.Event, m.WorkflowID, m.RunID, m.From, m.To, string(m.Outcome))
	if err != nil {
		return fail(err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fail(err)
	}
	if n > 0 {
		if err := tx.Commit(); err != nil {
			return fail(err)
		}
		return false, nil
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO workflow_moves (workflow_id, run_id, project, item, from_build, to_build, at, outcome, event)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		m.WorkflowID, m.RunID, m.Project, m.Item, m.From, m.To, nanos(m.At), string(m.Outcome), m.Event)
	if err != nil {
		return fail(err)
	}
	if m.Item != "" {
		if err := moveDecision(ctx, tx, m); err != nil {
			return fail(err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fail(err)
	}
	return true, nil
}

// moveDecision writes m as a decision in its item's log (RecordMove).
func moveDecision(ctx context.Context, tx *sql.Tx, m Move) error {
	var state string
	err := tx.QueryRowContext(ctx, `SELECT to_state FROM decisions WHERE project = ? AND item = ?
		ORDER BY at DESC, claim DESC, seq DESC LIMIT 1`, m.Project, m.Item).Scan(&state)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	var seq int64
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(seq), 0) + 1 FROM decisions WHERE workflow_id = ? AND claim = 0`,
		m.WorkflowID).Scan(&seq); err != nil {
		return err
	}
	event, action := EventBuildMoved, fmt.Sprintf("moved from build %s to %s", m.From, m.To)
	if m.Outcome == MoveReplayFailed {
		event, action = EventBuildMoveRefused, fmt.Sprintf("stays on build %s: %s", m.From, m.Event)
		if m.PinnedTo != "" {
			action = fmt.Sprintf("still pinned to build %s, which can't replay it, until it is moved back to %s: %s", m.PinnedTo, m.From, m.Event)
		}
	}
	basis, err := json.Marshal(toBasisJSON(core.Basis{}))
	if err != nil {
		return err
	}
	acts, err := json.Marshal([]string{action})
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO decisions
		(workflow_id, claim, seq, project, item, at, event, from_state, to_state, rule,
		 tracker_state, result_stage, result_run_id, result_outcome, actions)
		VALUES (?, 0, ?, ?, ?, ?, ?, ?, ?, '', ?, '', '', '', ?)`,
		m.WorkflowID, seq, m.Project, m.Item, nanos(m.At), event, state, state, string(basis), string(acts))
	return err
}

// refusedRuns selects the runs that can't move to a build: the last move
// recorded to it was refused. A later move that worked, which a development
// build with the same ID can make, ends the refusal (work plan #704 D1).
const refusedRuns = `SELECT workflow_id, run_id, from_build FROM workflow_moves AS m
	WHERE to_build = ? AND outcome = ? AND NOT EXISTS (SELECT 1 FROM workflow_moves AS n
		WHERE n.workflow_id = m.workflow_id AND n.run_id = m.run_id AND n.to_build = m.to_build
		AND n.outcome = ? AND n.at > m.at)`

// WorkflowRun is one run of a workflow.
type WorkflowRun struct{ WorkflowID, RunID string }

// RefusedRuns returns every run that is recorded as unable to move to the
// server build to, with the build it was last refused from: the work
// that is stuck on that server (TECHNICAL-SPEC §6.3 "Upgrades", work plan #704 D1).
func (p *DB) RefusedRuns(ctx context.Context, to string) (map[WorkflowRun]string, error) {
	rows, err := p.db.QueryContext(ctx, refusedRuns+` ORDER BY at`, to, string(MoveReplayFailed), string(MoveMoved))
	if err != nil {
		return nil, fmt.Errorf("projection: refused moves: %w", err)
	}
	defer rows.Close()
	out := map[WorkflowRun]string{}
	for rows.Next() {
		var r WorkflowRun
		var from string
		if err := rows.Scan(&r.WorkflowID, &r.RunID, &from); err != nil {
			return nil, fmt.Errorf("projection: refused moves: %w", err)
		}
		out[r] = from // the latest refusal wins, as in RefusedFrom
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("projection: refused moves: %w", err)
	}
	return out, nil
}

// RefusedFrom returns the build the last refused move of the run named it was
// refused from, when it was refused for the server build to: a run of
// that workflow listed on to with such a refusal is one server start
// couldn't move back (work plan #530 D8).
func (p *DB) RefusedFrom(ctx context.Context, workflowID, runID, to string) (string, bool, error) {
	var from string
	err := p.db.QueryRowContext(ctx, `SELECT from_build FROM (`+refusedRuns+` AND workflow_id = ? AND run_id = ? ORDER BY at DESC LIMIT 1)`,
		to, string(MoveReplayFailed), string(MoveMoved), workflowID, runID).Scan(&from)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return "", false, nil
	case err != nil:
		return "", false, fmt.Errorf("projection: refused move: %w", err)
	}
	return from, true, nil
}

// LastMoveRefused reports whether the last move recorded of the run named, to
// any server build, was refused. Such a run was stuck on that server, also
// when another build runs now. A build that took it over later ends that (work
// plan #717 D1).
func (p *DB) LastMoveRefused(ctx context.Context, workflowID, runID string) (bool, error) {
	var refused bool
	if err := p.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM workflow_moves AS m
		WHERE workflow_id = ? AND run_id = ? AND outcome = ? AND NOT EXISTS (SELECT 1 FROM workflow_moves AS n
			WHERE n.workflow_id = m.workflow_id AND n.run_id = m.run_id AND n.outcome = ? AND n.at > m.at))`,
		workflowID, runID, string(MoveReplayFailed), string(MoveMoved)).Scan(&refused); err != nil {
		return false, fmt.Errorf("projection: last move: %w", err)
	}
	return refused, nil
}

// Moves returns every recorded move, oldest first.
func (p *DB) Moves(ctx context.Context) ([]Move, error) {
	rows, err := p.db.QueryContext(ctx, `SELECT workflow_id, run_id, project, item, from_build, to_build, at, outcome, event
		FROM workflow_moves ORDER BY at, workflow_id, to_build, outcome`)
	if err != nil {
		return nil, fmt.Errorf("projection: moves: %w", err)
	}
	defer rows.Close()
	var out []Move
	for rows.Next() {
		var m Move
		var at int64
		var outcome string
		if err := rows.Scan(&m.WorkflowID, &m.RunID, &m.Project, &m.Item, &m.From, &m.To, &at, &outcome, &m.Event); err != nil {
			return nil, fmt.Errorf("projection: moves: %w", err)
		}
		m.At, m.Outcome = fromNanos(at), MoveOutcome(outcome)
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("projection: moves: %w", err)
	}
	return out, nil
}
