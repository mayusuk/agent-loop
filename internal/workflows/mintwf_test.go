package workflows

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/mock"
	enumspb "go.temporal.io/api/enums/v1"
	"go.temporal.io/sdk/converter"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/workflow"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/internal/adapters/fake"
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
func (w *wfHarness) mintAt(d time.Duration) *mintReply { return w.mintEndedAt(d, nil) }

// mintEndedAt is mintAt for a last mint whose run ended was terminated.
func (w *wfHarness) mintEndedAt(d time.Duration, ended *EndedMint) *mintReply {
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
		}, MintRequest{Ended: ended})
	}, d)
	return r
}

// runProjectFrom is runProject from a given project state. A plan in st
// has no plan workflow running, so the poll's plan versions sent to it are
// accepted and dropped.
func (w *wfHarness) runProjectFrom(st *ProjectState) ProjectState {
	w.t.Helper()
	w.env.OnSignalExternalWorkflow(mock.Anything, DeploymentID, "", SignalRegister, mock.Anything).Return(nil).Maybe()
	w.env.OnSignalExternalWorkflow(mock.Anything, mock.Anything, "", SignalPlanVersion, mock.Anything).Return(nil).Maybe()
	w.deployment()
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
// anything, while the project or deployment is paused, a proposal is open, a materialise is running or escalated, or the daily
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
			if out.Minting != nil {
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
		// The held request already names the mint, so the board can tell
		// its (not yet started) run from a stale one (work plan #254 D2).
		if m := w.projectView(t).State.Minting; m == nil || m.MintID == "" {
			t.Errorf("minting while held %+v, want the mint's ID", m)
		}
		// No run is admitted while held, so the board must not look one
		// up (a stale row of a terminated mint with this ID is not it).
		if m := w.projectView(t).State.Minting; m != nil && m.StageRunID != "" {
			t.Errorf("held mint records run %q, want none (work plan #262 D1)", m.StageRunID)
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

// FR-16 AC1: a mint run that reaches its time limit (Temporal's
// start-to-close timeout, or the runner's own limit) escalates the mint to
// mint_escalated with time_limit and notifies; it is not run again.
func TestFR16AC1_MintTimeLimitEscalates(t *testing.T) {
	cases := map[string]func(StageRequest) (StageReport, error){
		"start-to-close timeout": func(StageRequest) (StageReport, error) {
			return StageReport{}, temporal.NewTimeoutError(enumspb.TIMEOUT_TYPE_START_TO_CLOSE, nil)
		},
		"runner time limit": func(req StageRequest) (StageReport, error) {
			return StageReport{TimedOut: &core.StageTimedOut{At: core.At{Time: time.Now()}, RunID: req.Run.RunID}}, nil
		},
	}
	for name, run := range cases {
		t.Run(name, func(t *testing.T) {
			w := newMintWF(t)
			w.handle(contract.StageMint, minter("003-auth", validPlan("plans/003-auth", "003-auth")))
			w.env.OnActivity("RunStage", mock.Anything, mock.Anything).Return(func(_ context.Context, req StageRequest) (StageReport, error) {
				return run(req)
			})
			r := w.mintAt(time.Minute)
			st := w.runProject()
			r.want(t, "")
			if runs := w.mintRuns(); len(runs) != 1 {
				t.Fatalf("mint runs = %+v, want one", runs)
			}
			if st.LastMint == nil || st.LastMint.State != core.StateMintEscalated || st.LastMint.Escalation == nil ||
				st.LastMint.Escalation.Reason != core.ReasonTimeLimit {
				t.Fatalf("last mint = %+v, want mint_escalated with time_limit", st.LastMint)
			}
			if !slices.Contains(w.notes.reasons(), core.ReasonTimeLimit) {
				t.Fatalf("notifications %v, want time_limit", w.notes.reasons())
			}
			if st.Minting != nil || len(st.Plans) != 0 {
				t.Fatalf("minting %+v, plans %+v after the escalation", st.Minting, st.Plans)
			}
		})
	}
}

// NFR-1 AC2, FR-16 AC1, D42: a mint run whose worker is lost a fourth time
// on one attempt escalates with worker_lost after three reruns of that
// attempt, and runs no fifth time.
func TestNFR1AC2_MintFourthCrashEscalates(t *testing.T) {
	w := newMintWF(t)
	w.handle(contract.StageMint, minter("003-auth", validPlan("plans/003-auth", "003-auth")))
	w.env.OnActivity("RunStage", mock.Anything, mock.Anything).Return(func(context.Context, StageRequest) (StageReport, error) {
		return StageReport{}, errKilled
	})
	r := w.mintAt(time.Minute)
	st := w.runProject()
	r.want(t, "")
	runs := w.mintRuns()
	if len(runs) != core.MaxCrashReruns+1 {
		t.Fatalf("mint runs = %+v, want %d", runs, core.MaxCrashReruns+1)
	}
	ids := map[string]bool{}
	for _, run := range runs {
		if run.Attempt != 1 || run.Item != "mint-1" || ids[run.ID] {
			t.Fatalf("mint runs = %+v, want attempt 1 of mint-1, each with a new run ID", runs)
		}
		ids[run.ID] = true
	}
	if st.LastMint == nil || st.LastMint.State != core.StateMintEscalated || st.LastMint.Escalation == nil ||
		st.LastMint.Escalation.Reason != core.ReasonWorkerLost {
		t.Fatalf("last mint = %+v, want mint_escalated with worker_lost", st.LastMint)
	}
	if !slices.Contains(w.notes.reasons(), core.ReasonWorkerLost) {
		t.Fatalf("notifications %v, want worker_lost", w.notes.reasons())
	}
	if st.Minting != nil {
		t.Fatalf("minting = %+v after the escalation", st.Minting)
	}
}

// FR-9 AC5, #158 D2: a mint that reports complete notifies and refuses no
// later mint; the next mint continues the plan state (decision numbers
// carry on). A complete mint pushes no plan branch, so the next mint ID is
// mint-1 again (INTEGRATION-SPEC §5.2 numbers past proposals and branches).
func TestFR9AC5_CompleteAllowsALaterMint(t *testing.T) {
	w := newMintWF(t)
	w.handle(contract.StageMint, func(_ *harness, in contract.Input, _ string) string {
		return resultJSON(in, "complete", map[string]any{})
	})
	first := w.mintAt(time.Minute)
	w.env.RegisterDelayedCallback(func() {
		w.handle(contract.StageMint, minter("003-auth", validPlan("plans/003-auth", "003-auth")))
	}, 20*time.Minute)
	second := w.mintAt(30 * time.Minute)
	st := w.runProject()
	first.want(t, "")
	second.want(t, "")
	var msgs []string
	for _, n := range w.notes.got {
		msgs = append(msgs, n.Message)
	}
	if !slices.Contains(msgs, "Mint mint-1: nothing is left to plan, so the project is complete.") {
		t.Fatalf("notifications %q, want the complete one for mint-1", msgs)
	}
	if runs := w.mintRuns(); len(runs) != 2 || runs[0].Item != "mint-1" || runs[1].Item != "mint-1" || runs[0].ID == runs[1].ID {
		t.Fatalf("mint runs = %+v, want two runs, each numbered past the proposals and branches", runs)
	}
	w.rec.mu.Lock()
	var states []core.State
	var seqs []int
	for _, d := range w.rec.plans {
		states = append(states, d.Plan.State)
		seqs = append(seqs, d.Record.Seq)
	}
	w.rec.mu.Unlock()
	if !slices.Contains(states, core.StateComplete) || states[len(states)-1] != core.StatePlanProposed {
		t.Fatalf("plan states %v", states)
	}
	if !slices.IsSorted(seqs) || len(slices.Compact(slices.Clone(seqs))) != len(seqs) {
		t.Fatalf("decision numbers %v, want one plan's numbers carried on", seqs)
	}
	if st.LastMint != nil || len(st.Plans) != 1 || st.Plans[0].State != core.StatePlanProposed || st.Plans[0].PlanKey != "003-auth" {
		t.Fatalf("planning = last %+v, plans %+v", st.LastMint, st.Plans)
	}
}

// FR-16 AC3, #158 D10: a reached daily spend limit refuses mint with
// daily_limit, though runs are left under the run limit.
func TestFR16AC3_DailySpendLimitRefusesMint(t *testing.T) {
	w := newMintWF(t)
	w.handle(contract.StageMint, minter("003-auth", validPlan("plans/003-auth", "003-auth")))
	w.cfg.DailyRuns = 10
	w.cfg.DailySpend = 5
	day := w.f.Now().UTC().Format(time.DateOnly)
	r := w.mintAt(time.Minute)
	w.runProjectFrom(&ProjectState{Daily: core.DailyCount{Day: day, Runs: 1}, Spend: Spend{Day: day, Amount: 5}})
	r.want(t, core.ReasonDailyLimit)
	if w.runs(contract.StageMint) != 0 {
		t.Fatalf("mint handler runs = %d, want 0", w.runs(contract.StageMint))
	}
}

// FR-16 AC3, #158 D10, #155 D10: a mint run whose cost reaches the daily
// spend limit has its retry refused at admission: the mint ends refused
// with daily_limit.
func TestFR16AC3_DailySpendLimitAtAdmissionEndsTheMint(t *testing.T) {
	w := newMintWF(t)
	w.cfg.DailySpend = 5
	w.handle(contract.StageMint, withUsage(failing(), `{"cost":6,"currency":"USD"}`))
	r := w.mintAt(time.Minute)
	st := w.runProject()
	r.want(t, "")
	if w.runs(contract.StageMint) != 1 {
		t.Fatalf("mint handler runs = %d, want 1", w.runs(contract.StageMint))
	}
	if st.LastMint == nil || st.LastMint.Refused == nil || st.LastMint.Refused.Reason != string(core.ReasonDailyLimit) {
		t.Fatalf("last mint = %+v, want refused with daily_limit", st.LastMint)
	}
	if st.Spend.Amount != 6 || st.Daily.Runs != 1 {
		t.Fatalf("spend %+v, daily %+v", st.Spend, st.Daily)
	}
}

// projectView queries the running project workflow.
func (w *wfHarness) projectView(t *testing.T) ProjectView {
	var pv ProjectView
	v, err := w.env.QueryWorkflow(QueryState)
	if err == nil {
		err = v.Get(&pv)
	}
	if err != nil {
		t.Errorf("project query: %v", err)
	}
	return pv
}

// sleepingMint is a MintWorkflow that runs for an hour without telling the
// project it ended.
func (w *wfHarness) sleepingMint() {
	w.env.OnWorkflow(MintWorkflow, mock.Anything, mock.Anything).Return(func(ctx workflow.Context, _ MintInput) error {
		return workflow.Sleep(ctx, time.Hour)
	})
}

// FR-9 AC1, AC6, #158 D4: while a mint runs, mint is refused with
// minter_running, and the refused start leaves the running mint marked.
func TestFR9AC1_MintRefusedWhileAMintRuns(t *testing.T) {
	w := newMintWF(t)
	w.sleepingMint()
	first := w.mintAt(time.Minute)
	second := w.mintAt(10 * time.Minute)
	var after *RunningMint
	w.env.RegisterDelayedCallback(func() { after = w.projectView(t).State.Minting }, 20*time.Minute)
	st := w.runProject()
	first.want(t, "")
	second.want(t, core.ReasonMinterRunning)
	if after == nil || after.WorkflowID != "mint/p" {
		t.Fatalf("minting = %+v after the refused start, want the running mint kept", after)
	}
	// The mint ends at 1h01m without telling the project; the project
	// frees the minter when it sees the child end.
	if st.Minting != nil {
		t.Fatalf("minting = %+v after the mint ended", st.Minting)
	}
}

// FR-9 AC1, #158 D4: a minter flag left set by a mint that ended without
// its mint_ended signal (in an earlier project run) refuses no mint: the
// start succeeds, so no minter runs, and the new mint goes on.
func TestFR9AC1_StaleMinterFlagAllowsMint(t *testing.T) {
	w := newMintWF(t)
	w.handle(contract.StageMint, minter("003-auth", validPlan("plans/003-auth", "003-auth")))
	day := w.f.Now().UTC().Format(time.DateOnly)
	r := w.mintAt(time.Minute)
	st := w.runProjectFrom(&ProjectState{Daily: core.DailyCount{Day: day},
		Minting: &RunningMint{WorkflowID: "mint/p", RunID: "terminated"}})
	r.want(t, "")
	if w.runs(contract.StageMint) != 1 || st.Minting != nil || len(st.Plans) != 1 {
		t.Fatalf("mint runs %d, minting %+v, plans %+v", w.runs(contract.StageMint), st.Minting, st.Plans)
	}
}

// FR-9 AC1, #158 D4: a stale minter flag with another reason to refuse
// keeps minter_running, the first reason MintAllowed gives.
func TestFR9AC1_StaleMinterFlagWithAnotherReasonRefuses(t *testing.T) {
	w := newMintWF(t)
	w.handle(contract.StageMint, minter("003-auth", validPlan("plans/003-auth", "003-auth")))
	day := w.f.Now().UTC().Format(time.DateOnly)
	r := w.mintAt(time.Minute)
	w.runProjectFrom(&ProjectState{Daily: core.DailyCount{Day: day},
		Minting: &RunningMint{WorkflowID: "mint/p", RunID: "terminated"},
		Plans:   []core.PlanState{{State: core.StatePlanProposed, PlanKey: "k", Proposal: "9"}}})
	r.want(t, core.ReasonMinterRunning)
	if w.runs(contract.StageMint) != 0 {
		t.Fatalf("mint handler runs = %d, want 0", w.runs(contract.StageMint))
	}
}

// #158 D4: a mint that ends with no error but without its mint_ended
// signal frees the minter when the project sees it end.
func TestFR9AC1_MintEndedWithoutSignalFreesTheMinter(t *testing.T) {
	w := newMintWF(t)
	w.env.OnWorkflow(MintWorkflow, mock.Anything, mock.Anything).Return(func(ctx workflow.Context, _ MintInput) error {
		return workflow.Sleep(ctx, 5*time.Minute)
	})
	r := w.mintAt(time.Minute)
	var during *RunningMint
	w.env.RegisterDelayedCallback(func() { during = w.projectView(t).State.Minting }, 3*time.Minute)
	st := w.runProject()
	r.want(t, "")
	if during == nil {
		t.Fatal("minter not marked running while the mint ran")
	}
	if st.Minting != nil {
		t.Fatalf("minting = %+v after the mint ended", st.Minting)
	}
}

// FR-12 AC4, #155 D5, #158 D11: a proposal closed without merging by a
// human (an owner or another account) rejects its plan: plan_rejected is
// recorded, the plan leaves the planning state and mint is allowed again.
// A close by the coder, reviewer or loop identity is ignored, so mint stays
// refused with open_proposal.
func TestFR12AC4_ProposalClosedRejectsThePlan(t *testing.T) {
	cases := []struct {
		name     string
		by       ports.Actor
		rejected bool
	}{
		{"owner", fake.Owner, true},
		{"another human", ports.Actor{ID: "777", Login: "someone", Kind: ports.ActorHuman}, true},
		{"coder", fake.Coder, false},
		{"reviewer", fake.Reviewer, false},
		{"loop", fake.Loop, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			w := newMintWF(t)
			w.handle(contract.StageMint, minter("003-auth", validPlan("plans/003-auth", "003-auth")))
			first := w.mintAt(time.Minute)
			w.env.RegisterDelayedCallback(func() {
				ps := w.proposals()
				if len(ps) != 1 {
					t.Errorf("proposals = %+v, want one", ps)
					return
				}
				if err := w.f.CloseChange(c.by, ps[0].Ref); err != nil {
					t.Errorf("close: %v", err)
				}
				w.handle(contract.StageMint, minter("004-billing", validPlan("plans/004-billing", "004-billing")))
			}, 10*time.Minute)
			second := w.mintAt(30 * time.Minute)
			st := w.runProject()
			first.want(t, "")
			w.rec.mu.Lock()
			var states []core.State
			for _, d := range w.rec.plans {
				states = append(states, d.Plan.State)
			}
			w.rec.mu.Unlock()
			if !c.rejected {
				second.want(t, core.ReasonOpenProposal)
				if len(st.Plans) != 1 || st.Plans[0].State != core.StatePlanProposed || slices.Contains(states, core.StatePlanRejected) {
					t.Fatalf("plans %+v, recorded states %v; want the plan still proposed", st.Plans, states)
				}
				return
			}
			second.want(t, "")
			if !slices.Contains(states, core.StatePlanRejected) {
				t.Fatalf("recorded plan states %v, want plan_rejected", states)
			}
			if len(st.Plans) != 1 || st.Plans[0].PlanKey != "004-billing" || st.Plans[0].State != core.StatePlanProposed {
				t.Fatalf("plans = %+v, want only the second mint's proposal", st.Plans)
			}
			if w.runs(contract.StageMint) != 2 {
				t.Fatalf("mint handler runs = %d, want 2", w.runs(contract.StageMint))
			}
		})
	}
}

// FR-9 AC1, #158 D1: a mint sent as the project workflow starts, while it
// rebuilds the day's count, is answered, not rejected as an unknown Update.
func TestFR9AC1_MintAsTheProjectStarts(t *testing.T) {
	w := newMintWF(t)
	w.handle(contract.StageMint, minter("003-auth", validPlan("plans/003-auth", "003-auth")))
	r := w.mintAt(0)
	st := w.runProject()
	r.want(t, "")
	if w.runs(contract.StageMint) != 1 || len(st.Plans) != 1 {
		t.Fatalf("mint runs %d, plans %+v", w.runs(contract.StageMint), st.Plans)
	}
}

// FR-14 AC2, work plan #262 D2: a started mint's run ID names its
// MintWorkflow execution (the core test shows two executions differ), so a
// reused mint ID does not give the run a terminated mint's ID.
func TestFR14AC2_MintRunIDNamesTheWorkflowExecution(t *testing.T) {
	w := newMintWF(t)
	w.handle(contract.StageMint, minter("003-auth", validPlan("plans/003-auth", "003-auth")))
	r := w.mintAt(time.Minute)
	w.runProject()
	r.want(t, "")
	runs := w.mintRuns()
	if len(runs) != 1 || !strings.HasPrefix(runs[0].ID, "mint/p#mint-1:mint:1:1@") || strings.HasSuffix(runs[0].ID, "@") {
		t.Fatalf("mint runs = %+v, want a run ID that ends in the execution's run ID", runs)
	}
}
