package api

import (
	"context"
	"errors"
	"strings"

	enumspb "go.temporal.io/api/enums/v1"
	"go.temporal.io/api/serviceerror"
	"go.temporal.io/sdk/client"

	"github.com/mayusuk/agent-loop/internal/workflows"
)

// TemporalWorkflows is Workflows over a Temporal client. Signals and
// queries go to each workflow's current run.
type TemporalWorkflows struct {
	Client client.Client
}

var _ Workflows = TemporalWorkflows{}

func notFound(err error) error {
	var nf *serviceerror.NotFound
	if errors.As(err, &nf) {
		return errors.Join(ErrNotRunning, err)
	}
	return err
}

// queryErr is notFound, and ErrStarting for a running workflow that
// hasn't registered its state query yet (work plan #105 D2).
func queryErr(err error) error {
	var qf *serviceerror.QueryFailed
	if errors.As(err, &qf) && strings.Contains(qf.Message, "unknown queryType") {
		return errors.Join(ErrStarting, err)
	}
	return notFound(err)
}

// Signal signals the workflow's current run.
func (t TemporalWorkflows) Signal(ctx context.Context, id, name string, arg any) error {
	return notFound(t.Client.SignalWorkflow(ctx, id, "", name, arg))
}

// Run describes the workflow's latest run.
func (t TemporalWorkflows) Run(ctx context.Context, id string) (Run, error) {
	r, err := workflows.DescribeRun(ctx, t.Client, id)
	return r, notFound(err)
}

// End terminates one run of a workflow. A run that ended already is no
// error, so an End can be repeated.
func (t TemporalWorkflows) End(ctx context.Context, id, runID, reason string) error {
	err := notFound(t.Client.TerminateWorkflow(ctx, id, runID, reason))
	if errors.Is(err, ErrNotRunning) {
		return nil
	}
	return err
}

// TerminationReason reads the reason in the close event of a terminated run.
// For a run that ended in another way it is empty.
func (t TemporalWorkflows) TerminationReason(ctx context.Context, id, runID string) (string, error) {
	it := t.Client.GetWorkflowHistory(ctx, id, runID, false, enumspb.HISTORY_EVENT_FILTER_TYPE_CLOSE_EVENT)
	var reason string
	for it.HasNext() {
		e, err := it.Next()
		if err != nil {
			return "", err
		}
		reason = e.GetWorkflowExecutionTerminatedEventAttributes().GetReason()
	}
	return reason, nil
}

// QueryProject queries the project workflow's state.
func (t TemporalWorkflows) QueryProject(ctx context.Context, project string) (workflows.ProjectView, error) {
	var v workflows.ProjectView
	enc, err := t.Client.QueryWorkflow(ctx, workflows.ProjectID(project), "", workflows.QueryState)
	if err != nil {
		return v, queryErr(err)
	}
	return v, enc.Get(&v)
}

// Mint sends the mint Update to the project's workflow and waits for its
// answer (work plan #158 D1).
func (t TemporalWorkflows) Mint(ctx context.Context, project string, req workflows.MintRequest) (workflows.MintReply, error) {
	var r workflows.MintReply
	h, err := t.Client.UpdateWorkflow(ctx, client.UpdateWorkflowOptions{
		WorkflowID:   workflows.ProjectID(project),
		UpdateName:   workflows.UpdateMint,
		Args:         []any{req},
		WaitForStage: client.WorkflowUpdateStageCompleted,
	})
	if err != nil {
		return r, notFound(err)
	}
	return r, h.Get(ctx, &r)
}

// PlanAbandon sends the abandon Update to the plan's workflow and waits for
// its answer (work plan #160 D1).
func (t TemporalWorkflows) PlanAbandon(ctx context.Context, project, plan string) (workflows.PlanAbandonReply, error) {
	var r workflows.PlanAbandonReply
	h, err := t.Client.UpdateWorkflow(ctx, client.UpdateWorkflowOptions{
		WorkflowID:   workflows.PlanWorkflowID(project, plan),
		UpdateName:   workflows.UpdatePlanAbandon,
		WaitForStage: client.WorkflowUpdateStageCompleted,
	})
	if err != nil {
		return r, notFound(err)
	}
	return r, h.Get(ctx, &r)
}

// QueryDeployment queries the deployment workflow's state.
func (t TemporalWorkflows) QueryDeployment(ctx context.Context) (workflows.DeploymentState, error) {
	var v workflows.DeploymentState
	enc, err := t.Client.QueryWorkflow(ctx, workflows.DeploymentID, "", workflows.QueryState)
	if err != nil {
		return v, queryErr(err)
	}
	return v, enc.Get(&v)
}
