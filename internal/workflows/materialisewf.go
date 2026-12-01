package workflows

import (
	"errors"
	"fmt"

	enumspb "go.temporal.io/api/enums/v1"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/workflow"

	"github.com/mayusuk/agent-loop/internal/core"
)

// SignalPlanState tells the project a plan workflow's state changed: it
// waits for the owner (materialise_escalated), or it ended (materialised;
// T7 #160: abandoned, done). Work plan #159 D1.
const SignalPlanState = "plan_state"

// SignalPlanVersion is the plan's latest version, which the project's poll
// reads and sends a plan workflow waiting in materialise_escalated (work
// plan #159 D2).
const SignalPlanVersion = "plan_version"

// PlanEventLimit is how many plan versions and decisions a MaterialiseWorkflow
// run makes before it continues as new, so a plan that waits for the owner
// for weeks keeps a bounded history (work plan #159 D1).
const PlanEventLimit = 1000

// MaterialiseInput starts a MaterialiseWorkflow: the plan state after the
// decision that started it, and its Materialise action, or none for a plan
// that starts in materialise_escalated (a proposal a non-owner merged). On
// continue-as-new it carries the plan version the workflow last saw.
type MaterialiseInput struct {
	Settings   ItemSettings
	WorkflowID string
	Plan       core.PlanState
	Run        *core.Materialise `json:",omitempty"`
	Seen       PlanSeen          `json:",omitempty"`
}

// PlanSeen is the plan version the workflow last saw, against which a
// later version counts as a fix (FR-17 AC8, work plan #159 D2): a commit
// it read, or before any read the proposal that brought the plan in, or
// that the plan directory was missing.
type PlanSeen struct {
	Commit string `json:",omitempty"`
	Change string `json:",omitempty"`
	Absent bool   `json:",omitempty"`
}

// fix reports whether v is a version the workflow hasn't seen. An unknown
// seen version (none of the fields set) takes v as seen.
func (s PlanSeen) fix(v PlanVersionReport) bool {
	switch {
	case !v.Found:
		return false
	case s.Commit != "":
		return v.Commit != s.Commit
	case s.Change != "":
		return v.Change != s.Change
	default:
		return s.Absent
	}
}

// PlanUpdate is a plan's new state, for the project's copy (work plan #159
// D1).
type PlanUpdate struct {
	WorkflowID string
	Plan       core.PlanState
}

// PlanView is the materialise query's answer.
type PlanView struct {
	State      core.PlanState
	NextAction string
	WaitReason string
	Seen       PlanSeen
}

type planWF struct {
	ctx        workflow.Context
	in         MaterialiseInput
	s          core.PlanState
	seen       PlanSeen
	view       PlanView
	next       *core.Materialise
	ended      bool
	events     int
	detail     string
	admissions workflow.ReceiveChannel
	versions   workflow.ReceiveChannel
}

// MaterialiseWorkflow is a plan's workflow, plan/<project>/<plan-key>,
// from the owner's approval until the plan is done or abandoned
// (TECHNICAL-SPEC §6.1, FR-17). It runs materialise as the loop identity
// with no handler, deciding each run's result with core.DecidePlan:
// rerunning on a crash and retrying a failed run (FR-16 AC1). In
// materialise_escalated it stays and waits: the project's poll sends it
// the plan's latest version, and a version it hasn't seen is a fix, which
// restarts materialise when an owner merged it and escalates again
// otherwise (AC8). It continues as new after PlanEventLimit versions and
// decisions (work plan #159 D1, D2).
func MaterialiseWorkflow(ctx workflow.Context, in MaterialiseInput) error {
	w := &planWF{ctx: ctx, in: in, s: in.Plan.Clone(), seen: in.Seen, admissions: workflow.GetSignalChannel(ctx, SignalAdmission),
		versions: workflow.GetSignalChannel(ctx, SignalPlanVersion)}
	if in.Run != nil {
		run := *in.Run
		w.next = &run
	}
	if err := workflow.SetQueryHandler(ctx, QueryState, func() (PlanView, error) {
		v := w.view
		v.State, v.Seen = w.s, w.seen
		return v, nil
	}); err != nil {
		return err
	}
	// T7 (#160): the owner's abandon (FR-17 AC9) arrives here as a signal,
	// decided with w.decide(core.PlanAbandoned{...}); its RecordPlan action
	// is carried out in planActions.
	for ctx.Err() == nil {
		switch {
		case w.next != nil:
			a := *w.next
			w.next = nil
			if e := w.run(a); e != nil {
				w.decide(e)
			}
		case w.ended || w.s.State != core.StateMaterialiseEscalated:
			w.end()
			return nil
		case w.events >= w.eventLimit() || workflow.GetInfo(ctx).GetContinueAsNewSuggested():
			// Versions already received are decided first; one that
			// restarts materialise runs before the next run starts.
			var v PlanVersionReport
			for w.next == nil && w.versions.ReceiveAsync(&v) {
				w.version(v)
			}
			if w.next != nil || w.s.State != core.StateMaterialiseEscalated {
				continue
			}
			next := w.in
			next.Plan, next.Run, next.Seen = w.s.Clone(), nil, w.seen
			return workflow.NewContinueAsNewError(ctx, MaterialiseWorkflow, next)
		default:
			w.wait()
		}
	}
	return nil
}

func (w *planWF) eventLimit() int {
	if w.in.Settings.EventLimit > 0 {
		return w.in.Settings.EventLimit
	}
	return PlanEventLimit
}

// end is where the plan workflow ends. A materialised plan ends here for
// now; T7 (#160) waits here instead until every task item is closed, then
// closes the tracking item and records the plan done (FR-17 AC10).
func (w *planWF) end() {}

// wait waits for the plan's next version from the project's poll, or for
// the owner's abandon (T7 #160).
func (w *planWF) wait() {
	var v PlanVersionReport
	sel := workflow.NewSelector(w.ctx)
	sel.AddReceive(w.versions, func(c workflow.ReceiveChannel, _ bool) { c.Receive(w.ctx, &v) })
	sel.AddReceive(w.ctx.Done(), func(workflow.ReceiveChannel, bool) {})
	sel.Select(w.ctx)
	if w.ctx.Err() != nil {
		return
	}
	w.version(v)
}

// version decides a plan version: one the workflow hasn't seen is a fix,
// restarting materialise when an owner merged it and escalating again
// otherwise (FR-17 AC8, work plan #159 D2, D4).
func (w *planWF) version(v PlanVersionReport) {
	w.events++
	fix := w.seen.fix(v) && v.Fix != nil
	w.seen = v.seen()
	if fix {
		w.decide(*v.Fix)
	}
}

// read reads the plan's latest version on the base branch.
func (w *planWF) read() (PlanVersionReport, bool) {
	var v PlanVersionReport
	cctx := coreOpts(w.ctx)
	if err := workflow.ExecuteActivity(cctx, acts.PlanVersion, w.s.PlanKey).Get(w.ctx, &v); err != nil {
		workflow.GetLogger(w.ctx).Error("plan version not read", "plan", w.s.PlanKey, "error", err)
		return v, false
	}
	return v, true
}

// tell sends the project the plan's new state.
func (w *planWF) tell() {
	ctx, _ := workflow.NewDisconnectedContext(w.ctx)
	sig := PlanUpdate{WorkflowID: w.in.WorkflowID, Plan: w.s}
	if err := workflow.SignalExternalWorkflow(ctx, ProjectID(w.in.Settings.Project), "", SignalPlanState, sig).Get(ctx, nil); err != nil {
		workflow.GetLogger(ctx).Warn("project not told the plan state", "error", err)
	}
}

func (w *planWF) decide(e core.Event) {
	before := w.s.State
	s, actions := core.DecidePlan(w.s, e, w.in.Settings.Policy)
	w.s = s
	w.events++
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
	planActions(w.ctx, s, actions, w.detail)
	if s.State != before {
		w.tell()
	}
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
	// The version this run will read, so a fix merged while it runs, or
	// after it is lost, counts as unseen (work plan #159 D2).
	if v, ok := w.read(); ok {
		w.seen = v.seen()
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
		w.seen = PlanSeen{Commit: rep.Commit}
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
