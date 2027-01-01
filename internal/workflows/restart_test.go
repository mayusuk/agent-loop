package workflows

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/mock"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/internal/adapters/fake"
	"github.com/mayusuk/agent-loop/internal/core"
	"github.com/mayusuk/agent-loop/internal/ports"
)

// stuckMint is a project state whose mint run run holds an agent-run slot and
// continues an escalated mint.
func (w *wfHarness) stuckMint(run string) *ProjectState {
	return &ProjectState{
		Daily:    core.DailyCount{Day: w.f.Now().UTC().Format(time.DateOnly)},
		Minting:  &RunningMint{WorkflowID: "mint/p", RunID: run, MintID: "mint-1"},
		LastMint: &core.PlanState{State: core.StateMintEscalated, MintID: "mint-1", WorkflowID: "mint/p"},
		Slots:    SlotState{Held: []Slot{{WorkflowID: "mint/p", Item: "mint-1", RunID: "m1", Mint: true, Token: "project/p#1"}}},
	}
}

// strayProposal opens the plan proposal of a mint that the project lost.
func (w *wfHarness) strayProposal() ports.ChangeRef {
	w.t.Helper()
	w.pushFiles(fake.Owner, "agent/plan/mint-1", validPlan("plans/003-auth", "003-auth"))
	rec, err := record(contract.Record{Type: contract.RecordProposal, Key: "mint/p#mint-1:open_proposal:1", Plan: "003-auth"})
	if err != nil {
		w.t.Fatal(err)
	}
	ref, err := w.f.Host().OpenChange(context.Background(), ports.NewChange{Branch: "agent/plan/mint-1", Base: w.a.Repo.BaseBranch, Record: rec}, ports.IdentityCoder, "mint/p#mint-1:open_proposal:1")
	if err != nil {
		w.t.Fatal(err)
	}
	return ref
}

// FR-12 AC5, #704: the restart of a stuck mint frees the minter and its
// agent-run slot, and keeps the plan that the next mint continues. It starts
// no mint. The owner's mint is refused while an agent of the ended mint may
// still run, and starts after that.
func TestFR12AC5_ARestartedMintFreesTheMinter(t *testing.T) {
	w := newMintWF(t)
	w.handle(contract.StageMint, minter("003-auth", validPlan("plans/003-auth", "003-auth")))
	w.signalAt(time.Minute, SignalRestart, RestartSignal{WorkflowID: "mint/p", RunID: "stuck"})
	var after ProjectView
	w.env.RegisterDelayedCallback(func() { after = w.projectView(t) }, 90*time.Second)
	soon := w.mintAt(time.Minute + heartbeatTimeout - time.Second)
	later := w.mintAt(time.Minute + heartbeatTimeout + time.Second)
	st := w.runProjectFrom(w.stuckMint("stuck"))

	if after.State.Minting != nil || len(after.State.Slots.Held) != 0 || after.State.LastMint == nil {
		t.Fatalf("after the restart: minting %+v, slots %+v, last mint %+v", after.State.Minting, after.State.Slots.Held, after.State.LastMint)
	}
	if !slices.ContainsFunc(w.dep.released, func(s SlotToken) bool { return s.Token == "project/p#1" }) {
		t.Fatalf("slots given back to the deployment: %v", w.dep.released)
	}
	soon.want(t, ReasonMintStopping)
	later.want(t, "")
	if w.runs(contract.StageMint) != 1 || len(st.Plans) != 1 || st.LostMint != nil {
		t.Fatalf("mint runs %d, plans %+v, lost mint %+v", w.runs(contract.StageMint), st.Plans, st.LostMint)
	}
}

// FR-9 AC3, #704: the ended mint had opened its proposal, which the project
// never heard of. The owner's mint is refused, naming it, so no twin is
// opened, until the owner closes it.
func TestFR9AC3_AMintAfterARestartOpensNoTwin(t *testing.T) {
	w := newMintWF(t)
	w.handle(contract.StageMint, minter("004-billing", validPlan("plans/004-billing", "004-billing")))
	stray := w.strayProposal()
	w.signalAt(time.Minute, SignalRestart, RestartSignal{WorkflowID: "mint/p", RunID: "stuck"})
	first, again := w.mintAt(10*time.Minute), w.mintAt(20*time.Minute)
	w.env.RegisterDelayedCallback(func() {
		if n := w.runs(contract.StageMint); n != 0 {
			t.Errorf("mint handler runs = %d while the proposal is open", n)
		}
		if err := w.f.CloseChange(fake.Owner, stray); err != nil {
			t.Error(err)
		}
	}, 30*time.Minute)
	last := w.mintAt(40 * time.Minute)
	w.runProjectFrom(w.stuckMint("stuck"))
	for _, r := range []*mintReply{first, again} {
		r.want(t, core.ReasonOpenProposal)
		if r.reply.Proposal != string(stray) {
			t.Fatalf("refusal names %q, want %s", r.reply.Proposal, stray)
		}
	}
	last.want(t, "")
	if w.runs(contract.StageMint) != 1 {
		t.Fatalf("mint handler runs = %d, want 1", w.runs(contract.StageMint))
	}
}

// #704: when GitHub can't say whether a proposal is open, the mint says so
// and starts nothing, and the next one looks again.
func TestFR9AC3_AMintAfterARestartNeedsTheProposals(t *testing.T) {
	w := newMintWF(t)
	w.handle(contract.StageMint, minter("004-billing", validPlan("plans/004-billing", "004-billing")))
	down := true
	w.env.OnActivity(acts.StrayProposal, mock.Anything, mock.Anything).Return(func(ctx context.Context, known []string) (string, error) {
		if down {
			return "", errors.New("github is down")
		}
		return w.a.StrayProposal(ctx, known)
	})
	w.signalAt(time.Minute, SignalRestart, RestartSignal{WorkflowID: "mint/p", RunID: "stuck"})
	first := w.mintAt(10 * time.Minute)
	w.env.RegisterDelayedCallback(func() { down = false }, 20*time.Minute)
	again := w.mintAt(30 * time.Minute)
	w.runProjectFrom(w.stuckMint("stuck"))
	if !first.done || first.err == nil || !strings.Contains(first.err.Error(), "can't check whether the mint you restarted") {
		t.Fatalf("mint while GitHub is down: %+v", first)
	}
	again.want(t, "")
	if w.runs(contract.StageMint) != 1 {
		t.Fatalf("mint handler runs = %d, want 1", w.runs(contract.StageMint))
	}
}

// #704: a restart signal for an earlier run, such as a repeat that arrives
// late, frees nothing of the mint that runs now.
func TestFR12AC5_ALateRestartLeavesTheRunningMintAlone(t *testing.T) {
	w := newMintWF(t)
	w.signalAt(time.Minute, SignalRestart, RestartSignal{WorkflowID: "mint/p", RunID: "stuck"})
	st := w.runProjectFrom(w.stuckMint("newer"))
	if st.Minting == nil || len(st.Slots.Held) != 1 || st.LostMint != nil {
		t.Fatalf("minting %+v, slots %+v, lost mint %+v", st.Minting, st.Slots.Held, st.LostMint)
	}
}
