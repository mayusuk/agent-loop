package workflows

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/mock"
	enumspb "go.temporal.io/api/enums/v1"
	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/workflow"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/internal/adapters/fake"
	"github.com/mayusuk/agent-loop/internal/core"
	"github.com/mayusuk/agent-loop/internal/ports"
	"github.com/mayusuk/agent-loop/internal/projection"
)

// noDockerRunner is the runner of a host without Docker: a docker stage's
// handler can't start there. Any other stage runs as on the harness's runner.
type noDockerRunner struct{ ports.Runner }

func (r noDockerRunner) Run(ctx context.Context, s ports.RunSpec) (ports.RunOutcome, error) {
	if s.Runner == "docker" {
		return ports.RunOutcome{}, errors.New("docker isn't available on this host")
	}
	return r.Runner.Run(ctx, s)
}

// hosts are two workers of project p with the same profile: mac has only the
// capability agent, and linux has docker too.
type hosts struct {
	mac, linux *Activities
	mu         sync.Mutex
	took       []taken
}

// taken is one RunStage that a worker took.
type taken struct {
	host, queue string
	req         StageRequest
	slotsFreed  int // agent-run slots given back until then
}

// withoutDocker is a's worker on a host named name that has no Docker.
func withoutDocker(a *Activities, name string) *Activities {
	return &Activities{Config: a.Config, Tracker: a.Tracker, Host: a.Host, Workspace: a.Workspace,
		Runner: noDockerRunner{a.Runner}, Environments: a.Environments, Secrets: a.Secrets, Git: a.Git, Notifier: a.Notifier,
		CoderRuns: a.CoderRuns, Projection: a.Projection, HostName: name, NoDocker: true, Now: a.Now, RetryDelay: a.RetryDelay}
}

// twoHosts moves stage to the docker runner in the workers' profile, as an
// owner does while an item or mint is in progress: its queues keep the set it
// started with. Each run goes to the only worker its queue surely reaches: a
// queue with docker to linux, any other to mac (#650's steps).
func twoHosts(w *wfHarness, stage contract.Stage) *hosts {
	sc := w.a.Stages[stage]
	sc.Runner, sc.Image = "docker", "ghcr.io/o/r-agent:1"
	w.a.Stages[stage] = sc
	w.a.HostName = "linux"
	h := &hosts{linux: w.a, mac: withoutDocker(w.a, "mac")}
	w.env.OnActivity("RunStage", mock.Anything, mock.Anything).Return(func(ctx context.Context, req StageRequest) (StageReport, error) {
		q, on := activity.GetInfo(ctx).TaskQueue, h.mac
		if strings.Contains(q, dockerCap) {
			on = h.linux
		}
		x := taken{host: on.HostName, queue: q, req: req}
		if w.dep != nil {
			w.dep.mu.Lock()
			x.slotsFreed = len(w.dep.released)
			w.dep.mu.Unlock()
		}
		h.mu.Lock()
		h.took = append(h.took, x)
		h.mu.Unlock()
		return on.RunStage(ctx, req)
	})
	return h
}

// of are the takes of a stage's runs, in order.
func (h *hosts) of(st contract.Stage) []taken {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(h.took), func(x taken) bool { return x.req.Run.Stage != st })
}

// handedBack are the capabilities recorded for runs that were handed back.
func (r *recorder) handedBack() []RunCaps {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.caps)
}

// closeIfOpen closes the item an hour on when it is still open, so that a
// failing test ends.
func (w *wfHarness) closeIfOpen(item ports.ItemRef) {
	w.env.RegisterDelayedCallback(func() {
		if it, err := w.f.Tracker().Item(context.Background(), item); err != nil || it.CloseReason != ports.CloseOpen {
			return
		}
		if err := w.f.CloseItem(fake.Owner, item, ports.CloseNotDone); err != nil {
			w.t.Error(err)
		}
	}, time.Hour)
}

// TestFR14AC5_AWorkerWithoutDockerHandsTheRunBack (#650): the item started when
// every stage needed only agent. Its implement stage uses docker by now, and
// the worker without docker, which polls that queue for the review, takes the
// run. The run ends up on the worker with docker, and it costs no attempt, no
// crash rerun, no second daily-limit unit and no second agent-run slot.
func TestFR14AC5_AWorkerWithoutDockerHandsTheRunBack(t *testing.T) {
	w := newWF(t)
	item := w.item()
	w.handle(contract.StageImplement, passing("agent/"+string(item)))
	w.handle(contract.StageReview, approving())
	h := twoHosts(w, contract.StageImplement)
	w.closeIfOpen(item)
	st := w.runProject()

	runs := h.of(contract.StageImplement)
	if len(runs) != 2 || runs[0].host != "mac" || runs[0].queue != "project/p/cap:agent" ||
		runs[1].host != "linux" || runs[1].queue != "project/p/cap:agent+docker" {
		t.Fatalf("implement was taken %+v, want once by mac, then by linux", runs)
	}
	if a, b := runs[0].req.Run, runs[1].req.Run; a.RunID != b.RunID || a.Attempt != 1 || b.Attempt != 1 {
		t.Errorf("run %s attempt %d, then run %s attempt %d; want the same run", a.RunID, a.Attempt, b.RunID, b.Attempt)
	}
	if !runs[0].req.HandBack || runs[1].req.HandBack {
		t.Errorf("the requests allow a hand-back: %v, then %v; want only the first", runs[0].req.HandBack, runs[1].req.HandBack)
	}
	if runs[1].slotsFreed != 0 {
		t.Errorf("%d agent-run slots were given back before the run ended, want none", runs[1].slotsFreed)
	}
	if got := w.rec.handedBack(); len(got) != 1 || got[0].RunID != runs[0].req.Run.RunID || !slices.Equal(got[0].Caps, []string{"agent", "docker"}) {
		t.Errorf("recorded %+v, want the run with agent and docker", got)
	}
	// mac never shows as the host of the run it handed back.
	if got := w.rec.hosts[0]; got != [2]string{runs[0].req.Run.RunID, "linux"} {
		t.Errorf("the first host recorded is %v, want linux on the implement run", got)
	}
	started, results := w.rec.stages()
	if !slices.Equal(started, []contract.Stage{contract.StageImplement, contract.StageReview}) || !slices.Equal(results, []string{"done", "done"}) {
		t.Errorf("recorded starts %v and results %v, want one run of each stage, done", started, results)
	}
	if w.itemState(item).CloseReason != ports.CloseCompleted {
		t.Errorf("the item didn't merge: states %v", w.rec.states())
	}
	if st.Daily.Runs != 2 {
		t.Errorf("daily runs %d, want 2: the implement and the review", st.Daily.Runs)
	}
	if n := w.dep.requests; n != 2 {
		t.Errorf("%d agent-run slot requests, want 2: the implement and the review", n)
	}
	noSlotLeak(t, st)
	w.dep.idle(t)
}

// TestFR14AC5_AMintRunIsHandedBack (#650): a mint run that moved to Docker is
// handed back as an item's run is.
func TestFR14AC5_AMintRunIsHandedBack(t *testing.T) {
	w := newMintWF(t)
	w.handle(contract.StageMint, minter("003-auth", validPlan("plans/003-auth", "003-auth")))
	h := twoHosts(w, contract.StageMint)
	r := w.mintAt(time.Minute)
	st := w.runProject()
	r.want(t, "")

	runs := h.of(contract.StageMint)
	if len(runs) != 2 || runs[0].host != "mac" || runs[1].host != "linux" || runs[1].queue != "project/p/cap:agent+docker" ||
		runs[0].req.Run.RunID != runs[1].req.Run.RunID {
		t.Fatalf("the mint was taken %+v, want once by mac, then the same run by linux", runs)
	}
	if ms := w.mintRuns(); len(ms) != 1 || ms[0].Attempt != 1 {
		t.Errorf("mint runs %+v, want one, attempt 1", ms)
	}
	if len(st.Plans) != 1 || st.Plans[0].State != core.StatePlanProposed || st.Daily.Runs != 1 {
		t.Errorf("plans %+v, daily runs %d; want one proposed and one unit", st.Plans, st.Daily.Runs)
	}
	noSlotLeak(t, st)
}

// TestFR14AC5_EachRunOfTheStageCanBeHandedBack (#650): the item keeps the set
// it started with, so the stage's next run waits on the old queue again and is
// handed back again. The set gets docker beside its other capabilities.
func TestFR14AC5_EachRunOfTheStageCanBeHandedBack(t *testing.T) {
	w := newWF(t)
	item := w.item()
	pass, n := passing("agent/"+string(item)), 0
	w.handle(contract.StageImplement, func(h *harness, in contract.Input, out string) string {
		if n++; n == 1 {
			return failing()(h, in, out)
		}
		return pass(h, in, out)
	})
	w.handle(contract.StageReview, approving())
	w.cfg.Item.StageCaps = map[contract.Stage][]string{contract.StageImplement: {"x", "agent"}}
	h := twoHosts(w, contract.StageImplement)
	w.closeIfOpen(item)
	st := w.runProject()

	var got []string
	for _, r := range h.of(contract.StageImplement) {
		got = append(got, fmt.Sprintf("%d %s %s", r.req.Run.Attempt, r.host, r.queue))
	}
	if want := []string{
		"1 mac project/p/cap:agent+x", "1 linux project/p/cap:agent+docker+x",
		"2 mac project/p/cap:agent+x", "2 linux project/p/cap:agent+docker+x",
	}; !slices.Equal(got, want) {
		t.Errorf("implement was taken\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if _, results := w.rec.stages(); !slices.Equal(results, []string{"failed", "done", "done"}) || st.Daily.Runs != 3 {
		t.Errorf("results %v and %d daily runs, want one failed attempt and 3 runs", results, st.Daily.Runs)
	}
}

// TestFR14AC5_ARunThatIsNotHandedBackReadsNoVersion (#650, work plan D1): a
// version that is first read in a replay stays the old one for the rest of the
// workflow run. So a workflow that moved from 0.6.0 can take a hand-back only
// while its earlier runs didn't read the version. Its requests allow one all the
// same.
func TestFR14AC5_ARunThatIsNotHandedBackReadsNoVersion(t *testing.T) {
	w := newWF(t)
	item := w.item()
	w.handle(contract.StageImplement, passing("agent/"+string(item)))
	w.handle(contract.StageReview, approving())
	reads := 0
	w.env.OnGetVersion(handBackVersion, workflow.DefaultVersion, workflow.Version(1)).Return(
		func(string, workflow.Version, workflow.Version) workflow.Version { reads++; return 1 }).Maybe()
	h := twoHosts(w, contract.StageAddress) // which this item doesn't reach
	w.runProject()
	for _, st := range []contract.Stage{contract.StageImplement, contract.StageReview} {
		if r := h.of(st); len(r) != 1 || r[0].host != "mac" || !r[0].req.HandBack {
			t.Errorf("%s was taken %+v, want once by mac, with a hand-back allowed", st, r)
		}
	}
	if reads != 0 {
		t.Errorf("the version was read %d times, want none", reads)
	}
}

// TestFR14AC5_OnlyADockerRunOnAHostWithoutDockerIsHandedBack: the worker hands
// back only a run whose stage uses docker in its profile, when it has no
// docker and the request allows it. It starts nothing then. A request that
// 0.6.0 queued, whose input says nothing, fails as it did there: it reaches the
// docker runner and never a weaker one (TECHNICAL-SPEC §6.4, #675 D20).
func TestFR14AC5_OnlyADockerRunOnAHostWithoutDockerIsHandedBack(t *testing.T) {
	for _, c := range []struct {
		name               string
		runner             string
		noDocker, handBack bool
		want               string // "handed back", or the runner that got the run
	}{
		{"docker stage, no docker", "docker", true, true, "handed back"},
		{"docker stage, docker", "docker", false, true, "docker"},
		{"local stage, no docker", "local", true, true, "local"},
		{"default runner, no docker", "", true, true, ""},
		{"unsandboxed stage, no docker", "local-unsandboxed", true, true, "local-unsandboxed"},
		{"queued by 0.6.0", "docker", true, false, "docker"},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness(t)
			rec := &recorder{}
			h.a.Projection, h.a.HostName, h.a.NoDocker = rec, "mac", c.noDocker
			h.a.Stages[contract.StageImplement] = StageConfig{Command: []string{"x"}, Runner: c.runner, Image: "i", TimeLimit: time.Hour}
			var ran []string
			h.a.Runner = runnerFunc(func(_ context.Context, s ports.RunSpec) (ports.RunOutcome, error) {
				ran = append(ran, s.Runner)
				return ports.RunOutcome{}, errors.New("can't start")
			})
			req := h.req(h.item(), core.RunStage{Stage: contract.StageImplement})
			req.HandBack = c.handBack
			rep, err := h.a.RunStage(context.Background(), req)
			if err != nil {
				t.Fatal(err)
			}
			if c.want == "handed back" {
				if !rep.NeedsDocker || rep.Event() != nil || rep.LogPath != "" {
					t.Errorf("report %+v, want only a hand-back", rep)
				}
				if len(ran) != 0 || len(rec.hosts) != 0 || len(h.sec.issued) != 0 || len(h.coder) != 0 {
					t.Errorf("runs %v, hosts %v, %d tokens, coder runs %v; want nothing started", ran, rec.hosts, len(h.sec.issued), h.coder)
				}
				return
			}
			if rep.NeedsDocker || rep.Result == nil || rep.Result.Outcome != contract.OutcomeFailed || !slices.Equal(ran, []string{c.want}) {
				t.Errorf("report %+v from runners %q, want a failed run of %q", rep, ran, c.want)
			}
		})
	}
}

// TestFR14AC5_ARequestFrom060AllowsNoHandBack: a request in the form 0.6.0
// queued it doesn't allow a hand-back, and the workflow's own does.
func TestFR14AC5_ARequestFrom060AllowsNoHandBack(t *testing.T) {
	old, err := json.Marshal(StageRequest{WorkflowID: "item/p/1", Item: "1", Claim: 1})
	if err != nil || strings.Contains(string(old), "HandBack") {
		t.Fatalf("a request without the flag names it: %s, %v", old, err)
	}
	var req StageRequest
	if err := json.Unmarshal([]byte(`{"WorkflowID":"item/p/1","Item":"1","Claim":1,"Run":{"RunID":"r","Stage":"implement","Attempt":1}}`), &req); err != nil {
		t.Fatal(err)
	}
	if req.HandBack {
		t.Error("a 0.6.0 request allows a hand-back")
	}
}

type runnerFunc func(context.Context, ports.RunSpec) (ports.RunOutcome, error)

func (f runnerFunc) Run(ctx context.Context, s ports.RunSpec) (ports.RunOutcome, error) {
	return f(ctx, s)
}

// TestFR14AC5_AStoppedRunIsNotQueuedAgain (#650): a stop ends a run that was
// handed back, whether it comes with the hand-back or while the run waits for a
// host with Docker. The run is recorded as stopped once.
func TestFR14AC5_AStoppedRunIsNotQueuedAgain(t *testing.T) {
	for name, want := range map[string]int{"with the hand-back": 1, "while it waits": 2} {
		t.Run(name, func(t *testing.T) {
			w := newWF(t)
			w.env.SetStartWorkflowOptions(client.StartWorkflowOptions{ID: "item/p/x"})
			stage := func(ctx workflow.Context) error {
				tctx, cancel := workflow.WithCancel(ctx)
				done, ended := false, false
				workflow.Go(tctx, func(ctx workflow.Context) {
					run := projection.StageRun{RunID: "r1", Item: "x", Stage: contract.StageImplement, Attempt: 1, Started: workflow.Now(ctx)}
					req := StageRequest{WorkflowID: "item/p/x", Item: "x", Claim: 1, Run: core.RunStage{RunID: "r1", Stage: contract.StageImplement, Attempt: 1}}
					e, _, ok := stageRun(ctx, ItemSettings{Project: "p"}, run, req, nil, &runSlot{})
					done, ended = true, ok || e != nil
				})
				workflow.GetSignalChannel(ctx, "stop").Receive(ctx, nil)
				cancel()
				if err := workflow.Await(ctx, func() bool { return done }); err != nil {
					return err
				}
				if ended {
					return errors.New("the stopped run reported an outcome")
				}
				return nil
			}
			w.env.RegisterWorkflowWithOptions(stage, workflow.RegisterOptions{Name: "stage"})
			over := make(chan struct{})
			defer close(over)
			var mu sync.Mutex
			queued := 0
			w.env.OnActivity("RunStage", mock.Anything, mock.Anything).Return(func(ctx context.Context, req StageRequest) (StageReport, error) {
				mu.Lock()
				queued++
				n := queued
				mu.Unlock()
				if n == want {
					// The test environment doesn't cancel a mock's context, so
					// the worker answers once the workflow has ended.
					w.env.SignalWorkflow("stop", nil)
					select {
					case <-ctx.Done():
					case <-over:
					}
				}
				return StageReport{NeedsDocker: req.HandBack}, nil
			})
			w.env.ExecuteWorkflow("stage")
			if err := w.env.GetWorkflowError(); err != nil {
				t.Fatal(err)
			}
			mu.Lock()
			defer mu.Unlock()
			if queued != want {
				t.Errorf("the run was queued %d times, want %d", queued, want)
			}
			if started, results := w.rec.stages(); len(started) != 1 || !slices.Equal(results, []string{"stopped"}) {
				t.Errorf("starts %v, results %v; want one run, stopped", started, results)
			}
		})
	}
}

// TestFR16AC1_AHandedBackRunThatIsCutShort (PR #685, round 3, R3): the run gets
// the stage's full time limit on the worker that keeps it, and a time-out or a
// lost worker there ends it as it ends any run: one row, and no third try.
func TestFR16AC1_AHandedBackRunThatIsCutShort(t *testing.T) {
	const limit = 47 * time.Minute
	for _, c := range []struct {
		name   string
		kind   enumspb.TimeoutType
		result string
		event  core.Event
	}{
		{"timed out", enumspb.TIMEOUT_TYPE_START_TO_CLOSE, "timed_out", core.StageTimedOut{}},
		{"lost worker", enumspb.TIMEOUT_TYPE_HEARTBEAT, contract.ReasonWorkerLost, core.StageCrashed{}},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newWF(t)
			w.env.SetStartWorkflowOptions(client.StartWorkflowOptions{ID: "item/p/x"})
			var got core.Event
			stage := func(ctx workflow.Context) error {
				run := projection.StageRun{RunID: "r1", Item: "x", Stage: contract.StageImplement, Attempt: 1, Started: workflow.Now(ctx)}
				req := StageRequest{WorkflowID: "item/p/x", Item: "x", Claim: 1, Run: core.RunStage{RunID: "r1", Stage: contract.StageImplement, Attempt: 1}}
				s := ItemSettings{Project: "p", Policy: core.Policy{Stages: map[contract.Stage]core.StageLimits{contract.StageImplement: {TimeLimit: limit}}}}
				e, _, ok := stageRun(ctx, s, run, req, nil, &runSlot{})
				if got = e; ok {
					return errors.New("the run was cut short, and stageRun says it ended well")
				}
				return nil
			}
			w.env.RegisterWorkflowWithOptions(stage, workflow.RegisterOptions{Name: "stage"})
			var limits []time.Duration
			w.env.OnActivity("RunStage", mock.Anything, mock.Anything).Return(func(ctx context.Context, req StageRequest) (StageReport, error) {
				limits = append(limits, activity.GetInfo(ctx).StartToCloseTimeout)
				if req.HandBack {
					return StageReport{NeedsDocker: true}, nil
				}
				return StageReport{}, temporal.NewTimeoutError(c.kind, nil)
			})
			w.env.ExecuteWorkflow("stage")
			if err := w.env.GetWorkflowError(); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(limits, []time.Duration{limit, limit}) {
				t.Errorf("time limits %v, want %s for the run before and after the hand-back", limits, limit)
			}
			if reflect.TypeOf(got) != reflect.TypeOf(c.event) {
				t.Errorf("event %T, want %T", got, c.event)
			}
			if started, results := w.rec.stages(); len(started) != 1 || !slices.Equal(results, []string{c.result}) {
				t.Errorf("starts %v, results %v; want one run, %s", started, results, c.result)
			}
		})
	}
}

// failingCaps is a Projection whose SetRunCaps answers with errs in turn, and
// then writes.
type failingCaps struct {
	*recorder
	errs []error
}

func (p *failingCaps) SetRunCaps(ctx context.Context, id string, caps []string) error {
	p.mu.Lock()
	if len(p.errs) > 0 {
		err := p.errs[0]
		p.errs = p.errs[1:]
		p.mu.Unlock()
		return err
	}
	p.mu.Unlock()
	return p.recorder.SetRunCaps(ctx, id, caps)
}

// TestFR14AC5_RunHandedBackReportsAFailedRecord (review R1, work plan #650 D4):
// a run with no row has nothing to record, and any other failure is returned, so
// that Temporal tries again. A worker with no projection records nothing.
func TestFR14AC5_RunHandedBackReportsAFailedRecord(t *testing.T) {
	locked := errors.New("database is locked")
	for _, c := range []struct {
		name      string
		err, want error
	}{
		{"recorded", nil, nil},
		{"no such run", fmt.Errorf("run r1: %w", ports.ErrNotFound), nil},
		{"another failure", locked, locked},
	} {
		rec := &failingCaps{recorder: &recorder{}, errs: []error{c.err}}
		if c.err == nil {
			rec.errs = nil
		}
		err := (&Activities{Projection: rec}).RunHandedBack(context.Background(), RunCaps{RunID: "r1", Caps: []string{"agent", "docker"}})
		if !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", c.name, err, c.want)
		}
		if n := len(rec.handedBack()); (n == 1) != (c.err == nil) {
			t.Errorf("%s: %d records", c.name, n)
		}
	}
	if err := (&Activities{}).RunHandedBack(context.Background(), RunCaps{RunID: "r1"}); err != nil {
		t.Errorf("no projection: %v", err)
	}
}

// TestFR14AC5_ARunIsQueuedAgainOnlyOnceItsSetIsRecorded (review R1, work plan
// #650 D4): the record fails twice and is tried again, and the worker with
// docker gets the run only after that.
func TestFR14AC5_ARunIsQueuedAgainOnlyOnceItsSetIsRecorded(t *testing.T) {
	w := newWF(t)
	locked := errors.New("database is locked")
	w.a.Projection = &failingCaps{recorder: w.rec, errs: []error{locked, locked}}
	item := w.item()
	pass, recorded := passing("agent/"+string(item)), -1
	w.handle(contract.StageImplement, func(h *harness, in contract.Input, out string) string {
		recorded = len(w.rec.handedBack())
		return pass(h, in, out)
	})
	w.handle(contract.StageReview, approving())
	h := twoHosts(w, contract.StageImplement)
	w.closeIfOpen(item)
	w.runProject()
	if r := h.of(contract.StageImplement); len(r) != 2 || r[1].host != "linux" || recorded != 1 {
		t.Errorf("implement was taken %+v with %d sets recorded, want linux second, with one", r, recorded)
	}
}
