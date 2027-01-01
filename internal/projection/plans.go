package projection

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/mayusuk/agent-loop/internal/core"
)

// PlanRow is a mint's row in the plans table (TECHNICAL-SPEC §10, work
// plan #158 D6): one row per mint, keyed by project and mint ID.
type PlanRow struct {
	Project  string
	MintID   string
	PlanKey  string
	State    core.State
	Proposal string
	Items    []string
	// Reason is the escalation or refusal reason, if any.
	Reason    string
	UpdatedAt time.Time
	// Labelled are the task items materialise finished (FR-17 AC8), and Seen
	// is the plan version its workflow had seen, as JSON. Both are for a
	// project that is set up again (work plan #705 D10), and are empty in a
	// row a build before 0.7.0 wrote.
	Labelled []string
	Seen     string
	// Seq is the number of the decision that wrote the row. Plans sets it;
	// RecordPlanDecision takes it from the decision.
	Seq int
}

// PlanDecision is one DecidePlan decision and the mint's plan row after it.
// The decision is stored with workflow ID WorkflowID (mint/<project>), the
// mint number as its claim and the mint ID as its item (work plan #158 D6).
type PlanDecision struct {
	WorkflowID string
	MintNumber int
	Record     core.DecisionRecord
	Plan       PlanRow
}

func (d PlanDecision) validate() error {
	switch {
	case d.WorkflowID == "":
		return errors.New("no workflow ID")
	case d.MintNumber < 1:
		return errors.New("no mint number")
	case d.Plan.Project == "" || d.Plan.MintID == "":
		return errors.New("no project or mint ID")
	case d.Record.Event == "" || d.Record.At.IsZero() || d.Record.Seq <= 0:
		return errors.New("no event, time or decision number")
	}
	return nil
}

// RecordPlanDecision writes one planning decision and the mint's plan row
// in one transaction. A retry of the same decision changes nothing, and the
// row only moves forward (a later decision number).
func (p *DB) RecordPlanDecision(ctx context.Context, d PlanDecision) error {
	if err := d.validate(); err != nil {
		return fmt.Errorf("projection: record plan decision: %w", err)
	}
	var basis []byte
	var err error
	if b := d.Record.Plan; b != nil {
		basis, err = json.Marshal(basisJSON{Proposal: b.Proposal, PlanKey: b.PlanKey, Attempt: b.Attempt,
			BlockingFindings: []string{}, UnclearedManual: []string{}})
	} else {
		basis, err = json.Marshal(toBasisJSON(core.Basis{}))
	}
	if err != nil {
		return fmt.Errorf("projection: record plan decision: %w", err)
	}
	actions := d.Record.Actions
	if actions == nil {
		actions = []string{}
	}
	acts, err := json.Marshal(actions)
	if err != nil {
		return fmt.Errorf("projection: record plan decision: %w", err)
	}
	created, err := json.Marshal(append([]string{}, d.Plan.Items...))
	if err != nil {
		return fmt.Errorf("projection: record plan decision: %w", err)
	}
	labelled, err := json.Marshal(append([]string{}, d.Plan.Labelled...))
	if err != nil {
		return fmt.Errorf("projection: record plan decision: %w", err)
	}
	var rs, rid, ro string
	if r := d.Record.Result; r != nil {
		rs, rid, ro = string(r.Stage), r.RunID, string(r.Outcome)
	}
	at := nanos(d.Record.At)
	tx, err := p.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("projection: record plan decision: %w", err)
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `INSERT INTO decisions
		(workflow_id, claim, seq, project, item, at, event, from_state, to_state, rule,
		 tracker_state, result_stage, result_run_id, result_outcome, actions)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (workflow_id, claim, seq) DO NOTHING`,
		d.WorkflowID, d.MintNumber, d.Record.Seq, d.Plan.Project, d.Plan.MintID, at,
		d.Record.Event, string(d.Record.From), string(d.Record.To), d.Record.Rule,
		string(basis), rs, rid, ro, string(acts))
	if err != nil {
		return fmt.Errorf("projection: record plan decision: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil // already recorded
	}
	pl := d.Plan
	_, err = tx.ExecContext(ctx, `INSERT INTO plans
		(project, mint_id, plan_key, state, proposal, items, labelled, seen, reason, seq, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (project, mint_id) DO UPDATE SET
			plan_key = excluded.plan_key, state = excluded.state, proposal = excluded.proposal,
			items = excluded.items, labelled = excluded.labelled, seen = excluded.seen, reason = excluded.reason, seq = excluded.seq, updated_at = excluded.updated_at
		WHERE excluded.seq > plans.seq`,
		pl.Project, pl.MintID, pl.PlanKey, string(pl.State), pl.Proposal, string(created), string(labelled), pl.Seen, pl.Reason, d.Record.Seq, at)
	if err != nil {
		return fmt.Errorf("projection: record plan decision: %w", err)
	}
	return tx.Commit()
}

// Plans returns a project's plan rows, by mint number (mint-2 before
// mint-10).
func (p *DB) Plans(ctx context.Context, project string) ([]PlanRow, error) {
	rows, err := p.db.QueryContext(ctx, `SELECT mint_id, plan_key, state, proposal, items, labelled, seen, reason, updated_at, seq
		FROM plans WHERE project = ? ORDER BY CAST(substr(mint_id, 6) AS INTEGER), mint_id`, project)
	if err != nil {
		return nil, fmt.Errorf("projection: plans: %w", err)
	}
	defer rows.Close()
	var out []PlanRow
	for rows.Next() {
		r := PlanRow{Project: project}
		var state, items, labelled string
		var at int64
		if err := rows.Scan(&r.MintID, &r.PlanKey, &state, &r.Proposal, &items, &labelled, &r.Seen, &r.Reason, &at, &r.Seq); err != nil {
			return nil, fmt.Errorf("projection: plans: %w", err)
		}
		r.State, r.UpdatedAt = core.State(state), fromNanos(at)
		if err := json.Unmarshal([]byte(items), &r.Items); err != nil {
			return nil, fmt.Errorf("projection: plans: items: %w", err)
		}
		if err := json.Unmarshal([]byte(labelled), &r.Labelled); err != nil {
			return nil, fmt.Errorf("projection: plans: labelled: %w", err)
		}
		if len(r.Labelled) == 0 {
			r.Labelled = nil
		}
		if len(r.Items) == 0 {
			r.Items = nil
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("projection: plans: %w", err)
	}
	return out, nil
}
