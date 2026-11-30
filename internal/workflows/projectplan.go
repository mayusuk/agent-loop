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

// watchedPlans are the plans waiting for the owner's fix, whose changes
// the poll reports (FR-17 AC8, work plan #159 D2).
func (p *projectWF) watchedPlans() []PlanWatch {
	var out []PlanWatch
	for _, pl := range p.st.Plans {
		if pl.State == core.StateMaterialiseEscalated && pl.PlanKey != "" {
			out = append(out, PlanWatch{PlanKey: pl.PlanKey, Seen: p.st.PlanSeen[pl.PlanKey]})
		}
	}
	return out
}

// planEvent decides a proposal merge or a plan fix with DecidePlan (FR-17
// AC1, AC8, FR-12 AC4). An owner's merge starts MaterialiseWorkflow; a
// non-owner's sends the plan to, or keeps it in, materialise_escalated,
// whose marker and notification the project writes itself (#155 D6, D11).
// A merged change to a plan in any other state starts nothing (D33).
func (p *projectWF) planEvent(e PlanEvent) {
	i := -1
	var ev core.Event
	switch {
	case e.Merged != nil:
		i = slices.IndexFunc(p.st.Plans, func(x core.PlanState) bool { return x.Proposal == e.Merged.Change })
		ev = *e.Merged
	default:
		i = slices.IndexFunc(p.st.Plans, func(x core.PlanState) bool { return x.PlanKey == e.PlanKey })
		if e.Fix != nil {
			ev = *e.Fix
		}
	}
	if i < 0 {
		return
	}
	key := p.st.Plans[i].PlanKey
	if e.Commit != "" && key != "" {
		if p.st.PlanSeen == nil {
			p.st.PlanSeen = map[string]string{}
		}
		p.st.PlanSeen[key] = e.Commit
	}
	if ev == nil {
		return
	}
	s, actions := core.DecidePlan(p.st.Plans[i], ev, p.cfg.Item.Policy)
	p.st.Plans[i] = s
	planActions(p.ctx, s, actions, "")
	for _, a := range actions {
		if m, ok := a.(core.Materialise); ok {
			p.logErr(p.startMaterialise(s, m))
		}
	}
}

// startMaterialise starts the plan's MaterialiseWorkflow, plan/<project>/
// <plan key>, for one materialise run. Like an item workflow it outlives
// the project's run, so it is abandoned when that run ends.
func (p *projectWF) startMaterialise(s core.PlanState, m core.Materialise) error {
	id := PlanWorkflowID(p.cfg.Name, s.PlanKey)
	in := MaterialiseInput{Settings: p.cfg.Item, WorkflowID: id, Plan: s, Run: m}
	in.Settings.Project = p.cfg.Name
	cctx := workflow.WithChildOptions(p.ctx, workflow.ChildWorkflowOptions{
		WorkflowID:            id,
		TaskQueue:             CoreQueue,
		WorkflowIDReusePolicy: enumspb.WORKFLOW_ID_REUSE_POLICY_ALLOW_DUPLICATE,
		ParentClosePolicy:     enumspb.PARENT_CLOSE_POLICY_ABANDON,
	})
	f := workflow.ExecuteChildWorkflow(cctx, MaterialiseWorkflow, in)
	if err := f.GetChildWorkflowExecution().Get(p.ctx, nil); err != nil {
		var started *temporal.ChildWorkflowExecutionAlreadyStartedError
		var running *serviceerror.WorkflowExecutionAlreadyStarted
		if errors.As(err, &started) || errors.As(err, &running) {
			return nil // that run reports its end
		}
		return err
	}
	workflow.Go(p.ctx, func(ctx workflow.Context) {
		if err := f.Get(ctx, nil); err != nil {
			workflow.GetLogger(ctx).Error("materialise workflow failed", "plan", s.PlanKey, "error", err)
		}
	})
	return nil
}

// planEnded records the plan state a materialise run ended with and the
// plan commit it read. A materialised plan leaves the planning state, so
// mint is allowed again; one in materialise_escalated stays, watched for
// the owner's fix (work plan #159 D1, D2).
func (p *projectWF) planEnded(e PlanEnded) {
	key := e.Plan.PlanKey
	i := slices.IndexFunc(p.st.Plans, func(x core.PlanState) bool { return x.PlanKey == key })
	if i < 0 {
		return
	}
	if e.Commit != "" {
		if p.st.PlanSeen == nil {
			p.st.PlanSeen = map[string]string{}
		}
		p.st.PlanSeen[key] = e.Commit
	}
	switch e.Plan.State {
	case core.StateMaterialising, core.StateMaterialiseEscalated:
		p.st.Plans[i] = e.Plan.Clone()
	default:
		p.st.Plans = slices.Delete(p.st.Plans, i, i+1)
		delete(p.st.PlanSeen, key)
	}
}
