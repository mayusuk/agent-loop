package workflows

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/mock"
	"go.temporal.io/sdk/converter"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/workflow"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/internal/core"
	"github.com/mayusuk/agent-loop/internal/ports"
)

// newMintWF is the workflow harness with a mint stage and the minter enabled.
func newMintWF(t *testing.T) *wfHarness {
	t.Helper()
	w := newWF(t)
	w.a.Stages[contract.StageMint] = StageConfig{Command: []string{"agent-loop-claude", "mint"}, TimeLimit: time.Hour}
	w.a.PlansDir = "plans/"
	w.a.SourceOfTruth = []string{"specs/001.md"}
	w.a.Types = []string{"feature", "bug"}
	w.cfg.MintEnabled = true
	return w
}

// mintReply is one mint Update's answer.
type mintReply struct {
	reply MintReply
	err   error
	done  bool
}

// mintAt sends the owner's mint to the project at d into the workflow run.
func (w *wfHarness) mintAt(d time.Duration) *mintReply {
	r := &mintReply{}
	w.env.RegisterDelayedCallback(func() {
		w.env.UpdateWorkflow(UpdateMint, "mint-"+d.String(), &testsuite.TestUpdateCallback{
			OnAccept: func() {},
			OnReject: func(err error) { r.err, r.done = err, true },
			OnComplete: func(v any, err error) {
				r.err, r.done = err, true
				if m, ok := v.(MintReply); ok {
					r.reply = m
				}
			},
		})
	}, d)
	return r
}

// runProjectFrom is runProject from a given project state.
func (w *wfHarness) runProjectFrom(st *ProjectState) ProjectState {
	w.t.Helper()
	w.env.OnSignalExternalWorkflow(mock.Anything, DeploymentID, "", SignalRegister, mock.Anything).Return(nil).Maybe()
	w.env.ExecuteWorkflow(ProjectWorkflow, ProjectInput{Config: w.cfg, State: st})
	var can *workflow.ContinueAsNewError
	if err := w.env.GetWorkflowError(); !errors.As(err, &can) {
		w.t.Fatalf("project workflow ended with %v, want continue-as-new", err)
	}
	var in ProjectInput
	if err := converter.GetDefaultDataConverter().FromPayloads(can.Input, &in); err != nil {
		w.t.Fatal(err)
	}
	return *in.State
}

func (r *mintReply) want(t *testing.T, refused core.Reason) {
	t.Helper()
	if !r.done || r.err != nil {
		t.Fatalf("mint reply: done %v, err %v", r.done, r.err)
	}
	if r.reply.Refused != refused || r.reply.WorkflowID != "mint/p" {
		t.Fatalf("mint reply = %+v, want refused %q for mint/p", r.reply, refused)
	}
}

func needsOwner() handler {
	return func(h *harness, in contract.Input, out string) string {
		write(h.t, out, "q.md", "Which spec first?")
		return resultJSON(in, "needs_owner", map[string]any{"question_file": "q.md"})
	}
}

func failing() handler {
	return func(h *harness, in contract.Input, _ string) string {
		return resultJSON(in, "failed", map[string]any{"reason": "no plan"})
	}
}

func (w *wfHarness) mintRuns() (runs []struct {
	ID      string
	Item    string
	Attempt int
}) {
	w.rec.mu.Lock()
	defer w.rec.mu.Unlock()
	for _, s := range w.rec.starts {
		if s.Stage == contract.StageMint {
			runs = append(runs, struct {
				ID      string
				Item    string
				Attempt int
			}{s.RunID, s.Item, s.Attempt})
		}
	}
	return runs
}

// FR-9 AC1, AC3, FR-16 AC3: the owner's mint starts mint/<project>, which
// opens the proposal. The run takes one daily-limit unit and no WIP slot,
// the plan is recorded in the plans table, and a later mint is refused
// while the proposal is open.
func TestFR16AC3_MintUsesADailyUnitAndNoWIPSlot(t *testing.T) {
	w := newMintWF(t)
	w.handle(contract.StageMint, minter("003-auth", validPlan("plans/003-auth", "003-auth")))
	first := w.mintAt(time.Minute)
	again := w.mintAt(30 * time.Minute)
	st := w.runProject()

	first.want(t, "")
	again.want(t, core.ReasonOpenProposal)
	if w.runs(contract.StageMint) != 1 {
		t.Fatalf("mint handler runs = %d, want 1", w.runs(contract.StageMint))
	}
	if st.Daily.Runs != 1 || len(st.Items) != 0 || len(st.Waiting) != 0 {
		t.Fatalf("daily runs %d, items %v, waiting %v; want one unit and no WIP slot", st.Daily.Runs, st.Items, st.Waiting)
	}
	if st.Minting != nil || st.LastMint != nil || len(st.Plans) != 1 {
		t.Fatalf("planning = minting %+v, last %+v, plans %+v", st.Minting, st.LastMint, st.Plans)
	}
	pl := st.Plans[0]
	if pl.State != core.StatePlanProposed || pl.PlanKey != "003-auth" || pl.MintID != "mint-1" || pl.Proposal == "" {
		t.Fatalf("plan = %+v", pl)
	}
	if runs := w.mintRuns(); len(runs) != 1 || runs[0].Item != "mint-1" || runs[0].Attempt != 1 {
		t.Fatalf("mint stage runs = %+v", runs)
	}
	w.rec.mu.Lock()
	last := w.rec.plans[len(w.rec.plans)-1]
	w.rec.mu.Unlock()
	if last.WorkflowID != "mint/p" || last.MintNumber != 1 || last.Plan.State != core.StatePlanProposed || last.Plan.PlanKey != "003-auth" {
		t.Fatalf("last plans row = %+v", last)
	}
	if ps := w.proposals(); len(ps) != 1 {
		t.Fatalf("proposals = %+v, want one", ps)
	}
}

// FR-9 AC1: mint is refused, with its reason and without starting
// anything, while the project or deployment is paused, a minter runs, a
// proposal is open, a materialise is running or escalated, or the daily
// limit is reached; and when the profile has no minter (#158 D3).
func TestFR9AC1_MintRefusals(t *testing.T) {
	day := func(w *wfHarness) string { return w.f.Now().UTC().Format(time.DateOnly) }
	cases := []struct {
		name string
		set  func(w *wfHarness, st *ProjectState)
		want core.Reason
	}{
		{"paused", func(_ *wfHarness, st *ProjectState) { st.Paused = true }, core.ReasonProjectPaused},
		{"deployment paused", func(_ *wfHarness, st *ProjectState) { st.DeploymentPaused = true }, core.ReasonProjectPaused},
		{"minter running", func(_ *wfHarness, st *ProjectState) { st.Minting = &RunningMint{WorkflowID: "mint/p", RunID: "r"} },
			core.ReasonMinterRunning},
		{"open proposal", func(_ *wfHarness, st *ProjectState) {
			st.Plans = []core.PlanState{{State: core.StatePlanProposed, PlanKey: "k", Proposal: "9"}}
		}, core.ReasonOpenProposal},
		{"materialising", func(_ *wfHarness, st *ProjectState) {
			st.Plans = []core.PlanState{{State: core.StateMaterialising, PlanKey: "k"}}
		}, core.ReasonMaterialiseUnfinished},
		{"materialise escalated", func(_ *wfHarness, st *ProjectState) {
			st.Plans = []core.PlanState{{State: core.StateMaterialiseEscalated, PlanKey: "k"}}
		}, core.ReasonMaterialiseUnfinished},
		{"daily limit", func(w *wfHarness, st *ProjectState) {
			w.cfg.DailyRuns = 2
			st.Daily = core.DailyCount{Day: day(w), Runs: 2}
		}, core.ReasonDailyLimit},
		{"minter disabled", func(w *wfHarness, _ *ProjectState) { w.cfg.MintEnabled = false }, ReasonMinterDisabled},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			w := newMintWF(t)
			w.handle(contract.StageMint, minter("k2", validPlan("plans/k2", "k2")))
			st := &ProjectState{Daily: core.DailyCount{Day: day(w)}}
			c.set(w, st)
			r := w.mintAt(time.Minute)
			out := w.runProjectFrom(st)
			r.want(t, c.want)
			if w.runs(contract.StageMint) != 0 || len(w.mintRuns()) != 0 {
				t.Fatalf("a refused mint ran: %d handler runs", w.runs(contract.StageMint))
			}
			if c.want != core.ReasonMinterRunning && out.Minting != nil {
				t.Fatalf("minting = %+v after a refusal", out.Minting)
			}
		})
	}
}

// FR-9 AC6: a second start while mint/<project> runs is refused by the
// workflow ID, even when the project no longer counts that minter as
// running (#158 D4).
func TestFR9AC6_SecondMintRefusedByWorkflowID(t *testing.T) {
	w := newMintWF(t)
	// The mint tells the project it ended, then keeps running.
	w.env.OnWorkflow(MintWorkflow, mock.Anything, mock.Anything).Return(func(ctx workflow.Context, in MintInput) error {
		sig := MintEnded{WorkflowID: in.WorkflowID, RunID: workflow.GetInfo(ctx).WorkflowExecution.RunID,
			Plan: core.PlanState{State: core.StateMintEscalated, MintID: "mint-1"}}
		if err := workflow.SignalExternalWorkflow(ctx, ProjectID("p"), "", SignalMintEnded, sig).Get(ctx, nil); err != nil {
			return err
		}
		return workflow.Sleep(ctx, time.Hour)
	})
	first := w.mintAt(time.Minute)
	second := w.mintAt(10 * time.Minute)
	st := w.runProject()
	first.want(t, "")
	second.want(t, core.ReasonMinterRunning)
	if st.Minting != nil {
		t.Fatalf("minting = %+v, want none after the refused start", st.Minting)
	}
}

// FR-10 AC4, FR-10 AC1: a needs_owner mint goes to mint_escalated and
// notifies; mint again leaves mint_escalated and continues the same plan
// state (#155 D8, #158 D2).
func TestFR10AC4_MintNeedsOwnerEscalatesAndMintAgainLeaves(t *testing.T) {
	w := newMintWF(t)
	w.handle(contract.StageMint, needsOwner())
	first := w.mintAt(time.Minute)
	w.env.RegisterDelayedCallback(func() {
		w.handle(contract.StageMint, minter("003-auth", validPlan("plans/003-auth", "003-auth")))
	}, 20*time.Minute)
	second := w.mintAt(30 * time.Minute)
	st := w.runProject()
	first.want(t, "")
	second.want(t, "")
	if !slices.Contains(w.notes.reasons(), core.ReasonNeedsOwner) {
		t.Fatalf("notifications %v, want needs_owner", w.notes.reasons())
	}
	w.rec.mu.Lock()
	var states []core.State
	var seqs []int
	for _, d := range w.rec.plans {
		states = append(states, d.Plan.State)
		seqs = append(seqs, d.Record.Seq)
	}
	w.rec.mu.Unlock()
	if !slices.Contains(states, core.StateMintEscalated) || states[len(states)-1] != core.StatePlanProposed {
		t.Fatalf("plan states %v", states)
	}
	if !slices.IsSorted(seqs) || slices.Compact(slices.Clone(seqs))[0] != 1 || len(slices.Compact(slices.Clone(seqs))) != len(seqs) {
		t.Fatalf("decision numbers %v, want one plan's numbers carried on", seqs)
	}
	if st.LastMint != nil || len(st.Plans) != 1 || st.Plans[0].State != core.StatePlanProposed {
		t.Fatalf("planning = last %+v, plans %+v", st.LastMint, st.Plans)
	}
}

// FR-18 AC1, FR-16 AC1: a mint that fails on every attempt escalates to
// mint_escalated with retries_exhausted and notifies.
func TestFR18AC1_MintRetriesExhaustedEscalate(t *testing.T) {
	w := newMintWF(t)
	w.handle(contract.StageMint, failing())
	r := w.mintAt(time.Minute)
	st := w.runProject()
	r.want(t, "")
	if w.runs(contract.StageMint) != core.DefaultAttempts {
		t.Fatalf("mint handler runs = %d, want %d", w.runs(contract.StageMint), core.DefaultAttempts)
	}
	if st.LastMint == nil || st.LastMint.State != core.StateMintEscalated || st.LastMint.Escalation.Reason != core.ReasonRetriesExhausted {
		t.Fatalf("last mint = %+v", st.LastMint)
	}
	if !slices.Contains(w.notes.reasons(), core.ReasonRetriesExhausted) {
		t.Fatalf("notifications %v", w.notes.reasons())
	}
	if st.Minting != nil {
		t.Fatalf("minting = %+v after the mint ended", st.Minting)
	}
}

// FR-9 AC1, #155 D10: the daily limit refusing a mint's retry at
// admission ends the mint with mint_refused and a notification; it never
// starts again by itself.
func TestFR9AC1_DailyLimitAtAdmissionEndsTheMint(t *testing.T) {
	w := newMintWF(t)
	w.cfg.DailyRuns = 1
	w.handle(contract.StageMint, failing())
	r := w.mintAt(time.Minute)
	st := w.runProject()
	r.want(t, "")
	if w.runs(contract.StageMint) != 1 {
		t.Fatalf("mint handler runs = %d, want 1", w.runs(contract.StageMint))
	}
	if st.LastMint == nil || st.LastMint.Refused == nil || st.LastMint.Refused.Reason != string(core.ReasonDailyLimit) {
		t.Fatalf("last mint = %+v", st.LastMint)
	}
	if !slices.Contains(w.notes.reasons(), string(core.EventMintRefused)) {
		t.Fatalf("notifications %v, want mint_refused", w.notes.reasons())
	}
}

// NFR-1, FR-16 AC1, D42: a worker crash during mint reruns it with the
// same attempt number and a new run ID.
func TestNFR1_MintCrashRerunsTheSameAttempt(t *testing.T) {
	w := newMintWF(t)
	w.handle(contract.StageMint, minter("003-auth", validPlan("plans/003-auth", "003-auth")))
	crashed := false
	w.env.OnActivity("RunStage", mock.Anything, mock.Anything).Return(func(ctx context.Context, req StageRequest) (StageReport, error) {
		if !crashed {
			crashed = true
			return StageReport{}, errKilled
		}
		return w.a.RunStage(ctx, req)
	})
	r := w.mintAt(time.Minute)
	st := w.runProject()
	r.want(t, "")
	runs := w.mintRuns()
	if len(runs) != 2 || runs[0].Attempt != 1 || runs[1].Attempt != 1 || runs[0].ID == runs[1].ID {
		t.Fatalf("mint runs = %+v, want two runs of attempt 1", runs)
	}
	if _, results := w.rec.stages(); !slices.Equal(results, []string{contract.ReasonWorkerLost, "done"}) {
		t.Fatalf("results = %v", results)
	}
	if len(st.Plans) != 1 || st.Plans[0].State != core.StatePlanProposed {
		t.Fatalf("plans = %+v", st.Plans)
	}
}

// §6 paragraph 2, FR-10 AC3: a project pause holds a mint run until the
// project resumes.
func TestFR10AC3_PauseHoldsAMintRun(t *testing.T) {
	w := newMintWF(t)
	w.handle(contract.StageMint, minter("003-auth", validPlan("plans/003-auth", "003-auth")))
	r := w.mintAt(time.Minute)
	w.env.RegisterDelayedCallback(func() { w.env.SignalWorkflow(SignalPause, PauseSignal{Paused: true}) }, time.Minute)
	w.env.RegisterDelayedCallback(func() {
		if w.runs(contract.StageMint) != 0 {
			t.Errorf("the mint ran while the project was paused")
		}
		w.env.SignalWorkflow(SignalPause, PauseSignal{Paused: false})
	}, 30*time.Minute)
	st := w.runProject()
	r.want(t, "")
	if w.runs(contract.StageMint) != 1 || len(st.Plans) != 1 {
		t.Fatalf("mint runs %d, plans %+v; want the held run to go on after resume", w.runs(contract.StageMint), st.Plans)
	}
}

// work plan #158 D9: a mint notification names the mint, not an item.
func TestFR11AC3_MintNotificationNamesTheMint(t *testing.T) {
	h := newHarness(t)
	n := &notices{}
	h.a.Notifier = n
	err := h.a.Notify(context.Background(), NotifyRequest{Item: "mint-2", Mint: true,
		Action: core.Notify{Key: "k", Event: contract.EventEscalate, Reason: core.ReasonNeedsOwner}})
	if err != nil {
		t.Fatal(err)
	}
	got := n.got[0]
	if got.Item != "" || got.Reason != core.ReasonNeedsOwner || got.Message != "Mint mint-2 needs you: the handler has a question for the owner. Run agent-loop mint again when it is settled." {
		t.Fatalf("notification = %+v", got)
	}
	for _, ev := range []contract.StatusEvent{core.EventMintRefused, core.EventComplete} {
		n.got = nil
		if err := h.a.Notify(context.Background(), NotifyRequest{Item: "mint-2", Mint: true, Action: core.Notify{Key: "k", Event: ev}}); err != nil {
			t.Fatal(err)
		}
		if n.got[0].Reason != string(ev) || n.got[0].Item != ports.ItemRef("") {
			t.Fatalf("%s notification = %+v", ev, n.got[0])
		}
	}
}
