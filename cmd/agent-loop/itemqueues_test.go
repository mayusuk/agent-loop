package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/worker"
	"go.temporal.io/sdk/workflow"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/internal/ports"
	"github.com/mayusuk/agent-loop/internal/projection"
	"github.com/mayusuk/agent-loop/internal/workflows"
)

// TestTECH64_AWorkerStartsTheQueuesOfWaitingRuns (#639): with every stage
// moved to Docker, a worker starts the queue that an item in progress still
// waits on, at its start or at a later heartbeat, once. A queue that doesn't
// start, or a read that fails, is reported and tried again.
func TestTECH64_AWorkerStartsTheQueuesOfWaitingRuns(t *testing.T) {
	_, _, db := testServer(t, "p")
	ctx := context.Background()
	stages := map[contract.Stage][]string{contract.StageReview: {"agent", "docker"}}
	var started []string
	var fail, outdated error
	var out, errOut strings.Builder
	q := &queueSet{
		caps: []string{"agent", "docker", "x"}, stages: stages, project: "p", runs: db,
		profile: workflows.WorkerQueues("p", []string{"agent", "docker", "x"}, stages, false), added: map[string]func(){},
		start: func(q string) (func(), error) {
			if fail != nil {
				return nil, fmt.Errorf("queue %s: %w", q, fail)
			}
			started = append(started, q)
			return func() { t.Errorf("stopped %s", q) }, nil
		},
		outdated: func() error { return outdated }, shared: notShared,
		stdout: &out, stderr: &errOut,
	}
	q.poll(ctx)
	if len(started) != 0 {
		t.Fatalf("started %v with no waiting run", started)
	}
	for id, caps := range map[string][]string{"r1": {"agent"}, "r2": {"agent", "gpu"}, "r3": {"agent", "docker"}} {
		if err := db.StartRun(ctx, projection.StageRun{RunID: id, Project: "p", Item: id, Stage: contract.StageReview, Attempt: 1, Started: testNow, Caps: caps}); err != nil {
			t.Fatal(err)
		}
	}
	// The profile changed under the worker: the set may be a new one.
	outdated = errors.New("restart it")
	q.poll(ctx)
	q.poll(ctx)
	if n := strings.Count(errOut.String(), "not polling project/p/cap:agent, which a waiting run uses: restart it"); n != 1 || len(started) != 0 {
		t.Errorf("started %v, said %d times why not; want none and once", started, n)
	}
	outdated = nil
	fail = errors.New("no namespace")
	q.poll(ctx)
	if !strings.Contains(errOut.String(), "queue project/p/cap:agent: no namespace") || out.Len() != 0 {
		t.Errorf("stdout %q, stderr %q; want the failed queue", out.String(), errOut.String())
	}
	fail = nil
	q.poll(ctx)
	q.poll(ctx)
	if !slices.Equal(started, []string{"project/p/cap:agent"}) {
		t.Errorf("started %v, want project/p/cap:agent once", started)
	}
	if !strings.Contains(out.String(), "also polls project/p/cap:agent") {
		t.Errorf("stdout %q doesn't name the queue", out.String())
	}
	errOut.Reset()
	q.runs = failingRuns{}
	q.poll(ctx)
	if !strings.Contains(errOut.String(), "disk") {
		t.Errorf("stderr %q doesn't say why", errOut.String())
	}
}

// TestTECH64_AWorkerStopsTheQueuesItAdded (#639, #640 D9): it no longer polls an
// added queue once its profile is outdated, since a new item's run can wait
// there by then, or once no run waits on it. The profile's own queues stay.
func TestTECH64_AWorkerStopsTheQueuesItAdded(t *testing.T) {
	// The stages used docker when the item started, and are local now.
	waiting := waitingSets{{"agent", "docker"}}
	var outdated error
	var log []string
	var out, errOut strings.Builder
	stages := map[contract.Stage][]string{contract.StageReview: {"agent"}}
	caps := []string{"agent", "docker"}
	q := &queueSet{caps: caps, stages: stages, project: "p", runs: &waiting,
		profile: workflows.WorkerQueues("p", caps, stages, false), added: map[string]func(){},
		start: func(q string) (func(), error) {
			log = append(log, "start "+q)
			return func() { log = append(log, "stop "+q) }, nil
		},
		outdated: func() error { return outdated }, shared: notShared, stdout: &out, stderr: &errOut}
	step := func(what string, want ...string) {
		t.Helper()
		log = nil
		q.poll(context.Background())
		q.poll(context.Background())
		if !slices.Equal(log, want) {
			t.Errorf("%s: %v, want %v", what, log, want)
		}
	}
	const queue = "project/p/cap:agent+docker"
	step("an item's run waits", "start "+queue)

	// The owner moves the stages back to docker and reloads the project: a new
	// item's run now waits on the same queue, for the docker runner.
	outdated = errors.New("restart it")
	step("the profile changed", "stop "+queue)
	if s := errOut.String(); strings.Count(s, "no longer polls "+queue+", which items in progress use: restart it") != 1 ||
		strings.Count(s, "not polling "+queue+", which a waiting run uses: restart it") != 1 {
		t.Errorf("stderr %q doesn't say it once", s)
	}
	outdated = nil
	step("the profile is the loaded one again", "start "+queue)

	waiting = nil
	step("no run waits any more", "stop "+queue)
	if !strings.Contains(out.String(), "no longer polls "+queue+": no run waits on it") {
		t.Errorf("stdout %q doesn't say so", out.String())
	}
	waiting = waitingSets{{"agent", "docker"}}
	step("the item's next run", "start "+queue)

	// A read that fails says nothing about the queues, but the profile does.
	q.runs = failingRuns{}
	step("the runs can't be read")
	outdated = errors.New("restart it")
	step("and the profile changed", "stop "+queue)
}

// notShared is a project that doesn't own the shared queues of 0.6.0.
func notShared(context.Context) bool { return false }

type waitingSets [][]string

func (w *waitingSets) WaitingCaps(context.Context, string) ([][]string, error) { return *w, nil }

// drainingWorker is a Temporal worker with a run in progress: like the SDK's,
// its Stop waits for the run, which ends by itself or when the background
// context is cancelled.
type drainingWorker struct {
	worker.Worker
	runs   context.Context
	runEnd chan struct{}
	stops  atomic.Int32
	ended  chan string // why Stop returned
}

func (w *drainingWorker) Stop() {
	w.stops.Add(1)
	select {
	case <-w.runEnd:
		w.ended <- "the run ended"
	case <-w.runs.Done():
		w.ended <- "cancelled"
	}
}

// TestTECH64_StoppingAnAddedWorkerLeavesItsRun (#640 D9): stopping an added
// queue's worker returns at once, stops it once and leaves its run to end.
// Only closing cancels the runs, and it doesn't wait for one that hangs.
func TestTECH64_StoppingAnAddedWorkerLeavesItsRun(t *testing.T) {
	var ws []*drainingWorker
	var fail error
	added := newItemWorkers(worker.Options{MaxConcurrentActivityExecutionSize: 3}, func(q string, o worker.Options) (worker.Worker, error) {
		if fail != nil {
			return nil, fail
		}
		if o.WorkerStopTimeout < 7*24*time.Hour || o.MaxConcurrentActivityExecutionSize != 3 || o.BackgroundActivityContext == nil {
			t.Errorf("queue %s: options %+v, want the worker's with a long stop timeout and a context", q, o)
		}
		w := &drainingWorker{runs: o.BackgroundActivityContext, runEnd: make(chan struct{}), ended: make(chan string, 2)}
		ws = append(ws, w)
		return w, nil
	})
	within := func(what string, f func()) {
		t.Helper()
		done := make(chan struct{})
		go func() { f(); close(done) }()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Fatalf("%s waits for a run", what)
		}
	}
	end := func(w *drainingWorker, want string) {
		t.Helper()
		select {
		case got := <-w.ended:
			if got != want {
				t.Errorf("stopped because %s, want %s", got, want)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("not stopped, want %s", want)
		}
	}
	var stops []func()
	for range 3 {
		stop, err := added.start("cap:old")
		if err != nil {
			t.Fatal(err)
		}
		stops = append(stops, stop)
	}
	fail = errors.New("no namespace")
	if _, err := added.start("cap:old"); !errors.Is(err, fail) {
		t.Errorf("start: %v", err)
	}

	within("stop", stops[0])
	within("a second stop", stops[0])
	within("stop", stops[1])
	if err := ws[0].runs.Err(); err != nil {
		t.Errorf("stopping a queue cancelled the runs: %v", err)
	}
	close(ws[0].runEnd)
	end(ws[0], "the run ended")

	added.wait = time.Hour // every run ends once it is cancelled
	within("close", added.close)
	end(ws[1], "cancelled")
	end(ws[2], "cancelled")
	within("stop after close", stops[2])
	for i, w := range ws {
		if n := w.stops.Load(); n != 1 {
			t.Errorf("worker %d stopped %d times, want once", i, n)
		}
	}
}

// TestTECH64_ClosingDoesntWaitForARunThatHangs: the process still ends.
func TestTECH64_ClosingDoesntWaitForARunThatHangs(t *testing.T) {
	w := &drainingWorker{runs: context.Background(), runEnd: make(chan struct{}), ended: make(chan string, 1)}
	added := newItemWorkers(worker.Options{}, func(string, worker.Options) (worker.Worker, error) { return w, nil })
	if added.wait != closeWait {
		t.Errorf("waits %v, want %v", added.wait, closeWait)
	}
	if _, err := added.start("cap:old"); err != nil {
		t.Fatal(err)
	}
	added.wait = 10 * time.Millisecond
	done := make(chan struct{})
	go func() { added.close(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Error("close waits for the run")
	}
	close(w.runEnd)
}

// TestLiveTECH64_StoppingAQueueLeavesItsRun (#640 D9): on a real Temporal server,
// a run in progress on an added queue goes on after the queue's worker stopped,
// past its heartbeat timeout, while no new run is taken; closing the workers
// cancels the run that is left. It needs AGENT_LOOP_LIVE=1.
func TestLiveTECH64_StoppingAQueueLeavesItsRun(t *testing.T) {
	if os.Getenv("AGENT_LOOP_LIVE") != "1" {
		t.Skip("live Temporal tests run only with AGENT_LOOP_LIVE=1")
	}
	ctx := context.Background()
	srv, err := testsuite.StartDevServer(ctx, testsuite.DevServerOptions{Stdout: io.Discard, Stderr: io.Discard})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Stop()
	c := srv.Client()
	wf := func(ctx workflow.Context, name string) (string, error) {
		ctx = workflow.WithActivityOptions(ctx, workflow.ActivityOptions{TaskQueue: "cap:old", StartToCloseTimeout: time.Minute,
			HeartbeatTimeout: 2 * time.Second, RetryPolicy: &temporal.RetryPolicy{MaximumAttempts: 1}})
		var head string
		err := workflow.ExecuteActivity(ctx, "BranchHead", name).Get(ctx, &head)
		return head, err
	}
	core := worker.New(c, "core", worker.Options{})
	core.RegisterWorkflowWithOptions(wf, workflow.RegisterOptions{Name: "wf"})
	if err := core.Start(); err != nil {
		t.Fatal(err)
	}
	defer core.Stop()

	git := &slowGit{started: make(chan string, 4), end: make(chan struct{}), cancelled: make(chan string, 4)}
	added := newItemWorkers(worker.Options{}, func(q string, o worker.Options) (worker.Worker, error) {
		return startWorker(c, q, o, &workflows.Activities{Git: git})
	})
	run := func(name string) client.WorkflowRun {
		r, err := c.ExecuteWorkflow(ctx, client.StartWorkflowOptions{TaskQueue: "core"}, "wf", name)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	took := func(name string) {
		t.Helper()
		select {
		case got := <-git.started:
			if got != name {
				t.Fatalf("started %s, want %s", got, name)
			}
		case <-time.After(20 * time.Second):
			t.Fatalf("%s didn't start", name)
		}
	}
	stop, err := added.start("cap:old")
	if err != nil {
		t.Fatal(err)
	}
	first := run("first")
	took("first")
	stop()
	second := run("second")
	select {
	case got := <-git.started:
		t.Fatalf("%s started on a stopped queue", got)
	case got := <-git.cancelled:
		t.Fatalf("stopping the queue cancelled %s", got)
	case <-time.After(5 * time.Second): // more than two heartbeat timeouts
	}
	git.end <- struct{}{}
	var head string
	if err := first.Get(ctx, &head); err != nil || head != "first" {
		t.Fatalf("the run in progress ended with %q, %v", head, err)
	}
	if _, err := added.start("cap:old"); err != nil {
		t.Fatal(err)
	}
	took("second")
	added.close()
	if got := <-git.cancelled; got != "second" {
		t.Errorf("closing cancelled %s, want second", got)
	}
	_ = c.TerminateWorkflow(ctx, second.GetID(), "", "done")
}

// slowGit holds each RemoteHead, with heartbeats, until end or its context.
type slowGit struct {
	workflows.GitOps
	started, cancelled chan string
	end                chan struct{}
}

func (g *slowGit) RemoteHead(ctx context.Context, _ ports.RepoRef, branch string) (ports.Commit, error) {
	g.started <- branch
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-g.end:
			return ports.Commit(branch), nil
		case <-ctx.Done():
			g.cancelled <- branch
			return "", ctx.Err()
		case <-tick.C:
			activity.RecordHeartbeat(ctx)
		}
	}
}

type failingRuns struct{}

func (failingRuns) WaitingCaps(context.Context, string) ([][]string, error) {
	return nil, errors.New("disk")
}

// TestTECH64_AWorkerSeesThatItsStagesChanged (#639): the check reads the
// profile on disk; only a stage's runner or capabilities make the worker
// outdated.
func TestTECH64_AWorkerSeesThatItsStagesChanged(t *testing.T) {
	dir := t.TempDir()
	path, cfg := filepath.Join(dir, ".agent-loop.toml"), filepath.Join(dir, "deployment.toml")
	write := func(p, s string) {
		t.Helper()
		if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(cfg, "[projects.widgets]\nprofile = \""+path+"\"\n")
	write(path, cleanProfile)
	dep, err := loadDeployment(cfg)
	if err != nil {
		t.Fatal(err)
	}
	_, loaded, err := loadOnly(dep)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.BaseBranch = "main"; stagesChanged(cfg, "widgets", loaded) != nil {
		t.Errorf("the same profile: %v", stagesChanged(cfg, "widgets", loaded))
	}
	const review = "[stages.review]\n"
	for _, c := range []struct {
		name, text string
		changed    bool
	}{
		{"another setting", "wip = 2\n" + cleanProfile, false},
		{"runner", strings.Replace(cleanProfile, review, review+"runner = \"local-unsandboxed\"\n", 1), true},
		{"capabilities", strings.Replace(cleanProfile, review, review+"capabilities = [\"agent\", \"x\"]\n", 1), true},
		{"not readable", "[", true},
	} {
		write(path, c.text)
		if err := stagesChanged(cfg, "widgets", loaded); (err != nil) != c.changed {
			t.Errorf("%s: %v, want changed %v", c.name, err, c.changed)
		}
	}
	write(path, cleanProfile)
	if err := stagesChanged(cfg, "gadgets", loaded); err == nil || !strings.Contains(err.Error(), "project gadgets isn't registered") {
		t.Errorf("a project that left the deployment config: %v", err)
	}
}
