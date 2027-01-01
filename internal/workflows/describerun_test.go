package workflows

import (
	"context"
	"testing"
	"time"

	commonpb "go.temporal.io/api/common/v1"
	enumspb "go.temporal.io/api/enums/v1"
	workflowpb "go.temporal.io/api/workflow/v1"
	"go.temporal.io/api/workflowservice/v1"
	"go.temporal.io/sdk/client"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// describer is a Temporal client that only describes one run.
type describer struct {
	client.Client
	info *workflowpb.WorkflowExecutionInfo
}

func (d describer) DescribeWorkflowExecution(context.Context, string, string) (*workflowservice.DescribeWorkflowExecutionResponse, error) {
	return &workflowservice.DescribeWorkflowExecutionResponse{WorkflowExecutionInfo: d.info}, nil
}

// TestFR12AC5_DescribeRunTellsHowItEnded (#704 D9): only a run that was ended
// from outside counts as terminated, with the time of it.
func TestFR12AC5_DescribeRunTellsHowItEnded(t *testing.T) {
	at := time.Date(2026, 12, 31, 20, 0, 0, 0, time.UTC)
	for status, want := range map[enumspb.WorkflowExecutionStatus]RunInfo{
		enumspb.WORKFLOW_EXECUTION_STATUS_RUNNING:    {RunID: "r", Running: true},
		enumspb.WORKFLOW_EXECUTION_STATUS_COMPLETED:  {RunID: "r", Closed: at},
		enumspb.WORKFLOW_EXECUTION_STATUS_FAILED:     {RunID: "r", Closed: at},
		enumspb.WORKFLOW_EXECUTION_STATUS_TERMINATED: {RunID: "r", Terminated: true, Closed: at},
	} {
		info := &workflowpb.WorkflowExecutionInfo{Execution: &commonpb.WorkflowExecution{RunId: "r"}, Status: status}
		if !want.Running {
			info.CloseTime = timestamppb.New(at)
		}
		if got, err := DescribeRun(context.Background(), describer{info: info}, "mint/p"); err != nil || got != want {
			t.Errorf("%s: %+v, %v, want %+v", status, got, err, want)
		}
	}
}
