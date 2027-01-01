package core

import (
	"time"

	"github.com/mayusuk/agent-loop/contract"
)

// Event is a normalised fact from an adapter, a stage run or the owner
// (TECHNICAL-SPEC §4). Every event carries the time it happened, which is
// the only clock Decide reads.
type Event interface {
	// When is the time of the event.
	When() time.Time
	// Name is the event's name in decision records.
	Name() string
	isEvent()
}

// At is embedded in every event.
type At struct{ Time time.Time }

// When returns the event time.
func (a At) When() time.Time { return a.Time }
func (At) isEvent()          {}

// Started: the item was claimed and its workflow begins (FR-2 AC5). Change
// is its open change, if one exists (FR-3 AC3), and Reviews its review
// records in order (FR-6 AC5, work plan D3, D22).
type Started struct {
	At
	WorkflowID  string
	Item        string
	Claim       int
	Change      *Change
	Reviews     []ReviewRecord
	RoundsAdded int
	// ApprovedCommits are the commits of the item's approved_commits
	// records (FR-13 AC6, work plan #11 D5).
	ApprovedCommits []string
	// ClosedChanges is the number of the item's changes closed without
	// merging (D44, INTEGRATION-SPEC §6.2).
	ClosedChanges int
	// GateFixes counts the item's gate_fix records after its last resume
	// record (TECHNICAL-SPEC §10, plan #481 D6).
	GateFixes int `json:",omitempty"`
	// EnvironmentFixes counts its environment_fix records the same way
	// (TECHNICAL-SPEC §8.5).
	EnvironmentFixes int `json:",omitempty"`
	// Missing is set for an item that was claimed before and whose workflow
	// is gone (FR-12 AC1, missing.go).
	Missing *Missing `json:",omitempty"`
}

// ReviewRecord is one structured review record (INTEGRATION-SPEC §6.3).
type ReviewRecord struct {
	Commit   string
	Kind     contract.ReviewKind
	Stale    bool
	Findings []Finding
}

// StageResult is a handler's result as the worker validated and posted it
// (FR-18). A missing, malformed or disallowed result arrives as failed
// (FR-18 AC3). Only the outcome object named by Outcome is read.
type StageResult struct {
	At
	RunID   string
	Stage   contract.Stage
	Outcome contract.Outcome
	// Reason is the failed reason, for the log only.
	Reason string
	// RetryAt and Scope are a failed result's retry_at and scope: the run
	// stopped at its AI provider's limit (v0.2 plan D13).
	RetryAt time.Time `json:",omitzero"`
	Scope   string    `json:",omitempty"`
	// Held: a done of a RunStage with Hold that wasn't posted. Its head is
	// in Implement or Address; an adopted change isn't held.
	Held      bool `json:",omitempty"`
	Implement *ImplementOutcome
	Review    *ReviewOutcome
	Address   *AddressOutcome
	Blocked   *BlockedOutcome
	// Mint is a done mint, decided by DecidePlan (FR-9 AC7).
	Mint *MintOutcome `json:",omitempty"`
	// Manual is every manual comment on the change as read when a review
	// ended, so a comment left while it ran counts in what follows from
	// the result, such as an escalation naming it (§11.1 step 3, work plan
	// #25 D3).
	Manual []ManualCommentChanged `json:",omitempty"`
	// NotStarted: the run ended without starting its handler, for example
	// because its environment's image didn't build, or because it adopted an
	// open change (#637 D1).
	NotStarted bool `json:",omitempty"`
	// Pushed is the branch's head after a coder run that ended with no held
	// result, when the run didn't start on it: the commit it left there
	// (TECHNICAL-SPEC §8.5). StageCrashed and StageTimedOut have it too.
	Pushed string `json:",omitempty"`
}

// ImplementOutcome is a done implement: the change the worker opened or
// adopted (FR-3 AC1).
type ImplementOutcome struct {
	Change string
	Head   string
}

// ReviewOutcome is a posted review (FR-4 AC2). Findings is every finding on
// the change with its status after this review, new ones with their
// worker-assigned IDs (INTEGRATION-SPEC §5.2, §6.3).
type ReviewOutcome struct {
	Commit        string
	Kind          contract.ReviewKind
	Stale         bool
	Findings      []Finding
	ManualRulings []ManualRuling
}

// ManualRuling is a review's ruling on a reply to a manual comment
// (FR-4 AC8).
type ManualRuling struct {
	Comment string
	Ruling  contract.ManualRulingValue
}

// AddressOutcome is a done address run (FR-5 AC7). Counts on each reply is
// the worker's check that a deferred reply names an open item (FR-5 AC5,
// work plan D15).
type AddressOutcome struct {
	Head          string
	Replies       []ReplyOutcome
	ManualReplies []ReplyOutcome
}

// ReplyOutcome is one reply to a finding or a manual comment.
type ReplyOutcome struct {
	To     string
	Kind   contract.ReplyKind
	Counts bool
}

// DependencyState is the state of a dependency a blocked result names
// (work plan D14).
type DependencyState string

// The dependency states.
const (
	DependencyOpen    DependencyState = "open"
	DependencyDone    DependencyState = "done"
	DependencyNotDone DependencyState = "not_done"
)

// BlockedOutcome is a blocked result (FR-18 AC1).
type BlockedOutcome struct {
	Dependency string
	State      DependencyState
}

// StageCrashed: the run ended because a worker or the server crashed, with
// no result (FR-16 AC1, D42).
type StageCrashed struct {
	At
	RunID  string
	Pushed string `json:",omitempty"`
}

// RunMoved: the run's handler didn't start, because the change's head was no
// longer the run's commit when the worker made its trust check before it
// built the project's environment or ran the handler (TECHNICAL-SPEC §8.3).
type RunMoved struct {
	At
	RunID string
	Head  string
}

// StageTimedOut: the run was stopped at its time limit (FR-18 AC4).
type StageTimedOut struct {
	At
	RunID string
	// LateHost: the whole limit went to a wait for the code host, and no
	// handler started.
	LateHost *LateHost `json:",omitempty"`
	Pushed   string    `json:",omitempty"`
}

// LateHost is a code host that is behind a push: it still shows the head
// Shown, and the run's tree is at the pushed Commit (TECHNICAL-SPEC §8.3).
type LateHost struct {
	Commit string
	Shown  string
}

// DailyLimitReached: the project refused the pending agent run because the
// daily limit is reached (FR-16 AC3, work plan D12).
type DailyLimitReached struct {
	At
	RunID string
	// Pushed is the change's head when the run was refused, if it wasn't the
	// one the run was to start on: no event has named it yet
	// (TECHNICAL-SPEC §8.5).
	Pushed string `json:",omitempty"`
}

// HeadMoved: the change's head moved (FR-12 AC4 owner-push row). The event
// does not say who pushed: the core decides that from the item's state when
// it hears of the move (D47, headMoved).
type HeadMoved struct {
	At
	Commit string
}

// ManualCommentChanged: a manual review comment appeared or its clearing
// changed (FR-7 AC9). Reopened drops an addressed ruling, so the comment
// blocks again.
type ManualCommentChanged struct {
	At
	Comment      string
	Empty        bool
	HumanCleared bool
	Reopened     bool
}

// BaseUpdated: the worker merged the base without conflicts, with no agent
// run (D41, INTEGRATION-SPEC §5.3).
type BaseUpdated struct {
	At
	Head string
}

// BaseConflicts: the base merge has conflicts, so an address run in
// base_update mode resolves them (FR-5 AC6).
type BaseConflicts struct{ At }

// BaseUpdateRefused: the branch head moved before the base merge was
// pushed. Nothing was pushed (INTEGRATION-SPEC §5.3 step 2).
type BaseUpdateRefused struct{ At }

// Resumed: the owner resumed an escalated item (FR-10 AC2).
type Resumed struct{ At }

// DependencyClosed: the dependency a blocked item waits for was closed.
type DependencyClosed struct {
	At
	Dependency string
	Done       bool
}

// BlockRemoved: the owner removed blocked (FR-12 AC4).
type BlockRemoved struct{ At }

// DayBoundary: the daily count was reset (FR-16 AC4).
type DayBoundary struct{ At }

// DailyLimitRaised: a config raised the daily limit past what the day has
// used, so a daily-limit wait ends as at the day boundary (FR-16 AC4,
// TECHNICAL-SPEC §6.5, work plan #532 D1).
type DailyLimitRaised struct{ At }

// ProjectResumed: the project or the deployment pause ended (FR-10 AC3,
// AC8). A merging item gets a new merge time limit, because the gate held
// its checks during the pause (work plan #12 D12).
type ProjectResumed struct{ At }

// Name implementations.
func (Started) Name() string              { return "started" }
func (StageResult) Name() string          { return "stage_result" }
func (StageCrashed) Name() string         { return "stage_crashed" }
func (RunMoved) Name() string             { return "run_moved" }
func (StageTimedOut) Name() string        { return "stage_timed_out" }
func (DailyLimitReached) Name() string    { return "daily_limit_reached" }
func (HeadMoved) Name() string            { return "head_moved" }
func (ManualCommentChanged) Name() string { return "manual_comment_changed" }
func (BaseUpdated) Name() string          { return "base_updated" }
func (BaseConflicts) Name() string        { return "base_conflicts" }
func (BaseUpdateRefused) Name() string    { return "base_update_refused" }
func (Resumed) Name() string              { return "resumed" }
func (DependencyClosed) Name() string     { return "dependency_closed" }
func (BlockRemoved) Name() string         { return "block_removed" }
func (DayBoundary) Name() string          { return "day_boundary" }
func (DailyLimitRaised) Name() string     { return "daily_limit_raised" }
func (TrustRefused) Name() string         { return "trust_refused" }
func (ProjectResumed) Name() string       { return "project_resumed" }
func (MergeChecked) Name() string         { return "merge_checked" }
func (MergeResult) Name() string          { return "merge_result" }
func (GatesChecked) Name() string         { return "gates_checked" }
func (GateRerun) Name() string            { return "gate_rerun" }
