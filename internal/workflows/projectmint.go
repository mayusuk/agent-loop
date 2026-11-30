package workflows

import (
	"errors"
	"slices"

	enumspb "go.temporal.io/api/enums/v1"
	"go.temporal.io/api/serviceerror"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/workflow"

	"github.com/mayusuk/agent-loop/internal/core"
)

// mint is the UpdateMint handler: the owner's `agent-loop mint` (FR-9
// AC1). It checks that the minter is enabled and MintAllowed against the
// project's planning state, then starts the MintWorkflow with the last
// mint's plan to continue. A start Temporal refuses for a running
// mint/<project> is minter_running (FR-9 AC6, work plan #158 D1, D4). It
// never starts a mint by itself: only this handler starts one (D5).
func (p *projectWF) mint(ctx workflow.Context) (MintReply, error) {
	id := MintWorkflowID(p.cfg.Name)
	if !p.cfg.MintEnabled {
		return MintReply{WorkflowID: id, Refused: ReasonMinterDisabled}, nil
	}
	pp := core.ProjectPlanning{
		Plans:             slices.Clone(p.st.Plans),
		MinterRunning:     p.st.Minting != nil,
		Paused:            p.paused(),
		DailyLimitReached: p.limitReached(workflow.Now(ctx)),
	}
	if ok, why := core.MintAllowed(pp); !ok {
		return MintReply{WorkflowID: id, Refused: why}, nil
	}
	in := MintInput{Settings: p.cfg.Item, WorkflowID: id, Prior: p.st.LastMint}
	in.Settings.Project = p.cfg.Name
	// Marked running before the start, so a second mint while this one
	// starts is refused.
	p.st.Minting = &RunningMint{WorkflowID: id}
	cctx := workflow.WithChildOptions(ctx, workflow.ChildWorkflowOptions{
		WorkflowID:            id,
		TaskQueue:             CoreQueue,
		WorkflowIDReusePolicy: enumspb.WORKFLOW_ID_REUSE_POLICY_ALLOW_DUPLICATE,
		ParentClosePolicy:     enumspb.PARENT_CLOSE_POLICY_ABANDON,
	})
	f := workflow.ExecuteChildWorkflow(cctx, MintWorkflow, in)
	var exec workflow.Execution
	if err := f.GetChildWorkflowExecution().Get(ctx, &exec); err != nil {
		p.st.Minting = nil
		var started *temporal.ChildWorkflowExecutionAlreadyStartedError
		var running *serviceerror.WorkflowExecutionAlreadyStarted
		if errors.As(err, &started) || errors.As(err, &running) {
			return MintReply{WorkflowID: id, Refused: core.ReasonMinterRunning}, nil
		}
		return MintReply{}, err
	}
	// The run is filled in unless the mint already ended (its signal came
	// before the start returned) and freed the minter.
	if m := p.st.Minting; m != nil && m.RunID == "" {
		m.RunID = exec.RunID
	}
	// A mint that fails without telling the project frees the minter when
	// this run sees it end (work plan #158 D4).
	workflow.Go(p.ctx, func(gctx workflow.Context) {
		if err := f.Get(gctx, nil); err != nil {
			workflow.GetLogger(gctx).Error("mint workflow failed", "error", err)
			if m := p.st.Minting; m != nil && m.RunID == exec.RunID {
				p.st.Minting = nil
			}
		}
	})
	return MintReply{WorkflowID: id}, nil
}

// mintEnded records the plan a mint ended with and frees the minter. A
// signal from a run other than the running one is ignored (work plan #158
// D2, D4).
func (p *projectWF) mintEnded(e MintEnded) {
	if m := p.st.Minting; m != nil {
		// A run ID still empty is a start in flight whose mint ended
		// before the start returned.
		if m.RunID != "" && m.RunID != e.RunID {
			return
		}
		p.st.Minting = nil
	}
	pl := e.Plan.Clone()
	if pl.State != core.StatePlanProposed {
		p.st.LastMint = &pl
		return
	}
	p.st.LastMint = nil
	p.st.Plans = slices.DeleteFunc(p.st.Plans, func(x core.PlanState) bool { return x.PlanKey == pl.PlanKey })
	p.st.Plans = append(p.st.Plans, pl)
}
