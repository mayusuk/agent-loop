package workflows

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"time"

	enumspb "go.temporal.io/api/enums/v1"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/workflow"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/internal/core"
	"github.com/mayusuk/agent-loop/internal/projection"
)

// acts is a nil Activities used only to name activities in workflow code.
var acts *Activities

// runStartWithDecisionVersion guards the run start that carries its
// decision, so histories recorded before it replay (work plan #255).
const runStartWithDecisionVersion = "run-start-with-decision"

// resumeReadsHeadVersion guards the head read before a resume by command
// (work plan #376 D47): a run that started before it resumes without it.
const resumeReadsHeadVersion = "resume-reads-head"

// gatesBeforeReviewVersion guards the checking state (TECHNICAL-SPEC §8.4,
// work plan #485 D8): an item workflow that started before it goes on
// starting reviews without a gate read, so its history replays.
const gatesBeforeReviewVersion = "gates-before-review"

// addressThresholdVersion guards address_threshold (product spec FR-6 AC2,
// D50, work plan #564 D7): an item workflow that started before it goes to
// the coder only for blocking findings, as it did, so its history replays.
const addressThresholdVersion = "address-threshold"

// bypassAtStageVersion marks the item runs that send the owner's bypass of a
// provider hold with their agent stages' admission requests. Runs that took
// such a resume on older code signalled it to the project instead, and their
// histories must replay (work plan #637 D3).
const bypassAtStageVersion = "provider-bypass-at-stage"

// coderPushReadVersion guards the environment check of a coder's commit that
// has no held result, and the read of the branch's head that finds one
// (TECHNICAL-SPEC §8.5). A workflow asks once, at its start (work plan #640 D6).
const coderPushReadVersion = "coder-push-read"

// handBackVersion guards the second queueing of a run that a worker without
// Docker handed back (#650). It is read only when that happens: a version first
// read in a replay stays the old one for the rest of the workflow run, so a
// read before every run would keep a workflow that moved from 0.6.0 from ever
// taking a hand-back (work plan #650 D1).
const handBackVersion = "docker-hand-back"

// fixCountVersion guards how a gate or environment fix that a limit stops is
// counted (TECHNICAL-SPEC §8.4 "The record", §8.5 "Counting", issue #688).
// Histories from before it, those of 0.7.0 included, hold decisions of the
// older count. It is read only at a decision that the two counts make
// differently, for the reason given for handBackVersion (work plan #688 D1),
// and at the start of a run that carries a count below 0 (D4).
const fixCountVersion = "fix-count-at-limit"

// Defaults (TECHNICAL-SPEC §6.2, §6.5).
const (
	DefaultPollInterval       = 60 * time.Second
	DefaultSupervisorInterval = 10 * time.Minute
	// ItemEventLimit is how many decisions an ItemWorkflow makes before it
	// continues as new (TECHNICAL-SPEC §6.2).
	ItemEventLimit   = 2000
	heartbeatTimeout = 2 * time.Minute
)

// ItemSettings are the project settings an item workflow needs.
type ItemSettings struct {
	Project string
	Policy  core.Policy
	// StageCaps are each stage's required capabilities; a stage with none
	// requires agent (TECHNICAL-SPEC §6.4).
	StageCaps map[contract.Stage][]string `json:",omitempty"`
	// PollInterval is the wait before a merge check again while a gate is
	// pending (TECHNICAL-SPEC §8.1 cause 6). Zero is 60 s.
	PollInterval time.Duration
	// EventLimit overrides ItemEventLimit (tests).
	EventLimit int `json:",omitempty"`
	// SupervisorInterval is how often a plan workflow checks whether its
	// task items are closed (FR-17 AC10, work plan #160 D3). Zero is 10
	// minutes.
	SupervisorInterval time.Duration `json:",omitempty"`
}

// ItemInput starts an ItemWorkflow: the claim, and on continue-as-new the
// state and the signals not yet decided.
type ItemInput struct {
	Settings   ItemSettings
	WorkflowID string
	Item       string
	ItemURL    string
	ItemType   string
	Claim      int
	State      *core.ItemState `json:",omitempty"`
	Pending    []ItemSignal    `json:",omitempty"`
	// Missing: the item was claimed before and its workflow was gone, so the
	// run takes it up again (missing.go). Claim is then set from the item's
	// records.
	Missing bool `json:",omitempty"`
	// Abort: the owner aborted the item while its lost run was stuck
	// (restart.go), so the run that takes it up aborts it.
	Abort bool `json:",omitempty"`
}

// ItemView is the item query's answer, for the board (TECHNICAL-SPEC
// §6.3).
type ItemView struct {
	State      core.ItemState
	NextAction string
	WaitReason string
	// Running is the run ID of the stage run, merge check or base update
	// in flight, if any.
	Running string
}

// task is the one stage run, base update or merge step in flight.
type task struct {
	seq    int
	id     string
	cancel workflow.CancelFunc
}

// outcome is a task's result for the main loop. A nil event means the task
// was stopped and nothing is decided.
type outcome struct {
	seq    int
	event  core.Event
	detail string
}

type itemWF struct {
	ctx       workflow.Context
	in        ItemInput
	s         core.ItemState
	decisions int
	view      projection.View
	// deciding is the projection input of the decision being carried out.
	deciding *DecisionRequest
	running  *task
	seq      int
	results  workflow.Channel
	waiting  map[string]workflow.Channel
	detail   string
	ended    bool
	// limit is the timer of the provider-limit wait that ends at
	// limitUntil (v0.2 plan D13).
	limit      workflow.Future
	limitUntil time.Time
}

// limitTimer returns the timer for the item's provider-limit wait, or nil
// when it isn't in one. The wait's end is in the state, so a run that
// continued as new makes the timer again.
func (w *itemWF) limitTimer() workflow.Future {
	lw := w.s.LimitWait
	if w.s.State != core.StateWaitingLimit || lw == nil || lw.Reason != core.WaitProviderLimit {
		return nil
	}
	if w.limit == nil || !w.limitUntil.Equal(lw.Until) {
		w.limitUntil = lw.Until
		w.limit = workflow.NewTimer(w.ctx, max(lw.Until.Sub(workflow.Now(w.ctx)), 0))
	}
	return w.limit
}

func (w *itemWF) coreCtx(ctx workflow.Context) workflow.Context {
	return coreOpts(ctx, w.in.Settings.Project)
}

// coreOpts are the options of an adapter activity, on the project's core
// queue.
func coreOpts(ctx workflow.Context, project string) workflow.Context {
	return workflow.WithActivityOptions(ctx, workflow.ActivityOptions{
		TaskQueue:           ProjectQueue(project, CoreQueue),
		StartToCloseTimeout: 5 * time.Minute,
		// Adapter activities are idempotent, so Temporal retries them
		// with backoff until they succeed (TECHNICAL-SPEC §6.5).
		RetryPolicy: &temporal.RetryPolicy{InitialInterval: time.Second, BackoffCoefficient: 2, MaximumInterval: 5 * time.Minute},
	})
}

// ItemWorkflow runs one claimed item's lifecycle (TECHNICAL-SPEC §6.3): it
// decides each event with core.Decide and carries out the actions. Its ID
// is item/<project>/<item>, the item's lock (FR-2 AC4).
func ItemWorkflow(ctx workflow.Context, in ItemInput) error {
	w := &itemWF{ctx: ctx, in: in, results: workflow.NewChannel(ctx), waiting: map[string]workflow.Channel{}}
	if err := workflow.SetQueryHandler(ctx, QueryState, func() (ItemView, error) {
		v := ItemView{State: w.s, NextAction: w.view.NextAction, WaitReason: w.view.WaitReason}
		if w.running != nil {
			v.Running = w.running.id
		}
		return v, nil
	}); err != nil {
		return err
	}
	w.in.Settings.Policy.NoGateCheck = workflow.GetVersion(ctx, gatesBeforeReviewVersion, workflow.DefaultVersion, 1) < 1
	if workflow.GetVersion(ctx, addressThresholdVersion, workflow.DefaultVersion, 1) < 1 {
		w.in.Settings.Policy.AddressThreshold = w.in.Settings.Policy.BlockingThreshold
		if w.in.Settings.Policy.AddressThreshold == 0 {
			w.in.Settings.Policy.AddressThreshold = core.DefaultBlockingThreshold
		}
	}
	if w.in.Settings.Policy.Environment {
		w.in.Settings.Policy.NoPushCheck = workflow.GetVersion(ctx, coderPushReadVersion, workflow.DefaultVersion, 1) < 1
	}
	signals := workflow.GetSignalChannel(ctx, SignalEvent)
	admissions := workflow.GetSignalChannel(ctx, SignalAdmission)
	workflow.Go(ctx, func(ctx workflow.Context) {
		for {
			var r AdmissionReply
			admissions.Receive(ctx, &r)
			if c := w.waiting[r.RunID]; c != nil {
				c.SendAsync(r)
			}
		}
	})

	if in.State != nil {
		w.s = *in.State
		w.raiseFixCounts()
		// The board keeps a provider-limit wait's text across
		// continue-as-new (FR-11 AC1).
		if lw := w.s.LimitWait; w.s.State == core.StateWaitingLimit && lw != nil && lw.Reason == core.WaitProviderLimit {
			w.view.WaitReason = core.ProviderWaitText(lw.Scope, lw.Until)
		}
	} else {
		var st core.Started
		req := LoadRequest{WorkflowID: in.WorkflowID, Item: in.Item, Claim: in.Claim}
		if in.Missing {
			rep, err := w.loadMissing(req)
			if err != nil {
				return err
			}
			if !rep.Claimed {
				w.end(reasonNotClaimed)
				return nil
			}
			st = rep.Started
			st.Missing.Aborted = st.Missing.Aborted || in.Abort
			w.in.Claim = st.Claim
		} else if err := workflow.ExecuteActivity(w.coreCtx(ctx), acts.LoadItem, req).Get(ctx, &st); err != nil {
			return err
		}
		st.Time = workflow.Now(ctx)
		w.decide(st)
	}
	for _, p := range in.Pending {
		if w.ended {
			break
		}
		if e := p.Event(); e != nil {
			w.decide(e)
		}
	}

	for !w.ended {
		if w.running == nil && w.decisions >= w.eventLimit() {
			return w.continueAsNew(signals)
		}
		var next core.Event
		var detail string
		sel := workflow.NewSelector(ctx)
		sel.AddReceive(signals, func(c workflow.ReceiveChannel, _ bool) {
			var s ItemSignal
			c.Receive(ctx, &s)
			next = s.Event()
		})
		sel.AddReceive(w.results, func(c workflow.ReceiveChannel, _ bool) {
			var o outcome
			c.Receive(ctx, &o)
			if w.running == nil || o.seq != w.running.seq {
				return // a stopped or replaced task
			}
			w.running = nil
			next, detail = o.event, o.detail
		})
		if t := w.limitTimer(); t != nil {
			sel.AddFuture(t, func(workflow.Future) {
				w.limit, w.limitUntil = nil, time.Time{}
				next = core.ProviderLimitEnded{At: core.At{Time: workflow.Now(ctx)}}
			})
		}
		sel.Select(ctx)
		if next == nil {
			continue
		}
		if c, ok := next.(core.OwnerCommand); ok && c.Command == core.CommandResume &&
			workflow.GetVersion(ctx, resumeReadsHeadVersion, workflow.DefaultVersion, 1) >= 1 {
			// Read the head before the resume, as Poll does for a marker
			// removal, so a push made while stopped is the owner's however
			// late the feed lists it (D47).
			var hm core.HeadMoved
			if err := workflow.ExecuteActivity(w.coreCtx(ctx), acts.HeadBeforeResume, w.in.Item).Get(ctx, &hm); err == nil && hm.Commit != "" {
				hm.At = c.At
				w.decide(hm)
			}
		}
		w.detail = detail
		w.decide(next)
		w.detail = ""
	}
	return nil
}

func (w *itemWF) eventLimit() int {
	if w.in.Settings.EventLimit > 0 {
		return w.in.Settings.EventLimit
	}
	return ItemEventLimit
}

// continueAsNew carries the state and every signal not yet decided into a
// new run (TECHNICAL-SPEC §6.2).
func (w *itemWF) continueAsNew(signals workflow.ReceiveChannel) error {
	next := w.in
	s := w.s
	next.State = &s
	next.Pending = nil
	for {
		var sig ItemSignal
		if !signals.ReceiveAsync(&sig) {
			break
		}
		next.Pending = append(next.Pending, sig)
	}
	return workflow.NewContinueAsNewError(w.ctx, ItemWorkflow, next)
}

// decide runs core.Decide and carries out its actions in order.
func (w *itemWF) decide(e core.Event) {
	ctx := w.ctx
	if m, ok := e.(core.ManualCommentChanged); ok && !m.HumanCleared {
		// A comment a human had cleared is open again (work plan D13).
		for _, c := range w.s.ManualComments {
			if c.ID == m.Comment && c.HumanCleared {
				m.Reopened = true
			}
		}
		e = m
	}
	s, actions := w.coreDecide(e)
	signalBypass := w.oldBypass(&s, actions)
	changed := s.State != w.s.State
	w.s = s
	w.deciding = nil
	w.decisions++
	// A decision that only records (an event with no effect) leaves the
	// next action and the wait as they were, so the board keeps showing
	// them (FR-11 AC1, work plan #25 D7).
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
		if rd, ok := a.(core.RecordDecision); ok {
			w.deciding = &DecisionRequest{State: w.s, Policy: w.in.Settings.Policy, Record: rd.Record, View: w.view}
		}
	}
	if signalBypass {
		w.log(signalProviderWait(ctx, w.in.Settings.Project, ProviderWaitSignal{WorkflowID: w.in.WorkflowID, Item: w.in.Item, Bypass: true}))
	}
	for _, a := range actions {
		if err := w.do(a); err != nil {
			workflow.GetLogger(ctx).Error("action failed", "action", a.Kind(), "error", err)
		}
	}
	if w.s.State == core.StateMerged && !w.ended {
		w.mergedByLoop()
	}
}

// coreDecide is core.Decide, with the older count of fixes where this run's
// history has it (fixCountVersion).
func (w *itemWF) coreDecide(e core.Event) (core.ItemState, []core.Action) {
	p := w.in.Settings.Policy
	s, actions := core.Decide(w.s, e, p)
	p.OldFixCount = true
	old, oldActions := core.Decide(w.s, e, p)
	if reflect.DeepEqual(s, old) && reflect.DeepEqual(actions, oldActions) ||
		workflow.GetVersion(w.ctx, fixCountVersion, workflow.DefaultVersion, 1) >= 1 {
		return s, actions
	}
	return old, oldActions
}

// raiseFixCounts ends the older count of fixes for a run that continues one
// which left a count below 0: from there the next fix would have no record, and
// the item one fix too many (TECHNICAL-SPEC §8.4 "Older items", work plan #688
// D4). A run that older code began so keeps the count its history has.
func (w *itemWF) raiseFixCounts() {
	if w.s.GateFixes >= 0 && w.s.EnvironmentFixes >= 0 ||
		workflow.GetVersion(w.ctx, fixCountVersion, workflow.DefaultVersion, 1) < 1 {
		return
	}
	w.s.GateFixes, w.s.EnvironmentFixes = max(w.s.GateFixes, 0), max(w.s.EnvironmentFixes, 0)
}

// oldBypass reports whether this decision signals the owner's bypass of a
// provider hold to the project, as code before #637 did: at the resume, or at
// the start of an environment fix. It then takes the bypass from the item.
func (w *itemWF) oldBypass(s *core.ItemState, actions []core.Action) bool {
	resumed := w.s.Held == nil && w.s.State == core.StateWaitingLimit && w.s.ProviderWaited > 0 && s.ProviderWaited == 0
	i := slices.IndexFunc(actions, func(a core.Action) bool { r, ok := a.(core.RunStage); return ok && r.Bypass })
	if !resumed && i < 0 || workflow.GetVersion(w.ctx, bypassAtStageVersion, workflow.DefaultVersion, 1) >= 1 {
		return false
	}
	s.HoldBypass = false
	if i >= 0 {
		r := actions[i].(core.RunStage)
		r.Bypass, s.Run.Bypass = false, false
		actions[i] = r
	}
	return true
}

// mergedByLoop ends the item after the loop's own merge (#11 D13, work
// plan D14): it clears in-progress, closes the item if the tracker didn't,
// and frees the WIP slot.
func (w *itemWF) mergedByLoop() {
	ctx := w.coreCtx(w.ctx)
	key := fmt.Sprintf("%s#%d:merged", w.in.WorkflowID, w.in.Claim)
	mk := core.SetMarker{Key: key + ":marker", Marker: core.MarkerInProgress, On: false}
	w.log(workflow.ExecuteActivity(ctx, acts.SetMarker, MarkerRequest{Item: w.in.Item, Action: mk}).Get(ctx, nil))
	w.log(workflow.ExecuteActivity(ctx, acts.CloseItem, CloseRequest{Item: w.in.Item, Key: key + ":close_item"}).Get(ctx, nil))
	w.end("merged")
}

func (w *itemWF) log(err error) {
	if err != nil {
		workflow.GetLogger(w.ctx).Error("activity failed", "error", err)
	}
}

func (w *itemWF) change() string {
	if w.s.Change == nil {
		return ""
	}
	return w.s.Change.Ref
}

// do carries out one action. Adapter actions run to completion here;
// stage runs, base updates and merge steps run as a task, and their
// outcome comes back as the next event.
func (w *itemWF) do(a core.Action) error {
	ctx := w.coreCtx(w.ctx)
	in := w.in
	switch a := a.(type) {
	case core.RunStage:
		dec, first := w.deciding, w.s.Starts == 1
		w.start(a.RunID, func(ctx workflow.Context) (core.Event, string) { return w.runStage(ctx, a, dec, first) })
	case core.CheckEnvironment:
		dec := w.deciding
		w.start(a.RunID, func(ctx workflow.Context) (core.Event, string) { return w.checkEnvironment(ctx, a, dec), "" })
	case core.PostHeld:
		w.start(a.Key, func(ctx workflow.Context) (core.Event, string) { return w.postHeld(ctx, a), "" })
	case core.UpdateBase:
		w.start(a.Key, func(ctx workflow.Context) (core.Event, string) { return w.updateBase(ctx, a), "" })
	case core.CheckMerge:
		id := fmt.Sprintf("%s#%d:check_merge:%d", in.WorkflowID, in.Claim, w.s.Seq)
		w.start(id, func(ctx workflow.Context) (core.Event, string) { return w.checkMerge(ctx, id, a), "" })
	case core.CheckGates:
		id := fmt.Sprintf("%s#%d:check_gates:%d", in.WorkflowID, in.Claim, w.s.Seq)
		w.start(id, func(ctx workflow.Context) (core.Event, string) { return w.checkGates(ctx, id, a), "" })
	case core.RerunGate:
		w.start(a.Key, func(ctx workflow.Context) (core.Event, string) { return w.rerunGate(ctx, a), "" })
	case core.Merge:
		w.start(a.Key, func(ctx workflow.Context) (core.Event, string) { return w.merge(ctx, a), "" })
	case core.StopRun:
		if w.running != nil && w.running.id == a.RunID {
			w.running.cancel()
			w.running = nil
		}
	case core.SetMarker:
		return workflow.ExecuteActivity(ctx, acts.SetMarker, MarkerRequest{Item: in.Item, Action: a, Change: w.change()}).Get(ctx, nil)
	case core.PostStatus:
		req := StatusRequest{Item: in.Item, Claim: in.Claim, Action: a}
		if a.Reason == core.ReasonNeedsOwner || a.Event == contract.EventBlocked {
			req.DetailFile = w.detail
		}
		return workflow.ExecuteActivity(ctx, acts.PostStatus, req).Get(ctx, nil)
	case core.Notify:
		return workflow.ExecuteActivity(ctx, acts.Notify, NotifyRequest{Item: in.Item, URL: in.ItemURL, Action: a}).Get(ctx, nil)
	case core.FileFollowUp:
		return workflow.ExecuteActivity(ctx, acts.FileFollowUp, FollowUpRequest{Action: a}).Get(ctx, nil)
	case core.ApproveCommits:
		return workflow.ExecuteActivity(ctx, acts.ApproveCommits, ApproveRequest{Item: in.Item, Claim: in.Claim, Action: a}).Get(ctx, nil)
	case core.CloseItem:
		return workflow.ExecuteActivity(ctx, acts.CloseItem, CloseRequest{Item: in.Item, Key: a.Key}).Get(ctx, nil)
	case core.EndItem:
		if a.Reason == core.ReasonReleased {
			rel := projection.Release{Item: in.Item, Claim: in.Claim, At: workflow.Now(w.ctx)}
			w.log(workflow.ExecuteActivity(ctx, acts.RecordRelease, rel).Get(ctx, nil))
		}
		w.end(a.Reason)
	case core.RecordDecision:
		req := DecisionRequest{State: w.s, Policy: in.Settings.Policy, Record: a.Record, View: w.view}
		return workflow.ExecuteActivity(ctx, acts.RecordDecision, req).Get(ctx, nil)
	case core.ProviderHold:
		return signalProviderWait(w.ctx, in.Settings.Project, ProviderWaitSignal{WorkflowID: in.WorkflowID, Item: in.Item,
			Stage: a.Stage, Scope: a.Scope, Until: a.Until})
	case core.Wait:
	}
	return nil
}

// signalProviderWait tells the project of a provider-limit wait, or of its
// end by the owner (v0.2 plan D13).
func signalProviderWait(ctx workflow.Context, project string, s ProviderWaitSignal) error {
	return workflow.SignalExternalWorkflow(ctx, ProjectID(project), "", SignalProviderWait, s).Get(ctx, nil)
}

// end stops any task, tells the project the item left (freeing its WIP
// slot), and ends the workflow.
func (w *itemWF) end(reason string) {
	if w.running != nil {
		w.running.cancel()
		w.running = nil
	}
	w.ended = true
	sig := ItemEnded{WorkflowID: w.in.WorkflowID, Item: w.in.Item, Reason: reason}
	ctx, _ := workflow.NewDisconnectedContext(w.ctx)
	if err := workflow.SignalExternalWorkflow(ctx, ProjectID(w.in.Settings.Project), "", SignalItemEnded, sig).Get(ctx, nil); err != nil {
		workflow.GetLogger(w.ctx).Warn("project not told the item ended", "error", err)
	}
}

// start runs f as the item's one task. A task already in flight is
// stopped: its outcome no longer counts.
func (w *itemWF) start(id string, f func(workflow.Context) (core.Event, string)) {
	if w.running != nil {
		w.running.cancel()
	}
	w.seq++
	tctx, cancel := workflow.WithCancel(w.ctx)
	t := &task{seq: w.seq, id: id, cancel: cancel}
	w.running = t
	workflow.Go(tctx, func(ctx workflow.Context) {
		e, detail := f(ctx)
		if ctx.Err() != nil {
			e = nil
		}
		w.results.Send(ctx, outcome{seq: t.seq, event: e, detail: detail})
	})
}

// admit asks the project to start a stage (TECHNICAL-SPEC §6.3, work plan
// D4) and waits for its answer. ok is false when the task was stopped.
func (w *itemWF) admit(ctx workflow.Context, id string, agent bool) (core.Admission, bool) {
	r, ok := w.admitSlots(ctx, AdmitRequest{RunID: id, Agent: agent})
	return r.Admission, ok
}

// admitSlots is admit for an agent stage that, with slots set, takes an
// agent-run slot: a wait_slot answer keeps it waiting in its state (FR-16
// AC2, work plan #161).
func (w *itemWF) admitSlots(ctx workflow.Context, req AdmitRequest) (AdmissionReply, bool) {
	ch := workflow.NewBufferedChannel(ctx, 4)
	w.waiting[req.RunID] = ch
	defer delete(w.waiting, req.RunID)
	req.WorkflowID, req.Item = w.in.WorkflowID, w.in.Item
	for {
		err := workflow.SignalExternalWorkflow(ctx, ProjectID(w.in.Settings.Project), "", SignalAdmit, req).Get(ctx, nil)
		if err == nil {
			break
		}
		if ctx.Err() != nil {
			return AdmissionReply{}, false
		}
		workflow.GetLogger(ctx).Warn("admission request not delivered; trying again", "error", err)
		if workflow.Sleep(ctx, w.pollInterval()) != nil {
			return AdmissionReply{}, false
		}
	}
	for {
		var r AdmissionReply
		sel := workflow.NewSelector(ctx)
		sel.AddReceive(ch, func(c workflow.ReceiveChannel, _ bool) { c.Receive(ctx, &r) })
		sel.AddReceive(ctx.Done(), func(workflow.ReceiveChannel, bool) {})
		sel.Select(ctx)
		if ctx.Err() != nil {
			return AdmissionReply{}, false
		}
		if r.Admission != AdmitWaitSlot {
			return r, true
		}
	}
}

// slotsOn reports whether this run takes agent-run slots: runs that started
// on code before them don't (work plan #161 D10).
func slotsOn(ctx workflow.Context) bool {
	return workflow.GetVersion(ctx, slotsVersion, workflow.DefaultVersion, 1) >= 1
}

// releaseSlot tells the project a stage run's agent-run slot is free, or
// that it no longer waits for one, even when the run was stopped (FR-16
// AC2, TECHNICAL-SPEC §6.3).
func releaseSlot(ctx workflow.Context, project, workflowID, runID string) {
	dctx, _ := workflow.NewDisconnectedContext(ctx)
	r := SlotReleased{WorkflowID: workflowID, RunID: runID}
	if err := workflow.SignalExternalWorkflow(dctx, ProjectID(project), "", SignalSlotReleased, r).Get(dctx, nil); err != nil {
		workflow.GetLogger(ctx).Warn("project not told the agent-run slot is free", "run", runID, "error", err)
	}
}

func (w *itemWF) pollInterval() time.Duration {
	if w.in.Settings.PollInterval > 0 {
		return w.in.Settings.PollInterval
	}
	return DefaultPollInterval
}

// stageLimit is the stage's time limit: the RunStage StartToCloseTimeout
// (TECHNICAL-SPEC §6.5, #12 D17).
func stageLimit(p core.Policy, st contract.Stage) time.Duration {
	if l := p.Stages[st].TimeLimit; l > 0 {
		return l
	}
	return core.DefaultTimeLimit
}

// runStage is one agent stage: the pre-stage trust check, the project's
// admission, then the RunStage activity (TECHNICAL-SPEC §6.3, §6.5, §8.3).
//
// dec is the decision that scheduled the stage. The run's start is recorded
// with it in one transaction (work plan #255). first is the claim's first run.
func (w *itemWF) runStage(ctx workflow.Context, a core.RunStage, dec *DecisionRequest, first bool) (core.Event, string) {
	cctx := w.coreCtx(ctx)
	checked := ""
	if a.Trust != nil && a.Change != "" {
		var tr core.TrustReport
		if err := workflow.ExecuteActivity(cctx, acts.TrustCheck, a.Change).Get(ctx, &tr); err != nil {
			return nil, ""
		}
		if tr.Check(a.Trust.Approved).Untrusted {
			return w.refused(ctx, a, tr.Head, core.TrustRefused{At: core.At{Time: workflow.Now(ctx)}, RunID: a.RunID, Report: tr}), ""
		}
		checked = tr.Head
	}
	if a.Trust != nil && a.Change == "" {
		// The branch of an implement run may have commits already
		// (TECHNICAL-SPEC §8.3). A branch that isn't there has none.
		var head BranchHeadReport
		if err := workflow.ExecuteActivity(cctx, acts.TrustedHead, BranchHeadRequest{Item: w.in.Item, Branch: a.Branch}).Get(ctx, &head); err != nil {
			return nil, ""
		}
		if head.Report.Check(a.Trust.Approved).Untrusted {
			return core.TrustRefused{At: core.At{Time: workflow.Now(ctx)}, RunID: a.RunID, Report: head.Report}, ""
		}
		a.Head, checked = head.Head, head.Report.Head
	}
	slots := slotsOn(ctx)
	ask := AdmitRequest{RunID: a.RunID, Agent: true, Slots: slots, Stage: a.Stage, Bypass: a.Bypass}
	slot := &runSlot{project: w.in.Settings.Project, workflowID: w.in.WorkflowID, runID: a.RunID, on: slots, held: true,
		ask: func(ctx workflow.Context) (AdmissionReply, bool) {
			ask.Again = true
			return w.admitSlots(ctx, ask)
		}}
	adm, ok := w.admitSlots(ctx, ask)
	if !ok {
		slot.release(ctx)
		return nil, ""
	}
	if adm.Admission == core.AdmitWaitingLimit {
		return w.refused(ctx, a, checked, adm.event(workflow.Now(ctx))), ""
	}
	if a.Status != nil {
		// A gate or environment fix's record, now that the run is
		// admitted (TECHNICAL-SPEC §8.4 rule 4, §8.5 rule 4).
		w.log(slot.execute(cctx, nil, acts.PostStatus, StatusRequest{Item: w.in.Item, Claim: w.in.Claim, Action: *a.Status}))
		if slot.refused != nil {
			return w.refused(ctx, a, checked, slot.refusedAgain(ctx, core.FixNotPosted)), ""
		}
	}

	run := projection.StageRun{RunID: a.RunID, Item: w.in.Item, Stage: a.Stage, Attempt: a.Attempt, Started: workflow.Now(ctx)}
	switch {
	case a.Review != nil:
		run.Kind = string(a.Review.Kind)
	case a.Address != nil:
		run.Kind = string(a.Address.Mode)
	case a.EnvironmentCheck != nil:
		run.Kind = string(contract.ModeEnvironmentFailed)
	}
	// The limit counts from the admitted start, so the deadline the core
	// set when it decided isn't passed on (#12 D17).
	rs := a
	rs.Deadline = time.Time{}
	req := StageRequest{WorkflowID: w.in.WorkflowID, Item: w.in.Item, ItemURL: w.in.ItemURL, ItemType: w.in.ItemType, Claim: w.in.Claim, Run: rs, Checked: checked}
	e, rep, ok := stageRun(ctx, w.in.Settings, run, req, dec, slot)
	slot.release(ctx)
	if slot.refused != nil {
		return w.refused(ctx, a, checked, e), ""
	}
	// The resolves come after the run's end is recorded, so their retries
	// don't count as run time. They still come before the core's next
	// decision, so the next stage sees the threads as the review record
	// rules them (work plan #100 D2, D4).
	if ok && rep.Resolve != nil {
		w.resolveFindings(ctx, *rep.Resolve)
	}
	return w.coderPush(ctx, a, checked, first, e), rep.DetailFile
}

// stageRun runs one admitted agent stage (TECHNICAL-SPEC §6.5): it records
// the run's start, runs RunStage on the stage's capability queue, maps a
// time limit to StageTimedOut and a lost heartbeat or a run that couldn't
// be made to StageCrashed (same attempt, D42), reports the run's cost to the
// project, gives its slot back and records the run's end. A run that a worker
// without Docker hands back is queued once more, with docker (§6.4). ok is
// false when the run errored, was stopped or was refused a slot when it asked
// again.
func stageRun(ctx workflow.Context, s ItemSettings, run projection.StageRun, req StageRequest, dec *DecisionRequest, slot *runSlot) (core.Event, StageReport, bool) {
	cctx := coreOpts(ctx, s.Project)
	// The run is recorded with the capabilities its queue is named from,
	// the item's own (TECHNICAL-SPEC §6.4, work plan #525 D9). An
	// activity's input isn't replayed, so this needs no version.
	run.Caps = append([]string{}, s.StageCaps[run.Stage]...)
	logErr := func(err error) {
		if err != nil {
			workflow.GetLogger(ctx).Error("activity failed", "error", err)
		}
	}
	if dec != nil && workflow.GetVersion(ctx, runStartWithDecisionVersion, workflow.DefaultVersion, 1) >= 1 {
		logErr(slot.execute(cctx, nil, acts.RunStartedWithDecision, RunStartRequest{Run: run, Decision: *dec}))
	} else {
		logErr(slot.execute(cctx, nil, acts.RunStarted, run))
	}
	a := req.Run
	// Temporal doesn't compare an activity's input on replay, so this needs
	// no version either.
	req.HandBack = true
	opts := stageOptions(s, a.Stage)
	var rep StageReport
	err := slot.execute(workflow.WithActivityOptions(ctx, opts), &rep, acts.RunStage, req)
	if err == nil && rep.NeedsDocker && workflow.GetVersion(ctx, handBackVersion, workflow.DefaultVersion, 1) >= 1 {
		// The same run waits for a worker with Docker: no new admission, so
		// it keeps its agent-run slot and its daily-limit unit, unless no
		// worker takes it in time (runSlot.execute). It is recorded first,
		// because workers find the queue there (PRODUCT-SPEC FR-14 AC5, work
		// plan #650 D2, D4).
		caps := withDockerCap(run.Caps)
		logErr(slot.execute(cctx, nil, acts.RunHandedBack, RunCaps{RunID: a.RunID, Caps: caps}))
		opts.TaskQueue = ProjectQueue(s.Project, CapabilityQueue(caps))
		req.HandBack, rep = false, StageReport{}
		err = slot.execute(workflow.WithActivityOptions(ctx, opts), &rep, acts.RunStage, req)
	}
	end := RunEnd{RunID: a.RunID, LogPath: rep.LogPath}
	dctx, _ := workflow.NewDisconnectedContext(ctx)
	dctx = coreOpts(dctx, s.Project)
	var e core.Event
	switch {
	case ctx.Err() != nil:
		end.Result = "stopped"
	case slot.refused != nil:
		// Nothing ran: no attempt and no crash rerun. The run after the
		// hold is a new one (TECHNICAL-SPEC §6.3).
		end.Result = slot.refused.Reason
		e = slot.refusedAgain(ctx, core.FixPosted)
	case err != nil:
		var te *temporal.TimeoutError
		if errors.As(err, &te) && te.TimeoutType() == enumspb.TIMEOUT_TYPE_START_TO_CLOSE {
			end.Result = "timed_out"
			e = core.StageTimedOut{At: core.At{Time: workflow.Now(ctx)}, RunID: a.RunID}
		} else {
			// A lost heartbeat or a run that couldn't be made: a crash,
			// run again with the same attempt (FR-16 AC1, D42).
			end.Result = contract.ReasonWorkerLost
			e = core.StageCrashed{At: core.At{Time: workflow.Now(ctx)}, RunID: a.RunID}
		}
	default:
		e = rep.Event()
		if rep.TimedOut != nil {
			end.Result = "timed_out"
		} else if rep.Refused != nil {
			end.Result = "untrusted"
		} else if rep.Moved != nil {
			end.Result = "head_moved"
		} else if rep.Result != nil {
			end.Result = string(rep.Result.Outcome)
		}
		if rep.Cost != nil && *rep.Cost > 0 {
			sp := SpendReport{Item: run.Item, RunID: a.RunID, Cost: *rep.Cost, At: workflow.Now(ctx)}
			logErr(workflow.SignalExternalWorkflow(dctx, ProjectID(s.Project), "", SignalSpent, sp).Get(dctx, nil))
		}
	}
	end.Ended = workflow.Now(ctx)
	if end.Result == "" {
		end.Result = contract.ReasonWorkerLost
	}
	// The record of the end can wait for a host itself, so the slot goes
	// back first (TECHNICAL-SPEC §6.3 "The end of a run").
	if slot.on && workflow.GetVersion(ctx, releaseAtEndVersion, workflow.DefaultVersion, 1) >= 1 {
		slot.release(ctx)
	}
	logErr(workflow.ExecuteActivity(dctx, acts.RunFinished, end).Get(dctx, nil))
	return e, rep, err == nil && ctx.Err() == nil
}

// resolveAttempts bounds the ResolveFindings retries after a review, and
// resolveTimeout bounds each try, so a hanging code host holds the item's
// next decision for at most a few minutes (work plan #100 D4).
const (
	resolveAttempts = 5
	resolveTimeout  = time.Minute
)

// resolveFindings resolves the finding threads a review ruled addressed or
// withdrawn, as the loop identity, in an activity of its own that Temporal
// retries a few times. A resolve that still fails is logged and dropped:
// it never fails the review run, and the findings' statuses stay in the
// review records (owner decision on #100, work plan #100 D2).
func (w *itemWF) resolveFindings(ctx workflow.Context, req ResolveRequest) {
	rctx := workflow.WithActivityOptions(ctx, workflow.ActivityOptions{
		TaskQueue:           ProjectQueue(w.in.Settings.Project, CoreQueue),
		StartToCloseTimeout: resolveTimeout,
		RetryPolicy: &temporal.RetryPolicy{InitialInterval: time.Second, BackoffCoefficient: 2,
			MaximumInterval: time.Minute, MaximumAttempts: resolveAttempts},
	})
	if err := workflow.ExecuteActivity(rctx, acts.ResolveFindings, req).Get(ctx, nil); err != nil {
		workflow.GetLogger(ctx).Warn("finding threads not resolved", "change", req.Change, "error", err)
	}
}

// treeOpts are the options of an activity on the project's core queue that
// makes a tree of the repository.
func treeOpts(ctx workflow.Context, project string) workflow.Context {
	return workflow.WithActivityOptions(ctx, workflow.ActivityOptions{
		TaskQueue:           ProjectQueue(project, CoreQueue),
		StartToCloseTimeout: 30 * time.Minute,
		HeartbeatTimeout:    heartbeatTimeout,
		RetryPolicy:         &temporal.RetryPolicy{InitialInterval: time.Second, BackoffCoefficient: 2, MaximumInterval: 5 * time.Minute},
	})
}

// updateBase is the agent-free base merge (D41). It needs no daily-limit
// unit but waits out a pause (FR-10 AC3).
func (w *itemWF) updateBase(ctx workflow.Context, a core.UpdateBase) core.Event {
	if _, ok := w.admit(ctx, a.Key, false); !ok {
		return nil
	}
	var rep BaseUpdateReport
	if err := workflow.ExecuteActivity(treeOpts(ctx, w.in.Settings.Project), acts.UpdateBase, BaseUpdateRequest{Item: w.in.Item, Action: a}).Get(ctx, &rep); err != nil {
		return nil
	}
	return rep.Event()
}

// checkMerge reads the merge facts, after one poll interval when a gate
// had no result yet (TECHNICAL-SPEC §8.1 cause 6).
func (w *itemWF) checkMerge(ctx workflow.Context, id string, a core.CheckMerge) core.Event {
	if a.Recheck && workflow.Sleep(ctx, w.pollInterval()) != nil {
		return nil
	}
	if _, ok := w.admit(ctx, id, false); !ok {
		return nil
	}
	var mc core.MergeChecked
	if err := workflow.ExecuteActivity(w.coreCtx(ctx), acts.CheckMerge, MergeCheckRequest{Action: a}).Get(ctx, &mc); err != nil {
		return nil
	}
	return mc
}

// checkGates reads the required gates before a review, after one poll
// interval when a gate had no result yet (TECHNICAL-SPEC §8.4 rule 6).
func (w *itemWF) checkGates(ctx workflow.Context, id string, a core.CheckGates) core.Event {
	if a.Recheck && workflow.Sleep(ctx, w.pollInterval()) != nil {
		return nil
	}
	if _, ok := w.admit(ctx, id, false); !ok {
		return nil
	}
	var gc core.GatesChecked
	if err := workflow.ExecuteActivity(w.coreCtx(ctx), acts.CheckGates, GateCheckRequest{Action: a}).Get(ctx, &gc); err != nil {
		return nil
	}
	return gc
}

// rerunGate runs a never-started gate's job again (TECHNICAL-SPEC §8.4 rule
// 4a). Like a base merge, it needs no daily-limit unit but waits out a
// pause.
func (w *itemWF) rerunGate(ctx workflow.Context, a core.RerunGate) core.Event {
	if _, ok := w.admit(ctx, a.Key, false); !ok {
		return nil
	}
	var gr core.GateRerun
	if err := workflow.ExecuteActivity(w.coreCtx(ctx), acts.RerunGate, a).Get(ctx, &gr); err != nil {
		return nil
	}
	return gr
}

// merge merges the change, pinned to the reviewed commit (FR-7 AC5).
func (w *itemWF) merge(ctx workflow.Context, a core.Merge) core.Event {
	if _, ok := w.admit(ctx, a.Key, false); !ok {
		return nil
	}
	var mr core.MergeResult
	if err := workflow.ExecuteActivity(w.coreCtx(ctx), acts.Merge, a).Get(ctx, &mr); err != nil {
		return nil
	}
	return mr
}

// stageOptions are RunStage's activity options: the project's queue for the
// stage's capabilities, its time limit from the start and one attempt. A
// stage queued for a capable host waits there without using an attempt or its
// time limit (FR-14 AC2, TECHNICAL-SPEC §6.4, work plan #162 D3); runSlot adds
// the limit after which it waits without its slot.
func stageOptions(s ItemSettings, stage contract.Stage) workflow.ActivityOptions {
	return workflow.ActivityOptions{
		TaskQueue:           ProjectQueue(s.Project, CapabilityQueue(s.StageCaps[stage])),
		StartToCloseTimeout: stageLimit(s.Policy, stage),
		HeartbeatTimeout:    heartbeatTimeout,
		WaitForCancellation: true,
		RetryPolicy:         &temporal.RetryPolicy{MaximumAttempts: 1},
	}
}
