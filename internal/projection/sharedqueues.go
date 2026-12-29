package projection

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// RecordSharedQueues records the project that owns the shared task queues of
// 0.6.0, or "" for none. Only the first record is kept, so a project that
// starts later never gets them (TECHNICAL-SPEC §6.4 "The shared queues of
// 0.6.0", 0.7.0 plan D2).
func (p *DB) RecordSharedQueues(ctx context.Context, project string, now time.Time) error {
	if _, err := p.db.ExecContext(ctx, `INSERT INTO shared_queues (id, project, recorded_at) VALUES (1, ?, ?)
		ON CONFLICT (id) DO NOTHING`, project, nanos(now)); err != nil {
		return fmt.Errorf("projection: shared queues: %w", err)
	}
	return nil
}

// SharedQueues returns the project that owns the shared task queues of 0.6.0,
// "" for none, and whether a server has recorded it yet.
func (p *DB) SharedQueues(ctx context.Context) (project string, recorded bool, err error) {
	switch err := p.db.QueryRowContext(ctx, `SELECT project FROM shared_queues WHERE id = 1`).Scan(&project); {
	case errors.Is(err, sql.ErrNoRows):
		return "", false, nil
	case err != nil:
		return "", false, fmt.Errorf("projection: shared queues: %w", err)
	}
	return project, true, nil
}
