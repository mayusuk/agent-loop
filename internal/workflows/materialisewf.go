package workflows

import (
	"errors"
	"fmt"

	enumspb "go.temporal.io/api/enums/v1"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/workflow"

	"github.com/mayusuk/agent-loop/internal/core"
)

// SignalPlanEnded is a materialise run's end, sent to the project (work
// plan #159 D1).
const SignalPlanEnded = "plan_ended"

// MaterialiseInput starts a MaterialiseWorkflow: the plan state after the
// decision that started materialise, and its Materialise action.
type MaterialiseInput struct {
	Settings   ItemSettings
	WorkflowID string
	Plan       core.PlanState
	Run        core.Materialise
}

// PlanEnded tells the project a materialise run ended, with the plan state
// and the plan commit it read last (work plan #159 D1, D2).
type PlanEnded struct {
	WorkflowID string
	Plan       core.PlanState
	Commit     string `json:",omitempty"`
}

// PlanView is the materialise query's answer.
type PlanView struct {
	State      core.PlanState
	NextAction string
	WaitReason string
}

type planWF struct {
	ctx        workflow.Context
	in         MaterialiseInput
	s          core.PlanState
	view       PlanView
	next       *core.Materialise
	ended      bool
	commit     string
	detail     string
	admissions workflow.ReceiveChannel
}

// MaterialiseWorkflow runs one materialise run of an approved plan
// (TECHNICAL-SPEC §6.1, FR-17) as the loop identity, with no handler. It
// decides each run's result with core.DecidePlan, rerunning on a crash and
// retrying a failed run (FR-16 AC1), and ends when the plan is
// materialised or waits for the owner in materialise_escalated. It then
// tells the project, which holds the plan until the owner's fix or
// abandon (work plan #159 D1).
func MaterialiseWorkflow(ctx workflow.Context, in MaterialiseInput) error {
	w := &planWF{ctx: ctx, in: in, s: in.Plan.Clone(), admissions: workflow.GetSignalChannel(ctx, SignalAdmission)}
	run := in.Run
	w.next = &run
	if err := workflow.SetQueryHandler(ctx, QueryState, func() (PlanView, error) {
		v := w.view
		v.State = w.s
		return v, nil
	}); err != nil {
		return err
	}
	defer w.tellProject()
	for !w.ended && w.next != nil && ctx.Err() == nil {
		a := *w.next
		w.next = nil
		if e := w.run(a); e != nil {
			w.decide(e)
		}
	}
	return nil
}

func (w *planWF) tellProject() {
	ctx, _ := workflow.NewDisconnectedContext(w.ctx)
	sig := PlanEnded{WorkflowID: w.in.WorkflowID, Plan: w.s, Commit: w.commit}
	if err := workflow.SignalExternalWorkflow(ctx, ProjectID(w.in.Settings.Project), "", SignalPlanEnded, sig).Get(ctx, nil); err != nil {
		workflow.GetLogger(ctx).Warn("project not told the materialise run ended", "error", err)
	}
}

func (w *planWF) decide(e core.Event) {
	s, actions := core.DecidePlan(w.s, e, w.in.Settings.Policy)
	w.s = s
	w.view.NextAction, w.view.WaitReason = "", ""
	for _, a := range actions {
		switch a := a.(type) {
		case core.Materialise:
			w.next = &a
		case core.EndPlan:
			w.ended = true
		case core.Wait:
			w.view.WaitReason = a.Reason
		}
		if _, ok := a.(core.RecordDecision); !ok && w.view.NextAction == "" {
			w.view.NextAction = a.Kind()
		}
	}
	if s.State == core.StateMaterialiseEscalated {
		w.ended = true
	}
	planActions(w.ctx, s, actions, w.detail)
}

// planActions carries out a planning decision's writes: the proposal
// marker, the notification and the decision record (#155 D11). Materialise,
// EndPlan and Wait are the caller's.
func planActions(ctx workflow.Context, s core.PlanState, actions []core.Action, detail string) {
	cctx := coreOpts(ctx)
	for _, a := range actions {
		var err error
		switch a := a.(type) {
		case core.MarkProposal:
			mk := core.SetMarker{Key: a.Key, Marker: a.Marker, On: a.On, OnChange: true}
			err = workflow.ExecuteActivity(cctx, acts.SetMarker, MarkerRequest{Change: a.Proposal, Action: mk}).Get(ctx, nil)
		case core.Notify:
			req := NotifyRequest{Item: s.PlanKey, Plan: true, Detail: detail, Action: a}
			if s.Escalation != nil {
				req.Merge = s.Escalation.Merge
			}
			err = workflow.ExecuteActivity(cctx, acts.Notify, req).Get(ctx, nil)
		case core.RecordDecision:
			err = workflow.ExecuteActivity(cctx, acts.RecordPlanDecision, PlanDecisionRequest{Plan: s, Record: a.Record}).Get(ctx, nil)
		}
		if err != nil {
			workflow.GetLogger(ctx).Error("action failed", "action", a.Kind(), "error", err)
		}
	}
}

// admit asks the project to start the run: a pause holds it, and it takes
// no daily-limit unit or WIP slot (work plan #159 D10). ok is false when
// the workflow was cancelled.
func (w *planWF) admit(ctx workflow.Context, runID string) bool {
	req := AdmitRequest{WorkflowID: w.in.WorkflowID, Item: w.s.PlanKey, RunID: runID, Mint: true}
	for {
		err := workflow.SignalExternalWorkflow(ctx, ProjectID(w.in.Settings.Project), "", SignalAdmit, req).Get(ctx, nil)
		if err == nil {
			break
		}
		if ctx.Err() != nil {
			return false
		}
		workflow.GetLogger(ctx).Warn("admission request not delivered; trying again", "error", err)
		if workflow.Sleep(ctx, orDuration(w.in.Settings.PollInterval, DefaultPollInterval)) != nil {
			return false
		}
	}
	for {
		var r AdmissionReply
		sel := workflow.NewSelector(ctx)
		sel.AddReceive(w.admissions, func(c workflow.ReceiveChannel, _ bool) { c.Receive(ctx, &r) })
		sel.AddReceive(ctx.Done(), func(workflow.ReceiveChannel, bool) {})
		sel.Select(ctx)
		if ctx.Err() != nil {
			return false
		}
		if r.RunID == runID {
			return true
		}
	}
}

// run is one materialise run: admission, then the Materialise activity on
// the core queue. Its time limit counts from the admitted start; a time
// limit is StageTimedOut, and an activity that errors or loses its worker
// is StageCrashed, rerun with the same attempt (D42, work plan #159 D9).
func (w *planWF) run(a core.Materialise) core.Event {
	ctx := w.ctx
	w.detail = ""
	if !w.admit(ctx, a.RunID) {
		return nil
	}
	actx := workflow.WithActivityOptions(ctx, workflow.ActivityOptions{
		TaskQueue:           CoreQueue,
		StartToCloseTimeout: stageLimit(w.in.Settings.Policy, core.StageMaterialise),
		HeartbeatTimeout:    heartbeatTimeout,
		RetryPolicy:         &temporal.RetryPolicy{MaximumAttempts: 1},
	})
	var rep MaterialiseReport
	err := workflow.ExecuteActivity(actx, acts.Materialise, MaterialiseRequest{WorkflowID: w.in.WorkflowID, Action: a}).Get(ctx, &rep)
	at := core.At{Time: workflow.Now(ctx)}
	if ctx.Err() != nil {
		return nil
	}
	if err != nil {
		var te *temporal.TimeoutError
		if errors.As(err, &te) && te.TimeoutType() == enumspb.TIMEOUT_TYPE_START_TO_CLOSE {
			return core.StageTimedOut{At: at, RunID: a.RunID}
		}
		workflow.GetLogger(ctx).Warn("materialise run lost", "error", err)
		return core.StageCrashed{At: at, RunID: a.RunID}
	}
	if rep.Commit != "" {
		w.commit = rep.Commit
	}
	w.detail = rep.Reason
	return core.MaterialiseResult{At: at, RunID: a.RunID, Outcome: rep.Outcome, Items: rep.Items, Tracking: rep.Tracking,
		Invalid: rep.Invalid, NotApproved: rep.NotApproved, Reason: rep.Reason}
}

// planText is a plan notification's message (work plan #159 D5).
func planText(plan string, req NotifyRequest) string {
	act := req.Action
	why := reasonText[act.Reason]
	if why == "" {
		why = "reason " + act.Reason
	}
	msg := fmt.Sprintf("Plan %s needs you: %s", plan, why)
	if req.Merge != "" && (act.Reason == core.ReasonMergedByNonOwner || act.Reason == core.ReasonPlanNotApproved) {
		msg += " (" + req.Merge + ")"
	}
	msg += "."
	if req.Detail != "" && act.Reason != core.ReasonPlanNotApproved {
		msg += " " + req.Detail + "."
	}
	return msg + fmt.Sprintf(" Merge a fix to the plan, or run agent-loop plan abandon %s.", plan)
}
