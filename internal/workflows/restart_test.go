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
	"go.temporal.io/sdk/workflow"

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
	if !first.done || first.err == nil || !strings.Contains(first.err.Error(), "can't check whether the mint that was stopped") {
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

// How a project learns that the last mint's run was ended, and what it still
// held of it, in every pair (FR-9 AC1, AC3, work plan #704 D5, D9). A restart
// that stopped after it ended the run told the project nothing: then the
// owner's mint brings it. Each time the next mint waits for the agent and then
// names the proposal the lost mint opened.
func TestFR9AC3_AMintAfterALostOneOpensNoTwin(t *testing.T) {
	const ended = 30 * time.Second // after the project's start
	for _, tc := range []struct {
		name   string
		flag   bool // the project still has the mint as running
		signal time.Duration
		brings bool // the mint names the ended run
		repeat bool // the owner ran restart twice, and the second signal comes later
	}{
		{"signal, flag set", true, ended, false, false},
		{"signal, flag cleared", false, ended, false, false},
		{"signal twice", true, ended, false, true},
		{"signal and mint, flag set", true, ended, true, false},
		{"signal and mint, flag cleared", false, ended, true, false},
		{"no signal, flag set", true, 0, true, false},
		{"no signal, flag cleared", false, 0, true, false},
		{"signal read after the mint, flag set", true, ended + 20*time.Second, true, false},
		{"signal read after the mint, flag cleared", false, ended + 20*time.Second, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newMintWF(t)
			w.handle(contract.StageMint, minter("004-billing", validPlan("plans/004-billing", "004-billing")))
			stray := w.strayProposal()
			st := w.stuckMint("stuck")
			if !tc.flag {
				st.Minting = nil
			}
			var lost *EndedMint
			if tc.brings {
				lost = &EndedMint{RunID: "stuck", At: w.env.Now().Add(ended)}
			}
			if tc.signal > 0 {
				w.signalAt(tc.signal, SignalRestart, RestartSignal{WorkflowID: "mint/p", RunID: "stuck"})
			}
			if tc.repeat {
				w.signalAt(tc.signal+time.Minute, SignalRestart, RestartSignal{WorkflowID: "mint/p", RunID: "stuck"})
			}
			soon := w.mintEndedAt(ended+10*time.Second, lost)
			// A repeat doesn't start the wait again.
			late := w.mintEndedAt(ended+heartbeatTimeout+time.Second, lost)
			w.at(15*time.Minute, func() {
				if st := w.projectView(t).State; len(st.Slots.Held) != 0 || st.Minting != nil {
					t.Errorf("the lost mint still holds %+v, %+v", st.Slots.Held, st.Minting)
				}
			})
			w.at(20*time.Minute, func() { w.must(w.f.CloseChange(fake.Owner, stray)) })
			last := w.mintEndedAt(30*time.Minute, lost)
			end := w.runProjectFrom(st)
			soon.want(t, ReasonMintStopping)
			late.want(t, core.ReasonOpenProposal)
			if late.reply.Proposal != string(stray) {
				t.Errorf("refusal names %q, want %s", late.reply.Proposal, stray)
			}
			last.want(t, "")
			if w.runs(contract.StageMint) != 1 || end.LostMint != nil || len(end.Slots.Held) != 0 {
				t.Errorf("mint runs %d, lost mint %+v, slots %+v", w.runs(contract.StageMint), end.LostMint, end.Slots.Held)
			}
		})
	}
}

// A mint that names a run that ended long ago starts at once. What the lost
// mint held is freed, and the slot that the new one takes is its own.
func TestFR16AC2_ANewMintKeepsItsSlotWhenTheLostOnesIsFreed(t *testing.T) {
	w := newMintWF(t)
	w.cfg.AgentRuns = 1
	var mu sync.Mutex
	var got []core.Admission
	w.standIn("MintWorkflow", func(ctx workflow.Context, _ MintInput) error {
		return slotThenEnd(&got, &mu, nil, func(ctx workflow.Context) AdmitRequest {
			return AdmitRequest{WorkflowID: "mint/p", Item: "mint-2", RunID: "m2", Agent: true, Mint: true, Slots: true, Stage: contract.StageMint}
		})(ctx)
	})
	w.env.OnSignalExternalWorkflow(mock.Anything, "mint/p", "", SignalAdmission, mock.Anything).Return(nil).Maybe()
	mint := w.mintEndedAt(5*time.Second, &EndedMint{RunID: "stuck", At: w.env.Now().Add(-time.Hour)})
	var held []Slot
	w.at(3*time.Minute, func() { held = w.projectView(t).State.Slots.Held })
	w.runProjectFrom(w.stuckMint("stuck"))
	mint.want(t, "")
	if len(held) != 1 || held[0].RunID != "m2" {
		t.Errorf("slots held %+v, want the new mint's alone", held)
	}
}

// A mint that names an older run than the one that runs now frees nothing of
// it, and is refused as any second mint is.
func TestFR9AC6_AMintAfterALostOneLeavesTheRunningMintAlone(t *testing.T) {
	w := newMintWF(t)
	w.standIn("MintWorkflow", func(ctx workflow.Context, _ MintInput) error { return workflow.Sleep(ctx, 10*time.Hour) })
	first := w.mintAt(time.Minute)
	second := w.mintEndedAt(2*time.Minute, &EndedMint{RunID: "stuck", At: w.env.Now()})
	var after ProjectView
	w.at(3*time.Minute, func() { after = w.projectView(t) })
	w.runProjectFrom(&ProjectState{Daily: core.DailyCount{Day: w.f.Now().UTC().Format(time.DateOnly)}})
	first.want(t, "")
	second.want(t, core.ReasonMinterRunning)
	if after.State.Minting == nil || after.State.LostMint != nil {
		t.Errorf("minting %+v, lost mint %+v", after.State.Minting, after.State.LostMint)
	}
}

// The mint's result can reach the project after the run was ended: its
// proposal is then known, and refuses the next mint as any open one does.
func TestFR9AC1_ALostMintsResultStillCounts(t *testing.T) {
	w := newMintWF(t)
	stray := w.strayProposal()
	w.signalAt(time.Minute, SignalRestart, RestartSignal{WorkflowID: "mint/p", RunID: "stuck"})
	w.signalAt(2*time.Minute, SignalMintEnded, MintEnded{WorkflowID: "mint/p", RunID: "stuck",
		Plan: core.PlanState{State: core.StatePlanProposed, WorkflowID: "mint/p", MintID: "mint-1", PlanKey: "003-auth", Proposal: string(stray)}})
	mint := w.mintAt(2*time.Minute + 30*time.Second)
	w.runProjectFrom(w.stuckMint("stuck"))
	mint.want(t, core.ReasonOpenProposal)
	if mint.reply.Proposal != "" {
		t.Errorf("the refusal names %q as a lost mint's", mint.reply.Proposal)
	}
}

// FR-9 AC1: the checks for a lost mint come after all others, also when GitHub
// is away, and a pause while GitHub is asked still refuses.
func TestFR9AC1_TheLostMintIsCheckedLast(t *testing.T) {
	lost := RestartSignal{WorkflowID: "mint/p", RunID: "stuck"}
	t.Run("paused", func(t *testing.T) {
		w := newMintWF(t)
		w.env.OnActivity(acts.StrayProposal, mock.Anything, mock.Anything).Return("", errors.New("github is down")).Maybe()
		w.signalAt(time.Minute, SignalRestart, lost)
		w.signalAt(61*time.Second, SignalPause, PauseSignal{Paused: true})
		soon, late := w.mintAt(2*time.Minute), w.mintAt(10*time.Minute)
		w.runProjectFrom(w.stuckMint("stuck"))
		soon.want(t, core.ReasonProjectPaused)
		late.want(t, core.ReasonProjectPaused)
	})
	t.Run("unfinished plan", func(t *testing.T) {
		w := newMintWF(t)
		st := w.stuckMint("stuck")
		st.Plans = []core.PlanState{{State: core.StateMaterialising, PlanKey: "002-old", Proposal: "99"}}
		w.signalAt(time.Minute, SignalRestart, lost)
		soon := w.mintAt(2 * time.Minute)
		w.runProjectFrom(st)
		soon.want(t, core.ReasonMaterialiseUnfinished)
	})
	t.Run("paused while GitHub is asked", func(t *testing.T) {
		w := newMintWF(t)
		w.env.OnActivity(acts.StrayProposal, mock.Anything, mock.Anything).After(5*time.Second).Return("", nil)
		w.signalAt(time.Minute, SignalRestart, lost)
		mint := w.mintAt(10 * time.Minute)
		w.signalAt(10*time.Minute+2*time.Second, SignalPause, PauseSignal{Paused: true})
		w.runProjectFrom(w.stuckMint("stuck"))
		mint.want(t, core.ReasonProjectPaused)
	})
}
