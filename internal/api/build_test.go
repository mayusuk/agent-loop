package api

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/stretchr/testify/mock"
	commonpb "go.temporal.io/api/common/v1"
	deploymentpb "go.temporal.io/api/deployment/v1"
	enumspb "go.temporal.io/api/enums/v1"
	"go.temporal.io/api/serviceerror"
	workflowpb "go.temporal.io/api/workflow/v1"
	"go.temporal.io/api/workflowservice/v1"
	"go.temporal.io/sdk/mocks"

	"github.com/mayusuk/agent-loop/internal/projection"
	"github.com/mayusuk/agent-loop/internal/workflows"
)

func version(deployment, build string) *deploymentpb.WorkerDeploymentVersion {
	return &deploymentpb.WorkerDeploymentVersion{DeploymentName: deployment, BuildId: build}
}

func described(status enumspb.WorkflowExecutionStatus, vi *workflowpb.WorkflowExecutionVersioningInfo) *workflowservice.DescribeWorkflowExecutionResponse {
	return &workflowservice.DescribeWorkflowExecutionResponse{WorkflowExecutionInfo: &workflowpb.WorkflowExecutionInfo{Status: status, VersioningInfo: vi}}
}

func listed(id, typ string) *workflowpb.WorkflowExecutionInfo {
	return &workflowpb.WorkflowExecutionInfo{
		Execution: &commonpb.WorkflowExecution{WorkflowId: id, RunId: "run-" + id},
		Type:      &commonpb.WorkflowType{Name: typ},
	}
}

// TestFR11AC4_TemporalListsPinnedWorkflowsWithTheirBuild: Pinned lists the
// running item, mint and materialise workflows through visibility, page by
// page, describes each, and returns those pinned in the agent-loop
// deployment with their build: a pinned override's version first, else the
// version of a workflow whose behaviour is pinned (work plan #529 D4).
func TestFR11AC4_TemporalListsPinnedWorkflowsWithTheirBuild(t *testing.T) {
	running := enumspb.WORKFLOW_EXECUTION_STATUS_RUNNING
	pinned := enumspb.VERSIONING_BEHAVIOR_PINNED
	c := &mocks.Client{}
	c.On("ListWorkflow", mock.Anything, mock.MatchedBy(func(r *workflowservice.ListWorkflowExecutionsRequest) bool {
		return len(r.NextPageToken) == 0
	})).Return(&workflowservice.ListWorkflowExecutionsResponse{
		Executions: []*workflowpb.WorkflowExecutionInfo{
			listed("item/p/42", "ItemWorkflow"),
			listed("mint/p", "MintWorkflow"),
			listed("item/p/override", "ItemWorkflow"),
		},
		NextPageToken: []byte("page2"),
	}, nil).Once()
	c.On("ListWorkflow", mock.Anything, mock.MatchedBy(func(r *workflowservice.ListWorkflowExecutionsRequest) bool {
		return string(r.NextPageToken) == "page2"
	})).Return(&workflowservice.ListWorkflowExecutionsResponse{
		Executions: []*workflowpb.WorkflowExecutionInfo{
			listed("plan/p/003-auth", "MaterialiseWorkflow"),
			listed("item/p/unversioned", "ItemWorkflow"),
			listed("item/p/new", "ItemWorkflow"),
			listed("item/p/other", "ItemWorkflow"),
			listed("item/p/auto", "ItemWorkflow"),
			listed("item/p/closed", "ItemWorkflow"),
			listed("item/p/gone", "ItemWorkflow"),
		},
	}, nil).Once()
	describe := func(id string, resp *workflowservice.DescribeWorkflowExecutionResponse, err error) {
		c.On("DescribeWorkflowExecution", mock.Anything, id, "run-"+id).Return(resp, err).Once()
	}
	describe("item/p/42", described(running, &workflowpb.WorkflowExecutionVersioningInfo{Behavior: pinned, DeploymentVersion: version(workflows.DeploymentName, "0.4.0")}), nil)
	describe("mint/p", described(running, &workflowpb.WorkflowExecutionVersioningInfo{Behavior: pinned, DeploymentVersion: version(workflows.DeploymentName, "0.5.0")}), nil)
	describe("item/p/override", described(running, &workflowpb.WorkflowExecutionVersioningInfo{
		Behavior: pinned, DeploymentVersion: version(workflows.DeploymentName, "0.4.0"),
		VersioningOverride: &workflowpb.VersioningOverride{Override: &workflowpb.VersioningOverride_Pinned{Pinned: &workflowpb.VersioningOverride_PinnedOverride{
			Behavior: workflowpb.VersioningOverride_PINNED_OVERRIDE_BEHAVIOR_PINNED, Version: version(workflows.DeploymentName, "0.5.0"),
		}}},
	}), nil)
	describe("plan/p/003-auth", described(running, &workflowpb.WorkflowExecutionVersioningInfo{Behavior: pinned, DeploymentVersion: version(workflows.DeploymentName, "0.4.0")}), nil)
	describe("item/p/unversioned", described(running, nil), nil)
	describe("item/p/new", described(running, &workflowpb.WorkflowExecutionVersioningInfo{Behavior: pinned}), nil)
	describe("item/p/other", described(running, &workflowpb.WorkflowExecutionVersioningInfo{Behavior: pinned, DeploymentVersion: version("elsewhere", "0.4.0")}), nil)
	describe("item/p/auto", described(running, &workflowpb.WorkflowExecutionVersioningInfo{
		Behavior: pinned, DeploymentVersion: version(workflows.DeploymentName, "0.4.0"),
		VersioningOverride: &workflowpb.VersioningOverride{Override: &workflowpb.VersioningOverride_AutoUpgrade{AutoUpgrade: true}},
	}), nil)
	describe("item/p/closed", described(enumspb.WORKFLOW_EXECUTION_STATUS_COMPLETED, &workflowpb.WorkflowExecutionVersioningInfo{Behavior: pinned, DeploymentVersion: version(workflows.DeploymentName, "0.4.0")}), nil)
	describe("item/p/gone", nil, serviceerror.NewNotFound("gone"))

	got, err := TemporalWorkflows{Client: c}.Pinned(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := []PinnedWorkflow{
		{WorkflowID: "item/p/42", Type: "ItemWorkflow", BuildID: "0.4.0", RunID: "run-item/p/42"},
		{WorkflowID: "mint/p", Type: "MintWorkflow", BuildID: "0.5.0", RunID: "run-mint/p"},
		{WorkflowID: "item/p/override", Type: "ItemWorkflow", BuildID: "0.5.0", RunID: "run-item/p/override"},
		{WorkflowID: "plan/p/003-auth", Type: "MaterialiseWorkflow", BuildID: "0.4.0", RunID: "run-plan/p/003-auth"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("pinned:\n got %+v\nwant %+v", got, want)
	}
	c.AssertExpectations(t)
	for _, call := range c.Calls {
		if call.Method != "ListWorkflow" {
			continue
		}
		q := call.Arguments.Get(1).(*workflowservice.ListWorkflowExecutionsRequest).Query
		for _, w := range []string{"ExecutionStatus = 'Running'", "'ItemWorkflow'", "'MintWorkflow'", "'MaterialiseWorkflow'"} {
			if !strings.Contains(q, w) {
				t.Errorf("query %q doesn't contain %s", q, w)
			}
		}
	}
}

// TestFR11AC4_TemporalPinnedFailsWhenTemporalFails: a list or describe
// error is returned, not taken as "nothing pinned" (work plan #529 D5).
func TestFR11AC4_TemporalPinnedFailsWhenTemporalFails(t *testing.T) {
	c := &mocks.Client{}
	c.On("ListWorkflow", mock.Anything, mock.Anything).Return(nil, errors.New("unavailable")).Once()
	if _, err := (TemporalWorkflows{Client: c}).Pinned(context.Background()); err == nil {
		t.Fatal("list error: want an error")
	}
	c = &mocks.Client{}
	c.On("ListWorkflow", mock.Anything, mock.Anything).Return(&workflowservice.ListWorkflowExecutionsResponse{
		Executions: []*workflowpb.WorkflowExecutionInfo{listed("item/p/42", "ItemWorkflow")},
	}, nil).Once()
	c.On("DescribeWorkflowExecution", mock.Anything, "item/p/42", "run-item/p/42").Return(nil, errors.New("unavailable")).Once()
	if _, err := (TemporalWorkflows{Client: c}).Pinned(context.Background()); err == nil {
		t.Fatal("describe error: want an error")
	}
}

// TestFR11AC4_StrandedWorkflows: a workflow waits for a build when it is
// pinned to another one than the server's own, whatever workers run: none of
// them runs workflows (#704). One whose move to the server's build was
// refused needs the owner, and when it couldn't be moved back it waits all
// the same, for the build it came from. A refusal of an earlier run says
// nothing about the one that runs now.
func TestFR11AC4_StrandedWorkflows(t *testing.T) {
	pin := func(id, build string) PinnedWorkflow {
		return PinnedWorkflow{WorkflowID: id, Type: "ItemWorkflow", BuildID: build, RunID: "run-" + id}
	}
	pinned := []PinnedWorkflow{pin("item/p/9", "0.3.0"), pin("item/p/42", "0.4.0"), pin("item/p/7", "0.5.0"), pin("item/p/8", "0.5.0"), pin("item/p/1", "0.5.0")}
	refused := map[projection.WorkflowRun]string{
		{WorkflowID: "item/p/42", RunID: "run-item/p/42"}: "0.4.0",
		{WorkflowID: "item/p/8", RunID: "run-item/p/8"}:   "0.4.1",
		{WorkflowID: "item/p/1", RunID: "an earlier run"}: "0.4.0",
	}
	want := []Waiting{{pin("item/p/42", "0.4.0"), true}, {pin("item/p/8", "0.4.1"), true}, {pin("item/p/9", "0.3.0"), false}}
	if got := Stranded(pinned, refused, "0.5.0"); !reflect.DeepEqual(got, want) {
		t.Errorf("stranded\n got %+v\nwant %+v", got, want)
	}
	if got := BuildWait("0.4.0"); got != "build 0.4.0" {
		t.Errorf("wait %q, want build 0.4.0", got)
	}
}

// TestFR12AC5_TemporalRunAndEnd: Run reads the latest run, its status and the
// build it is pinned to. End terminates exactly the run named, and one that
// ended already is no error, so a repeat goes on (#704).
func TestFR12AC5_TemporalRunAndEnd(t *testing.T) {
	ctx := context.Background()
	c := &mocks.Client{}
	d := described(enumspb.WORKFLOW_EXECUTION_STATUS_RUNNING, &workflowpb.WorkflowExecutionVersioningInfo{
		Behavior: enumspb.VERSIONING_BEHAVIOR_PINNED, DeploymentVersion: version(workflows.DeploymentName, "0.4.0")})
	d.WorkflowExecutionInfo.Execution = &commonpb.WorkflowExecution{WorkflowId: "item/p/42", RunId: "r1"}
	c.On("DescribeWorkflowExecution", mock.Anything, "item/p/42", "").Return(d, nil).Once()
	c.On("DescribeWorkflowExecution", mock.Anything, "item/p/43", "").Return(nil, serviceerror.NewNotFound("gone")).Once()
	wf := TemporalWorkflows{Client: c}
	if r, err := wf.Run(ctx, "item/p/42"); err != nil || r != (Run{RunID: "r1", Running: true, BuildID: "0.4.0"}) {
		t.Errorf("run %+v, %v", r, err)
	}
	if _, err := wf.Run(ctx, "item/p/43"); !errors.Is(err, ErrNotRunning) {
		t.Errorf("missing workflow: %v, want ErrNotRunning", err)
	}
	for _, tc := range []struct{ err, want error }{{nil, nil}, {serviceerror.NewNotFound("already completed"), nil}, {errUnavailable, errUnavailable}} {
		c.On("TerminateWorkflow", mock.Anything, "item/p/42", "r1", "why").Return(tc.err).Once()
		if err := wf.End(ctx, "item/p/42", "r1", "why"); !errors.Is(err, tc.want) {
			t.Errorf("end with %v: %v, want %v", tc.err, err, tc.want)
		}
	}
	c.AssertExpectations(t)
}

var errUnavailable = errors.New("unavailable")
