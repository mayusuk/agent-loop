package api

import (
	"context"
	"errors"
	"strings"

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
func (t TemporalWorkflows) Mint(ctx context.Context, project string) (workflows.MintReply, error) {
	var r workflows.MintReply
	h, err := t.Client.UpdateWorkflow(ctx, client.UpdateWorkflowOptions{
		WorkflowID:   workflows.ProjectID(project),
		UpdateName:   workflows.UpdateMint,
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
