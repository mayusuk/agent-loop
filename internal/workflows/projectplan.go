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

// watchedPlans are the plans waiting for the owner's fix, whose versions
// the poll reads (FR-17 AC8, work plan #159 D2).
func (p *projectWF) watchedPlans() []string {
	var out []string
	for _, pl := range p.st.Plans {
		if pl.State == core.StateMaterialiseEscalated && pl.PlanKey != "" {
			out = append(out, pl.PlanKey)
		}
	}
	return out
}

// planVersions sends each waiting plan workflow its plan's latest version,
// when it differs from the one last sent; the workflow decides whether it
// is a fix (work plan #159 D2).
func (p *projectWF) planVersions(vs []PlanVersionAt) {
	for _, v := range vs {
		if last, ok := p.planSent[v.PlanKey]; ok && last.Found == v.Version.Found && last.Commit == v.Version.Commit {
			continue
		}
		err := workflow.SignalExternalWorkflow(p.ctx, PlanWorkflowID(p.cfg.Name, v.PlanKey), "", SignalPlanVersion, v.Version).Get(p.ctx, nil)
		if err != nil {
			workflow.GetLogger(p.ctx).Warn("plan workflow not signalled", "plan", v.PlanKey, "error", err)
			continue
		}
		if p.planSent == nil {
			p.planSent = map[string]PlanVersionReport{}
		}
		p.planSent[v.PlanKey] = v.Version
	}
}

// proposalMerged decides a proposal merge with DecidePlan (FR-17 AC1,
// AC8, FR-12 AC4). An owner's merge starts the plan's MaterialiseWorkflow
// with its first run; a non-owner's sends the plan to materialise_escalated,
// whose marker and notification the project writes itself (#155 D6, D11),
// and starts the plan workflow waiting for the owner's fix (work plan #159
// D1).
func (p *projectWF) proposalMerged(e core.ChangeMerged) {
	i := slices.IndexFunc(p.st.Plans, func(x core.PlanState) bool { return x.Proposal == e.Change })
	if i < 0 {
		return
	}
	s, actions := core.DecidePlan(p.st.Plans[i], e, p.cfg.Item.Policy)
	p.st.Plans[i] = s
	seen := PlanSeen{Change: s.Proposal}
	planActions(p.ctx, p.cfg.Name, s, seen, actions, "", PlanWorkflowID(p.cfg.Item.Project, s.PlanKey))
	var run *core.Materialise
	for _, a := range actions {
		if m, ok := a.(core.Materialise); ok {
			run = &m
		}
	}
	if run != nil || s.State == core.StateMaterialiseEscalated {
		_, err := p.startPlan(s, run, seen)
		p.logErr(err)
	}
}

// afterHeartbeat makes a plan workflow wait until a materialise run of a lost
// workflow can't write any more.
func afterHeartbeat(in *MaterialiseInput) { in.Wait = true }

// startPlan starts the plan's MaterialiseWorkflow, plan/<project>/<plan
// key>, which lives until the plan is done or abandoned (TECHNICAL-SPEC
// §6.1). Like an item workflow it outlives the project's run, so it is
// abandoned when that run ends. seen is the plan version seen so far: the
// proposal, for a plan nothing has read yet (work plan #159 D2). started is false when the
// plan's workflow already runs.
func (p *projectWF) startPlan(s core.PlanState, run *core.Materialise, seen PlanSeen, opts ...func(*MaterialiseInput)) (started bool, err error) {
	id := PlanWorkflowID(p.cfg.Name, s.PlanKey)
	in := MaterialiseInput{Settings: p.cfg.Item, WorkflowID: id, Plan: s, Run: run, Seen: seen}
	in.Settings.Project = p.cfg.Name
	for _, o := range opts {
		o(&in)
	}
	cctx := workflow.WithChildOptions(p.ctx, workflow.ChildWorkflowOptions{
		WorkflowID:            id,
		TaskQueue:             CoreQueue,
		WorkflowIDReusePolicy: enumspb.WORKFLOW_ID_REUSE_POLICY_ALLOW_DUPLICATE,
		ParentClosePolicy:     enumspb.PARENT_CLOSE_POLICY_ABANDON,
	})
	f := workflow.ExecuteChildWorkflow(cctx, MaterialiseWorkflow, in)
	if err := f.GetChildWorkflowExecution().Get(p.ctx, nil); err != nil {
		var already *temporal.ChildWorkflowExecutionAlreadyStartedError
		var running *serviceerror.WorkflowExecutionAlreadyStarted
		if errors.As(err, &already) || errors.As(err, &running) {
			return false, nil // that workflow already owns the plan
		}
		return false, err
	}
	workflow.Go(p.ctx, func(ctx workflow.Context) {
		if err := f.Get(ctx, nil); err != nil {
			workflow.GetLogger(ctx).Error("plan workflow failed", "plan", s.PlanKey, "error", err)
		}
	})
	return true, nil
}

// planState updates the project's copy of a plan from its workflow. A plan
// that materialises or waits for the owner stays, so MintAllowed refuses
// with materialise_unfinished; one that ended (materialised; T7: abandoned)
// leaves the planning state, so mint is allowed again (work plan #159 D1).
func (p *projectWF) planState(e PlanUpdate) {
	key := e.Plan.PlanKey
	i := slices.IndexFunc(p.st.Plans, func(x core.PlanState) bool { return x.PlanKey == key })
	if i < 0 {
		return
	}
	switch e.Plan.State {
	case core.StateMaterialising, core.StateMaterialiseEscalated:
		p.st.Plans[i] = e.Plan.Clone()
	default:
		p.st.Plans = slices.Delete(p.st.Plans, i, i+1)
	}
}
