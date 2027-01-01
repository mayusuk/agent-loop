package workflows

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"go.temporal.io/sdk/workflow"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/internal/core"
	"github.com/mayusuk/agent-loop/internal/projection"
)

// MintWorkflowID is a project's MintWorkflow ID, mint/<project>: Temporal
// refuses a second running workflow with it, so a project has at most one
// minter (TECHNICAL-SPEC §6.1, FR-9 AC6).
func MintWorkflowID(project string) string { return "mint/" + project }

// ReasonMinterDisabled refuses a mint for a profile with no source_of_truth
// or no mint stage (TECHNICAL-SPEC §13, work plan #158 D3). It is checked
// before MintAllowed's reasons.
const ReasonMinterDisabled core.Reason = "minter_disabled"

// MintInput starts a MintWorkflow.
type MintInput struct {
	Settings   ItemSettings
	WorkflowID string
	// Prior is the plan of the project's last mint that opened no
	// proposal (mint_escalated, complete, or refused), which this mint
	// continues (#155 D8, work plan #158 D2).
	Prior *core.PlanState `json:",omitempty"`
}

// MintView is the mint query's answer.
type MintView struct {
	State      core.PlanState
	NextAction string
	WaitReason string
}

// MintReply is the project's answer to the owner's mint (UpdateMint): the
// workflow it started, or why it started none (FR-9 AC1).
type MintReply struct {
	WorkflowID string
	Refused    core.Reason `json:",omitempty"`
	// Proposal is, in a refusal for an open proposal of a mint that was
	// ended by a restart, that proposal (restart.go).
	Proposal string `json:",omitempty"`
}

// MintEnded tells the project a mint run ended, with its plan state (work
// plan #158 D2, D4). RunID is the MintWorkflow's run.
type MintEnded struct {
	WorkflowID string
	RunID      string
	Plan       core.PlanState
}

// mintRunIDPerExecVersion guards the mint execution's run ID in the mint
// stage's run IDs, so a mint started before it replays (work plan #262).
const mintRunIDPerExecVersion = "mint-run-id-per-execution"

type mintWF struct {
	ctx        workflow.Context
	in         MintInput
	s          core.PlanState
	view       projection.View
	next       *core.RunStage
	ended      bool
	admissions workflow.ReceiveChannel
}

// MintWorkflow runs one mint run (TECHNICAL-SPEC §6.1, FR-9): it works out
// the mint ID once, then decides each event with core.DecidePlan. It ends
// when the run does, at plan_proposed, mint_escalated, complete or a
// refusal, and tells the project the plan state it ended with.
func MintWorkflow(ctx workflow.Context, in MintInput) error {
	w := &mintWF{ctx: ctx, in: in, admissions: workflow.GetSignalChannel(ctx, SignalAdmission)}
	if in.Prior != nil {
		w.s = in.Prior.Clone()
	}
	if err := workflow.SetQueryHandler(ctx, QueryState, func() (MintView, error) {
		return MintView{State: w.s, NextAction: w.view.NextAction, WaitReason: w.view.WaitReason}, nil
	}); err != nil {
		return err
	}
	defer w.tellProject()

	var id string
	if err := workflow.ExecuteActivity(coreOpts(ctx, in.Settings.Project), acts.NextMintID).Get(ctx, &id); err != nil {
		return err
	}
	// The run ID names this execution, so a reused mint ID gives a new
	// mint's run an ID of its own (work plan #262 D2). A mint that started
	// before keeps the run IDs it recorded.
	exec := ""
	if workflow.GetVersion(ctx, mintRunIDPerExecVersion, workflow.DefaultVersion, 1) >= 1 {
		exec = workflow.GetInfo(ctx).WorkflowExecution.RunID
	}
	w.decide(core.MintRequested{At: core.At{Time: workflow.Now(ctx)}, WorkflowID: in.WorkflowID, MintID: id, Exec: exec})
	for !w.ended && ctx.Err() == nil {
		if w.next == nil {
			// A provider-limit wait: sleep until its end, then run the
			// same attempt again (work plan #178 D12).
			lw := w.s.LimitWait
			if lw == nil {
				break
			}
			if err := workflow.Sleep(ctx, max(lw.Until.Sub(workflow.Now(ctx)), 0)); err != nil {
				break
			}
			w.decide(core.ProviderLimitEnded{At: core.At{Time: workflow.Now(ctx)}})
			continue
		}
		a := *w.next
		w.next = nil
		if e := w.runStage(a); e != nil {
			w.decide(e)
		}
	}
	return nil
}

// tellProject signals the plan state the mint ended with to the project,
// which frees the minter (work plan #158 D4).
func (w *mintWF) tellProject() {
	ctx, _ := workflow.NewDisconnectedContext(w.ctx)
	sig := MintEnded{WorkflowID: w.in.WorkflowID, RunID: workflow.GetInfo(ctx).WorkflowExecution.RunID, Plan: w.s}
	if err := workflow.SignalExternalWorkflow(ctx, ProjectID(w.in.Settings.Project), "", SignalMintEnded, sig).Get(ctx, nil); err != nil {
		workflow.GetLogger(ctx).Warn("project not told the mint ended", "error", err)
	}
}

func (w *mintWF) decide(e core.Event) {
	s, actions := core.DecidePlan(w.s, e, w.in.Settings.Policy)
	changed := s.State != w.s.State
	w.s = s
	for _, a := range actions {
		if _, ok := a.(core.RecordDecision); !ok {
			changed = true
		}
	}
	if changed {
		w.view.NextAction, w.view.WaitReason = "", ""
		for _, a := range actions {
			if _, ok := a.(core.RecordDecision); !ok && w.view.NextAction == "" {
				w.view.NextAction = a.Kind()
			}
			if wt, ok := a.(core.Wait); ok {
				w.view.WaitReason = wt.Reason
			}
		}
	}
	for _, a := range actions {
		if err := w.do(a); err != nil {
			workflow.GetLogger(w.ctx).Error("action failed", "action", a.Kind(), "error", err)
		}
	}
}

func (w *mintWF) do(a core.Action) error {
	ctx := coreOpts(w.ctx, w.in.Settings.Project)
	switch a := a.(type) {
	case core.RunStage:
		w.next = &a
	case core.Notify:
		return workflow.ExecuteActivity(ctx, acts.Notify, NotifyRequest{Item: w.s.MintID, Mint: true, Action: a}).Get(ctx, nil)
	case core.MarkProposal:
		mk := core.SetMarker{Key: a.Key, Marker: a.Marker, On: a.On, OnChange: true}
		return workflow.ExecuteActivity(ctx, acts.SetMarker, MarkerRequest{Change: a.Proposal, Action: mk}).Get(ctx, nil)
	case core.RecordDecision:
		return workflow.ExecuteActivity(ctx, acts.RecordPlanDecision, PlanDecisionRequest{Plan: w.s, Record: a.Record}).Get(ctx, nil)
	case core.EndPlan:
		w.ended = true
	case core.ProviderHold:
		return signalProviderWait(w.ctx, w.in.Settings.Project, ProviderWaitSignal{WorkflowID: w.in.WorkflowID, Item: w.s.MintID,
			Stage: a.Stage, Scope: a.Scope, Until: a.Until})
	case core.Wait:
	default:
		return fmt.Errorf("workflows: %s is not a mint action", a.Kind())
	}
	return nil
}

// admit asks the project for the mint run's daily-limit unit, as an agent
// stage that takes no WIP slot (FR-16 AC3, work plan #158 D5). A pause
// holds the answer. again is AdmitRequest.Again. ok is false when the workflow
// was cancelled.
func (w *mintWF) admit(ctx workflow.Context, runID string, slots, again bool) (AdmissionReply, bool) {
	req := AdmitRequest{WorkflowID: w.in.WorkflowID, Item: w.s.MintID, RunID: runID, Agent: true, Mint: true, Slots: slots, Stage: contract.StageMint, Again: again}
	for {
		err := workflow.SignalExternalWorkflow(ctx, ProjectID(w.in.Settings.Project), "", SignalAdmit, req).Get(ctx, nil)
		if err == nil {
			break
		}
		if ctx.Err() != nil {
			return AdmissionReply{}, false
		}
		workflow.GetLogger(ctx).Warn("admission request not delivered; trying again", "error", err)
		if workflow.Sleep(ctx, orDuration(w.in.Settings.PollInterval, DefaultPollInterval)) != nil {
			return AdmissionReply{}, false
		}
	}
	for {
		var r AdmissionReply
		sel := workflow.NewSelector(ctx)
		sel.AddReceive(w.admissions, func(c workflow.ReceiveChannel, _ bool) { c.Receive(ctx, &r) })
		sel.AddReceive(ctx.Done(), func(workflow.ReceiveChannel, bool) {})
		sel.Select(ctx)
		if ctx.Err() != nil {
			return AdmissionReply{}, false
		}
		if r.RunID == runID && r.Admission != AdmitWaitSlot {
			return r, true
		}
	}
}

// runStage is one mint run: the project's admission, then the RunStage
// activity with the mint ID (TECHNICAL-SPEC §6.3, §6.5, #157 D2).
func (w *mintWF) runStage(a core.RunStage) core.Event {
	ctx := w.ctx
	// The mint run takes an agent-run slot and no WIP slot (FR-16 AC2).
	slots := slotsOn(ctx)
	slot := &runSlot{project: w.in.Settings.Project, workflowID: w.in.WorkflowID, runID: a.RunID, on: slots, held: true,
		ask: func(ctx workflow.Context) (AdmissionReply, bool) { return w.admit(ctx, a.RunID, slots, true) }}
	adm, ok := w.admit(ctx, a.RunID, slots, false)
	if !ok {
		slot.release(ctx)
		return nil
	}
	if adm.Admission == core.AdmitWaitingLimit {
		return adm.event(workflow.Now(ctx))
	}
	run := projection.StageRun{RunID: a.RunID, Item: w.s.MintID, Stage: a.Stage, Attempt: a.Attempt, Started: workflow.Now(ctx)}
	rs := a
	rs.Deadline = time.Time{}
	req := StageRequest{WorkflowID: w.in.WorkflowID, MintID: w.s.MintID, Run: rs}
	e, _, _ := stageRun(ctx, w.in.Settings, run, req, nil, slot)
	slot.release(ctx)
	return e
}

// PlanDecisionRequest is one planning decision for the projection.
type PlanDecisionRequest struct {
	Plan   core.PlanState
	Record core.DecisionRecord
	// Seen is the plan version seen so far, nil for a mint's decision.
	Seen *PlanSeen `json:",omitempty"`
}

// RecordPlanDecision writes a planning decision and the mint's plans row
// (TECHNICAL-SPEC §10, work plan #158 D6).
func (a *Activities) RecordPlanDecision(ctx context.Context, req PlanDecisionRequest) error {
	if a.Projection == nil {
		return nil
	}
	s := req.Plan
	n, err := strconv.Atoi(strings.TrimPrefix(s.MintID, "mint-"))
	if err != nil || !mintIDRe.MatchString(s.MintID) {
		return fmt.Errorf("workflows: plan decision for mint ID %q", s.MintID)
	}
	row := projection.PlanRow{Project: a.Project, MintID: s.MintID, PlanKey: s.PlanKey, State: s.State,
		Proposal: s.Proposal, Items: s.Items, Labelled: s.Labelled}
	if req.Seen != nil {
		b, err := json.Marshal(req.Seen)
		if err != nil {
			return err
		}
		row.Seen = string(b)
	}
	switch {
	case s.Escalation != nil:
		row.Reason = s.Escalation.Reason
	case s.Refused != nil:
		row.Reason = s.Refused.Reason
	}
	return a.Projection.RecordPlanDecision(ctx, projection.PlanDecision{WorkflowID: s.WorkflowID, MintNumber: n, Record: req.Record, Plan: row})
}
