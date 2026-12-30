package main

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	enumspb "go.temporal.io/api/enums/v1"
	"go.temporal.io/api/workflowservice/v1"
	"go.temporal.io/sdk/client"

	"github.com/mayusuk/agent-loop/internal/profile"
	"github.com/mayusuk/agent-loop/internal/workflows"
)

// startClient records the workflow starts server start makes. It models
// Temporal for a workflow that keeps running between server starts: a
// start of a running workflow with the USE_EXISTING conflict policy drops
// its input, and a signal-with-start of a running workflow delivers only
// the signal. running is the project config the running project workflow
// has: its start input, then each config signal it received.
type startClient struct {
	client.Client
	signalled []string // "<workflow> <signal> <workflow type>"
	limits    workflows.LimitsSignal
	started   []string // "<workflow> <workflow type>"
	project   workflows.ProjectInput
	running   map[string]workflows.ProjectConfig
	// failOn is the workflow whose start fails.
	failOn string
	// fakeTemporal lists and stops workflows.
	fakeTemporal
}

func (c *startClient) ListWorkflow(ctx context.Context, req *workflowservice.ListWorkflowExecutionsRequest) (*workflowservice.ListWorkflowExecutionsResponse, error) {
	return c.fakeTemporal.ListWorkflow(ctx, req)
}

func (c *startClient) TerminateWorkflow(ctx context.Context, id, run, reason string, details ...any) error {
	return c.fakeTemporal.TerminateWorkflow(ctx, id, run, reason, details...)
}

func (c *startClient) SignalWorkflow(ctx context.Context, id, run, name string, arg any) error {
	return c.fakeTemporal.SignalWorkflow(ctx, id, run, name, arg)
}

func (c *startClient) run(id string, in workflows.ProjectInput) {
	if c.running == nil {
		c.running = map[string]workflows.ProjectConfig{}
	}
	c.started = append(c.started, id+" ProjectWorkflow")
	c.project = in
	c.running[id] = in.Config
}

func (c *startClient) SignalWithStartWorkflow(_ context.Context, id, signal string, arg any, opts client.StartWorkflowOptions, wf any, args ...any) (client.WorkflowRun, error) {
	if id == c.failOn {
		return nil, errors.New("temporal is down")
	}
	c.signalled = append(c.signalled, id+" "+signal+" "+wf.(string))
	if opts.ID != id || opts.TaskQueue != workflows.CoreQueue {
		panic("unexpected start options")
	}
	switch a := arg.(type) {
	case workflows.LimitsSignal:
		c.limits = a
	case workflows.ConfigSignal:
		if _, ok := c.running[id]; !ok {
			c.run(id, args[0].(workflows.ProjectInput))
		}
		c.running[id] = a.Config
	}
	return nil, nil
}

func (c *startClient) ExecuteWorkflow(_ context.Context, opts client.StartWorkflowOptions, wf any, args ...any) (client.WorkflowRun, error) {
	if _, ok := c.running[opts.ID]; ok {
		if opts.WorkflowIDConflictPolicy != enumspb.WORKFLOW_ID_CONFLICT_POLICY_USE_EXISTING {
			panic("start of a running workflow without USE_EXISTING")
		}
		return nil, nil
	}
	c.run(opts.ID, args[0].(workflows.ProjectInput))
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
			var c startClient
			if err := startServerWorkflows(context.Background(), &c, dep, loadServer(t, dep, 0)); err != nil {
				t.Fatal(err)
			}
			if len(c.signalled) == 0 || c.signalled[0] != workflows.DeploymentID+" "+workflows.SignalLimits+" DeploymentWorkflow" || c.limits.AgentRuns != tc.want {
				t.Fatalf("signal-with-start %v with %+v, want the deployment's limits signal with %d", c.signalled, c.limits, tc.want)
			}
			if len(c.started) != 1 || c.started[0] != workflows.ProjectID("widgets")+" ProjectWorkflow" || c.project.State != nil || c.project.Config.AgentRuns != 1 {
				t.Fatalf("starts %v with %+v", c.started, c.project)
			}
		})
	}
}

// Issue #392: the server refuses the live test clock outside a live test,
// before it touches the secrets, Temporal or the API socket.
func TestIssue392_ServerStartRefusesTheTestClockOutsideLiveMode(t *testing.T) {
	cfg := writeDeployment(t, map[string]string{"widgets": testProfile})
	t.Setenv(profile.LiveClockEnv, "23h")
	t.Setenv("AGENT_LOOP_LIVE", "")
	code, _, errs := cli(t, "server", "start", "--config", cfg)
	if code != 1 || !strings.Contains(errs, profile.LiveClockEnv+" is a live-test clock and is refused unless AGENT_LOOP_LIVE=1") {
		t.Fatalf("code %d, stderr %q", code, errs)
	}
}

// Issue #392: the offset reaches the ProjectWorkflow's input.
func TestIssue392_TheClockOffsetIsInTheProjectInput(t *testing.T) {
	path := writeDeployment(t, map[string]string{"widgets": testProfile})
	dep, err := profile.LoadDeployment(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := loadServer(t, dep, 0)[0].cfg.ClockOffset; got != 0 {
		t.Fatalf("a profile alone sets a clock offset: %s", got)
	}
	var c startClient
	if err := startServerWorkflows(context.Background(), &c, dep, loadServer(t, dep, 90*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if c.project.Config.ClockOffset != 90*time.Minute {
		t.Fatalf("project input %+v", c.project.Config)
	}
}

// FR-12 AC5 (profile changes), TECHNICAL-SPEC §6.2, #523 D-a, #524: a
// second server start, after the owner changed the profile, sends the new
// config to the project workflow that is still running from the first.
func TestFR12AC5_ServerRestartSendsTheConfigToTheRunningProject(t *testing.T) {
	path := writeDeployment(t, map[string]string{"widgets": testProfile})
	dep, err := profile.LoadDeployment(path)
	if err != nil {
		t.Fatal(err)
	}
	var c startClient
	projects := loadServer(t, dep, 0)
	first := projects[0].cfg
	if err := startServerWorkflows(context.Background(), &c, dep, projects); err != nil {
		t.Fatal(err)
	}
	second := first
	second.Pick.WIP = first.Pick.WIP + 1
	second.Item.Policy.MaxRounds = first.Item.Policy.MaxRounds + 2
	projects[0].cfg = second
	if err := startServerWorkflows(context.Background(), &c, dep, projects); err != nil {
		t.Fatal(err)
	}
	id := workflows.ProjectID("widgets")
	if len(c.started) != 1 || c.project.State != nil || c.project.Config.Pick.WIP != first.Pick.WIP {
		t.Fatalf("starts %v with %+v, want one start with the first config", c.started, c.project)
	}
	got := c.running[id]
	if got.Pick.WIP != second.Pick.WIP || got.Item.Policy.MaxRounds != second.Item.Policy.MaxRounds {
		t.Fatalf("the running project has wip %d, max_rounds %d; want the second start's %d and %d",
			got.Pick.WIP, got.Item.Policy.MaxRounds, second.Pick.WIP, second.Item.Policy.MaxRounds)
	}
	if want := id + " " + workflows.SignalConfig + " ProjectWorkflow"; c.signalled[len(c.signalled)-1] != want {
		t.Fatalf("signals %v, want the last to be %q", c.signalled, want)
	}
}

// TestFR15AC1_AFailedWorkflowStartStopsTheServer: Temporal belongs to no
// project, so a workflow that can't be started is an error of the server's,
// which names the project's workflow (TECHNICAL-SPEC §11 "Server start").
func TestFR15AC1_AFailedWorkflowStartStopsTheServer(t *testing.T) {
	dep, err := profile.LoadDeployment(writeDeployment(t, map[string]string{"a": cleanProfile, "b": gadgets}))
	if err != nil {
		t.Fatal(err)
	}
	for failOn, want := range map[string]string{
		workflows.DeploymentID: "temporal is down", "project/b": "starting project/b: temporal is down",
	} {
		c := startClient{failOn: failOn}
		if err := startServerWorkflows(context.Background(), &c, dep, loadServer(t, dep, 0)); err == nil || err.Error() != want {
			t.Errorf("%s fails: %v, want %q", failOn, err, want)
		}
	}
}
