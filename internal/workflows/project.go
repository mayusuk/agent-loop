package workflows

import (
	"errors"
	"fmt"
	"slices"
	"time"

	enumspb "go.temporal.io/api/enums/v1"
	"go.temporal.io/api/serviceerror"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/workflow"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/internal/core"
)

// ProjectConfig is a project's supervisor settings from the profile
// (TECHNICAL-SPEC §6.2, §13).
type ProjectConfig struct {
	Name string
	Item ItemSettings
	Pick core.PickPolicy
	// DailyRuns is limits.daily_agent_runs (zero is the default, 20) and
	// DailySpend limits.daily_spend (zero is no spend limit), FR-16 AC3.
	DailyRuns  int
	DailySpend float64
	Timezone   string
	// ClockOffset is the live test clock (AGENT_LOOP_LIVE_CLOCK_OFFSET,
	// TECHNICAL-SPEC §14, #392): the day is counted as if now were now plus
	// it. Zero outside a live test. It is part of the input, so a replay
	// sees the same value.
	ClockOffset time.Duration `json:",omitempty"`
	// PollInterval and SupervisorInterval: zero is 60 s and 10 minutes.
	PollInterval       time.Duration
	SupervisorInterval time.Duration
	// MintEnabled: the profile names a source_of_truth and a mint stage
	// command (TECHNICAL-SPEC §13, work plan #158 D3).
	MintEnabled bool `json:",omitempty"`
	// AgentRuns is limits.agent_runs, the project's agent-run slots
	// (FR-16 AC2); zero is the default, 2.
	AgentRuns int `json:",omitempty"`
}

// RunningMint is the project's running MintWorkflow. RunID is empty while
// its start is in flight.
type RunningMint struct {
	WorkflowID string
	RunID      string
	// MintID is the running mint's provisional mint-<n>, which its
	// admission request names. It is empty until the mint asks to run.
	MintID string `json:",omitempty"`
	// StageRunID is the run ID of the mint's most recently granted run
	// (AdmitRequest.RunID), recorded when the project grants it. It is empty
	// before the first grant. After a retry's run ended it still names that
	// run until the next grant, which the board reads as not queued. The
	// board finds the queued run by it (work plan #262 D1).
	StageRunID string `json:",omitempty"`
}

// RunningItem is an item with a running ItemWorkflow.
// Types and Created are its pick-priority fields when it was picked, which
// order its agent-run slot waits (work plan #161 D2).
type RunningItem struct {
	WorkflowID string
	Claim      int
	Types      []string  `json:",omitempty"`
	Created    time.Time `json:",omitzero"`
}

// Spend is the day's reported handler spend (FR-16 AC3).
type Spend struct {
	Day    string
	Amount float64
}

// ProjectState is what ProjectWorkflow carries across continue-as-new
// (TECHNICAL-SPEC §6.2).
type ProjectState struct {
	Cursors Cursors
	Daily   core.DailyCount
	Spend   Spend
	Items   map[string]RunningItem
	// Waiting are the items refused at the daily limit, which the day
	// boundary wakes (FR-16 AC4).
	Waiting map[string]string
	// Held are admission requests held by a pause (work plan D5).
	Held             []AdmitRequest
	Paused           bool
	DeploymentPaused bool
	// LastPick is the last pick's verdicts, for the board and dry runs.
	LastPick []core.Verdict
	// The planning state (FR-9 AC1, work plan #158 D2, D4): the running
	// mint, the plan of the last mint that opened no proposal, which the
	// next mint continues, and the plans with a proposal.
	Minting  *RunningMint     `json:",omitempty"`
	LastMint *core.PlanState  `json:",omitempty"`
	Plans    []core.PlanState `json:",omitempty"`
	// Slots are the agent-run slots (FR-16 AC2, work plan #161).
	Slots SlotState `json:",omitzero"`
	// ProviderHolds are the project's provider-limit holds: each scope
	// ("" for a limit reported with none) and when it ends. StageScopes is
	// each stage's handler's last reported scope (v0.2 plan D13, work plan
	// #178 D8).
	ProviderHolds map[string]time.Time      `json:",omitempty"`
	StageScopes   map[contract.Stage]string `json:",omitempty"`
	// HoldBypass are the items whose next agent stage the hold doesn't
	// refuse, once (work plan #178 D7). Only an item on code before #637
	// signals it; any other sends it with its request (AdmitRequest.Bypass).
	HoldBypass []string `json:",omitempty"`
	// LostMint is set when the owner ended a mint that couldn't move to the
	// server's build, until the next mint is known to open no second
	// proposal (restart.go).
	LostMint *LostMint `json:",omitempty"`
	// MintSlots: what the lost mint held or waited for isn't freed yet.
	MintSlots bool `json:",omitempty"`
	// Restarts are the items and plans whose stuck run the owner ended and
	// whose new run isn't started yet (restart.go).
	Restarts []RestartSignal `json:",omitempty"`
	// ConfigHash names the config the project runs with (ConfigHash), and
	// ConfigApplied is when the project took it: at a start, or at a config
	// signal that changed it (TECHNICAL-SPEC §10, work plan #532 D4). The
	// board shows both.
	ConfigHash    string    `json:",omitempty"`
	ConfigApplied time.Time `json:",omitzero"`
	// Fresh: the project started with no state and hasn't read its claimed
	// items and unfinished plans yet (missing.go).
	Fresh bool `json:",omitempty"`
}

// ConfigSignal is the config signal's payload: the whole ProjectConfig as
// the server built it from the profile (work plan #524 D7).
type ConfigSignal struct {
	Config ProjectConfig
}

// ProjectInput starts a ProjectWorkflow; State is nil on the first start.
type ProjectInput struct {
	Config ProjectConfig
	State  *ProjectState `json:",omitempty"`
}

// ProjectView is the project query's answer.
type ProjectView struct {
	State             ProjectState
	DailyLimitReached bool
}

type projectWF struct {
	ctx workflow.Context
	cfg ProjectConfig
	st  ProjectState
	loc *time.Location
	// ready: the state is built, so the mint Update may read it.
	ready bool
	// planSent is the plan version last sent to each waiting plan
	// workflow, so a plan that doesn't change isn't signalled every poll.
	planSent map[string]PlanVersionReport
	// childEnded carries the ID of an item or mint workflow this run saw
	// end, from the coroutine that waits on it to the main loop, which
	// frees its slots (work plan #161 D12).
	childEnded workflow.Channel
}

func (p *projectWF) coreCtx() workflow.Context {
	return workflow.WithActivityOptions(p.ctx, workflow.ActivityOptions{
		TaskQueue:           ProjectQueue(p.cfg.Name, CoreQueue),
		StartToCloseTimeout: 5 * time.Minute,
		RetryPolicy:         &temporal.RetryPolicy{InitialInterval: time.Second, BackoffCoefficient: 2, MaximumInterval: 5 * time.Minute},
	})
}

// ProjectWorkflow is a project's supervisor (TECHNICAL-SPEC §6.2): every
// poll interval it routes the change feeds to the item workflows and picks;
// every supervisor interval it reconciles and continues as new. It holds
// WIP, the daily agent-run count and spend, the day-boundary timer, the
// project pause, and the admission of every stage start.
func ProjectWorkflow(ctx workflow.Context, in ProjectInput) error {
	p := &projectWF{ctx: ctx, cfg: in.Config, childEnded: workflow.NewChannel(ctx)}
	started := workflow.Now(ctx)
	loc, err := location(in.Config.Timezone)
	if err != nil {
		return temporal.NewNonRetryableApplicationError("bad time zone", "config", err)
	}
	loc = core.DayLocation(loc, in.Config.ClockOffset, workflow.Now(ctx))
	p.loc = loc
	// The mint Update handler is set before anything blocks, so a mint
	// sent as the workflow starts is not rejected as unknown; it waits
	// until the state is built (review R7).
	if err := workflow.SetUpdateHandler(ctx, UpdateMint, func(ctx workflow.Context, req MintRequest) (MintReply, error) {
		if err := workflow.Await(ctx, func() bool { return p.ready }); err != nil {
			return MintReply{}, err
		}
		return p.mint(ctx, req)
	}); err != nil {
		return err
	}
	if in.State != nil {
		p.st = *in.State
	} else {
		// A fresh start rebuilds the day's count from stage_runs
		// (TECHNICAL-SPEC §10).
		now := workflow.Now(ctx)
		var n int
		if err := workflow.ExecuteActivity(p.coreCtx(), acts.DailyRuns, DailyRequest{Day: now, Timezone: in.Config.Timezone, ClockOffset: in.Config.ClockOffset}).Get(ctx, &n); err != nil {
			return err
		}
		p.st.Daily = core.DailyCount{Day: dayOf(now, loc), Runs: n}
		p.register()
	}
	if p.st.Items == nil {
		p.st.Items = map[string]RunningItem{}
	}
	if p.st.Waiting == nil {
		p.st.Waiting = map[string]string{}
	}
	p.tookConfig(started)
	if err := workflow.SetQueryHandler(ctx, QueryState, func() (ProjectView, error) {
		return ProjectView{State: p.st, DailyLimitReached: p.limitReached(workflow.Now(ctx))}, nil
	}); err != nil {
		return err
	}

	admit := workflow.GetSignalChannel(ctx, SignalAdmit)
	spent := workflow.GetSignalChannel(ctx, SignalSpent)
	ended := workflow.GetSignalChannel(ctx, SignalItemEnded)
	pause := workflow.GetSignalChannel(ctx, SignalPause)
	dpause := workflow.GetSignalChannel(ctx, SignalDeploymentPause)
	mintEnded := workflow.GetSignalChannel(ctx, SignalMintEnded)
	planState := workflow.GetSignalChannel(ctx, SignalPlanState)
	released := workflow.GetSignalChannel(ctx, SignalSlotReleased)
	granted := workflow.GetSignalChannel(ctx, SignalSlotGrant)
	queued := workflow.GetSignalChannel(ctx, SignalSlotQueued)
	providerWait := workflow.GetSignalChannel(ctx, SignalProviderWait)
	config := workflow.GetSignalChannel(ctx, SignalConfig)
	restart := workflow.GetSignalChannel(ctx, SignalRestart)
	// rearm sets the timers whose settings a config signal changed; it is
	// set once the timers exist.
	var rearm func(old ProjectConfig)
	p.ready = true
	handle := func(c workflow.ReceiveChannel, async bool) bool {
		switch c {
		case admit:
			var r AdmitRequest
			if !recv(ctx, c, &r, async) {
				return false
			}
			// A provider wait an item reported (or the owner ended)
			// before asking counts first (work plan #178 D7).
			for {
				var s ProviderWaitSignal
				if !providerWait.ReceiveAsync(&s) {
					break
				}
				p.providerWait(s)
			}
			// A run that asks again gave its slot back first. Read after
			// the request, that release would take the new slot away.
			for r.Again {
				var rel SlotReleased
				if !released.ReceiveAsync(&rel) {
					break
				}
				p.slotReleased(rel)
			}
			p.freeLostMint()
			p.admit(r)
		case spent:
			var s SpendReport
			if !recv(ctx, c, &s, async) {
				return false
			}
			p.spend(s)
		case ended:
			var e ItemEnded
			if !recv(ctx, c, &e, async) {
				return false
			}
			if cur, ok := p.st.Items[e.Item]; ok && cur.WorkflowID == e.WorkflowID {
				delete(p.st.Items, e.Item)
			}
			delete(p.st.Waiting, e.Item)
			p.takeBypass(e.Item)
			p.workflowEnded(e.WorkflowID)
		case pause, dpause:
			var s PauseSignal
			if !recv(ctx, c, &s, async) {
				return false
			}
			was := p.paused()
			if c == pause {
				p.st.Paused = s.Paused
			} else {
				p.st.DeploymentPaused = s.Paused
			}
			if was && !p.paused() {
				p.resumed()
			}
		case mintEnded:
			var e MintEnded
			if !recv(ctx, c, &e, async) {
				return false
			}
			p.mintEnded(e)
		case planState:
			var e PlanUpdate
			if !recv(ctx, c, &e, async) {
				return false
			}
			p.planState(e)
		case released:
			var r SlotReleased
			if !recv(ctx, c, &r, async) {
				return false
			}
			p.slotReleased(r)
		case granted:
			var t SlotToken
			if !recv(ctx, c, &t, async) {
				return false
			}
			p.slotGranted(t)
		case queued:
			var t SlotToken
			if !recv(ctx, c, &t, async) {
				return false
			}
			p.slotQueued(t)
		case providerWait:
			var s ProviderWaitSignal
			if !recv(ctx, c, &s, async) {
				return false
			}
			p.providerWait(s)
		case p.childEnded:
			var id string
			if !recv(ctx, c, &id, async) {
				return false
			}
			p.workflowEnded(id)
		case config:
			var s ConfigSignal
			if !recv(ctx, c, &s, async) {
				return false
			}
			old := p.cfg
			if p.configSignal(s) {
				rearm(old)
			}
		case restart:
			var s RestartSignal
			if !recv(ctx, c, &s, async) {
				return false
			}
			p.restart(s)
		}
		return true
	}
	channels := []workflow.ReceiveChannel{admit, spent, ended, pause, dpause, mintEnded, planState, released, granted, queued, providerWait, p.childEnded, config, restart}

	pollEvery := orDuration(in.Config.PollInterval, DefaultPollInterval)
	superEvery := orDuration(in.Config.SupervisorInterval, DefaultSupervisorInterval)
	tctx, cancelTimers := workflow.WithCancel(ctx)
	defer cancelTimers()
	poll := workflow.NewTimer(tctx, pollEvery)
	super := workflow.NewTimer(tctx, superEvery)
	day := workflow.NewTimer(tctx, core.NextDayBoundary(workflow.Now(ctx), loc).Sub(workflow.Now(ctx)))
	// A timer a config signal replaces is left to fire unheard, since the
	// selector only waits on the current one; continue-as-new cancels it
	// with the rest. A replaced timer starts a full interval from the
	// signal (work plan #524 D3).
	rearm = func(old ProjectConfig) {
		now := workflow.Now(ctx)
		if d := orDuration(p.cfg.PollInterval, DefaultPollInterval); d != pollEvery {
			pollEvery = d
			poll = workflow.NewTimer(tctx, pollEvery)
		}
		if d := orDuration(p.cfg.SupervisorInterval, DefaultSupervisorInterval); d != superEvery {
			superEvery = d
			super = workflow.NewTimer(tctx, superEvery)
		}
		if p.cfg.Timezone != old.Timezone || p.cfg.ClockOffset != old.ClockOffset {
			day = workflow.NewTimer(tctx, core.NextDayBoundary(now, p.loc).Sub(now))
		}
	}
	if in.State == nil {
		p.st.Fresh = true
		p.pass(false)
	}
	for {
		sel := workflow.NewSelector(ctx)
		for _, c := range channels {
			sel.AddReceive(c, func(c workflow.ReceiveChannel, _ bool) { handle(c, false) })
		}
		reconcile := false
		sel.AddFuture(poll, func(workflow.Future) {
			p.pass(false)
			poll = workflow.NewTimer(tctx, pollEvery)
		})
		sel.AddFuture(super, func(workflow.Future) { reconcile = true })
		sel.AddFuture(day, func(workflow.Future) {
			p.dayBoundary()
			now := workflow.Now(ctx)
			day = workflow.NewTimer(tctx, core.NextDayBoundary(now, p.loc).Sub(now))
		})
		sel.Select(ctx)
		p.freeLostMint()
		if reconcile || workflow.GetInfo(ctx).GetContinueAsNewSuggested() {
			if reconcile {
				p.pass(true)
			}
			// A mint Update in flight finishes in this run, so its
			// start is in the state carried over.
			if err := workflow.Await(ctx, func() bool { return workflow.AllHandlersFinished(ctx) }); err != nil {
				return err
			}
			// Everything signalled so far is handled before the state
			// moves to the new run.
			for _, c := range channels {
				for handle(c, true) {
				}
			}
			cancelTimers()
			st := p.st
			return workflow.NewContinueAsNewError(ctx, ProjectWorkflow, ProjectInput{Config: p.cfg, State: &st})
		}
	}
}

func recv(ctx workflow.Context, c workflow.ReceiveChannel, v any, async bool) bool {
	if async {
		return c.ReceiveAsync(v)
	}
	c.Receive(ctx, v)
	return true
}

func orDuration(d, def time.Duration) time.Duration {
	if d > 0 {
		return d
	}
	return def
}

func dayOf(t time.Time, loc *time.Location) string { return t.In(loc).Format(time.DateOnly) }

// register asks the deployment for its pause and every later change (work
// plan D6). A deployment that isn't running leaves the project unpaused.
func (p *projectWF) register() {
	ctx := p.ctx
	err := workflow.SignalExternalWorkflow(ctx, DeploymentID, "", SignalRegister, RegisterSignal{WorkflowID: workflow.GetInfo(ctx).WorkflowExecution.ID, Fresh: true}).Get(ctx, nil)
	if err != nil {
		workflow.GetLogger(ctx).Warn("deployment workflow not reached", "error", err)
	}
}

func (p *projectWF) paused() bool { return p.st.Paused || p.st.DeploymentPaused }

// roll starts a new day's count and spend when now is on a later day.
func (p *projectWF) roll(now time.Time) {
	d := dayOf(now, p.loc)
	if p.st.Daily.Day != d {
		p.st.Daily = core.DailyCount{Day: d}
	}
	if p.st.Spend.Day != d {
		p.st.Spend = Spend{Day: d}
	}
}

// spendReached: the profile sets a spend limit and the day's reported spend
// reached it (FR-16 AC3, INTEGRATION-SPEC §5.1).
func (p *projectWF) spendReached(now time.Time) bool {
	p.roll(now)
	return p.cfg.DailySpend > 0 && p.st.Spend.Amount >= p.cfg.DailySpend
}

func (p *projectWF) limitReached(now time.Time) bool {
	return p.st.Daily.Reached(now, p.loc, p.cfg.DailyRuns) || p.spendReached(now)
}

// admit answers an admission request (TECHNICAL-SPEC §6.3, FR-16 AC2, AC3).
// A pause holds it; an agent stage at the run or spend limit waits, and the
// owner is told once a day. An agent stage within the limit that releases
// its slot waits for an agent-run slot (work plan #161).
func (p *projectWF) admit(r AdmitRequest) {
	if m := p.st.Minting; r.Mint && m != nil && m.WorkflowID == r.WorkflowID {
		m.MintID = r.Item
	}
	if p.paused() {
		if !slices.ContainsFunc(p.st.Held, func(h AdmitRequest) bool { return h.RunID == r.RunID }) {
			p.st.Held = append(p.st.Held, r)
		}
		return
	}
	// The bypass is for the item's next stage only: a stage that isn't an
	// agent run uses it up.
	if p.takeBypass(r.Item) && r.Agent {
		r.Bypass = true
	}
	if p.refuseHeld(r) {
		return
	}
	if r.Agent && r.Slots && (r.Again || !p.limitReached(workflow.Now(p.ctx))) {
		p.waitSlot(r)
		return
	}
	if p.admitUnit(r) == core.AdmitGranted {
		p.reply(r, core.AdmitGranted)
	}
}

// admitUnit takes an agent stage's daily-limit unit (FR-16 AC3). At the run
// or spend limit it answers waiting_limit, and the owner is told once a
// day; a granted request isn't answered here. A run that asks again has its
// unit.
func (p *projectWF) admitUnit(r AdmitRequest) core.Admission {
	if p.refuseHeld(r) {
		// A slot waiter granted while a hold began (work plan #178 D9).
		return core.AdmitWaitingLimit
	}
	if r.Again {
		return core.AdmitGranted
	}
	now := workflow.Now(p.ctx)
	var adm core.Admission
	var notify bool
	if r.Agent && p.spendReached(now) {
		adm, notify = core.AdmitWaitingLimit, !p.st.Daily.Notified
		p.st.Daily.Notified = true
	} else {
		p.st.Daily, adm, notify = core.Admit(p.st.Daily, core.AdmitRequest{Now: now, Agent: r.Agent, Limit: p.cfg.DailyRuns, Loc: p.loc})
	}
	if adm == core.AdmitWaitingLimit && !r.Mint {
		p.st.Waiting[r.Item] = r.WorkflowID
	}
	if notify {
		p.notify(fmt.Sprintf("%s:daily_limit:%s", ProjectID(p.cfg.Name), p.st.Daily.Day), "daily_limit",
			"The daily limit is reached: no new agent stage starts until 00:00.")
	}
	if adm != core.AdmitGranted {
		p.reply(r, adm)
	}
	return adm
}

// reply answers an admission request.
func (p *projectWF) reply(r AdmitRequest, adm core.Admission) {
	ctx := p.ctx
	if m := p.st.Minting; adm == core.AdmitGranted && r.Mint && r.Stage == contract.StageMint && m != nil && m.WorkflowID == r.WorkflowID {
		m.StageRunID = r.RunID
	}
	if err := workflow.SignalExternalWorkflow(ctx, r.WorkflowID, "", SignalAdmission, AdmissionReply{RunID: r.RunID, Admission: adm}).Get(ctx, nil); err != nil {
		workflow.GetLogger(ctx).Warn("admission not delivered", "item", r.Item, "error", err)
	}
}

// spend adds a run's reported cost to the day's spend (FR-16 AC3).
func (p *projectWF) spend(s SpendReport) {
	p.roll(workflow.Now(p.ctx))
	p.st.Spend.Amount += s.Cost
}

// resumed: the project and the deployment are both unpaused. The held
// admissions are answered, and every item hears ProjectResumed, which gives
// a merging item a new merge time limit (#12 D12).
func (p *projectWF) resumed() {
	held := p.st.Held
	p.st.Held = nil
	for _, r := range held {
		p.admit(r)
	}
	p.askSlot()
	p.broadcast(MustSignal(core.ProjectResumed{At: core.At{Time: workflow.Now(p.ctx)}}), p.itemIDs())
}

// dayBoundary resets the day's count and spend at 00:00 in the profile's
// time zone, wakes every item that waited for the limit, and tells the
// owner (FR-16 AC4).
func (p *projectWF) dayBoundary() {
	now := workflow.Now(p.ctx)
	next, _, notify := core.DayReset(p.st.Daily, now, p.loc)
	p.st.Daily = next
	p.st.Spend = Spend{Day: next.Day}
	if !p.wakeWaiting(MustSignal(core.DayBoundary{At: core.At{Time: now}})) && !notify {
		return
	}
	p.notify(fmt.Sprintf("%s:daily_reset:%s", ProjectID(p.cfg.Name), next.Day), "daily_reset",
		"The daily limit was reset: waiting items continue.")
}

// wakeWaiting clears the items waiting for the daily limit and sends s to
// each that still runs, in key order. It reports whether any waited.
func (p *projectWF) wakeWaiting(s ItemSignal) bool {
	waiting := p.st.Waiting
	p.st.Waiting = map[string]string{}
	var ids []string
	for item := range waiting {
		if _, ok := p.st.Items[item]; ok {
			ids = append(ids, item)
		}
	}
	slices.Sort(ids)
	p.broadcast(s, ids)
	return len(waiting) > 0
}

func (p *projectWF) notify(key, reason, msg string) {
	ctx := p.coreCtx()
	if err := workflow.ExecuteActivity(ctx, acts.NotifyProject, ProjectNotice{Key: key, Reason: reason, Message: msg}).Get(ctx, nil); err != nil {
		workflow.GetLogger(p.ctx).Warn("notification failed", "error", err)
	}
}

// itemIDs are the running items, sorted so every replay signals in one
// order.
func (p *projectWF) itemIDs() []string {
	var ids []string
	for item := range p.st.Items {
		ids = append(ids, item)
	}
	slices.Sort(ids)
	return ids
}

func (p *projectWF) broadcast(s ItemSignal, items []string) {
	for _, item := range items {
		p.signal(item, s)
	}
}

func (p *projectWF) signal(item string, s ItemSignal) {
	ri, ok := p.st.Items[item]
	if !ok {
		return
	}
	ctx := p.ctx
	if err := workflow.SignalExternalWorkflow(ctx, ri.WorkflowID, "", SignalEvent, s).Get(ctx, nil); err != nil {
		workflow.GetLogger(ctx).Warn("item not signalled", "item", item, "error", err)
	}
}

// pass is one supervisor pass (TECHNICAL-SPEC §6.2): poll and route, on a
// full pass reconcile, then pick and claim. A full pass, and the first pass
// of a project with no state, also starts the runs that are missing, before
// the pick so that the items already claimed come first.
func (p *projectWF) pass(full bool) {
	if len(p.st.Restarts) > 0 {
		p.finishRestarts() // what failed when the signal came
	}
	ctx := p.coreCtx()
	var rep PollReport
	req := PollRequest{Cursors: p.st.Cursors, Items: p.itemIDs(), Proposals: p.openProposals(), Watch: p.watchedPlans()}
	if err := workflow.ExecuteActivity(ctx, acts.Poll, req).Get(ctx, &rep); err != nil {
		workflow.GetLogger(p.ctx).Error("poll failed", "error", err)
	} else {
		p.st.Cursors = rep.Cursors
		for _, r := range rep.Events {
			p.signal(r.Item, r.Signal)
		}
		for _, e := range rep.ProposalsClosed {
			p.proposalClosed(e)
		}
		for _, e := range rep.ProposalsMerged {
			p.proposalMerged(e)
		}
		p.planVersions(rep.PlanVersions)
	}
	if full {
		p.resyncSlots()
		var closed []Routed
		if err := workflow.ExecuteActivity(ctx, acts.Reconcile, p.itemIDs()).Get(ctx, &closed); err == nil {
			for _, r := range closed {
				p.signal(r.Item, r.Signal)
			}
		}
	}
	if (full || p.st.Fresh) && workflow.GetVersion(p.ctx, startMissingVersion, workflow.DefaultVersion, 1) >= 1 {
		ok := p.startMissing()
		if p.st.Fresh && (!ok || !p.startPlans()) {
			return // the WIP in use isn't known yet: the next pass tries again
		}
	}
	p.st.Fresh = false
	p.pick()
}

// pick claims candidates while WIP, the daily limit and the pauses allow
// (FR-2 AC1–AC3, AC6), then starts each claimed item's workflow.
func (p *projectWF) pick() {
	ctx := p.coreCtx()
	var cands []core.Candidate
	if err := workflow.ExecuteActivity(ctx, acts.Candidates).Get(ctx, &cands); err != nil {
		workflow.GetLogger(p.ctx).Error("candidates failed", "error", err)
		return
	}
	now := workflow.Now(p.ctx)
	view := core.ProjectView{
		Paused: p.st.Paused, DeploymentPaused: p.st.DeploymentPaused,
		DailyLimitReached: p.limitReached(now), Claimed: len(p.st.Items), ProviderLimited: p.providerLimited(now),
	}
	res := core.Pick(p.cfg.Name, cands, view, p.cfg.Pick)
	p.st.LastPick = res.Verdicts
	for _, e := range res.Escalate {
		p.logErr(workflow.ExecuteActivity(ctx, acts.EscalateDependency, e).Get(ctx, nil))
	}
	for _, item := range res.Picks {
		if _, ok := p.st.Items[item]; ok {
			continue
		}
		var plan ClaimPlanReport
		if err := workflow.ExecuteActivity(ctx, acts.PlanClaim, item).Get(ctx, &plan); err != nil {
			p.logErr(err)
			continue
		}
		var claimed bool
		if err := workflow.ExecuteActivity(ctx, acts.Claim, plan).Get(ctx, &claimed); err != nil || !claimed {
			p.logErr(err)
			continue
		}
		if err := p.startItem(plan); err != nil {
			p.logErr(err)
			continue
		}
		// Its pick-priority fields order its slot waits (work plan #161 D2).
		ri := p.st.Items[item]
		ri.Types, ri.Created = pickedAt(cands, item)
		p.st.Items[item] = ri
	}
}

func (p *projectWF) logErr(err error) {
	if err != nil {
		workflow.GetLogger(p.ctx).Error("supervisor step failed", "error", err)
	}
}

// ErrItemRunning is the start of an item whose workflow is running: the
// workflow ID is the item's lock (FR-2 AC4).
var ErrItemRunning = errors.New("workflows: the item's workflow is already running")

// startItem starts the claimed item's workflow with ID item/<project>/<item>
// (TECHNICAL-SPEC §6.1): a running workflow with that ID refuses the start,
// and a closed one doesn't. The item workflow outlives the project's run
// (continue-as-new), so it is abandoned, not cancelled, when that run ends.
func (p *projectWF) startItem(plan ClaimPlanReport) error { return p.startWorkflow(p.itemInput(plan)) }

func (p *projectWF) itemInput(plan ClaimPlanReport) ItemInput {
	in := ItemInput{
		Settings: p.cfg.Item, WorkflowID: plan.Plan.WorkflowID, Item: plan.Plan.Item,
		ItemURL: plan.URL, ItemType: plan.ItemType, Claim: plan.Plan.Claim,
	}
	in.Settings.Project = p.cfg.Name
	return in
}

func (p *projectWF) startWorkflow(in ItemInput) error {
	cctx := workflow.WithChildOptions(p.ctx, workflow.ChildWorkflowOptions{
		WorkflowID:            in.WorkflowID,
		TaskQueue:             CoreQueue,
		WorkflowIDReusePolicy: enumspb.WORKFLOW_ID_REUSE_POLICY_ALLOW_DUPLICATE,
		ParentClosePolicy:     enumspb.PARENT_CLOSE_POLICY_ABANDON,
	})
	f := workflow.ExecuteChildWorkflow(cctx, ItemWorkflow, in)
	if err := f.GetChildWorkflowExecution().Get(p.ctx, nil); err != nil {
		var started *temporal.ChildWorkflowExecutionAlreadyStartedError
		var running *serviceerror.WorkflowExecutionAlreadyStarted
		if errors.As(err, &started) || errors.As(err, &running) {
			return fmt.Errorf("%w: %s", ErrItemRunning, in.WorkflowID)
		}
		return err
	}
	p.st.Items[in.Item] = RunningItem{WorkflowID: in.WorkflowID, Claim: in.Claim}
	// An item workflow that ends without item_ended (it failed or was
	// terminated) frees its agent-run slots when this run sees it end
	// (work plan #161 D12).
	workflow.Go(p.ctx, func(ctx workflow.Context) {
		if err := f.Get(ctx, nil); err != nil {
			workflow.GetLogger(ctx).Error("item workflow failed", "item", in.Item, "error", err)
		}
		p.childEnded.Send(ctx, in.WorkflowID)
	})
	return nil
}

// pickedAt is a picked candidate's pick-priority fields (work plan #161 D2).
func pickedAt(cands []core.Candidate, item string) ([]string, time.Time) {
	for _, c := range cands {
		if c.Key == item {
			return slices.Clone(c.Types), c.Created
		}
	}
	return nil, time.Time{}
}
