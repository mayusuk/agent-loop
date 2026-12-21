package api

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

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

// TestFR11AC4_StrandedWorkflows: a workflow waits for its build when the
// build isn't the server's own and no worker of it heartbeated within a
// minute, under any host name. A worker that records no build (older than
// 0.5.0) may run any build, and a build last seen over a minute ago runs
// nowhere (work plan #529 D1, D2, D9).
func TestFR11AC4_StrandedWorkflows(t *testing.T) {
	now := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	recent, old := now.Add(-10*time.Second), now.Add(-2*time.Minute)
	pinned := []PinnedWorkflow{
		{WorkflowID: "item/p/9", Type: "ItemWorkflow", BuildID: "0.3.0"},
		{WorkflowID: "item/p/42", Type: "ItemWorkflow", BuildID: "0.4.0"},
		{WorkflowID: "item/p/7", Type: "ItemWorkflow", BuildID: "0.5.0"},
		{WorkflowID: "mint/p", Type: "MintWorkflow", BuildID: "0.4.1"},
	}
	host := func(name string, builds map[string]time.Time, unknown time.Time) projection.Host {
		return projection.Host{Name: name, Capabilities: []string{"agent"}, LastSeen: recent, Builds: builds, UnknownBuildSeen: unknown}
	}
	for _, tc := range []struct {
		name  string
		hosts []projection.Host
		want  []string
	}{
		{"only current-build hosts", []projection.Host{host("mac", map[string]time.Time{"0.5.0": recent, "0.4.0": old}, time.Time{})}, []string{"item/p/42", "item/p/9", "mint/p"}},
		{"no hosts", nil, []string{"item/p/42", "item/p/9", "mint/p"}},
		{"a 0.4.1 worker on another host", []projection.Host{host("mac", map[string]time.Time{"0.5.0": recent}, time.Time{}), host("box", map[string]time.Time{"0.4.1": recent}, time.Time{})}, []string{"item/p/42", "item/p/9"}},
		{"0.4.0 and 0.5.0 under one name", []projection.Host{host("mac", map[string]time.Time{"0.5.0": recent, "0.4.0": recent}, time.Time{})}, []string{"item/p/9", "mint/p"}},
		{"a worker of unknown build", []projection.Host{host("mac", map[string]time.Time{"0.5.0": recent}, recent)}, nil},
		{"a worker of unknown build that stopped", []projection.Host{host("mac", map[string]time.Time{"0.5.0": recent}, old)}, []string{"item/p/42", "item/p/9", "mint/p"}},
	} {
		var got []string
		for _, w := range Stranded(pinned, tc.hosts, "0.5.0", now) {
			got = append(got, w.WorkflowID)
		}
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: stranded %v, want %v", tc.name, got, tc.want)
		}
	}
	if got := BuildWait("0.4.0"); got != "build 0.4.0" {
		t.Errorf("wait %q, want build 0.4.0", got)
	}
}
