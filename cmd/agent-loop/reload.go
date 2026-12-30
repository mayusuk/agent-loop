package main

import (
	"context"
	"fmt"
	"strings"
	"time"

	"go.temporal.io/sdk/client"

	"github.com/mayusuk/agent-loop/internal/api"
	"github.com/mayusuk/agent-loop/internal/ports"
	"github.com/mayusuk/agent-loop/internal/profile"
	"github.com/mayusuk/agent-loop/internal/secrets"
	"github.com/mayusuk/agent-loop/internal/workflows"
)

// projectStarter is the part of the Temporal client that starts projects and
// lists what runs; tests replace it with a fake.
type projectStarter interface {
	temporalWorkflows
	SignalWithStartWorkflow(ctx context.Context, workflowID, signalName string, signalArg any, options client.StartWorkflowOptions, workflow any, workflowArgs ...any) (client.WorkflowRun, error)
}

// startProject starts the project's workflow with the config, or signals the
// config to the one that runs (TECHNICAL-SPEC §6.2 "Profile changes", #523
// D-a).
func startProject(ctx context.Context, c projectStarter, cfg workflows.ProjectConfig) error {
	id := workflows.ProjectID(cfg.Name)
	_, err := c.SignalWithStartWorkflow(ctx, id, workflows.SignalConfig,
		workflows.ConfigSignal{Config: cfg},
		client.StartWorkflowOptions{ID: id, TaskQueue: workflows.CoreQueue},
		"ProjectWorkflow", workflows.ProjectInput{Config: cfg})
	return err
}

// serverReloader is the server's api.Reloader for `project reload` (FR-12
// AC5, FR-15 AC6, TECHNICAL-SPEC §11 "Project reload").
type serverReloader struct {
	// dep is the deployment config the server started with. A reload reads only
	// the list of projects again (0.7.0 plan D6).
	dep     *profile.Deployment
	backend secrets.Backend
	c       projectStarter
	// clockOffset is the live test clock the server started with, which a
	// reload keeps (work plan #525 D7).
	clockOffset time.Duration
}

var _ api.Reloader = (*serverReloader)(nil)

func (r *serverReloader) Start(ctx context.Context, cfg workflows.ProjectConfig) error {
	return startProject(ctx, r.c, cfg)
}

func (r *serverReloader) Reload(ctx context.Context, name string, loaded bool) (api.Reload, error) {
	dep, err := withProjectsNow(r.dep)
	if err != nil {
		return api.Reload{}, fmt.Errorf("%w: %s", api.ErrConfig, strings.Join(problemLines(err), "; "))
	}
	if _, ok := dep.Projects[name]; !ok {
		ids, err := runningWorkflowIDs(ctx, r.c)
		return api.Reload{Gone: true, Running: projectWorkflowIDs(ids, name)}, err
	}
	lp := &localProject{name: name, dep: dep}
	lp.prof, lp.profErr = profile.LoadProfile(dep.Projects[name].Profile, dep)
	if lp.prof != nil {
		// First of all, so that nothing of a project on another one's
		// repository is read or called (FR-15 AC7).
		if probs := repoProblem(lp); probs != nil {
			return api.Reload{Problems: apiProblems(probs)}, nil
		}
	}
	if lp.prof != nil && !loaded {
		// Before the validation reads the items, which would wait at a
		// password prompt (TECHNICAL-SPEC §7.2 "Unattended commands").
		if err := checkItemTrust(ctx, r.backend, projectSecretNames(lp.prof)); err != nil {
			return api.Reload{Problems: []api.Problem{{Error: true, Code: "secrets_unreadable", Message: err.Error()}}}, nil
		}
	}
	out := api.Reload{Problems: apiProblems(validateProject(ctx, lp))}
	if lp.prof != nil {
		out.Config = serverConfig(name, lp.prof, r.clockOffset)
		out.WorkerSettings = workerSettings(lp.prof)
	}
	return out, nil
}

func apiProblems(probs []ports.Problem) []api.Problem {
	var out []api.Problem
	for _, p := range probs {
		out = append(out, api.Problem{Error: p.Severity == ports.SeverityError, Code: p.Code, Message: p.Message, Hint: p.Hint})
	}
	return out
}

// withProjectsNow is dep with the projects that its file registers now. The
// other settings are dep's: they change on a restart (TECHNICAL-SPEC §6.4,
// §11).
func withProjectsNow(dep *profile.Deployment) (*profile.Deployment, error) {
	now, err := profile.LoadDeployment(dep.Path)
	if err != nil {
		return nil, err
	}
	out := *dep
	out.Projects = now.Projects
	return &out, nil
}
