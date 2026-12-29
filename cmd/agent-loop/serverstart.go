package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/worker"

	"github.com/mayusuk/agent-loop/internal/api"
	"github.com/mayusuk/agent-loop/internal/notify"
	"github.com/mayusuk/agent-loop/internal/profile"
	"github.com/mayusuk/agent-loop/internal/projection"
	"github.com/mayusuk/agent-loop/internal/secrets"
	"github.com/mayusuk/agent-loop/internal/workflows"
)

// dialTemporal connects to the deployment's Temporal server.
func dialTemporal(dep *profile.Deployment) (client.Client, error) {
	c, err := client.Dial(client.Options{HostPort: dep.Temporal.Address, Namespace: dep.Temporal.Namespace})
	if err != nil {
		return nil, fmt.Errorf("connecting to Temporal at %s (is it running? agent-loop server init starts it): %w", dep.Temporal.Address, err)
	}
	return c, nil
}

// untilSignal returns a context that ends on SIGINT or SIGTERM.
func untilSignal() (context.Context, context.CancelFunc) {
	return signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
}

// setCurrentVersion makes this build the worker deployment's current
// version (TECHNICAL-SPEC §6.3), so new workflows run on it. The version
// exists once this process's worker has polled, so it is retried for a
// while. A queue of the last version with work and no worker of this build
// doesn't stop it: it belongs to a project that no worker can load, or to a
// host that isn't up yet, and its work waits for a worker of this build
// (#680).
func setCurrentVersion(ctx context.Context, c client.Client, buildID string) error {
	h := c.WorkerDeploymentClient().GetHandle(workflows.DeploymentName)
	var err error
	for range 30 {
		if _, err = h.SetCurrentVersion(ctx, client.WorkerDeploymentSetCurrentVersionOptions{BuildID: buildID, IgnoreMissingTaskQueues: true}); err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
	return fmt.Errorf("making build %s the current worker version: %w", buildID, err)
}

// runServerStart runs the server (TECHNICAL-SPEC §3, §11): the workflows on
// the core queue, the deployment and project workflows, and the local API.
// It refuses a second registered project until the workers can serve
// several (#668); serveProjects, which does the rest, has no such limit.
func runServerStart(args []string, stdout, stderr io.Writer) int {
	fl, cfg := newFlags("server start", stderr)
	if fl.Parse(args) != nil || fl.NArg() != 0 {
		return usageErr(stderr, "server start [--config <path>]")
	}
	fail := func(err error) int {
		fmt.Fprintf(stderr, "agent-loop server start: %v\n", err)
		return 1
	}
	dep, err := loadDeployment(*cfg)
	if err != nil {
		return fail(err)
	}
	if err := checkOneProject(dep); err != nil {
		return fail(err)
	}
	// The live test clock, refused unless AGENT_LOOP_LIVE=1, before the
	// server touches anything (TECHNICAL-SPEC §14, #392).
	clockOffset, err := profile.LiveClockOffset(os.Getenv)
	if err != nil {
		return fail(err)
	}
	if clockOffset != 0 {
		fmt.Fprintf(stdout, "live test clock: the project's day is counted %s ahead (%s)\n", clockOffset, profile.LiveClockEnv)
	}
	ctx, stop := untilSignal()
	defer stop()
	return serveProjects(ctx, dep, clockOffset, stdout, stderr)
}

// serveProjects runs the server for every registered project until ctx
// ends. Each project is loaded on its own: one that can't be is skipped and
// shown on the board with its error, and the others run (PRODUCT-SPEC FR-15
// AC5, TECHNICAL-SPEC §11 "Server start"). It returns the exit code, 1 when
// no project loads.
func serveProjects(ctx context.Context, dep *profile.Deployment, clockOffset time.Duration, stdout, stderr io.Writer) int {
	fail := func(err error) int {
		fmt.Fprintf(stderr, "agent-loop server start: %v\n", err)
		return 1
	}
	backend, err := openBackend(dep.Secrets)
	if err != nil {
		return fail(err)
	}
	if w := adHocWarning(ctx, backend); w != "" {
		fmt.Fprintf(stderr, "agent-loop server start: warning: %s\n", w)
	}
	projects, err := loadServerProjects(ctx, dep, backend, clockOffset)
	printSkipped(stderr, projects)
	if err != nil {
		return fail(err)
	}
	// The gateway token belongs to no project, so a stale one stops the
	// server (TECHNICAL-SPEC §7.2 "Unattended commands").
	if dep.API.Gateway.Enabled {
		if gw, err := secrets.ParseRef(dep.API.Gateway.Token); err == nil {
			if err := checkItemTrust(ctx, backend, []string{gw}); err != nil {
				return fail(err)
			}
		}
	}
	loaded := loadedNames(projects)
	if len(loaded) == 0 {
		return fail(errors.New("no registered project could be loaded"))
	}
	db, err := projection.Open(ctx, dep.Projection.Path)
	if err != nil {
		return fail(err)
	}
	defer db.Close()
	var gatewayToken string
	if dep.API.Gateway.Enabled {
		if gatewayToken, err = readSecret(ctx, dep, dep.API.Gateway.Token); err != nil {
			return fail(fmt.Errorf("api.gateway.token: %w", err))
		}
	}
	l, err := api.Listen(dep.API.Socket)
	if err != nil {
		return fail(err)
	}
	c, err := dialTemporal(dep)
	if err != nil {
		l.Close()
		return fail(err)
	}
	defer c.Close()
	// A removed project's workflows must be stopped first, or they would
	// run on this deployment (TECHNICAL-SPEC §6.1 "Project scoping", #477).
	if err := checkNoStrayProjects(ctx, c, dep); err != nil {
		l.Close()
		return fail(err)
	}
	if err := recordSharedQueues(ctx, c, db, time.Now(), stderr); err != nil {
		l.Close()
		return fail(err)
	}

	buildID := resolvedVersion()
	opts := workflows.WorkerOptions(buildID)
	opts.LocalActivityWorkerOnly = true // activities run on workers
	w := worker.New(c, workflows.CoreQueue, opts)
	workflows.RegisterWorkflows(w)
	if err := w.Start(); err != nil {
		l.Close()
		return fail(err)
	}
	defer w.Stop()
	if err := setCurrentVersion(ctx, c, buildID); err != nil {
		l.Close()
		return fail(err)
	}
	// Move the workflows an earlier build left running to this one, before
	// the project workflows start (TECHNICAL-SPEC §6.3 "Upgrades", work plan
	// #530 D6). The worker prints the notifier's warnings, so they aren't
	// repeated here.
	note, _, err := notify.New(dep.Notifiers, notify.Options{})
	if err != nil {
		l.Close()
		return fail(err)
	}
	if err := workflows.MovePinned(ctx, workflows.TemporalMover{Client: c}, db, note, buildID, time.Now, stdout, stderr); err != nil {
		l.Close()
		return fail(err)
	}
	if err := startServerWorkflows(ctx, c, dep, projects); err != nil {
		l.Close()
		return fail(err)
	}

	svc := serverService(dep, projects, api.TemporalWorkflows{Client: c}, db, buildID)
	g := api.NewServer(svc)
	errs := make(chan error, 2)
	go func() { errs <- g.Serve(l) }()
	defer g.GracefulStop()
	if dep.API.Gateway.Enabled {
		gl, err := api.ListenGateway(dep.API.Gateway.Address)
		if err != nil {
			return fail(err)
		}
		hs := &http.Server{Handler: api.Gateway(svc, gatewayToken), ReadHeaderTimeout: 10 * time.Second}
		go func() { errs <- hs.Serve(gl) }()
		defer hs.Close()
		fmt.Fprintf(stdout, "Gateway on http://%s\n", dep.API.Gateway.Address)
	}
	fmt.Fprintf(stdout, "agent-loop server %s: %s, API on %s. Start a worker with agent-loop worker --capabilities agent.\n", buildID, projectsLabel(loaded), dep.API.Socket)
	select {
	case <-ctx.Done():
		return 0
	case err := <-errs:
		if errors.Is(err, http.ErrServerClosed) {
			return 0
		}
		return fail(err)
	}
}

// startServerWorkflows starts the deployment workflow and the workflow of
// each project that loaded, or signals the running ones. Each gets its
// settings as a signal with its start, which also reaches a workflow that is
// already running: the deployment its [limits] agent_runs (work plan #161
// D4), the project the profile's server settings as a config signal
// (TECHNICAL-SPEC §6.2 "Profile changes", #523 D-a). A skipped project's
// workflow is left as it is, because stopping it would lose the state of its
// items (§11 "Server start").
func startServerWorkflows(ctx context.Context, c client.Client, dep *profile.Deployment, projects []serverProject) error {
	_, err := c.SignalWithStartWorkflow(ctx, workflows.DeploymentID, workflows.SignalLimits,
		workflows.LimitsSignal{AgentRuns: dep.Limits.AgentRuns},
		client.StartWorkflowOptions{ID: workflows.DeploymentID, TaskQueue: workflows.CoreQueue},
		"DeploymentWorkflow", workflows.DeploymentState{})
	if err != nil {
		return err
	}
	for _, p := range projects {
		if p.err != nil {
			continue
		}
		id := workflows.ProjectID(p.name)
		if _, err := c.SignalWithStartWorkflow(ctx, id, workflows.SignalConfig,
			workflows.ConfigSignal{Config: p.cfg},
			client.StartWorkflowOptions{ID: id, TaskQueue: workflows.CoreQueue},
			"ProjectWorkflow", workflows.ProjectInput{Config: p.cfg}); err != nil {
			return fmt.Errorf("starting %s: %w", id, err)
		}
	}
	return nil
}

// readSecret reads the secret a reference names from the deployment's
// backend (work plan D2).
func readSecret(ctx context.Context, dep *profile.Deployment, ref string) (string, error) {
	name, err := secrets.ParseRef(ref)
	if err != nil {
		return "", err
	}
	b, err := secrets.Open(dep.Secrets)
	if err != nil {
		return "", err
	}
	v, err := b.Get(ctx, name)
	if err != nil {
		return "", err
	}
	if v = strings.TrimSpace(v); v == "" {
		return "", fmt.Errorf("secret %s is empty", name)
	}
	return v, nil
}
