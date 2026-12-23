package workflows

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/internal/adapters/fake"
	"github.com/mayusuk/agent-loop/internal/core"
	"github.com/mayusuk/agent-loop/internal/ports"
)

// TestTECH85_APushBeforeTheProviderLimitIsCheckedFirst (#640): an address run
// in findings mode pushes and then reports its provider's limit. The pushed
// head is checked before its gates and its review.
func TestTECH85_APushBeforeTheProviderLimitIsCheckedFirst(t *testing.T) {
	w, item, _ := envWF(t)
	branch := "agent/" + string(item)
	w.handle(contract.StageReview, findingThenAddressed())
	w.handle(contract.StageAddress, pushThenLimited(branch))
	w.runProject()
	w.wantStates(core.StateImplementing, core.StateVerifying, core.StateChecking, core.StateInReview, core.StateAddressing,
		core.StateWaitingLimit, core.StateVerifying, core.StateChecking, core.StateInReview, core.StateMerging, core.StateMerged)
	if n := w.runs(contract.StageAddress); n != 1 || len(w.checks) != 2 || w.checks[1].Dir.Head != w.head(branch) {
		t.Errorf("%d address runs, %d checks; want 1 and 2, the last on the pushed head", n, len(w.checks))
	}
}

// TestTECH85_APushBeforeACrashIsCheckedFirst (#640): the worker loses an
// address run that pushed, under a pause. No report says so: the workflow
// reads the branch.
func TestTECH85_APushBeforeACrashIsCheckedFirst(t *testing.T) {
	w, item, _ := envWF(t)
	branch := "agent/" + string(item)
	w.handle(contract.StageReview, findingThenAddressed())
	w.a.Runner = lostAddress{w.a.Runner, w, item}
	w.ownerAt(30*time.Minute, item, core.CommandResume)
	w.handle(contract.StageAddress, func(h *harness, in contract.Input, _ string) string {
		if err := h.f.SetGate(h.push(branch), "ci", ports.GatePass); err != nil {
			t.Errorf("gate: %v", err)
		}
		return resultJSON(in, "failed", map[string]any{"reason": "no"})
	})
	w.runProject()
	want := []core.State{core.StateImplementing, core.StateVerifying, core.StateChecking, core.StateInReview, core.StateAddressing,
		core.StatePaused, core.StateVerifying, core.StateChecking, core.StateInReview, core.StateMerging, core.StateMerged}
	if got := w.rec.states(); !slices.Equal(got, want) {
		t.Fatalf("states %v, want %v", got, want)
	}
	if _, results := w.rec.stages(); results[3] != contract.ReasonWorkerLost {
		t.Errorf("results %v, want the address run lost", results)
	}
	if len(w.checks) != 2 || w.checks[1].Dir.Head != w.head(branch) {
		t.Errorf("%d checks, want the last on the pushed head", len(w.checks))
	}
}

// TestTECH85_APushAfterTheReadIsCheckedFirst (#640 D14): an address run ended at
// its provider's limit with nothing pushed, and its push landed later, while
// the item waited. The feed names it, and it is checked before its review.
func TestTECH85_APushAfterTheReadIsCheckedFirst(t *testing.T) {
	w, item, _ := envWF(t)
	branch := "agent/" + string(item)
	w.handle(contract.StageReview, findingThenAddressed())
	w.handle(contract.StageAddress, limitedThen(1, time.Hour, "claude:me", nil))
	w.env.RegisterDelayedCallback(func() {
		// The event names no account: when it lands says whose it is (D47).
		if err := w.f.SetGate(w.pushFiles(fake.Owner, branch, nil), "ci", ports.GatePass); err != nil {
			t.Errorf("gate: %v", err)
		}
	}, 30*time.Minute)
	w.runProject()
	w.wantStates(core.StateImplementing, core.StateVerifying, core.StateChecking, core.StateInReview, core.StateAddressing,
		core.StateWaitingLimit, core.StateVerifying, core.StateChecking, core.StateInReview, core.StateMerging, core.StateMerged)
	if n := w.runs(contract.StageAddress); n != 1 || len(w.checks) != 2 || w.checks[1].Dir.Head != w.head(branch) {
		t.Errorf("%d address runs, %d checks; want 1 and 2, the last on the pushed head", n, len(w.checks))
	}
}

// lostAddress loses every address run once its handler ended, with the item
// paused meanwhile.
type lostAddress struct {
	ports.Runner
	w    *wfHarness
	item ports.ItemRef
}

func (l lostAddress) Run(ctx context.Context, s ports.RunSpec) (ports.RunOutcome, error) {
	n := l.w.runs(contract.StageAddress)
	out, err := l.Runner.Run(ctx, s)
	if l.w.runs(contract.StageAddress) == n {
		return out, err
	}
	if err := l.w.env.SignalWorkflowByID("item/p/"+string(l.item), SignalEvent,
		MustSignal(core.OwnerCommand{At: core.At{Time: l.w.env.Now()}, Command: core.CommandPause})); err != nil {
		l.w.t.Error(err)
	}
	return ports.RunOutcome{Started: l.w.env.Now()}, errors.New("the worker is gone")
}

// TestTECH85_ACutShortRunThatPushedNothing: the item goes on as before, with no
// other check.
func TestTECH85_ACutShortRunThatPushedNothing(t *testing.T) {
	w, item, _ := envWF(t)
	branch := "agent/" + string(item)
	w.handle(contract.StageReview, findingThenAddressed())
	address := addresser(contract.ReplyFixed, "", branch)
	w.handle(contract.StageAddress, limitedThen(1, time.Second, "claude:me", func(h *harness, in contract.Input, out string) string {
		res := address(h, in, out)
		h.f.SetGate(h.head(branch), "ci", ports.GatePass)
		return res
	}))
	w.runProject()
	if n := w.runs(contract.StageAddress); n != 2 || len(w.checks) != 2 || len(w.replies()) != 1 {
		t.Errorf("%d address runs, %d checks, %d replies; want 2, 2 and 1", n, len(w.checks), len(w.replies()))
	}
	if st := w.rec.states(); st[len(st)-1] != core.StateMerged {
		t.Errorf("states %v", st)
	}
}

func TestTECH85_PushedHead(t *testing.T) {
	h := newHarness(t)
	item := h.item()
	req := BranchHeadRequest{Item: string(item), Branch: 1}
	if head, err := h.a.PushedHead(t.Context(), req); err != nil || head != "" {
		t.Errorf("no branch: %q, %v", head, err)
	}
	ch := h.implemented(item)
	want := string(h.head("agent/" + string(item)))
	for _, r := range []BranchHeadRequest{req, {Item: string(item), Change: string(ch.Ref)}} {
		if head, err := h.a.PushedHead(t.Context(), r); err != nil || head != want {
			t.Errorf("%+v: %q, %v; want %s", r, head, err, want)
		}
	}
	// A fork's branch has the same name here; its head is no coder's.
	h.a.Host = &headsHost{CodeHost: h.a.Host, pr: "forked", fork: true}
	if head, err := h.a.PushedHead(t.Context(), BranchHeadRequest{Item: string(item), Change: string(ch.Ref)}); err != nil || head != "" {
		t.Errorf("a change from a fork: %q, %v; want no head", head, err)
	}
	if _, err := h.a.PushedHead(t.Context(), BranchHeadRequest{Item: string(item), Change: "404"}); !errors.Is(err, ports.ErrNotFound) {
		t.Errorf("a missing change: %v", err)
	}
}

// TestTECH85_APushTheReadMissed (#640 D14): a later implement run finds the
// commit on its branch when it starts. On the claim's first run nobody of the
// loop can have pushed it, and an address run's start is the change's head.
func TestTECH85_APushTheReadMissed(t *testing.T) {
	implement, address := core.RunStage{Stage: contract.StageImplement, Branch: 1}, core.RunStage{Stage: contract.StageAddress, Change: "57"}
	for _, c := range []struct {
		name          string
		run           core.RunStage
		started, head string
		first, want   bool
	}{
		{"the run pushed", implement, "", "h1", true, true},
		{"there at the claim", implement, "h1", "h1", true, false},
		{"there at a later run", implement, "h1", "h1", false, true},
		{"an address run pushed", address, "h1", "h2", false, true},
		{"an address run pushed nothing", address, "h1", "h1", false, false},
	} {
		if got := pushedByCoder(c.run, c.started, c.head, c.first); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}
