package main

import (
	"context"
	"crypto/rand"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	enumspb "go.temporal.io/api/enums/v1"
	"go.temporal.io/api/serviceerror"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/worker"

	"github.com/mayusuk/agent-loop/internal/profile"
	"github.com/mayusuk/agent-loop/internal/projection"
	"github.com/mayusuk/agent-loop/internal/runners"
	"github.com/mayusuk/agent-loop/internal/workflows"
)

// parseCapabilities splits a comma-separated capability list, dropping
// empty entries and duplicates, sorted.
func parseCapabilities(s string) []string {
	var out []string
	for _, c := range strings.Split(s, ",") {
		if c = strings.TrimSpace(c); c != "" && !slices.Contains(out, c) {
			out = append(out, c)
		}
	}
	slices.Sort(out)
	return out
}

// dockerCapability is the docker capability's name (TECHNICAL-SPEC §7.2).
const dockerCapability = "docker"

// withDocker adds the docker capability to caps when the Docker daemon
// answers, and refuses caps that name it when the daemon doesn't, so only
// a host that can run containers polls a docker stage's queue (FR-14 AC2,
// work plan #164 D9). The result is sorted.
func withDocker(caps []string, reachable func() bool) ([]string, error) {
	listed := slices.Contains(caps, dockerCapability)
	switch up := reachable(); {
	case up && !listed:
		caps = append(slices.Clone(caps), dockerCapability)
		slices.Sort(caps)
	case !up && listed:
		return nil, errors.New("--capabilities names docker, but the Docker daemon doesn't answer `docker version`: start Docker or drop docker from --capabilities")
	}
	return caps, nil
}

// onHost tells the activities which host they run on, which the board shows on
// the stage runs it takes, and whether it has no docker: they then hand back a
// run that needs it (PRODUCT-SPEC FR-14 AC5).
func onHost(acts *workflows.Activities, host string, caps []string) {
	acts.HostName, acts.NoDocker = host, !slices.Contains(caps, dockerCapability)
}

// workerName is the worker's host name: --name, trimmed, or the OS host
// name when --name isn't given (plan D3). An empty name is an error (work
// plan #162 D1).
func workerName(flag string, given bool, osHost func() (string, error)) (string, error) {
	if given {
		if n := strings.TrimSpace(flag); n != "" {
			return n, nil
		}
		return "", errors.New("--name is empty")
	}
	n, err := osHost()
	if n = strings.TrimSpace(n); err != nil || n == "" {
		return "", fmt.Errorf("can't read the OS host name (%v): name this host with --name", err)
	}
	return n, nil
}

// heartbeatInterval is how often a worker records itself in the hosts
// table; a host is unhealthy after projection.HostHealthWindow without one
// (work plan #162 D2). A test of the whole command shortens it.
var heartbeatInterval = 15 * time.Second

// hostStore is the projection's hosts table.
type hostStore interface {
	ClaimHost(ctx context.Context, h projection.Host, now time.Time) (bool, projection.Host, error)
}

// workerID tells this worker process from others that share its host name
// (TECHNICAL-SPEC §10 `hosts`).
var workerID = rand.Text()

// projectLoads is the projects of a worker, by name.
type projectLoads map[string]projectLoad

// projectLoad is why the worker couldn't load a project, or, for one it
// serves, the hash of the worker settings it opened it with.
type projectLoad struct{ reason, settings string }

// recordHost records the worker's name, capabilities, build, projects and
// heartbeat at now, keeping the host's last check (FR-11 AC4, FR-14 AC1). The build
// is this binary's release version, for the board's build wait
// (TECHNICAL-SPEC §6.4). It refuses,
// writing nothing, when a healthy host already uses the name with other
// capabilities: one name is one host (plan D3), so two workers with it
// must poll the same queues, or the board would switch between their
// capability sets (work plan #162 D7). The check and the write are one
// conditional write, so two workers that start at the same moment can't
// both pass it.
func recordHost(ctx context.Context, db hostStore, name string, caps []string, loads projectLoads, now time.Time) error {
	h := projection.Host{Name: name, Capabilities: caps, BuildID: resolvedVersion(), LastSeen: now, Worker: workerID, Projects: map[string]projection.HostProject{}}
	for project, l := range loads {
		if l.reason == "" {
			h.Projects[project] = projection.HostProject{Served: now, Settings: l.settings}
		} else {
			h.Projects[project] = projection.HostProject{Failed: now, Reason: l.reason}
		}
	}
	ok, holder, err := db.ClaimHost(ctx, h, now)
	if err != nil {
		return err
	}
	if !ok {
		return nameTakenError{name: name, holder: holder.Capabilities}
	}
	return nil
}

// nameTakenError is recordHost's refusal: a healthy host already uses the
// name with other capabilities.
type nameTakenError struct {
	name   string
	holder []string
}

func (e nameTakenError) Error() string {
	return fmt.Sprintf("host %s is already running with capabilities %s: give this worker another --name, or stop that worker and wait until the board shows it unhealthy",
		e.name, strings.Join(e.holder, ","))
}

// runWorker runs the activities of every registered project that it can open
// (PRODUCT-SPEC FR-15 AC5, TECHNICAL-SPEC §3, §6.4): each project's on that
// project's core queue and on every stage queue of it that the capabilities
// cover.
func runWorker(args []string, stdout, stderr io.Writer) int {
	const usage = "worker --capabilities <list> [--name <name>] [--config <path>]"
	fl, cfg := newFlags("worker", stderr)
	capList := fl.String("capabilities", "", "comma-separated capabilities of this host, for example agent,docker")
	nameFlag := fl.String("name", "", "this host's name on the board and its stage runs (default the OS host name)")
	if fl.Parse(args) != nil || fl.NArg() != 0 || len(parseCapabilities(*capList)) == 0 {
		return usageErr(stderr, usage)
	}
	caps := parseCapabilities(*capList)
	given := false
	fl.Visit(func(f *flag.Flag) { given = given || f.Name == "name" })
	host, err := workerName(*nameFlag, given, os.Hostname)
	if err != nil {
		fmt.Fprintf(stderr, "agent-loop worker: %v\n", err)
		return usageErr(stderr, usage)
	}
	fail := func(err error) int {
		fmt.Fprintf(stderr, "agent-loop worker: %v\n", err)
		return 1
	}
	dep, err := loadDeployment(*cfg)
	if err != nil {
		return fail(err)
	}
	if err := checkRegistered(dep); err != nil {
		return fail(err)
	}
	ctx, stop := untilSignal()
	defer stop()
	if caps, err = withDocker(caps, func() bool { return runners.DockerReachable(ctx, nil) }); err != nil {
		return fail(err)
	}
	return workProjects(ctx, dep, host, caps, stdout, stderr)
}

// workProjects is the worker, once its name and capabilities are known, until
// ctx ends. It returns the exit code, 1 when no project could be opened, or when
// two share a repository (PRODUCT-SPEC FR-15 AC7). While it runs, liveProjects
// follows the deployment config's list of projects.
func workProjects(ctx context.Context, dep *profile.Deployment, host string, caps []string, stdout, stderr io.Writer) int {
	fail := func(err error) int {
		fmt.Fprintf(stderr, "agent-loop worker: %v\n", err)
		return 1
	}
	if refuseSharedRepos(dep, "worker", stderr) {
		return 1
	}
	db, err := projection.Open(ctx, dep.Projection.Path)
	if err != nil {
		return fail(err)
	}
	defer db.Close()
	shared, err := newWorkerShared(dep, host, caps, db, stderr)
	if err != nil {
		return fail(err)
	}
	if w := adHocWarning(ctx, shared.backend); w != "" {
		fmt.Fprintf(stderr, "agent-loop worker: warning: %s\n", w)
	}
	projects, err := shared.openAll(ctx)
	live := newLiveProjects(shared, projects, stdout, stderr)
	defer live.end(ctx)
	shared.printSkipped(stderr, projects)
	if err != nil {
		return fail(err)
	}
	if len(opened(projects)) == 0 {
		return fail(errors.New("no registered project could be loaded"))
	}

	c, err := dialTemporal(dep)
	if err != nil {
		return fail(err)
	}
	defer c.Close()
	// The heartbeat stands for polling: it is recorded only while the
	// Temporal server answers and every queue's worker runs (work plan #162
	// D2).
	check := func(ctx context.Context) error {
		_, err := c.CheckHealth(ctx, &client.CheckHealthRequest{})
		return err
	}
	if err := check(ctx); err != nil {
		return fail(fmt.Errorf("temporal: %w", err))
	}
	// A docker worker takes its instance lock now and refuses to start
	// without it, so no run ever makes a container without the instance
	// label (work plan #207 D7). The lock and the sweep cover every project.
	docker := slices.Contains(caps, dockerCapability)
	if docker {
		if err := shared.docker.Open(); err != nil {
			return fail(err)
		}
		defer shared.docker.Close()
	}
	if err := claimName(ctx, db, host, caps, live.loaded(), time.Now()); err != nil {
		return fail(err)
	}
	if docker {
		// Containers a crashed run of this worker left go, now and every
		// SweepInterval (NFR-7 AC1, work plan #207 D2).
		go shared.docker.SweepEvery(ctx, runners.SweepInterval, func(m string) { fmt.Fprintf(stderr, "agent-loop worker: %s\n", m) })
	}
	onFatal, fatal := fatalSink()
	opts := workflows.WorkerOptions(resolvedVersion())
	opts.OnFatalError = onFatal       // a worker that stops polling stops the heartbeat (work plan #162 D2)
	opts.DisableWorkflowWorker = true // the server runs the workflows
	opts.Identity = fmt.Sprintf("%d@%s", os.Getpid(), host)
	live.serve = func(p workerProject) (*servedProject, error) {
		return p.serve(dep.Path, caps, opts, func(q string, o worker.Options, a *workflows.Activities) (worker.Worker, error) {
			return startWorker(c, q, o, a)
		}, db, stdout, stderr)
	}
	live.running = func(ctx context.Context, project string) (bool, error) {
		return workflowRuns(ctx, c, workflows.ProjectID(project))
	}
	defer live.stopServing()
	names, queues, err := live.serveAll()
	if err != nil {
		return fail(err)
	}
	fmt.Fprintf(stdout, "agent-loop worker %s: %s, capabilities %s, queues %s\n", host, projectsLabel(names), strings.Join(caps, ","), strings.Join(queues, ", "))
	step := live.follow(ctx)
	step()
	beat := func() error {
		if err := heartbeat(ctx, check, db, host, caps, live.loaded(), time.Now(), stderr); err != nil {
			return err
		}
		step()
		return nil
	}
	tick := time.NewTicker(heartbeatInterval)
	defer tick.Stop()
	return heartbeatLoop(ctx, tick.C, fatal, beat, stderr)
}

// workflowRuns reports whether the workflow is running.
func workflowRuns(ctx context.Context, c client.Client, id string) (bool, error) {
	d, err := c.DescribeWorkflowExecution(ctx, id, "")
	var nf *serviceerror.NotFound
	if errors.As(err, &nf) {
		return false, nil
	}
	return err == nil && d.GetWorkflowExecutionInfo().GetStatus() == enumspb.WORKFLOW_EXECUTION_STATUS_RUNNING, err
}

// claimName claims the worker's name before its queues start: it is the
// first heartbeat, and it fails when the name is in use with other
// capabilities (work plan #162 D7).
func claimName(ctx context.Context, db hostStore, name string, caps []string, loads projectLoads, now time.Time) error {
	return recordHost(ctx, db, name, caps, loads, now)
}

// fatalSink is a Temporal worker's OnFatalError and the channel that
// reports the first fatal error: the SDK has then stopped that worker.
func fatalSink() (func(error), <-chan error) {
	ch := make(chan error, 1)
	return func(err error) {
		select {
		case ch <- err:
		default:
		}
	}, ch
}

// heartbeat records the host as seen at now, only if check (the Temporal
// client's health check) passes (work plan #162 D2). It returns an error
// only when another healthy worker has taken the name with other
// capabilities, which ends the worker (work plan #197 D1); other failures
// can pass, so they are logged and the worker goes on.
func heartbeat(ctx context.Context, check func(context.Context) error, db hostStore, host string, caps []string, loads projectLoads, now time.Time, stderr io.Writer) error {
	hctx, cancel := context.WithTimeout(ctx, heartbeatInterval)
	defer cancel()
	if err := check(hctx); err != nil {
		fmt.Fprintf(stderr, "agent-loop worker: Temporal isn't answering, so the host isn't marked seen: %v\n", err)
		return nil
	}
	err := recordHost(ctx, db, host, caps, loads, now)
	var taken nameTakenError
	if errors.As(err, &taken) {
		return err
	}
	if err != nil {
		fmt.Fprintf(stderr, "agent-loop worker: recording the host: %v\n", err)
	}
	return nil
}

// heartbeatLoop beats on every tick until ctx ends (exit 0), a Temporal
// worker stops with a fatal error (exit 1), or a beat fails because
// another worker took the name (exit 1, work plan #197 D1). Then no more
// heartbeats are recorded and the caller stops every queue's worker, so
// the host turns unhealthy within a minute and the board shows the stages
// that wait for it (FR-14 AC2, FR-11 AC4).
func heartbeatLoop(ctx context.Context, tick <-chan time.Time, fatal <-chan error, beat func() error, stderr io.Writer) int {
	for {
		select {
		case <-ctx.Done():
			return 0
		case err := <-fatal:
			fmt.Fprintf(stderr, "agent-loop worker: a Temporal worker stopped polling: %v\n", err)
			return 1
		case <-tick:
			if err := beat(); err != nil {
				fmt.Fprintf(stderr, "agent-loop worker: another worker took this host's name, so this one stops polling: %v\n", err)
				return 1
			}
		}
	}
}
