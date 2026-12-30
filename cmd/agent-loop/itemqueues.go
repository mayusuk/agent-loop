package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/worker"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/internal/profile"
	"github.com/mayusuk/agent-loop/internal/workflows"
)

// waitingRuns is the projection's record of the runs no worker has taken.
type waitingRuns interface {
	WaitingCaps(ctx context.Context, project string) ([][]string, error)
}

// queueSet is the queues a worker polls: the profile's until it stops, and
// those that waiting runs of items in progress still use after the profile's
// stages moved to other capabilities (TECHNICAL-SPEC §6.4, #639).
type queueSet struct {
	caps    []string
	stages  map[contract.Stage][]string
	project string
	runs    waitingRuns
	profile []string
	// added are the other queues it polls now, each with what stops it. A
	// run in progress goes on after that.
	added map[string]func()
	start func(queue string) (stop func(), err error)
	// shared reports whether the project owns the shared queues of 0.6.0. A
	// waiting run may then be on the one beside its project's queue.
	shared func(ctx context.Context) bool
	// outdated says why the profile on disk isn't the one the worker runs
	// stages by, or nil. A queue that isn't the profile's may then have a new
	// item's run, whose stage the worker would run under the old runner, so
	// it polls none (work plan #640 D9).
	outdated       func() error
	said           string // the last refusal, printed once
	stdout, stderr io.Writer
}

// queueStore is what a worker reads in the projection to know its queues.
type queueStore interface {
	waitingRuns
	sharedQueueStore
}

// newQueueSet is the queue set of a project's worker that already polls
// profile, the profile's queues. keep polls a queue until the worker stops, for
// the shared queues of 0.6.0; add polls one until it is stopped.
func newQueueSet(project string, caps []string, stages map[contract.Stage][]string, profile []string, db queueStore,
	keep func(queue string) error, add func(queue string) (stop func(), err error), stdout, stderr io.Writer) *queueSet {
	shared := &sharedQueues{project: project, profile: profile, store: db, start: keep, stdout: stdout, stderr: stderr}
	return &queueSet{caps: caps, stages: stages, project: project, runs: db, profile: profile, added: map[string]func(){},
		start: add, shared: shared.poll, outdated: func() error { return nil }, stdout: stdout, stderr: stderr}
}

// poll starts the queue of every waiting run that this worker covers and
// doesn't poll yet, and stops the added ones no run waits on. A failure is
// logged and the next heartbeat tries again.
func (s *queueSet) poll(ctx context.Context) {
	waiting, readErr := s.runs.WaitingCaps(ctx, s.project)
	if readErr != nil {
		fmt.Fprintf(s.stderr, "agent-loop worker: reading the queues of project %s's items in progress: %v\n", s.project, readErr)
	}
	want := slices.DeleteFunc(workflows.ItemQueues(s.project, s.caps, s.stages, waiting), func(q string) bool { return slices.Contains(s.profile, q) })
	if s.shared(ctx) {
		want = append(want, workflows.SharedQueues(s.project, want)...)
	}
	if len(want)+len(s.added) == 0 {
		return
	}
	if err := s.outdated(); err != nil {
		for _, q := range slices.Sorted(maps.Keys(s.added)) {
			s.stop(q)
			fmt.Fprintf(s.stderr, "agent-loop worker: no longer polls %s, which items in progress use: %v\n", q, err)
		}
		if len(want) == 0 {
			return
		}
		if m := fmt.Sprintf("agent-loop worker: not polling %s, which a waiting run uses: %v\n", strings.Join(want, ", "), err); m != s.said {
			s.said = m
			fmt.Fprint(s.stderr, m)
		}
		return
	}
	s.said = ""
	if readErr != nil {
		return // nobody knows which queues are still used
	}
	for _, q := range slices.Sorted(maps.Keys(s.added)) {
		if !slices.Contains(want, q) {
			s.stop(q)
			fmt.Fprintf(s.stdout, "agent-loop worker: no longer polls %s: no run waits on it\n", q)
		}
	}
	for _, q := range want {
		if s.added[q] != nil {
			continue
		}
		stop, err := s.start(q)
		if err != nil {
			fmt.Fprintf(s.stderr, "agent-loop worker: %v\n", err)
			continue
		}
		s.added[q] = stop
		fmt.Fprintf(s.stdout, "agent-loop worker: also polls %s, which an item in progress uses\n", q)
	}
}

func (s *queueSet) stop(q string) {
	s.added[q]()
	delete(s.added, q)
}

// startWorker starts a Temporal worker that polls q for the activities.
func startWorker(c client.Client, q string, opts worker.Options, acts *workflows.Activities) (worker.Worker, error) {
	w := worker.New(c, q, opts)
	workflows.RegisterActivities(w, acts)
	if err := w.Start(); err != nil {
		return nil, fmt.Errorf("queue %s: %w", q, err)
	}
	return w, nil
}

const (
	// drainLimit is longer than any stage's time limit: a stopped worker's
	// runs end by themselves.
	drainLimit = 30 * 24 * time.Hour
	// closeWait is how long the process waits for them when it ends.
	closeWait = 5 * time.Second
)

// itemWorkers are the Temporal workers of the added queues. Stopping one ends
// its polling at once and leaves a run in progress on it to end. Only close
// cancels the runs.
type itemWorkers struct {
	begin   func(queue string, opts worker.Options) (worker.Worker, error)
	opts    worker.Options
	cancel  context.CancelFunc
	wait    time.Duration // closeWait
	mu      sync.Mutex
	running map[worker.Worker]bool
	stops   sync.WaitGroup
}

func newItemWorkers(opts worker.Options, begin func(string, worker.Options) (worker.Worker, error)) *itemWorkers {
	// The SDK's Stop cancels a worker's activities after WorkerStopTimeout,
	// which is zero by default.
	runs, cancel := context.WithCancel(context.Background())
	opts.WorkerStopTimeout, opts.BackgroundActivityContext = drainLimit, runs
	return &itemWorkers{begin: begin, opts: opts, cancel: cancel, wait: closeWait, running: map[worker.Worker]bool{}}
}

func (i *itemWorkers) start(q string) (func(), error) {
	w, err := i.begin(q, i.opts)
	if err != nil {
		return nil, err
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	i.running[w] = true
	return func() { i.stop(w) }, nil
}

func (i *itemWorkers) stop(w worker.Worker) {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.running[w] {
		delete(i.running, w)
		i.stops.Go(w.Stop)
	}
}

// close ends the process's added workers and the runs still in progress on
// them, as stopping the profile's workers does.
func (i *itemWorkers) close() {
	i.cancel()
	for _, w := range func() []worker.Worker {
		i.mu.Lock()
		defer i.mu.Unlock()
		return slices.Collect(maps.Keys(i.running))
	}() {
		i.stop(w)
	}
	done := make(chan struct{})
	go func() { i.stops.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(i.wait):
	}
}

// stagesChanged reports whether the project's profile on disk gives a stage
// another runner or other capabilities than the loaded one, or can't be read.
func stagesChanged(config, project string, loaded *profile.Profile) error {
	dep, err := loadDeployment(config)
	if err != nil {
		return err
	}
	entry, ok := dep.Projects[project]
	if !ok {
		return fmt.Errorf("project %s isn't registered in the deployment config any more", project)
	}
	now, err := profile.LoadProfile(entry.Profile, dep)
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
