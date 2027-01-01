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
// never starts a mint by itself: only this handler starts one (D5). After a
// mint whose run was ended, it also looks for what that run left, last of all
// (restart.go).
func (p *projectWF) mint(ctx workflow.Context, req MintRequest) (MintReply, error) {
	id := MintWorkflowID(p.cfg.Name)
	if !p.cfg.MintEnabled {
		return MintReply{WorkflowID: id, Refused: ReasonMinterDisabled}, nil
	}
	if e := req.Ended; e != nil {
		p.lostMint(e.RunID, e.At)
	}
	if why := p.mintRefused(ctx); why != "" {
		return MintReply{WorkflowID: id, Refused: why}, nil
	}
	if p.st.LostMint != nil {
		if r, err := p.afterLostMint(ctx); err != nil || r.Refused != "" {
			r.WorkflowID = id
			return r, err
		}
		// Much can happen while GitHub is asked, such as a pause.
		if why := p.mintRefused(ctx); why != "" {
			return MintReply{WorkflowID: id, Refused: why}, nil
		}
	}
	in := MintInput{Settings: p.cfg.Item, WorkflowID: id, Prior: p.st.LastMint}
	in.Settings.Project = p.cfg.Name
	// Marked running before the start, for the board and the reason; a
	// second start meanwhile is refused by the workflow ID. A refused
	// start puts back what was there.
	prev := p.st.Minting
	mine := &RunningMint{WorkflowID: id}
	p.st.Minting = mine
	cctx := workflow.WithChildOptions(ctx, workflow.ChildWorkflowOptions{
		WorkflowID:            id,
		TaskQueue:             CoreQueue,
		WorkflowIDReusePolicy: enumspb.WORKFLOW_ID_REUSE_POLICY_ALLOW_DUPLICATE,
		ParentClosePolicy:     enumspb.PARENT_CLOSE_POLICY_ABANDON,
	})
	f := workflow.ExecuteChildWorkflow(cctx, MintWorkflow, in)
	var exec workflow.Execution
	if err := f.GetChildWorkflowExecution().Get(ctx, &exec); err != nil {
		p.st.Minting = prev
		var started *temporal.ChildWorkflowExecutionAlreadyStartedError
		var running *serviceerror.WorkflowExecutionAlreadyStarted
		if errors.As(err, &started) || errors.As(err, &running) {
			return MintReply{WorkflowID: id, Refused: core.ReasonMinterRunning}, nil
		}
		return MintReply{}, err
	}
	// This start's mark gets its run, even while another mint Update's
	// start holds the flag; a mint that already ended (its signal came
	// before the start returned) has freed it.
	mine.RunID = exec.RunID
	p.st.LostMint = nil
	// A mint that ends without telling the project, failed or not, frees
	// the minter when this run sees it end (work plan #158 D4).
	workflow.Go(p.ctx, func(gctx workflow.Context) {
		if err := f.Get(gctx, nil); err != nil {
			workflow.GetLogger(gctx).Error("mint workflow failed", "error", err)
		}
		if m := p.st.Minting; m != nil && m.RunID == exec.RunID {
			p.st.Minting = nil
			p.childEnded.Send(gctx, id)
		}
	})
	return MintReply{WorkflowID: id}, nil
}

// mintRefused is why MintAllowed refuses a mint now, or "".
func (p *projectWF) mintRefused(ctx workflow.Context) core.Reason {
	pp := core.ProjectPlanning{
		Plans:             slices.Clone(p.st.Plans),
		MinterRunning:     p.st.Minting != nil,
		Paused:            p.paused(),
		DailyLimitReached: p.limitReached(workflow.Now(ctx)),
	}
	ok, why := core.MintAllowed(pp)
	if ok {
		return ""
	}
	// The minter flag may outlive its mint: a mint terminated, timed
	// out or whose mint_ended signal was lost after this project
	// continued as new never clears it. When the flag is the only
	// reason, the start asks Temporal: the workflow ID refuses
	// it while mint/<project> really runs (work plan #158 D4).
	pp.MinterRunning = false
	if again, _ := core.MintAllowed(pp); why == core.ReasonMinterRunning && again {
		return ""
	}
	return why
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
	// The ended mint's slot and wait are free (work plan #161).
	p.workflowEnded(e.WorkflowID)
	pl := e.Plan.Clone()
	if pl.State != core.StatePlanProposed {
		p.st.LastMint = &pl
		return
	}
	p.st.LastMint = nil
	p.st.Plans = slices.DeleteFunc(p.st.Plans, func(x core.PlanState) bool { return x.PlanKey == pl.PlanKey })
	p.st.Plans = append(p.st.Plans, pl)
}

// openProposals are the proposals of the plans in plan_proposed, whose
// closes the poll reports (work plan #158 D11).
func (p *projectWF) openProposals() []string {
	var out []string
	for _, pl := range p.st.Plans {
		if pl.State == core.StatePlanProposed && pl.Proposal != "" {
			out = append(out, pl.Proposal)
		}
	}
	return out
}

// proposalClosed decides a close without merging of a proposed plan's
// proposal with DecidePlan (FR-12 AC4, #155 D5). A close by a human
// rejects the plan: the decision and the plans row record plan_rejected,
// and the plan leaves the planning state, so mint is allowed again. A close
// by one of the three identities changes nothing but the decision log.
// The RecordPlan record on the proposal is T6/T7's (#155 D12, work plan
// #158 D11).
func (p *projectWF) proposalClosed(e core.ChangeClosed) {
	i := slices.IndexFunc(p.st.Plans, func(x core.PlanState) bool { return x.Proposal == e.Change })
	if i < 0 {
		return
	}
	s, actions := core.DecidePlan(p.st.Plans[i], e, p.cfg.Item.Policy)
	ctx := p.coreCtx()
	for _, a := range actions {
		if rd, ok := a.(core.RecordDecision); ok {
			p.logErr(workflow.ExecuteActivity(ctx, acts.RecordPlanDecision, PlanDecisionRequest{Plan: s, Record: rd.Record}).Get(ctx, nil))
		}
	}
	if s.State == core.StatePlanRejected {
		p.st.Plans = slices.Delete(p.st.Plans, i, i+1)
		return
	}
	p.st.Plans[i] = s
}
