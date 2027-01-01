package workflows

import (
	"errors"
	"fmt"
	"slices"

	enumspb "go.temporal.io/api/enums/v1"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/workflow"

	"github.com/mayusuk/agent-loop/internal/core"
)

// SignalPlanState tells the project a plan workflow's state changed: it
// waits for the owner (materialise_escalated), or it ended (materialised;
// abandoned; a materialised plan is done: it leaves the project's planning
// state but its workflow stays until its tracking item is closed). Work
// plans #159 D1, #160 D3.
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
	// Wait: the plan had a workflow that was lost, whose materialise run can
	// live until its worker's next heartbeat. The first run waits for that
	// (TECHNICAL-SPEC §6.5), so that no item is created twice.
	Wait bool `json:",omitempty"`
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
	done       bool // the tracking item was closed (FR-17 AC10)
	events     int
	detail     string
	admissions workflow.ReceiveChannel
	versions   workflow.ReceiveChannel
	// wake ends the wait for a plan version, for an abandon that arrives
	// meanwhile; abandons are the Updates it answers (work plan #160 D1).
	wake     workflow.Channel
	abandons []*abandonReq
}

// abandonReq is one abandon Update, decided by the main loop: an Update
// handler has its own coroutine and can't use the workflow's context.
type abandonReq struct {
	reply PlanAbandonReply
	done  bool
}

// PlanAbandonReply is the plan workflow's answer to the owner's abandon
// (UpdatePlanAbandon): whether the plan was abandoned, and the state it is
// in, which says why not (FR-17 AC9, work plan #160 D1).
type PlanAbandonReply struct {
	Abandoned bool
	State     core.State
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
		versions: workflow.GetSignalChannel(ctx, SignalPlanVersion), wake: workflow.NewBufferedChannel(ctx, 1)}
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
	// The owner's abandon (FR-17 AC9) is an Update: it is decided at once,
	// and only a plan in materialise_escalated accepts it.
	if err := workflow.SetUpdateHandler(ctx, UpdatePlanAbandon, w.abandon); err != nil {
		return err
	}
	if in.Wait {
		if err := workflow.Sleep(ctx, heartbeatTimeout); err != nil {
			return err
		}
	}
	for ctx.Err() == nil {
		w.serveAbandons()
		switch {
		case w.next != nil:
			a := *w.next
			w.next = nil
			if e := w.run(a); e != nil {
				w.decide(e)
			}
		case w.watchesTasks():
			if w.events >= w.eventLimit() || workflow.GetInfo(ctx).GetContinueAsNewSuggested() {
				return w.continueAsNew()
			}
			w.checkTasks()
		case w.ended || w.s.State != core.StateMaterialiseEscalated:
			return w.end()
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
			return w.continueAsNew()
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

// continueAsNew carries the plan state and the version seen to a new run,
// after any Update in flight is answered.
func (w *planWF) continueAsNew() error {
	if err := w.awaitHandlers(); err != nil {
		return err
	}
	if w.s.State == core.StatePlanAbandoned {
		// An abandon was decided while the handlers were awaited.
		return nil
	}
	next := w.in
	next.Plan, next.Run, next.Seen, next.Wait = w.s.Clone(), nil, w.seen, false
	return workflow.NewContinueAsNewError(w.ctx, MaterialiseWorkflow, next)
}

// end is where the plan workflow ends, once any Update in flight is
// answered.
func (w *planWF) end() error { return w.awaitHandlers() }

// awaitHandlers waits for the Updates in flight, serving the abandons they
// wait on: an abandon handler waits for the main loop, so the loop can't
// just wait for the handler (work plan #160 D8).
func (w *planWF) awaitHandlers() error {
	for {
		w.serveAbandons()
		if workflow.AllHandlersFinished(w.ctx) {
			return nil
		}
		if err := workflow.Await(w.ctx, func() bool {
			return len(w.abandons) > 0 || workflow.AllHandlersFinished(w.ctx)
		}); err != nil {
			return err
		}
	}
}

// watchesTasks reports whether the workflow is a materialised plan still
// waiting for its task items to close (FR-17 AC10). A plan that ended
// before this version, in a recorded history, ends as it did (work plan
// #160 D3).
func (w *planWF) watchesTasks() bool {
	if w.s.State != core.StateMaterialised || w.done || w.s.Tracking == "" {
		return false
	}
	return workflow.GetVersion(w.ctx, "plan-tasks-closed", workflow.DefaultVersion, 1) >= 1
}

// checkTasks waits one supervisor interval, then checks whether every task
// item is closed. When it is, the tracking item is closed and the plan is
// done (FR-17 AC10, work plan #160 D3).
func (w *planWF) checkTasks() {
	every := orDuration(w.in.Settings.SupervisorInterval, DefaultSupervisorInterval)
	if workflow.Sleep(w.ctx, every) != nil {
		return
	}
	w.events++
	var all bool
	if err := workflow.ExecuteActivity(coreOpts(w.ctx, w.in.Settings.Project), acts.PlanTasks, PlanTasksRequest{Items: w.s.Items}).Get(w.ctx, &all); err != nil {
		workflow.GetLogger(w.ctx).Error("plan tasks not read", "plan", w.s.PlanKey, "error", err)
		return
	}
	if all {
		w.decide(core.PlanTasksClosed{At: core.At{Time: workflow.Now(w.ctx)}})
	}
}

// abandon is the UpdatePlanAbandon handler: the owner's abandon of a plan
// in materialise_escalated (FR-17 AC9). In any other state it changes
// nothing and the reply names the state. The main loop decides it.
func (w *planWF) abandon(ctx workflow.Context) (PlanAbandonReply, error) {
	if w.s.State != core.StateMaterialiseEscalated {
		return PlanAbandonReply{State: w.s.State}, nil
	}
	r := &abandonReq{}
	w.abandons = append(w.abandons, r)
	w.wake.SendAsync(struct{}{})
	if err := workflow.Await(ctx, func() bool { return r.done }); err != nil {
		return PlanAbandonReply{}, err
	}
	return r.reply, nil
}

// serveAbandons decides the abandons waiting. A plan that left
// materialise_escalated since the Update checked it ignores the abandon,
// and the reply says so.
func (w *planWF) serveAbandons() {
	for len(w.abandons) > 0 {
		r := w.abandons[0]
		w.abandons = w.abandons[1:]
		w.decide(core.PlanAbandoned{At: core.At{Time: workflow.Now(w.ctx)}})
		r.reply = PlanAbandonReply{Abandoned: w.s.State == core.StatePlanAbandoned, State: w.s.State}
		r.done = true
	}
}

// wait waits for the plan's next version from the project's poll, or for
// the owner's abandon (FR-17 AC9).
func (w *planWF) wait() {
	var v PlanVersionReport
	sel := workflow.NewSelector(w.ctx)
	sel.AddReceive(w.versions, func(c workflow.ReceiveChannel, _ bool) { c.Receive(w.ctx, &v) })
	abandoned := false
	sel.AddReceive(w.wake, func(c workflow.ReceiveChannel, _ bool) { c.Receive(w.ctx, nil); abandoned = true })
	sel.AddReceive(w.ctx.Done(), func(workflow.ReceiveChannel, bool) {})
	sel.Select(w.ctx)
	if w.ctx.Err() != nil || abandoned {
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
	cctx := coreOpts(w.ctx, w.in.Settings.Project)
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
			w.done = a.Reason == core.PlanDone
		case core.Wait:
			w.view.WaitReason = a.Reason
		}
		if _, ok := a.(core.RecordDecision); !ok && w.view.NextAction == "" {
			w.view.NextAction = a.Kind()
		}
	}
	planActions(w.ctx, w.in.Settings.Project, s, w.seen, actions, w.detail, w.in.WorkflowID)
	if s.State != before {
		w.tell()
	}
}

// planActions carries out a planning decision's writes: the proposal
// marker, the notification, the tracking item's close, the abandon's
// comment on the proposal and the tracking item, and the decision record
// (#155 D11, work plan #160 D2). seen is the plan version seen so far, which
// the plan's row keeps for a project that is set up again (work plan #705 D10).
// Materialise, EndPlan and Wait are the caller's.
func planActions(ctx workflow.Context, project string, s core.PlanState, seen PlanSeen, actions []core.Action, detail, wf string) {
	cctx := coreOpts(ctx, project)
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
		case core.CloseTracking:
			err = workflow.ExecuteActivity(cctx, acts.CloseTracking, CloseTrackingRequest{Action: a}).Get(ctx, nil)
		case core.RecordPlan:
			err = workflow.ExecuteActivity(cctx, acts.CommentPlan, PlanCommentRequest{Plan: s, Action: a, WorkflowID: wf}).Get(ctx, nil)
		case core.RecordDecision:
			err = workflow.ExecuteActivity(cctx, acts.RecordPlanDecision, PlanDecisionRequest{Plan: s, Record: a.Record, Seen: &seen}).Get(ctx, nil)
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
// the project's core queue. Its time limit counts from the admitted start; a time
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
		TaskQueue:           ProjectQueue(w.in.Settings.Project, CoreQueue),
		StartToCloseTimeout: stageLimit(w.in.Settings.Policy, core.StageMaterialise),
		HeartbeatTimeout:    heartbeatTimeout,
		RetryPolicy:         &temporal.RetryPolicy{MaximumAttempts: 1},
	})
	var rep MaterialiseReport
	// Before this version a run was told nothing of earlier runs' items.
	track := workflow.GetVersion(ctx, "plan-labelled", workflow.DefaultVersion, 1) >= 1
	req := MaterialiseRequest{WorkflowID: w.in.WorkflowID, Action: a}
	if track {
		req.Done = slices.Clone(w.s.Labelled)
	}
	err := workflow.ExecuteActivity(actx, acts.Materialise, req).Get(ctx, &rep)
	at := core.At{Time: workflow.Now(ctx)}
	if ctx.Err() != nil {
		return nil
	}
	if err != nil {
		if track {
			// A run that stopped part-way returns its error with the
			// items it finished as details (#216 D1).
			var ae *temporal.ApplicationError
			var done []string
			if errors.As(err, &ae) && ae.Type() == LabelledErrorType && ae.Details(&done) == nil {
				w.mergeLabelled(done)
			}
		}
		var te *temporal.TimeoutError
		if errors.As(err, &te) && te.TimeoutType() == enumspb.TIMEOUT_TYPE_START_TO_CLOSE {
			return core.StageTimedOut{At: at, RunID: a.RunID}
		}
		workflow.GetLogger(ctx).Warn("materialise run lost", "error", err)
		return core.StageCrashed{At: at, RunID: a.RunID}
	}
	if track {
		w.mergeLabelled(rep.Labelled)
	}
	if rep.Commit != "" {
		w.seen = PlanSeen{Commit: rep.Commit}
	}
	w.detail = rep.Reason
	return core.MaterialiseResult{At: at, RunID: a.RunID, Outcome: rep.Outcome, Items: rep.Items, Tracking: rep.Tracking,
		Invalid: rep.Invalid, NotApproved: rep.NotApproved, Reason: rep.Reason}
}

// mergeLabelled adds the task items a run finished to the plan's Labelled.
func (w *planWF) mergeLabelled(items []string) {
	for _, it := range items {
		if !slices.Contains(w.s.Labelled, it) {
			w.s.Labelled = append(w.s.Labelled, it)
		}
	}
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
