package main

import (
	"os"
	"slices"
	"testing"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/internal/core"
	"github.com/mayusuk/agent-loop/internal/ports"
)

// TestScenario_GateFix_Live is gates before review and a gate fix on the
// GitHub test repository, with the scripted handler (plan #481 T8, work
// plan #489 D4): the change's first head waits in checking while its gate
// is pending, its gate fails, the coder gets a gate_failed address run
// naming the gate and pushes a fix, the gate passes, one clean review runs
// on the fix, and the loop merges. The release gate runs it as tier 3's
// "gate fix" run (`--tiers 3gatefix`). Skipped unless AGENT_LOOP_LIVE=1;
// docs/LIVE-SCENARIO.md has the setup.
func TestScenario_GateFix_Live(t *testing.T) {
	if os.Getenv("AGENT_LOOP_LIVE") != "1" {
		t.Skip("the live scenario runs only with AGENT_LOOP_LIVE=1")
	}
	lv := newLive(t, false)
	lv.steps(t, []liveStep{{"GateFixBeforeReview", lv.gateFix}})
	t.Run("NoCredentials", func(t *testing.T) { lv.noCredentials(t) })
}

func (lv *live) gateFix(t *testing.T) {
	g := lv.newItem(t, "G")
	var first string
	impl := lv.impl()
	finish := impl.finish
	impl.finish = func(in contract.Input, head string) (map[string]string, string, any) {
		// The first head's gate reads pending until the board shows the
		// item checking, before the change even exists.
		lv.setGate(ports.Commit(head), ports.GatePending)
		lv.mu.Lock()
		first = head
		lv.mu.Unlock()
		return finish(in, head)
	}
	var fix *contract.Input
	lv.on(g, contract.StageImplement, impl)
	lv.on(g, contract.StageAddress, lv.addr(address{push: true, during: func(in contract.Input) {
		lv.mu.Lock()
		fix = &in
		lv.mu.Unlock()
	}}))
	lv.on(g, contract.StageReview, lv.clean())

	lv.await(t, "G checking its first head's gate", func() bool { return lv.inState(g, core.StateChecking) })
	lv.mu.Lock()
	head := first
	lv.mu.Unlock()
	lv.setGate(ports.Commit(head), ports.GateFail)
	lv.await(t, "G merged", func() bool { return lv.merged(g) })

	if got := lv.stagesOf(g); !slices.Equal(got, []contract.Stage{contract.StageImplement, contract.StageAddress, contract.StageReview}) {
		t.Fatalf("G's runs %v, want implement, a gate fix, then one review", got)
	}
	lv.mu.Lock()
	in := fix
	lv.mu.Unlock()
	if in == nil || in.Address == nil || in.Address.Mode != contract.ModeGateFailed || len(in.Address.AnswerFindings) != 0 ||
		len(in.Address.AnswerManual) != 0 || in.Workspace.Head != head {
		t.Fatalf("the address run's input %+v, want gate_failed on %s with nothing to answer", in, head)
	}
	if fg := in.Address.FailedGates; len(fg) != 1 || fg[0].Name != lv.gate || fg[0].Conclusion != "failure" {
		t.Fatalf("failed_gates %+v, want the failed %s gate", fg, lv.gate)
	}

	var fixes []contract.Record
	for _, r := range lv.records(t, g, ports.RecordStatus) {
		if r.Event == contract.EventGateFix {
			fixes = append(fixes, r)
		}
	}
	if len(fixes) != 1 || fixes[0].Attempt != 1 || !slices.Equal(fixes[0].Gates, []string{lv.gate}) {
		t.Fatalf("gate_fix records %+v, want one, attempt 1, naming %s", fixes, lv.gate)
	}
	if n := lv.escalations(t, g); n != 0 {
		t.Fatalf("G escalated %d times", n)
	}
	refs := lv.changeRefs(g)
	if len(refs) != 1 {
		t.Fatalf("G's changes %v, want one", refs)
	}
	revs := lv.reviews(t, refs[0])
	if got := kinds(revs); !slices.Equal(got, []string{"round/1"}) {
		t.Fatalf("G's reviews %v, want round/1 only: none on the failed head", got)
	}
	if revs[0].Commit == head {
		t.Fatalf("the review ran on the failed head %s", head)
	}
	t.Logf("G: item %s, change %s, failed head %s, reviewed head %s", g, refs[0], head, revs[0].Commit)
}
