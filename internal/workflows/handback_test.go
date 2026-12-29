package workflows

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/mock"
	"go.temporal.io/sdk/activity"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/internal/adapters/fake"
	"github.com/mayusuk/agent-loop/internal/core"
	"github.com/mayusuk/agent-loop/internal/ports"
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
}

// withoutDocker is a's worker on a host named name that has no Docker.
func withoutDocker(a *Activities, name string) *Activities {
	return &Activities{Config: a.Config, Tracker: a.Tracker, Host: a.Host, Workspace: a.Workspace,
		Runner: noDockerRunner{a.Runner}, Environments: a.Environments, Secrets: a.Secrets, Git: a.Git, Notifier: a.Notifier,
		CoderRuns: a.CoderRuns, Projection: a.Projection, HostName: name, Now: a.Now, RetryDelay: a.RetryDelay}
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
		h.mu.Lock()
		h.took = append(h.took, taken{on.HostName, q, req})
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
