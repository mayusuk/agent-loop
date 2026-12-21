package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	enumspb "go.temporal.io/api/enums/v1"
	"go.temporal.io/api/serviceerror"
	workflowpb "go.temporal.io/api/workflow/v1"
	"go.temporal.io/api/workflowservice/v1"

	"github.com/mayusuk/agent-loop/internal/projection"
	"github.com/mayusuk/agent-loop/internal/workflows"
)

// PinnedWorkflow is an open item, mint or materialise workflow and the
// build it is pinned to (TECHNICAL-SPEC §6.4 "Build wait").
type PinnedWorkflow struct {
	WorkflowID string
	Type       string // ItemWorkflow, MintWorkflow or MaterialiseWorkflow
	BuildID    string
	// RunID is the run that was described, so a move reads, replays and
	// overrides that run (work plan #530).
	RunID string
}

// pinnedQuery lists the running workflows that are registered as pinned
// (workflows.RegisterWorkflows).
const pinnedQuery = "ExecutionStatus = 'Running' AND WorkflowType IN ('ItemWorkflow', 'MintWorkflow', 'MaterialiseWorkflow')"

// Pinned lists the running item, mint and materialise workflows through
// Temporal's visibility, describes each, and returns those pinned to a
// build in the agent-loop worker deployment (work plan #529 D4). A
// workflow that closed or went away between the list and its describe is
// left out.
func (t TemporalWorkflows) Pinned(ctx context.Context) ([]PinnedWorkflow, error) {
	var out []PinnedWorkflow
	var token []byte
	for {
		resp, err := t.Client.ListWorkflow(ctx, &workflowservice.ListWorkflowExecutionsRequest{Query: pinnedQuery, NextPageToken: token})
		if err != nil {
			return nil, fmt.Errorf("listing pinned workflows: %w", err)
		}
		for _, e := range resp.GetExecutions() {
			id := e.GetExecution().GetWorkflowId()
			d, err := t.Client.DescribeWorkflowExecution(ctx, id, e.GetExecution().GetRunId())
			var nf *serviceerror.NotFound
			switch {
			case errors.As(err, &nf):
				continue
			case err != nil:
				return nil, fmt.Errorf("describing %s: %w", id, err)
			}
			info := d.GetWorkflowExecutionInfo()
			if info.GetStatus() != enumspb.WORKFLOW_EXECUTION_STATUS_RUNNING {
				continue
			}
			if build, ok := pinnedBuild(info.GetVersioningInfo()); ok {
				out = append(out, PinnedWorkflow{WorkflowID: id, Type: e.GetType().GetName(), BuildID: build, RunID: e.GetExecution().GetRunId()})
			}
		}
		if token = resp.GetNextPageToken(); len(token) == 0 {
			return out, nil
		}
	}
}

// pinnedBuild is the build a workflow is pinned to in the agent-loop
// deployment: a pinned override's version first, then the version of a
// workflow whose own behaviour is pinned. An auto-upgrade override, an
// unversioned workflow, one with no version yet (no workflow task
// completed) and one of another deployment aren't pinned here (work plan
// #529 D4).
func pinnedBuild(vi *workflowpb.WorkflowExecutionVersioningInfo) (string, bool) {
	v := vi.GetDeploymentVersion()
	switch o := vi.GetVersioningOverride(); {
	case o.GetPinned() != nil:
		v = o.GetPinned().GetVersion()
	case o.GetAutoUpgrade():
		return "", false
	case vi.GetBehavior() != enumspb.VERSIONING_BEHAVIOR_PINNED:
		return "", false
	}
	if v.GetDeploymentName() != workflows.DeploymentName || v.GetBuildId() == "" {
		return "", false
	}
	return v.GetBuildId(), true
}

// Stranded returns the pinned workflows that wait for their build, sorted
// by workflow ID: the build isn't current (the server's own) and no worker
// of it heartbeated within the health window under any host name. A worker
// that records no build is older than 0.5.0 and may run any build, so
// while one heartbeats nothing is stranded (TECHNICAL-SPEC §6.4 "Build
// wait", work plan #529 D1, D2, D9).
func Stranded(pinned []PinnedWorkflow, hosts []projection.Host, current string, now time.Time) []PinnedWorkflow {
	for _, h := range hosts {
		if h.UnknownBuild(now) {
			return nil
		}
	}
	var out []PinnedWorkflow
	for _, w := range pinned {
		if w.BuildID != current && !slices.ContainsFunc(hosts, func(h projection.Host) bool { return h.RunsBuild(w.BuildID, now) }) {
			out = append(out, w)
		}
	}
	slices.SortFunc(out, func(a, b PinnedWorkflow) int { return cmp.Compare(a.WorkflowID, b.WorkflowID) })
	return out
}

// BuildWait is the board's wait reason for a workflow waiting for a worker
// of its build: build and the build ID, for example build 0.4.0
// (TECHNICAL-SPEC §6.4).
func BuildWait(build string) string { return "build " + build }
