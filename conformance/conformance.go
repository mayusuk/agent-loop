package conformance

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/mayusuk/agent-loop/internal/ports"
)

// ChangedFile is the file every Driver.Push changes, so a finding can point
// at a path and line that are in a change's diff (INTEGRATION-SPEC §5.2).
const ChangedFile = "conformance.txt"

// Review states for Driver.SubmitReview, as the code host names them.
type ReviewState = string

const (
	ReviewApprove          ReviewState = "APPROVE"
	ReviewComment          ReviewState = "COMMENT"
	ReviewChangesRequested ReviewState = "CHANGES_REQUESTED"
)

// The rulesets of INTEGRATION-SPEC §9.8 step 1, and what a test can do to
// them.
type (
	Ruleset       = string
	RulesetAction = string
)

const (
	RulesetLoopBranches Ruleset = "loop_branches"
	RulesetBaseBranch   Ruleset = "base_branch"
	RulesetTags         Ruleset = "tags"

	RulesetChange  RulesetAction = "change"  // edit it; it stays active
	RulesetDisable RulesetAction = "disable" // keep it, not enforced
	RulesetEnable  RulesetAction = "enable"
	RulesetRemove  RulesetAction = "remove"
	RulesetRestore RulesetAction = "restore" // create it again
	// RulesetAddBypass adds an actor that §9.8 step 1 doesn't allow to its
	// bypass list; it stays active (C17).
	RulesetAddBypass RulesetAction = "add_bypass"
	// RulesetRevert undoes RulesetChange and RulesetAddBypass, so a case can
	// leave the ruleset as it found it (issue #330).
	RulesetRevert RulesetAction = "revert"
)

// Driver acts in the sandbox project as a given account, the way a person or
// app would on the real tracker and code host. An action the account isn't
// allowed to take returns an error that is ports.ErrPermission.
type Driver interface {
	// Tracker.
	NewItem(as ports.Actor, title, body string, markers ...ports.Marker) (ports.ItemRef, error)
	SetMarker(as ports.Actor, item ports.ItemRef, m ports.Marker, on bool) error
	Assign(as ports.Actor, item ports.ItemRef, assignee *ports.Actor) error // nil clears
	// CommentItem comments on the item. rec, if set, is a record marker in
	// the comment (to forge records, C3).
	CommentItem(as ports.Actor, item ports.ItemRef, body string, rec *ports.Record) error
	CloseItem(as ports.Actor, item ports.ItemRef, reason ports.CloseReason) error
	ReopenItem(as ports.Actor, item ports.ItemRef) error

	// Code host. A branch named "<login>:<name>" is in that account's fork.
	// Push pushes one new commit that changes ChangedFile, creating the
	// branch from the base tip if it doesn't exist.
	Push(as ports.Actor, branch string) (ports.Commit, error)
	MergeBaseInto(as ports.Actor, branch string) (ports.Commit, error) // pushes a merge of the base tip
	// PushFiles pushes one or more commits to branch that set each file to
	// its content, creating the branch from the base tip if it doesn't
	// exist. It returns the new head (C19, C20).
	PushFiles(as ports.Actor, branch string, files map[string]string) (ports.Commit, error)
	// OpenChange opens a change from branch. A non-empty item is the code
	// host's closing reference (INTEGRATION-SPEC §6.2).
	OpenChange(as ports.Actor, item ports.ItemRef, branch string) (ports.ChangeRef, error)
	CommentChange(as ports.Actor, change ports.ChangeRef, body string) error // a conversation comment
	// ReviewComment starts a review thread on path and line (0: file level).
	ReviewComment(as ports.Actor, change ports.ChangeRef, path string, line int, body string) (ports.ThreadRef, error)
	ReplyInThread(as ports.Actor, change ports.ChangeRef, thread ports.ThreadRef, body string) error
	ResolveThread(as ports.Actor, change ports.ChangeRef, thread ports.ThreadRef) error
	UnresolveThread(as ports.Actor, change ports.ChangeRef, thread ports.ThreadRef) error
	SubmitReview(as ports.Actor, change ports.ChangeRef, state ReviewState, body string, rec *ports.Record) (ports.ReviewRef, error)
	DismissReview(as ports.Actor, change ports.ChangeRef, review ports.ReviewRef) error
	MergeChange(as ports.Actor, change ports.ChangeRef) error
	CloseChange(as ports.Actor, change ports.ChangeRef) error
	ReopenChange(as ports.Actor, change ports.ChangeRef) error
	CreateTag(as ports.Actor, name string) error
	// Replies returns the records in a thread's comments, or in the change's
	// conversation comments when thread is ThreadRef(change) (D3), each with
	// its Author. It only reads.
	Replies(change ports.ChangeRef, thread ports.ThreadRef) ([]ports.Record, error)

	// Repository settings, as the owner.
	SetGate(c ports.Commit, name string, s ports.GateState) error
	// SetGateStatus reports a gate result as a commit status with a link
	// (C25). Missing can't be set.
	SetGateStatus(c ports.Commit, name string, s ports.GateState, targetURL string) error
	RequireApprovals(n int) error
	SetRuleset(r Ruleset, a RulesetAction) error
	AddAdmin(a ports.Actor) error
	RemoveAdmin(a ports.Actor) error

	// StartCoderRun records a coder run for the item in the worker's run
	// records, holding a live coder push token until end is called
	// (INTEGRATION-SPEC §9.8 step 6). The worker's base merge is one too.
	StartCoderRun(item ports.ItemRef) (end func(), err error)
}

// Env is one fresh sandbox project.
type Env struct {
	Tracker ports.WorkTracker
	Host    ports.CodeHost
	Driver  Driver

	Owner    ports.Actor // an owner account, admin of the repository
	Human    ports.Actor // another human with write access
	Bot      ports.Actor // a bot listed in manual_comment_bots
	Coder    ports.Actor
	Reviewer ports.Actor
	Loop     ports.Actor

	BaseBranch   string
	BranchPrefix string
	Gates        []string // the required gates, at least one
	FeedPage     int      // the most events one Changes call returns

	// Jobs scripts CI jobs that never start (C28). Nil on a real code host,
	// where no test can keep a job from getting a runner: C28 then records
	// that and passes, without t.Skip.
	Jobs JobDriver

	// OwnerIsUser says the repository belongs to a personal account. There
	// only the owner can be an admin, so C10 AdminNotOwner can't happen: it
	// records that and passes, without t.Skip (issue #331).
	OwnerIsUser bool

	// Settle is how long to wait between reads of state a write has not
	// reached yet, for a host whose reads lag its writes (GitHub's
	// feeds). Zero, as for a fake, means read once: no case waits. A case
	// waits at most settleTries times for the state it asserts on and
	// then asserts exactly what it asserts without waiting.
	Settle time.Duration
}

// JobDriver scripts CI jobs that never start.
type JobDriver interface {
	// SetGateNotStarted ends the gate's job on c without it ever starting;
	// cancelled says its run was cancelled.
	SetGateNotStarted(c ports.Commit, gate string, cancelled bool) error
	// Reruns are the jobs that were run again.
	Reruns() []string
}

// settleTries bounds every wait on Env.Settle.
const settleTries = 15

// Factory returns a fresh Env for each case.
type Factory func(t *testing.T) Env

// Run runs every conformance case, C1 to C30 of INTEGRATION-SPEC §11 (C17
// is recorded in work plan #101 D5), each
// as a subtest on a fresh Env. The Env needs both ports.
func Run(t *testing.T, f Factory) {
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := &suite{t: t, f: f}
			if s.env().Host == nil {
				t.Fatal("conformance: Run needs Env.Host; use RunTracker for a tracker alone")
			}
			c.run(s)
		})
	}
}

// trackerCases are the cases a WorkTracker alone can run (work plan #14
// D13).
var trackerCases = map[string]bool{
	"TestC1_RepeatedWritesLeaveOneResult":       true,
	"TestC2_ClaimConflictsAfterHumanChange":     true,
	"TestC3_RecordsCountOnlyFromAllowedAuthor":  true,
	"TestC4_ChangesReportLabelActors":           true,
	"TestC5_ClosedDoneAndNotDoneAreDistinct":    true,
	"TestC11_HumanTextOnlyAsUntrustedText":      true,
	"TestC12_ChangesNeverSkipAcrossPages":       true,
	"TestC21_CreateItemFindsTaskAndPlanRecords": true,
	"TestC29_ClaimedListsOpenItemsInProgress":   true,
}

// RunTracker runs the tracker cases for a WorkTracker with no CodeHost yet
// (Env.Host nil): C1 to C5, C11, C12, C21 and C29, without their code-host parts.
func RunTracker(t *testing.T, f Factory) {
	for _, c := range cases {
		if !trackerCases[c.name] {
			continue
		}
		t.Run(c.name, func(t *testing.T) { c.run(&suite{t: t, f: f}) })
	}
}

// trustCases need Trust and pusher attribution (GitHub work plan #15
// D17).
var trustCases = map[string]bool{
	"TestC10_TrustReportsEachCause":               true,
	"TestC13_CoderTokenRefusedOnBaseMergeAndTags": true,
	"TestC15_HeadMovedForEveryPush":               true,
	"TestC17_BypassActorAddedIsUntrusted":         true,
}

// RunWithoutTrust runs every case except C10, C13, C15 and C17, for a code host
// whose trust checks come later. The Env needs both ports.
func RunWithoutTrust(t *testing.T, f Factory) {
	for _, c := range cases {
		if trustCases[c.name] {
			continue
		}
		t.Run(c.name, func(t *testing.T) {
			s := &suite{t: t, f: f}
			if s.env().Host == nil {
				t.Fatal("conformance: RunWithoutTrust needs Env.Host")
			}
			c.run(s)
		})
	}
}

// hostless reports whether the Env has no CodeHost (RunTracker).
func (s *suite) hostless() bool { return s.env().Host == nil }

var cases = []struct {
	name string
	run  func(*suite)
}{
	{"TestC1_RepeatedWritesLeaveOneResult", c1},
	{"TestC2_ClaimConflictsAfterHumanChange", c2},
	{"TestC3_RecordsCountOnlyFromAllowedAuthor", c3},
	{"TestC4_ChangesReportLabelActors", c4},
	{"TestC5_ClosedDoneAndNotDoneAreDistinct", c5},
	{"TestC6_ManualCommentClearing", c6},
	{"TestC7_MergeWithOldPinIsHeadMoved", c7},
	{"TestC8_ContainsBase", c8},
	{"TestC9_GatesForHeadCommitOnly", c9},
	{"TestC10_TrustReportsEachCause", c10},
	{"TestC11_HumanTextOnlyAsUntrustedText", c11},
	{"TestC12_ChangesNeverSkipAcrossPages", c12},
	{"TestC13_CoderTokenRefusedOnBaseMergeAndTags", c13},
	{"TestC14_ReviewerApprovalSatisfiesRequiredApproval", c14},
	{"TestC15_HeadMovedForEveryPush", c15},
	{"TestC16_ManualCommentsInFindingThreadsAndEmptyReviews", c16},
	{"TestC17_BypassActorAddedIsUntrusted", c17},
	{"TestC18_FindingThreadResolvedByLoopIdentity", c18},
	{"TestC19_PlanAtLatestMergedChange", c19},
	{"TestC20_ProposalRecordsOnPlanBranches", c20},
	{"TestC21_CreateItemFindsTaskAndPlanRecords", c21},
	{"TestC22_ProposalsListsEveryProposal", c22},
	{"TestC23_CommentOnChangeIsAnIdempotentLoopComment", c23},
	{"TestC24_FindItemLooksUpWithoutCreating", c24},
	{"TestC25_GateDetailsAndBaseTip", c25},
	{"TestC26_FindingLinksToItsThread", c26},
	{"TestC27_ConflictsWithTheBase", c27},
	{"TestC28_NeverStartedGateIsRerunOnce", c28},
	{"TestC29_ClaimedListsOpenItemsInProgress", c29},
	{"TestC30_LastChangeInAnyState", c30},
}

// suite is one case's state.
type suite struct {
	t   *testing.T
	f   Factory
	e   Env
	set bool
	n   int
}

func (s *suite) env() *Env {
	if !s.set {
		s.e, s.set = s.f(s.t), true
		if len(s.e.Gates) == 0 || s.e.FeedPage <= 0 {
			s.t.Fatal("conformance: Env needs at least one gate and a FeedPage")
		}
		// The worker reads the code host's feed when it starts, before any
		// change exists, so a host dates a later push by that read. A host
		// whose first read came after a case's push would take the head for
		// one that was already there, pushed at any time, and report it
		// pushed before every ruleset (issue #340).
		if s.e.Host != nil {
			if _, _, err := s.e.Host.Changes(s.ctx(), ""); err != nil {
				s.t.Fatalf("conformance: the host's first feed read: %v", err)
			}
		}
	}
	return &s.e
}

// fresh runs fn as a subtest on its own Env.
func (s *suite) fresh(name string, fn func(*suite)) {
	s.t.Run(name, func(t *testing.T) { fn(&suite{t: t, f: s.f}) })
}

// setRuleset changes a ruleset and registers its undo with t.Cleanup before
// it calls, so the ruleset is put back even when the case fails or the
// change fails halfway. Rulesets are shared state on a real host: a case that
// leaves one changed breaks every case after it (issue #330). A failed undo
// fails the case (D5).
func (s *suite) setRuleset(r Ruleset, a RulesetAction) {
	s.t.Helper()
	d := s.env().Driver
	var undo RulesetAction
	switch a {
	case RulesetRemove:
		undo = RulesetRestore
	case RulesetDisable:
		undo = RulesetEnable
	case RulesetChange, RulesetAddBypass:
		undo = RulesetRevert
	}
	if undo != "" {
		s.t.Cleanup(func() {
			if err := d.SetRuleset(r, undo); err != nil {
				s.t.Errorf("undoing %s on ruleset %s with %s: %v", a, r, undo, err)
			}
		})
	}
	s.must(d.SetRuleset(r, a))
}

// requireApprovals sets the base branch's required approvals and registers
// turning them off with t.Cleanup.
func (s *suite) requireApprovals(n int) {
	s.t.Helper()
	d := s.env().Driver
	s.t.Cleanup(func() {
		if err := d.RequireApprovals(0); err != nil {
			s.t.Errorf("turning required approvals off: %v", err)
		}
	})
	s.must(d.RequireApprovals(n))
}

// addAdmin makes an account an admin and registers RemoveAdmin with t.Cleanup.
func (s *suite) addAdmin(a ports.Actor) {
	s.t.Helper()
	d := s.env().Driver
	s.t.Cleanup(func() {
		if err := d.RemoveAdmin(a); err != nil {
			s.t.Errorf("removing admin from %s: %v", a.Login, err)
		}
	})
	s.must(d.AddAdmin(a))
}

func (s *suite) ctx() context.Context { return context.Background() }

func (s *suite) must(err error) {
	s.t.Helper()
	if err != nil {
		s.t.Fatal(err)
	}
}

func (s *suite) refused(err error, what string) {
	s.t.Helper()
	if !errors.Is(err, ports.ErrPermission) {
		s.t.Errorf("%s: got %v, want ErrPermission", what, err)
	}
}

// key returns a fresh idempotency key.
func (s *suite) key(what string) ports.IdemKey {
	s.n++
	return ports.IdemKey("conformance/" + s.t.Name() + ":" + what + ":" + strconv.Itoa(s.n))
}

// rec returns a record of type rt with key.
func rec(rt ports.RecordType, key ports.IdemKey) ports.Record {
	data, _ := json.Marshal(map[string]any{"type": rt, "v": 1, "key": key})
	return ports.Record{Type: rt, Key: key, Data: data}
}

func (s *suite) item(markers ...ports.Marker) ports.ItemRef {
	s.t.Helper()
	ref, err := s.env().Driver.NewItem(s.env().Owner, "conformance item", "conformance body", markers...)
	s.must(err)
	return ref
}

func (s *suite) getItem(ref ports.ItemRef) ports.Item {
	s.t.Helper()
	it, err := s.env().Tracker.Item(s.ctx(), ref)
	s.must(err)
	return it
}

func (s *suite) getChange(ref ports.ChangeRef) ports.Change {
	s.t.Helper()
	c, err := s.env().Host.Change(s.ctx(), ref)
	s.must(err)
	return c
}

// coderRun runs fn during a coder run for item.
func (s *suite) coderRun(item ports.ItemRef, fn func()) {
	s.t.Helper()
	end, err := s.env().Driver.StartCoderRun(item)
	s.must(err)
	defer end()
	fn()
}

// loopChange pushes the item's branch as the coder and opens its change as
// the worker does. It returns the change and its head.
func (s *suite) loopChange(item ports.ItemRef) (ports.ChangeRef, ports.Commit) {
	s.t.Helper()
	e := s.env()
	branch := e.BranchPrefix + string(item)
	var head ports.Commit
	s.coderRun(item, func() {
		var err error
		head, err = e.Driver.Push(e.Coder, branch)
		s.must(err)
	})
	k := s.key("open")
	ref, err := e.Host.OpenChange(s.ctx(), ports.NewChange{
		Item: item, Branch: branch, Base: e.BaseBranch, Record: rec(ports.RecordChange, k),
	}, ports.IdentityCoder, k)
	s.must(err)
	return ref, head
}

// coderPush pushes one commit to the change's branch during a coder run.
func (s *suite) coderPush(item ports.ItemRef, ch ports.ChangeRef) ports.Commit {
	s.t.Helper()
	var head ports.Commit
	s.coderRun(item, func() {
		var err error
		head, err = s.env().Driver.Push(s.env().Coder, s.getChange(ch).Branch)
		s.must(err)
	})
	return head
}

func (s *suite) passGates(c ports.Commit) {
	s.t.Helper()
	for _, g := range s.env().Gates {
		s.must(s.env().Driver.SetGate(c, g, ports.GatePass))
	}
}

// trackerFeed reads the tracker feed from cur until a call returns no
// events (D2).
func (s *suite) trackerFeed(cur ports.Cursor) ([]ports.ItemEvent, ports.Cursor) {
	s.t.Helper()
	var all []ports.ItemEvent
	for {
		evs, next, err := s.env().Tracker.Changes(s.ctx(), cur)
		s.must(err)
		cur = next
		if len(evs) == 0 {
			return all, cur
		}
		all = append(all, evs...)
	}
}

// hostFeed reads the code-host feed from cur until a call returns no events.
func (s *suite) hostFeed(cur ports.Cursor) ([]ports.ChangeEvent, ports.Cursor) {
	s.t.Helper()
	var all []ports.ChangeEvent
	for {
		evs, next, err := s.env().Host.Changes(s.ctx(), cur)
		s.must(err)
		cur = next
		if len(evs) == 0 {
			return all, cur
		}
		all = append(all, evs...)
	}
}

func (s *suite) manual(ch ports.ChangeRef) []ports.ManualComment {
	s.t.Helper()
	mcs, err := s.env().Host.ManualComments(s.ctx(), ch)
	s.must(err)
	return mcs
}

func hasMarker(ms []ports.Marker, m ports.Marker) bool {
	for _, x := range ms {
		if x == m {
			return true
		}
	}
	return false
}
