package workflows

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/internal/core"
)

// Workflow IDs (TECHNICAL-SPEC §6.1).
const DeploymentID = "deployment"

// ProjectID is a project's ProjectWorkflow ID.
func ProjectID(project string) string { return "project/" + project }

// Signal, query and queue names.
const (
	// Item signals: an event for core.Decide, and the project's answer to
	// an admission request.
	SignalEvent     = "event"
	SignalAdmission = "admission"

	// Project signals.
	SignalAdmit           = "admit"
	SignalSpent           = "spent"
	SignalItemEnded       = "item_ended"
	SignalPause           = "pause"
	SignalDeploymentPause = "deployment_pause"
	// SignalMintEnded is a mint run's end (work plan #158 D4).
	SignalMintEnded = "mint_ended"
	// SignalSlotReleased frees a stage run's agent-run slot, or drops its
	// wait (FR-16 AC2, work plan #161 D1). SignalSlotGrant is the
	// deployment granting a slot request, and SignalSlotQueued the
	// deployment queueing it at its limit.
	SignalSlotReleased = "slot_released"
	SignalSlotGrant    = "slot_grant"
	SignalSlotQueued   = "slot_queued"
	// SignalProviderWait is an item or mint run whose handler reported its
	// AI provider limited, or the owner ending such a wait (v0.2 plan D13,
	// work plan #178 D7).
	SignalProviderWait = "provider_wait"
	// SignalConfig is the project's server settings from the profile, sent
	// on every server start (and by project reload): the project takes them
	// for everything it starts from then on (TECHNICAL-SPEC §6.2 "Profile
	// changes", #523).
	SignalConfig = "config"

	// SignalRestart tells the project that the owner ended the stuck run of
	// an item, mint or plan, which the project starts again or frees
	// (FR-12 AC5, TECHNICAL-SPEC §6.3, #704).
	SignalRestart = "restart"

	// UpdateMint is the owner's mint, an Update on the project: it starts
	// the MintWorkflow or says why not (FR-9 AC1, work plan #158 D1).
	UpdateMint = "mint"

	// UpdatePlanAbandon is the owner's abandon, an Update on the plan's
	// workflow: it abandons a plan in materialise_escalated or says why
	// not (FR-17 AC9, work plan #160 D1).
	UpdatePlanAbandon = "plan_abandon"

	// Deployment signals (SignalPause too). SignalSlotRequest and
	// SignalSlotRelease ask for and give back a deployment-wide agent-run
	// slot; SignalLimits sets the deployment limit (work plan #161 D4).
	SignalRegister    = "register"
	SignalSlotRequest = "slot_request"
	SignalSlotRelease = "slot_release"
	SignalLimits      = "limits"

	// QueryState is every workflow's state query, for the board.
	QueryState = "state"

	// CoreQueue is the task queue of every project's workflows, which only
	// the server polls for workflow tasks. Up to 0.6.0 the adapter-only
	// activities ran on it too (TECHNICAL-SPEC §6.4).
	CoreQueue = "core"
)

// ProjectQueue is the project's own task queue for the activities that a
// deployment with one project, up to 0.6.0, ran on queue: project/<name>/core
// or project/<name>/cap:<set> (TECHNICAL-SPEC §6.4). Only a worker that has
// loaded the project polls it, so a host that can't load it never takes its
// work (FR-15 AC4).
func ProjectQueue(project, queue string) string { return ProjectID(project) + "/" + queue }

// SharedQueues are the 0.6.0 queues beside the project's own queues, which
// the project that 0.6.0 ran still has work on (TECHNICAL-SPEC §6.4 "The
// shared queues of 0.6.0"). 0.8.0 drops them.
func SharedQueues(project string, queues []string) []string {
	var out []string
	for _, q := range queues {
		out = append(out, strings.TrimPrefix(q, ProjectQueue(project, "")))
	}
	return out
}

// CapabilityQueue names the queue of a stage that requires caps, within its
// project (ProjectQueue): "cap:" and the sorted set joined with "+", for
// example cap:agent (TECHNICAL-SPEC §6.4). No capabilities means the
// default, agent.
func CapabilityQueue(caps []string) string {
	if len(caps) == 0 {
		caps = []string{"agent"}
	}
	c := slices.Clone(caps)
	slices.Sort(c)
	return "cap:" + strings.Join(slices.Compact(c), "+")
}

// WorkerQueues are the project's queues that a worker with caps polls: its
// core queue, and every stage queue of the profile whose capability set is a
// subset of caps (TECHNICAL-SPEC §6.4).
//
// environment says that the project has one, so its coder stages' environment
// checks have queues too.
func WorkerQueues(project string, caps []string, stageCaps map[contract.Stage][]string, environment bool) []string {
	out := []string{ProjectQueue(project, CoreQueue)}
	sets := slices.Collect(maps.Values(stageCaps))
	if environment {
		for _, st := range []contract.Stage{contract.StageImplement, contract.StageAddress} {
			if sc, ok := stageCaps[st]; ok {
				sets = append(sets, withDockerCap(sc))
			}
		}
	}
	for _, sc := range sets {
		if q := ProjectQueue(project, CapabilityQueue(sc)); covers(caps, sc) && !slices.Contains(out, q) {
			out = append(out, q)
		}
	}
	slices.Sort(out[1:])
	return out
}

// covers reports whether caps have every capability of the set, which is
// agent when it is empty.
func covers(caps, set []string) bool {
	if len(set) == 0 {
		set = []string{"agent"}
	}
	return !slices.ContainsFunc(set, func(c string) bool { return !slices.Contains(caps, c) })
}

// ItemQueues are the project's queues that a worker with caps polls besides
// the profile's: those of the runs that wait with the sets in waiting, which no
// stage of the profile has any more, where caps cover what the run needs
// (TECHNICAL-SPEC §6.4, #639).
func ItemQueues(project string, caps []string, stageCaps map[contract.Stage][]string, waiting [][]string) []string {
	var out []string
	for _, set := range waiting {
		q := ProjectQueue(project, CapabilityQueue(set))
		if !currentQueue(stageCaps, CapabilityQueue(set)) && covers(caps, RunNeeds(stageCaps, set)) && !slices.Contains(out, q) {
			out = append(out, q)
		}
	}
	slices.Sort(out)
	return out
}

// RunNeeds are the capabilities a worker needs to take a run that waits with
// the given set. A stage's runner is the profile's, not the item's, so once a
// stage uses docker, a run whose set no stage has any more needs docker too:
// its stage may be the one that moved (work plan #640 D9).
func RunNeeds(stageCaps map[contract.Stage][]string, set []string) []string {
	if currentQueue(stageCaps, CapabilityQueue(set)) {
		return set
	}
	for _, sc := range stageCaps {
		if slices.Contains(sc, dockerCap) {
			return withDockerCap(set)
		}
	}
	return set
}

// currentQueue reports whether q is the queue of a stage in stageCaps.
func currentQueue(stageCaps map[contract.Stage][]string, q string) bool {
	for _, sc := range stageCaps {
		if CapabilityQueue(sc) == q {
			return true
		}
	}
	return false
}

// ItemSignal is an event for an item's core.Decide, as a signal carries
// it. Exactly one field is set.
type ItemSignal struct {
	MarkerChanged        *core.MarkerChanged        `json:",omitempty"`
	OwnerCommand         *core.OwnerCommand         `json:",omitempty"`
	Assigned             *core.Assigned             `json:",omitempty"`
	ItemClosed           *core.ItemClosed           `json:",omitempty"`
	ChangeClosed         *core.ChangeClosed         `json:",omitempty"`
	ChangeMerged         *core.ChangeMerged         `json:",omitempty"`
	ChangeReopened       *core.ChangeReopened       `json:",omitempty"`
	Commented            *core.Commented            `json:",omitempty"`
	HeadMoved            *core.HeadMoved            `json:",omitempty"`
	ManualCommentChanged *core.ManualCommentChanged `json:",omitempty"`
	DependencyClosed     *core.DependencyClosed     `json:",omitempty"`
	BlockRemoved         *core.BlockRemoved         `json:",omitempty"`
	Resumed              *core.Resumed              `json:",omitempty"`
	DayBoundary          *core.DayBoundary          `json:",omitempty"`
	DailyLimitRaised     *core.DailyLimitRaised     `json:",omitempty"`
	ProjectResumed       *core.ProjectResumed       `json:",omitempty"`
}

// Event returns the signal's event, or nil if none is set.
func (s ItemSignal) Event() core.Event {
	switch {
	case s.MarkerChanged != nil:
		return *s.MarkerChanged
	case s.OwnerCommand != nil:
		return *s.OwnerCommand
	case s.Assigned != nil:
		return *s.Assigned
	case s.ItemClosed != nil:
		return *s.ItemClosed
	case s.ChangeClosed != nil:
		return *s.ChangeClosed
	case s.ChangeMerged != nil:
		return *s.ChangeMerged
	case s.ChangeReopened != nil:
		return *s.ChangeReopened
	case s.Commented != nil:
		return *s.Commented
	case s.HeadMoved != nil:
		return *s.HeadMoved
	case s.ManualCommentChanged != nil:
		return *s.ManualCommentChanged
	case s.DependencyClosed != nil:
		return *s.DependencyClosed
	case s.BlockRemoved != nil:
		return *s.BlockRemoved
	case s.Resumed != nil:
		return *s.Resumed
	case s.DayBoundary != nil:
		return *s.DayBoundary
	case s.DailyLimitRaised != nil:
		return *s.DailyLimitRaised
	case s.ProjectResumed != nil:
		return *s.ProjectResumed
	}
	return nil
}

// Signal wraps e for an item signal. An event that can't be signalled (a
// stage outcome, which only the item's own activities produce) is an error.
func Signal(e core.Event) (ItemSignal, error) {
	var s ItemSignal
	switch e := e.(type) {
	case core.MarkerChanged:
		s.MarkerChanged = &e
	case core.OwnerCommand:
		s.OwnerCommand = &e
	case core.Assigned:
		s.Assigned = &e
	case core.ItemClosed:
		s.ItemClosed = &e
	case core.ChangeClosed:
		s.ChangeClosed = &e
	case core.ChangeMerged:
		s.ChangeMerged = &e
	case core.ChangeReopened:
		s.ChangeReopened = &e
	case core.Commented:
		s.Commented = &e
	case core.HeadMoved:
		s.HeadMoved = &e
	case core.ManualCommentChanged:
		s.ManualCommentChanged = &e
	case core.DependencyClosed:
		s.DependencyClosed = &e
	case core.BlockRemoved:
		s.BlockRemoved = &e
	case core.Resumed:
		s.Resumed = &e
	case core.DayBoundary:
		s.DayBoundary = &e
	case core.DailyLimitRaised:
		s.DailyLimitRaised = &e
	case core.ProjectResumed:
		s.ProjectResumed = &e
	default:
		return s, fmt.Errorf("workflows: %T can't be signalled", e)
	}
	return s, nil
}

// MustSignal is Signal for events known to be signallable.
func MustSignal(e core.Event) ItemSignal {
	s, err := Signal(e)
	if err != nil {
		panic(err)
	}
	return s
}

// AdmitRequest is an item asking the project to start a stage
// (TECHNICAL-SPEC §6.3). Agent is set for a handler stage, which needs a
// daily-limit unit. Mint is set for a mint run, whose Item is its mint ID:
// it takes no WIP slot and isn't woken at the day boundary (work plan #158
// D5).
//
// Slots is set by item and mint code that releases its agent-run slot when
// the stage ends (SignalSlotReleased): only such an agent request takes a
// slot (FR-16 AC2, work plan #161 D10).
type AdmitRequest struct {
	WorkflowID string
	Item       string
	RunID      string
	Agent      bool
	Mint       bool `json:",omitempty"`
	Slots      bool `json:",omitempty"`
	// Stage is the stage to start; a provider-limit hold covers it by its
	// handler's last reported scope (work plan #178 D8).
	Stage contract.Stage `json:",omitempty"`
	// Bypass: the owner ended the item's provider wait, so the hold doesn't
	// refuse this request (work plan #178 D7). The item sets it; for an item
	// on older code, which signals the bypass, the project does.
	Bypass bool `json:",omitempty"`
	// Again: the run was granted before and gave its slot back, because no
	// worker took it. It has its daily-limit unit, so it takes no other and
	// the daily limit doesn't refuse it (TECHNICAL-SPEC §6.3).
	Again bool `json:",omitempty"`
}

// AdmitWaitSlot is the project's answer to a stage that waits for an
// agent-run slot (TECHNICAL-SPEC §6.3, FR-16 AC2). It isn't final: the
// stage stays in its state and gets granted or waiting_limit later.
const AdmitWaitSlot core.Admission = "wait_slot"

// AdmissionReply is the project's answer: granted, wait_slot or
// waiting_limit. A paused project holds the request and answers when the
// pause ends (work plan D5).
//
// A waiting_limit answer with Reason provider_limit is the project's
// provider-limit hold of Scope, which lasts until Until (v0.2 plan D13,
// work plan #178 D9).
type AdmissionReply struct {
	RunID     string
	Admission core.Admission
	Reason    string    `json:",omitempty"`
	Scope     string    `json:",omitempty"`
	Until     time.Time `json:",omitzero"`
}

// event is the core event for a waiting_limit answer: the project's
// provider-limit hold, or the daily limit.
func (r AdmissionReply) event(at time.Time) core.Event {
	if r.Reason == core.WaitProviderLimit {
		return core.ProviderLimitReached{At: core.At{Time: at}, RunID: r.RunID, Scope: r.Scope, Until: r.Until}
	}
	return core.DailyLimitReached{At: core.At{Time: at}, RunID: r.RunID}
}

// ProviderWaitSignal tells the project that a stage's handler reported its
// AI provider limited until Until, so the project holds Scope; with Bypass
// set, the owner ended the item's wait, and the item's next agent stage
// starts once despite the hold, which stays (v0.2 plan D13, work plan #178
// D7).
type ProviderWaitSignal struct {
	WorkflowID string
	Item       string
	Stage      contract.Stage `json:",omitempty"`
	Scope      string         `json:",omitempty"`
	Until      time.Time      `json:",omitzero"`
	Bypass     bool           `json:",omitempty"`
}

// SlotReleased frees the agent-run slot of a stage run that ended, or drops
// its wait when the run was stopped while waiting (work plan #161 D1).
type SlotReleased struct {
	WorkflowID string
	RunID      string
}

// SlotToken is one deployment-wide agent-run slot: the project workflow
// that asked and its token, <project workflow>#<n> (work plan #161 D2).
type SlotToken struct {
	Project string
	Token   string
}

// LimitsSignal sets the deployment-wide agent-run limit, [limits]
// agent_runs (v0.2 plan D7, work plan #161 D4).
type LimitsSignal struct{ AgentRuns int }

// SpendReport is a run's cost, added to the project's daily spend (FR-16
// AC3, work plan D2).
type SpendReport struct {
	Item  string
	RunID string
	Cost  float64
	At    time.Time
}

// ItemEnded tells the project an item workflow ended, which frees its WIP
// slot (FR-2 AC3).
type ItemEnded struct {
	WorkflowID string
	Item       string
	Reason     string
}

// RestartSignal is the end of a run that couldn't move to the server's build
// (SignalRestart). RunID is that run, which is ended before the signal is
// sent. Abort: the owner aborts the item instead of continuing it.
type RestartSignal struct {
	WorkflowID string
	RunID      string
	Abort      bool `json:",omitempty"`
}

// MintRequest is the owner's mint (UpdateMint). Ended is the last mint's run
// when it was terminated: a restart that stopped after it ended the run told
// the project nothing (#704 D9).
type MintRequest struct {
	Ended *EndedMint `json:",omitempty"`
}

// EndedMint is a mint run that was ended from outside, and when.
type EndedMint struct {
	RunID string
	At    time.Time
}

// PauseSignal sets or clears a pause.
type PauseSignal struct{ Paused bool }

// RegisterSignal registers a project with the deployment, which answers
// with its pause and signals every later change (work plan D6).
//
// Fresh is set by a project run that started with no carried state: the
// deployment drops the slots and requests of the project's lost run (work
// plan #161 D6).
type RegisterSignal struct {
	WorkflowID string
	Fresh      bool `json:",omitempty"`
}
