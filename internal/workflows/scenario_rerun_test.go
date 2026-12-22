package workflows

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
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
	s.escalatedNotStarted(b, "Reruns done: 2.", "https://ci.example.test/job-3")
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
	s.escalatedNotStarted(b, "was cancelled", "https://ci.example.test/job-1")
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
