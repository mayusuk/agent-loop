package workflows

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/internal/adapters/fake"
	"github.com/mayusuk/agent-loop/internal/core"
	"github.com/mayusuk/agent-loop/internal/ports"
)

// A required gate whose job never got a runner (TECHNICAL-SPEC §8.4 rule 4a,
// D52, #581).

// rerunHost calls after with each rerun the code host took, 1 for the first.
// Its error is returned as if the worker died before the answer was kept.
type rerunHost struct {
	ports.CodeHost
	mu    sync.Mutex
	calls int
	after func(call int) error
}

func (h *rerunHost) RerunGate(ctx context.Context, ref ports.ChangeRef, gate string, key ports.IdemKey) error {
	if err := h.CodeHost.RerunGate(ctx, ref, gate, key); err != nil {
		return err
	}
	h.mu.Lock()
	h.calls++
	n := h.calls
	h.mu.Unlock()
	return h.after(n)
}

// stuckGate is a scenario with one item whose first gate job gets no runner.
func stuckGate(t *testing.T, cancelled bool) (*scen, ports.ItemRef, *rerunHost, *ports.Commit) {
	s := newScenario(t)
	host := &rerunHost{CodeHost: s.a.Host, after: func(int) error { return nil }}
	s.a.Host = host
	b := s.newItem("B")
	s.holdChecks(b)
	head := new(ports.Commit)
	impl := s.impl()
	s.on(b, contract.StageImplement, func(h *harness, in contract.Input, out string) string {
		res := impl(h, in, out)
		tip, err := s.f.BranchHead(branchOf(b))
		s.must(err)
		*head = tip
		s.must(s.f.SetGateNotStarted(*head, "ci", cancelled))
		return res
	})
	return s, b, host, head
}

func (s *scen) closeAt(d time.Duration, b ports.ItemRef) {
	s.at(d, func() {
		if !hasMarker(s.itemState(b), ports.MarkerNeedsOwner) {
			s.t.Error("no needs-owner label")
		}
		s.must(s.f.CloseItem(fake.Owner, b, ports.CloseNotDone)) // ends the run
	})
}

func TestScenario_NeverStartedGateIsRerunAndMerges(t *testing.T) {
	s, b, host, _ := stuckGate(t, false)
	host.after = func(call int) error {
		if call == 1 {
			// The worker dies between the rerun and its record.
			return fmt.Errorf("worker lost: %w", ports.ErrTransient)
		}
		s.release(b) // the job got a runner and passes
		return nil
	}
	s.on(b, contract.StageReview, s.clean())
	s.runProject()
	s.noCredentials()

	if !slices.Contains(s.itemStates(b), core.StateMerged) || len(s.escalations(b)) != 0 {
		t.Fatalf("states %v, escalations %v", s.itemStates(b), s.escalations(b))
	}
	if got := s.stagesOf(b); !slices.Equal(got, []contract.Stage{contract.StageImplement, contract.StageReview}) {
		t.Fatalf("stages %v, want no address run", got)
	}
	if got := s.f.Reruns(); len(got) != 1 || host.calls != 2 {
		t.Fatalf("reruns %v after %d calls, want one after two", got, host.calls)
	}
}

func TestScenario_NeverStartedGateUsesUpItsReruns(t *testing.T) {
	s, b, host, head := stuckGate(t, false)
	host.after = func(int) error { return s.f.SetGateNotStarted(*head, "ci", false) }
	s.closeAt(30*time.Minute, b)
	s.runProject()

	if got := s.f.Reruns(); len(got) != 2 {
		t.Fatalf("reruns %v, want the default 2", got)
	}
	s.escalatedNotStarted(b, "Reruns done: 2.", "used up", "https://ci.example.test/job-3")
}

func TestScenario_NeverStartedGateWithoutThePermission(t *testing.T) {
	s, b, _, _ := stuckGate(t, false)
	s.f.AllowReruns(false)
	s.closeAt(10*time.Minute, b)
	s.runProject()
	s.escalatedNotStarted(b, "refused the rerun", "actions: write", "https://ci.example.test/job-1")
}

func TestScenario_CancelledRunIsNotRerun(t *testing.T) {
	s, b, _, _ := stuckGate(t, true)
	s.closeAt(10*time.Minute, b)
	s.runProject()
	if got := s.f.Reruns(); len(got) != 0 {
		t.Fatalf("reruns %v", got)
	}
	s.escalatedNotStarted(b, "run was cancelled", "https://ci.example.test/job-1")
}

// escalatedNotStarted asserts one gate_not_started escalation, no run after
// implement, and a comment with each text.
func (s *scen) escalatedNotStarted(b ports.ItemRef, texts ...string) {
	s.t.Helper()
	if got := s.stagesOf(b); !slices.Equal(got, []contract.Stage{contract.StageImplement}) {
		s.t.Errorf("stages %v, want implement only", got)
	}
	if got := s.escalations(b); len(got) != 1 || !strings.Contains(got[0], "rule 4a") {
		s.t.Errorf("escalations %q", got)
	}
	all := s.posted.all()
	for _, w := range texts {
		if !strings.Contains(all, w) {
			s.t.Errorf("no comment has %q:\n%s", w, all)
		}
	}
}

// gatesHook calls before ahead of each gate read, 1 for the first.
type gatesHook struct {
	ports.CodeHost
	mu     sync.Mutex
	reads  int
	before func(read int, c ports.Commit)
}

func (h *gatesHook) Gates(ctx context.Context, ref ports.ChangeRef, c ports.Commit) ([]ports.GateResult, error) {
	h.mu.Lock()
	h.reads++
	n := h.reads
	h.mu.Unlock()
	h.before(n, c)
	return h.CodeHost.Gates(ctx, ref, c)
}

// oldRun is what a push leaves of the old head's run in a workflow whose
// concurrency group has cancel-in-progress: a job that was still queued never
// started, and one that was running failed.
type oldRun struct {
	name string
	set  func(f *fake.Fake, old ports.Commit) error
}

var oldRuns = []oldRun{
	{"queued", func(f *fake.Fake, old ports.Commit) error { return f.SetGateNotStarted(old, "ci", true) }},
	{"running", func(f *fake.Fake, old ports.Commit) error {
		return f.SetGateStatus(old, "ci", ports.GateFail, "https://ci.example/run/1")
	}},
}

// pushes moves the item's head as the owner and cancels the old head's run.
// The new head's gate passes.
func (s *scen) pushes(b ports.ItemRef, old ports.Commit, run oldRun) {
	s.t.Helper()
	_, err := s.f.Push(fake.Owner, branchOf(b))
	s.must(err)
	s.must(run.set(s.f, old))
	s.release(b)
}

// mergedWithoutHelp asserts the item merged with no escalation, address run
// or rerun.
func (s *scen) mergedWithoutHelp(b ports.ItemRef) {
	s.t.Helper()
	if !slices.Contains(s.itemStates(b), core.StateMerged) || len(s.escalations(b)) != 0 {
		s.t.Errorf("states %v, escalations %v, want merged", s.itemStates(b), s.escalations(b))
	}
	if slices.Contains(s.stagesOf(b), contract.StageAddress) || len(s.f.Reruns()) != 0 {
		s.t.Errorf("stages %v, reruns %v, want no address run and no rerun", s.stagesOf(b), s.f.Reruns())
	}
}

// Review #599 R1, R6: the push lands, the old head's run is cancelled, and
// the gates are read before the feed reports the push.
func TestScenario_PushCancelsTheRunInChecking(t *testing.T) {
	for _, run := range oldRuns {
		t.Run(run.name, func(t *testing.T) { pushInChecking(t, run) })
	}
}

func pushInChecking(t *testing.T, run oldRun) {
	s, b, host, _ := stuckGate(t, false)
	s.a.Host = &gatesHook{CodeHost: host, before: func(read int, c ports.Commit) {
		if read == 1 {
			s.pushes(b, c, run)
		}
	}}
	s.on(b, contract.StageReview, s.clean(), s.clean())
	// Not wanted: a gate fix for the old head would run this and merge.
	s.on(b, contract.StageAddress, s.addr(address{push: true}))
	s.closeIfStuck(b)
	s.runProject()
	s.mergedWithoutHelp(b)
}

// The same push while the merge facts are read.
func TestScenario_PushCancelsTheRunDuringTheMergeCheck(t *testing.T) {
	for _, run := range oldRuns {
		t.Run(run.name, func(t *testing.T) { pushInMerging(t, run) })
	}
}

func pushInMerging(t *testing.T, run oldRun) {
	s := newScenario(t)
	b := s.newItem("B")
	var merge bool
	hook := &gatesHook{CodeHost: s.a.Host}
	hook.before = func(_ int, c ports.Commit) {
		if ch, err := s.f.Host().ChangeForItem(context.Background(), b); err == nil && ch != nil && merge && ch.Head == c {
			merge = false
			s.pushes(b, c, run)
		}
	}
	s.a.Host = hook
	review := s.clean()
	s.on(b, contract.StageImplement, s.impl())
	s.on(b, contract.StageReview, func(h *harness, in contract.Input, out string) string {
		merge = true
		return review(h, in, out)
	}, s.clean())
	s.closeIfStuck(b)
	s.runProject()
	s.mergedWithoutHelp(b)
	if merge {
		t.Error("the push never happened")
	}
}

// The opposite of the push in merging: the gate of the reviewed head fails
// and the head stays, so the item escalates with gate_failed (TECHNICAL-SPEC
// §8.1 cause 5). In checking it starts a gate fix:
// TestFR5AC8_GateFixThenReviewAndMerge.
func TestScenario_FailedGateInMergingWithNoPushEscalates(t *testing.T) {
	s := newScenario(t)
	b := s.newItem("B")
	var reviewed atomic.Bool
	s.a.Host = &gatesHook{CodeHost: s.a.Host, before: func(_ int, c ports.Commit) {
		if reviewed.Load() {
			s.must(s.f.SetGate(c, "ci", ports.GateFail))
		}
	}}
	review := s.clean()
	s.on(b, contract.StageImplement, s.impl())
	s.on(b, contract.StageReview, func(h *harness, in contract.Input, out string) string {
		reviewed.Store(true)
		return review(h, in, out)
	})
	s.closeAt(30*time.Minute, b)
	s.runProject()
	if got := s.escalations(b); len(got) != 1 || !strings.Contains(got[0], "§8.1 cause 5") {
		t.Errorf("escalations %q, want one for the failed gate", got)
	}
	if got := s.stagesOf(b); !slices.Equal(got, []contract.Stage{contract.StageImplement, contract.StageReview}) {
		t.Errorf("stages %v", got)
	}
}

// Review #599 R2: the head moves while a project pause holds the rerun.
func TestScenario_RerunHeldByAPauseIsDroppedWhenTheHeadMoves(t *testing.T) {
	s, b, host, _ := stuckGate(t, false)
	s.a.Host = &gatesHook{CodeHost: host, before: func(read int, _ ports.Commit) {
		if read == 1 {
			s.env.SignalWorkflow(SignalPause, PauseSignal{Paused: true})
		}
	}}
	s.at(10*time.Minute, func() {
		if len(s.f.Reruns()) != 0 || !slices.Contains(s.itemStates(b), core.StateChecking) {
			t.Errorf("reruns %v, states %v, want a held rerun", s.f.Reruns(), s.itemStates(b))
		}
		_, err := s.f.Push(fake.Owner, branchOf(b))
		s.must(err)
		s.release(b)
	})
	s.at(20*time.Minute, func() { s.env.SignalWorkflow(SignalPause, PauseSignal{Paused: false}) })
	s.on(b, contract.StageReview, s.clean(), s.clean())
	s.closeIfStuck(b)
	s.runProject()
	s.mergedWithoutHelp(b)
	if host.calls != 0 {
		t.Errorf("%d reruns taken", host.calls)
	}
}

// closeIfStuck ends the scenario when the item is still open much later,
// after the 2 hour merge stage limit.
func (s *scen) closeIfStuck(b ports.ItemRef) {
	s.at(3*time.Hour, func() {
		if ch, err := s.f.Host().ChangeForItem(context.Background(), b); err == nil && ch != nil {
			s.t.Error("the item is stuck")
			s.must(s.f.CloseItem(fake.Owner, b, ports.CloseNotDone))
		}
	})
}
