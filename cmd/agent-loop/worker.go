package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"
	"time"

	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/worker"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/internal/ports"
	"github.com/mayusuk/agent-loop/internal/profile"
	"github.com/mayusuk/agent-loop/internal/projection"
	"github.com/mayusuk/agent-loop/internal/runners"
	"github.com/mayusuk/agent-loop/internal/secrets"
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
// (work plan #162 D2).
const heartbeatInterval = 15 * time.Second

// hostStore is the projection's hosts table.
type hostStore interface {
	ClaimHost(ctx context.Context, h projection.Host, now time.Time) (bool, projection.Host, error)
}

// recordHost records the worker's name, capabilities, build and heartbeat
// at now, keeping the host's last check (FR-11 AC4, FR-14 AC1). The build
// is this binary's release version, for the board's build wait
// (TECHNICAL-SPEC §6.4). It refuses,
// writing nothing, when a healthy host already uses the name with other
// capabilities: one name is one host (plan D3), so two workers with it
// must poll the same queues, or the board would switch between their
// capability sets (work plan #162 D7). The check and the write are one
// conditional write, so two workers that start at the same moment can't
// both pass it.
func recordHost(ctx context.Context, db hostStore, name string, caps []string, now time.Time) error {
	ok, holder, err := db.ClaimHost(ctx, projection.Host{Name: name, Capabilities: caps, BuildID: resolvedVersion(), LastSeen: now}, now)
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

// runWorker runs the project's activities on the core queue and on every
// stage queue the capabilities cover (TECHNICAL-SPEC §3, §6.4).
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
	name, prof, err := onlyProject(dep)
	if err != nil {
		return fail(err)
	}
	ctx, stop := untilSignal()
	defer stop()
	if caps, err = withDocker(caps, func() bool { return runners.DockerReachable(ctx, nil) }); err != nil {
		return fail(err)
	}
	db, err := projection.Open(ctx, dep.Projection.Path)
	if err != nil {
		return fail(err)
	}
	defer db.Close()

	backend, err := openBackend(dep.Secrets)
	if err != nil {
		return fail(err)
	}
	if err := checkKeychainTrust(ctx, backend, append(identitySecretNames(prof.Identities), agentSecretNames(prof)...), func(w string) {
		fmt.Fprintf(stderr, "agent-loop worker: warning: %s\n", w)
	}); err != nil {
		return fail(err)
	}
	red := secrets.NewRedactor()
	store, err := secrets.NewGitHubApps(backend, prof.Identities, red)
	if err != nil {
		return fail(err)
	}
	setup, tokens, err := resolveGitHub(ctx, store, prof.CodeHost.Repo, prof.BaseBranch)
	defer tokens.Close(context.WithoutCancel(ctx))
	if err != nil {
		return fail(err)
	}
	// An empty base_branch is the repository's default branch; from here
	// the host, the workspace and the handler input all see the one value.
	prof.BaseBranch = setup.BaseBranch
	gh, err := newGitHubAdapters(name, prof, db, setup)
	if err != nil {
		return fail(err)
	}
	acts, err := newActivities(ctx, dep, name, prof, db, gh, setup, store, red, host)
	if err != nil {
		return fail(err)
	}
	acts.HostName = host // recorded on the stage runs it starts, shown on the board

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
	// label (work plan #207 D7).
	if slices.Contains(caps, dockerCapability) {
		if d, ok := dockerRunner(acts.Runner); ok {
			if err := d.Open(); err != nil {
				return fail(err)
			}
			defer d.Close()
		}
	}
	if err := claimName(ctx, db, host, caps, time.Now()); err != nil {
		return fail(err)
	}
	if slices.Contains(caps, dockerCapability) {
		// Containers a crashed run of this worker left go, now and every
		// SweepInterval (NFR-7 AC1, work plan #207 D2).
		if d, ok := dockerRunner(acts.Runner); ok {
			go d.SweepEvery(ctx, runners.SweepInterval, func(m string) { fmt.Fprintf(stderr, "agent-loop worker: %s\n", m) })
		}
	}
	onFatal, fatal := fatalSink()
	// The worker refuses activities of any project but its own, so a
	// workflow of a removed project never runs with this project's
	// adapters (TECHNICAL-SPEC §6.1 "Project scoping", #477).
	opts := workflows.ServeOnly(workflows.WorkerOptions(resolvedVersion()), []string{name})
	opts.OnFatalError = onFatal       // a worker that stops polling stops the heartbeat (work plan #162 D2)
	opts.DisableWorkflowWorker = true // the server runs the workflows
	opts.Identity = fmt.Sprintf("%d@%s", os.Getpid(), host)
	queues := workflows.WorkerQueues(caps, stageCaps(prof), prof.Environment.Set())
	var workers []worker.Worker
	defer func() {
		for _, w := range slices.Backward(workers) {
			w.Stop()
		}
	}()
	start := func(q string) error {
		w := worker.New(c, q, opts)
		workflows.RegisterActivities(w, acts)
		if err := w.Start(); err != nil {
			return fmt.Errorf("queue %s: %w", q, err)
		}
		workers = append(workers, w)
		return nil
	}
	for _, q := range queues {
		if err := start(q); err != nil {
			return fail(err)
		}
	}
	items := &queueSet{caps: caps, stages: stageCaps(prof), project: name, runs: db,
		polled: slices.Clone(queues), start: start, outdated: func() error { return stagesChanged(*cfg, prof) }, stdout: stdout, stderr: stderr}
	beat := func() error {
		if err := heartbeat(ctx, check, db, host, caps, time.Now(), stderr); err != nil {
			return err
		}
		items.poll(ctx)
		return nil
	}
	fmt.Fprintf(stdout, "agent-loop worker %s: project %s, capabilities %s, queues %s\n", host, name, strings.Join(caps, ","), strings.Join(queues, ", "))
	items.poll(ctx)
	tick := time.NewTicker(heartbeatInterval)
	defer tick.Stop()
	return heartbeatLoop(ctx, tick.C, fatal, beat, stderr)
}

// waitingRuns is the projection's record of the runs no worker has taken.
type waitingRuns interface {
	WaitingCaps(ctx context.Context, project string) ([][]string, error)
}

// queueSet is the queues a worker polls. poll adds those that items in
// progress still use after the profile's stages moved to other capabilities
// (TECHNICAL-SPEC §6.4, #639).
type queueSet struct {
	caps    []string
	stages  map[contract.Stage][]string
	project string
	runs    waitingRuns
	polled  []string
	start   func(queue string) error
	// outdated says why the profile on disk isn't the one the worker runs
	// stages by, or nil. A set the worker doesn't know may then be a new
	// one, whose stage it would run under the old runner, so it adds none
	// (work plan #640 D9).
	outdated       func() error
	said           string // the last refusal, printed once
	stdout, stderr io.Writer
}

// poll starts the queue of every waiting run that this worker covers and
// doesn't poll yet; it then polls it until it stops. A failure is logged and
// the next heartbeat tries again.
func (s *queueSet) poll(ctx context.Context) {
	waiting, err := s.runs.WaitingCaps(ctx, s.project)
	if err != nil {
		fmt.Fprintf(s.stderr, "agent-loop worker: reading the queues of items in progress: %v\n", err)
		return
	}
	add := slices.DeleteFunc(workflows.ItemQueues(s.caps, s.stages, waiting), func(q string) bool { return slices.Contains(s.polled, q) })
	if len(add) == 0 {
		return
	}
	if err := s.outdated(); err != nil {
		if m := fmt.Sprintf("agent-loop worker: not polling %s, which a waiting run uses: %v\n", strings.Join(add, ", "), err); m != s.said {
			s.said = m
			fmt.Fprint(s.stderr, m)
		}
		return
	}
	s.said = ""
	for _, q := range add {
		if err := s.start(q); err != nil {
			fmt.Fprintf(s.stderr, "agent-loop worker: %v\n", err)
			continue
		}
		s.polled = append(s.polled, q)
		fmt.Fprintf(s.stdout, "agent-loop worker: also polls %s, which an item in progress uses\n", q)
	}
}

// stagesChanged reports whether the project's profile on disk gives a stage
// another runner or other capabilities than the loaded one, or can't be read.
func stagesChanged(config string, loaded *profile.Profile) error {
	dep, err := loadDeployment(config)
	if err != nil {
		return err
	}
	_, now, err := onlyProject(dep)
	if err != nil {
		return err
	}
	same := maps.EqualFunc(now.Stages, loaded.Stages, func(a, b profile.Stage) bool {
		return a.Runner == b.Runner && slices.Equal(a.Capabilities, b.Capabilities)
	})
	if !same || now.Environment.Set() != loaded.Environment.Set() {
		return errors.New("the profile's stages changed since this worker started: restart it")
	}
	return nil
}

// claimName claims the worker's name before its queues start: it is the
// first heartbeat, and it fails when the name is in use with other
// capabilities (work plan #162 D7).
func claimName(ctx context.Context, db hostStore, name string, caps []string, now time.Time) error {
	return recordHost(ctx, db, name, caps, now)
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
func heartbeat(ctx context.Context, check func(context.Context) error, db hostStore, host string, caps []string, now time.Time, stderr io.Writer) error {
	hctx, cancel := context.WithTimeout(ctx, heartbeatInterval)
	defer cancel()
	if err := check(hctx); err != nil {
		fmt.Fprintf(stderr, "agent-loop worker: Temporal isn't answering, so the host isn't marked seen: %v\n", err)
		return nil
	}
	err := recordHost(ctx, db, host, caps, now)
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

// dockerRunner is the docker runner of a worker's runner, if it has one.
func dockerRunner(r ports.Runner) (*runners.Docker, bool) {
	b, ok := r.(runners.ByRunner)
	if !ok {
		return nil, false
	}
	d, ok := b.Docker.(*runners.Docker)
	return d, ok
}
