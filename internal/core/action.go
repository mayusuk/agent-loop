package core

import (
	"time"

	"github.com/mayusuk/agent-loop/contract"
)

// Action is something the workflow does for a decision (TECHNICAL-SPEC §4).
// Every write carries an idempotency key (TECHNICAL-SPEC §9).
type Action interface {
	// Kind is the action's name in decision records.
	Kind() string
	isAction()
}

// RunStage starts an agent stage run. Before starting, the workflow asks
// the project for a daily-limit unit; a refusal comes back as
// DailyLimitReached (FR-16 AC3, work plan D12).
type RunStage struct {
	RunID    string
	Stage    contract.Stage
	Attempt  int
	Deadline time.Time
	Change   string
	Head     string
	Review   *ReviewSpec
	Address  *AddressSpec
	// Trust, when set, asks the workflow for the pre-stage trust check
	// before the start (FR-13 AC5, TECHNICAL-SPEC §8.3, work plan #11 D2).
	// An untrusted change comes back as TrustRefused, and nothing starts.
	Trust *TrustCheck
	// Approved are the commits of the change the owner approved, for the
	// worker's own trust check before it builds the project's environment.
	// They come with every run, also of an item that started before the
	// project had an environment (TECHNICAL-SPEC §8.3).
	Approved []string `json:",omitempty"`
	// Branch is the implement branch number: 1 for <prefix><key>, n for
	// <prefix><key>-<n> after n-1 changes were closed without merging (D44,
	// INTEGRATION-SPEC §3.3). Zero for other stages.
	Branch int
	// Status, when set, is posted once the run is admitted and before it
	// starts: a gate or environment fix's record, so a run the daily limit
	// refuses posts none (TECHNICAL-SPEC §8.4 rule 4).
	Status *PostStatus `json:",omitempty"`
	// Hold: a valid done isn't posted. Its result is held for the
	// environment check (TECHNICAL-SPEC §8.5).
	Hold bool `json:",omitempty"`
	// EnvironmentCheck, when set, makes the run an environment fix, in
	// environment_failed mode.
	EnvironmentCheck *FailedCheck `json:",omitempty"`
	// Bypass: the project's provider-limit hold doesn't refuse the run
	// (FR-16 AC5).
	Bypass bool `json:",omitempty"`
}

// TrustCheck is what the workflow needs for the pre-stage trust check: the
// commits the owner approved (FR-13 AC6). The workflow starts the run only
// when TrustReport.Check(Approved) is trusted.
type TrustCheck struct {
	Approved []string
}

// UpdateBase makes the agent-free base merge as the coder identity (D41,
// INTEGRATION-SPEC §5.3). Its outcome is BaseUpdated, BaseConflicts or
// BaseUpdateRefused.
type UpdateBase struct {
	Key    string
	Change string
	Head   string
}

// CheckMerge asks the workflow to read the merge facts for the change and
// answer with MergeChecked (FR-7, work plan #11 D1). Recheck says to wait
// one poll interval first, because a required gate has no result yet
// (TECHNICAL-SPEC §8.1 cause 6).
type CheckMerge struct {
	Change  string
	Head    string
	Recheck bool
}

// Merge merges the change as the loop identity, pinned to the reviewed
// commit, with the profile's merge method (FR-7 AC5, AC7). Its outcome
// comes back as MergeResult.
type Merge struct {
	Key    string
	Change string
	Pinned string
}

// FileFollowUp files the follow-up item for findings left open after the
// loop's merge (FR-8). The workflow takes its type and status from the
// profile, writes the row links from the comment IDs, links the item and
// change, and comments on the item with a link to it (FR-8 AC2, AC5).
type FileFollowUp struct {
	Key    string // followup:<change> (INTEGRATION-SPEC §6.6, FR-8 AC3)
	Item   string
	Change string
	Rows   []FollowUpRow
}

// FollowUpRow is one unresolved finding in a follow-up. It has references
// only, never a title or reviewer text (FR-8 AC1, §8.5).
type FollowUpRow struct {
	ID      string
	Score   int
	Status  contract.FindingStatus
	Comment string // the finding's thread on the code host; the follow-up links by finding ID (#498 D3)
}

// ApproveCommits writes an approved_commits record: the owner approved these
// commits by resuming (FR-13 AC6, INTEGRATION-SPEC §9.8 step 4).
type ApproveCommits struct {
	Key     string
	Commits []string
}

// SetMarker sets or clears a loop marker on the item, or on its change
// when OnChange is set (only aborted goes on a change, FR-10 AC7).
type SetMarker struct {
	Key      string
	Marker   string
	On       bool
	OnChange bool
}

// The markers (INTEGRATION-SPEC §8.1 spellings). Type markers are
// "type:<type>".
const (
	MarkerReady        = "ready"
	MarkerInProgress   = "in_progress"
	MarkerNeedsOwner   = "needs_owner"
	MarkerBlocked      = "blocked"
	MarkerPaused       = "paused"
	MarkerAborted      = "aborted"
	MarkerFollowUp     = "follow_up"
	MarkerPlan         = "plan"
	MarkerPlanProposal = "plan_proposal"
)

// StopRun cancels the running handler run RunID: the item or change was
// closed, or the change merged by hand (§6, TECHNICAL-SPEC §6.5).
type StopRun struct{ RunID string }

// CloseItem closes the item if the tracker didn't (FR-12 AC4, merge by
// hand).
type CloseItem struct{ Key string }

// EndItem says the item left the loop: the workflow frees its WIP slot and
// ends (FR-2 AC3, FR-12 AC4). Reason is released, item_closed or
// merged_by_hand.
type EndItem struct{ Reason string }

// PostStatus posts a loop status comment with a status record
// (INTEGRATION-SPEC §6.5). The workflow writes the plain-language text and
// mentions the owner accounts on an escalation.
type PostStatus struct {
	Key        string
	Event      contract.StatusEvent
	Reason     string
	Stage      contract.Stage
	FindingIDs []string
	CommentIDs []string
	Dependency string
	Commits    []string
	Gates      []string
	// Attempt is a gate_fix or environment_fix record's attempt, or the
	// fixes a gate_failed or environment_check_failed escalation reached
	// (INTEGRATION-SPEC §6.5).
	Attempt     int
	RoundsAdded *int
	// Links and RerunStops are a gate_not_started escalation's job URLs
	// and why they don't run again (TECHNICAL-SPEC §8.4 rule 4a).
	Links      []string    `json:",omitempty"`
	RerunStops []RerunStop `json:",omitempty"`
	// TrustCauses are an untrusted escalation's trust causes (§8.3).
	TrustCauses []string
	// EnvironmentCheck and NoEnvironmentFixes are for the text of an
	// environment_fix comment and an environment_check_failed one. The
	// record doesn't have them (INTEGRATION-SPEC §6.5).
	EnvironmentCheck   *FailedCheck `json:",omitempty"`
	NoEnvironmentFixes bool         `json:",omitempty"`
	// LateHost is for the text of a time_limit escalation of a run that
	// waited for the code host. The record doesn't have it.
	LateHost *LateHost `json:",omitempty"`
	// Hold is, in the claim of an item taken up again, the state it stays
	// in, for the text (ReasonTakenUp). The record doesn't have it.
	Hold State `json:",omitempty"`
}

// Notify notifies the owner (FR-11 AC3).
type Notify struct {
	Key    string
	Event  contract.StatusEvent
	Reason string
}

// Wait says the item waits; nothing runs until another event.
type Wait struct{ Reason string }

// RecordDecision is the decision record of this call (NFR-5 AC1, work plan
// D1). It is always the last action.
type RecordDecision struct{ Record DecisionRecord }

// DecisionRecord names what a decision was based on and what it did.
type DecisionRecord struct {
	Seq     int
	At      time.Time
	Event   string
	From    State
	To      State
	Basis   Basis
	Result  *ResultRef
	Rule    string
	Actions []string
	// Plan is the plan state a DecidePlan decision saw; nil for an item
	// (work plan #155 D2).
	Plan *PlanBasis `json:",omitempty"`
}

// Basis is the tracker state a decision saw.
type Basis struct {
	Head             string
	ReviewCommit     string
	ReviewKind       contract.ReviewKind
	RoundsUsed       int
	RoundAllowance   int
	BaseUpdates      int
	BlockingFindings []string
	UnclearedManual  []string
}

// ResultRef names the stage result a decision was based on.
type ResultRef struct {
	Stage   contract.Stage
	RunID   string
	Outcome contract.Outcome
}

// Kind implementations.
func (RunStage) Kind() string       { return "run_stage" }
func (UpdateBase) Kind() string     { return "update_base" }
func (CheckMerge) Kind() string     { return "check_merge" }
func (CheckGates) Kind() string     { return "check_gates" }
func (RerunGate) Kind() string      { return "rerun_gate" }
func (Merge) Kind() string          { return "merge" }
func (FileFollowUp) Kind() string   { return "file_follow_up" }
func (ApproveCommits) Kind() string { return "approve_commits" }
func (SetMarker) Kind() string      { return "set_marker" }
func (PostStatus) Kind() string     { return "post_status" }
func (Notify) Kind() string         { return "notify" }
func (Wait) Kind() string           { return "wait" }
func (StopRun) Kind() string        { return "stop_run" }
func (CloseItem) Kind() string      { return "close_item" }
func (EndItem) Kind() string        { return "end_item" }
func (RecordDecision) Kind() string { return "record_decision" }

func (RunStage) isAction()       {}
func (UpdateBase) isAction()     {}
func (CheckMerge) isAction()     {}
func (CheckGates) isAction()     {}
func (RerunGate) isAction()      {}
func (Merge) isAction()          {}
func (FileFollowUp) isAction()   {}
func (ApproveCommits) isAction() {}
func (SetMarker) isAction()      {}
func (PostStatus) isAction()     {}
func (Notify) isAction()         {}
func (Wait) isAction()           {}
func (StopRun) isAction()        {}
func (CloseItem) isAction()      {}
func (EndItem) isAction()        {}
func (RecordDecision) isAction() {}
