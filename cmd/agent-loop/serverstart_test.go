package main

import (
	"context"
	"os"
	"testing"

	"go.temporal.io/sdk/client"

	"github.com/mayusuk/agent-loop/internal/profile"
	"github.com/mayusuk/agent-loop/internal/workflows"
)

// startClient records the workflow starts server start makes.
type startClient struct {
	client.Client
	signalled []string // "<workflow> <signal> <workflow type>"
	limits    workflows.LimitsSignal
	started   []string // "<workflow> <workflow type>"
	project   workflows.ProjectInput
}

func (c *startClient) SignalWithStartWorkflow(_ context.Context, id, signal string, arg any, opts client.StartWorkflowOptions, wf any, args ...any) (client.WorkflowRun, error) {
	c.signalled = append(c.signalled, id+" "+signal+" "+wf.(string))
	c.limits = arg.(workflows.LimitsSignal)
	if opts.ID != id || opts.TaskQueue != workflows.CoreQueue {
		panic("unexpected start options")
	}
	return nil, nil
}

func (c *startClient) ExecuteWorkflow(_ context.Context, opts client.StartWorkflowOptions, wf any, args ...any) (client.WorkflowRun, error) {
	c.started = append(c.started, opts.ID+" "+wf.(string))
	c.project = args[0].(workflows.ProjectInput)
	return nil, nil
}

// FR-16 AC2, work plan #161 D4: server start signals-with-start the
// deployment workflow with the deployment config's [limits] agent_runs,
// then starts the project workflow with the profile's limits.agent_runs
// and no carried state.
func TestFR16AC2_ServerStartSendsTheDeploymentLimit(t *testing.T) {
	for _, tc := range []struct {
		name   string
		limits string
		want   int
	}{
		{"set", "[limits]\nagent_runs = 3\n", 3},
		{"default", "", profile.DefaultDeploymentAgentRun},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := writeDeployment(t, map[string]string{"widgets": testProfile + "\n[limits]\nagent_runs = 1\n"})
			f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.WriteString(tc.limits); err != nil {
				t.Fatal(err)
			}
			f.Close()
			dep, err := profile.LoadDeployment(path)
			if err != nil {
				t.Fatal(err)
			}
			name, prof, err := onlyProject(dep)
			if err != nil {
				t.Fatal(err)
			}
			var c startClient
			if err := startServerWorkflows(context.Background(), &c, dep, name, projectConfig(name, prof)); err != nil {
				t.Fatal(err)
			}
			if len(c.signalled) != 1 || c.signalled[0] != workflows.DeploymentID+" "+workflows.SignalLimits+" DeploymentWorkflow" || c.limits.AgentRuns != tc.want {
				t.Fatalf("signal-with-start %v with %+v, want the deployment's limits signal with %d", c.signalled, c.limits, tc.want)
			}
			if len(c.started) != 1 || c.started[0] != workflows.ProjectID("widgets")+" ProjectWorkflow" || c.project.State != nil || c.project.Config.AgentRuns != 1 {
				t.Fatalf("starts %v with %+v", c.started, c.project)
			}
		})
	}
}
