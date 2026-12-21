package projection

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// MoveOutcome is what server start did with a workflow pinned to another
// build (TECHNICAL-SPEC §6.3 "Upgrades").
type MoveOutcome string

// The move outcomes.
const (
	MoveMoved        MoveOutcome = "moved"
	MoveReplayFailed MoveOutcome = "replay_failed"
)

// Move is one move of a workflow to the server's build, or one refused
// because its history didn't replay (work plan #530 D1).
type Move struct {
	WorkflowID string
	RunID      string
	From, To   string // the workflow's build and the server's
	At         time.Time
	Outcome    MoveOutcome
	Event      string // the diverging event of a refused move
}

// RecordMove records m, and reports whether it is new: no move with the
// same workflow, builds and outcome was recorded before. A repeat keeps
// the first row, so a refusal is notified once per workflow, its build and
// the server's build (work plan #530 D2).
func (p *DB) RecordMove(ctx context.Context, m Move) (bool, error) {
	switch {
	case m.WorkflowID == "" || m.From == "" || m.To == "":
		return false, errors.New("projection: record move: no workflow or build")
	case m.At.IsZero():
		return false, errors.New("projection: record move: no time")
	case m.Outcome != MoveMoved && m.Outcome != MoveReplayFailed:
		return false, fmt.Errorf("projection: record move: outcome %q", m.Outcome)
	}
	res, err := p.db.ExecContext(ctx, `INSERT INTO workflow_moves (workflow_id, run_id, from_build, to_build, at, outcome, event)
		VALUES (?, ?, ?, ?, ?, ?, ?) ON CONFLICT (workflow_id, from_build, to_build, outcome) DO NOTHING`,
		m.WorkflowID, m.RunID, m.From, m.To, nanos(m.At), string(m.Outcome), m.Event)
	if err != nil {
		return false, fmt.Errorf("projection: record move: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("projection: record move: %w", err)
	}
	return n > 0, nil
}

// Moves returns every recorded move, oldest first.
func (p *DB) Moves(ctx context.Context) ([]Move, error) {
	rows, err := p.db.QueryContext(ctx, `SELECT workflow_id, run_id, from_build, to_build, at, outcome, event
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
		if err := rows.Scan(&m.WorkflowID, &m.RunID, &m.From, &m.To, &at, &outcome, &m.Event); err != nil {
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
