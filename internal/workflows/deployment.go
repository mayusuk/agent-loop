package workflows

import (
	"slices"

	"go.temporal.io/sdk/workflow"
)

// DefaultDeploymentAgentRuns is the deployment-wide agent-run limit when
// none is set (FR-16 AC2, v0.2 plan D7).
const DefaultDeploymentAgentRuns = 4

// DeploymentEventLimit is the number of signals a DeploymentWorkflow run
// handles before it continues as new (work plan #161 D9).
const DeploymentEventLimit = 1000

// slotsVersion guards the agent-run slot commands, so histories recorded
// before them still replay (work plan #161 D10).
const slotsVersion = "agent-run-slots"

// DeploymentState is what DeploymentWorkflow carries across
// continue-as-new.
type DeploymentState struct {
	Paused   bool
	Projects []string // registered ProjectWorkflow IDs
	// Limit is [limits] agent_runs (zero is the default, 4). Slots are
	// the granted deployment-wide agent-run slots, and Waiting the
	// requests over the limit, first come first served (FR-16 AC2, work
	// plan #161 D2).
	Limit   int         `json:",omitempty"`
	Slots   []SlotToken `json:",omitempty"`
	Waiting []SlotToken `json:",omitempty"`
	// EventLimit overrides DeploymentEventLimit (tests).
	EventLimit int `json:",omitempty"`
}

func (st *DeploymentState) limit() int {
	if st.Limit > 0 {
		return st.Limit
	}
	return DefaultDeploymentAgentRuns
}

// DeploymentWorkflow holds the deployment pause (FR-10 AC3) and the
// deployment-wide agent-run slots (FR-16 AC2). Projects register with it
// and get every pause change as a signal (work plan D6); they ask it for a
// slot before an agent stage starts and give the slot back when the stage
// ends. It continues as new after DeploymentEventLimit signals or when
// Temporal suggests it (TECHNICAL-SPEC §6.2).
func DeploymentWorkflow(ctx workflow.Context, st DeploymentState) error {
	slots := workflow.GetVersion(ctx, slotsVersion, workflow.DefaultVersion, 1) >= 1
	if err := workflow.SetQueryHandler(ctx, QueryState, func() (DeploymentState, error) { return st, nil }); err != nil {
		return err
	}
	pause := workflow.GetSignalChannel(ctx, SignalPause)
	reg := workflow.GetSignalChannel(ctx, SignalRegister)
	request := workflow.GetSignalChannel(ctx, SignalSlotRequest)
	release := workflow.GetSignalChannel(ctx, SignalSlotRelease)
	limits := workflow.GetSignalChannel(ctx, SignalLimits)
	tell := func(id string) {
		err := workflow.SignalExternalWorkflow(ctx, id, "", SignalDeploymentPause, PauseSignal{Paused: st.Paused}).Get(ctx, nil)
		if err != nil {
			workflow.GetLogger(ctx).Warn("project not told of the deployment pause", "project", id, "error", err)
		}
	}
	// grant gives waiting requests their slots while the limit allows. A
	// project that can't be told gets nothing: its slot goes to the next.
	grant := func() {
		for len(st.Waiting) > 0 && len(st.Slots) < st.limit() {
			t := st.Waiting[0]
			st.Waiting = st.Waiting[1:]
			st.Slots = append(st.Slots, t)
			if err := workflow.SignalExternalWorkflow(ctx, t.Project, "", SignalSlotGrant, t).Get(ctx, nil); err != nil {
				workflow.GetLogger(ctx).Warn("slot grant not delivered", "project", t.Project, "error", err)
				st.Slots = slices.DeleteFunc(st.Slots, func(x SlotToken) bool { return x == t })
			}
		}
	}
	onPause := func(s PauseSignal) {
		if s.Paused == st.Paused {
			return
		}
		st.Paused = s.Paused
		for _, id := range st.Projects {
			tell(id)
		}
	}
	onRegister := func(r RegisterSignal) {
		if !slices.Contains(st.Projects, r.WorkflowID) {
			st.Projects = append(st.Projects, r.WorkflowID)
			slices.Sort(st.Projects)
		}
		if r.Fresh {
			// The project's earlier run is gone, with the slots it held
			// (work plan #161 D6).
			mine := func(t SlotToken) bool { return t.Project == r.WorkflowID }
			st.Slots = slices.DeleteFunc(st.Slots, mine)
			st.Waiting = slices.DeleteFunc(st.Waiting, mine)
			grant()
		}
		tell(r.WorkflowID)
	}
	onRequest := func(t SlotToken) {
		if slices.Contains(st.Slots, t) {
			// A repeated request for a granted slot: grant it again.
			if err := workflow.SignalExternalWorkflow(ctx, t.Project, "", SignalSlotGrant, t).Get(ctx, nil); err != nil {
				workflow.GetLogger(ctx).Warn("slot grant not delivered", "project", t.Project, "error", err)
			}
			return
		}
		if !slices.Contains(st.Waiting, t) {
			st.Waiting = append(st.Waiting, t)
		}
		grant()
		if slices.Contains(st.Waiting, t) {
			// At the limit: the project tells its stages they wait.
			if err := workflow.SignalExternalWorkflow(ctx, t.Project, "", SignalSlotQueued, t).Get(ctx, nil); err != nil {
				workflow.GetLogger(ctx).Warn("project not told its slot request waits", "project", t.Project, "error", err)
			}
		}
	}
	onRelease := func(t SlotToken) {
		st.Slots = slices.DeleteFunc(st.Slots, func(x SlotToken) bool { return x == t })
		st.Waiting = slices.DeleteFunc(st.Waiting, func(x SlotToken) bool { return x == t })
		grant()
	}
	onLimits := func(l LimitsSignal) {
		st.Limit = l.AgentRuns
		grant()
	}
	handle := func(c workflow.ReceiveChannel, async bool) bool {
		switch c {
		case pause:
			var s PauseSignal
			if !recv(ctx, c, &s, async) {
				return false
			}
			onPause(s)
		case reg:
			var r RegisterSignal
			if !recv(ctx, c, &r, async) {
				return false
			}
			onRegister(r)
		case request:
			var t SlotToken
			if !recv(ctx, c, &t, async) {
				return false
			}
			onRequest(t)
		case release:
			var t SlotToken
			if !recv(ctx, c, &t, async) {
				return false
			}
			onRelease(t)
		case limits:
			var l LimitsSignal
			if !recv(ctx, c, &l, async) {
				return false
			}
			onLimits(l)
		}
		return true
	}
	channels := []workflow.ReceiveChannel{pause, reg, request, release, limits}
	eventLimit := st.EventLimit
	if eventLimit <= 0 {
		eventLimit = DeploymentEventLimit
	}
	for n := 1; ; n++ {
		sel := workflow.NewSelector(ctx)
		for _, c := range channels {
			sel.AddReceive(c, func(c workflow.ReceiveChannel, _ bool) { handle(c, false) })
		}
		sel.Select(ctx)
		if workflow.GetInfo(ctx).GetContinueAsNewSuggested() || (slots && n >= eventLimit) {
			for _, c := range channels {
				for handle(c, true) {
				}
			}
			return workflow.NewContinueAsNewError(ctx, DeploymentWorkflow, st)
		}
	}
}
