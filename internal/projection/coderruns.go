package projection

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/mayusuk/agent-loop/internal/ports"
)

// CoderRuns records one project's coder runs in the coder_runs table: an
// implement or address handler run, or the worker's own base merge
// (TECHNICAL-SPEC §7.3). It implements workflows.CoderRuns, which writes the
// records. Who pushed a head is not read from them (D47).
type CoderRuns struct {
	DB      *DB
	Project string
}

// Started records a coder run's start. A retry with the same run ID
// changes nothing.
func (c CoderRuns) Started(ctx context.Context, item ports.ItemRef, runID string, at time.Time) error {
	switch {
	case c.Project == "" || item == "" || runID == "":
		return errors.New("projection: coder run: needs a project, item and run ID")
	case at.IsZero():
		return errors.New("projection: coder run: no start time")
	}
	_, err := c.DB.db.ExecContext(ctx, `INSERT INTO coder_runs (run_id, project, item, started_at, ended_at, head)
		VALUES (?, ?, ?, ?, 0, '') ON CONFLICT (run_id) DO NOTHING`, runID, c.Project, string(item), nanos(at))
	if err != nil {
		return fmt.Errorf("projection: coder run: %w", err)
	}
	return nil
}

// Ended records a coder run's end and the head it left. A run that was
// never started is ports.ErrNotFound.
func (c CoderRuns) Ended(ctx context.Context, _ ports.ItemRef, runID string, at time.Time, head ports.Commit) error {
	if at.IsZero() {
		return errors.New("projection: coder run: no end time")
	}
	res, err := c.DB.db.ExecContext(ctx, `UPDATE coder_runs SET ended_at = ?, head = ? WHERE run_id = ? AND project = ?`,
		nanos(at), string(head), runID, c.Project)
	if err != nil {
		return fmt.Errorf("projection: coder run: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("projection: coder run %s: %w", runID, ports.ErrNotFound)
	}
	return nil
}
