package workflows

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"go.temporal.io/sdk/activity"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/internal/core"
	"github.com/mayusuk/agent-loop/internal/ports"
	"github.com/mayusuk/agent-loop/internal/projection"
)

// Projection is the read model the workflows write (TECHNICAL-SPEC §10).
// *projection.DB implements it.
type Projection interface {
	RecordDecision(ctx context.Context, d projection.Decision) error
	RecordPlanDecision(ctx context.Context, d projection.PlanDecision) error
	StartRun(ctx context.Context, r projection.StageRun) error
	StartRunWithDecision(ctx context.Context, d projection.Decision, r projection.StageRun) error
	SetRunHost(ctx context.Context, runID, host string) error
	SetRunCaps(ctx context.Context, runID string, caps []string) error
	FinishRun(ctx context.Context, runID string, ended time.Time, result, logPath string) error
	RecordRelease(ctx context.Context, r projection.Release) error
	DailyCount(ctx context.Context, project string, day time.Time, loc *time.Location) (int, error)
	Plans(ctx context.Context, project string) ([]projection.PlanRow, error)
	Board(ctx context.Context, project string, now time.Time) ([]projection.BoardRow, error)
}

var _ Projection = (*projection.DB)(nil)

// role is the role of an actor, matched by its stable account ID (FR-13
// AC7, INTEGRATION-SPEC §8.1).
func (a *Activities) role(act ports.Actor) core.Role {
	ids := a.Identities
	if len(ids.Owners) == 0 {
		for _, o := range a.Owners {
			ids.Owners = append(ids.Owners, o.ID)
		}
	}
	return ids.Role(act.ID)
}

// LoadRequest asks for the facts of a claimed item for core.Started.
type LoadRequest struct {
	WorkflowID string
	Item       string
	Claim      int
}

// LoadItem reads what a new item workflow starts from (FR-2 AC5, FR-3 AC3,
// FR-6 AC5, TECHNICAL-SPEC §10): the open change and its review records,
// the rounds added by resumes, the approved commits, and the number of
// changes closed without merging (work plan D9).
func (a *Activities) LoadItem(ctx context.Context, req LoadRequest) (core.Started, error) {
	ref := ports.ItemRef(req.Item)
	st := core.Started{At: core.At{Time: a.now()}, WorkflowID: req.WorkflowID, Item: req.Item, Claim: req.Claim}
	recs, err := a.Tracker.FindRecords(ctx, ref, ports.RecordStatus)
	if err != nil {
		return st, err
	}
	var events []contract.StatusEvent
	for _, r := range decodeRecords(recs) {
		if r.Event == contract.EventResume && r.RoundsAdded != nil {
			st.RoundsAdded += *r.RoundsAdded
		}
		events = append(events, r.Event)
	}
	st.GateFixes, st.EnvironmentFixes = core.CountGateFixes(events), core.CountEnvironmentFixes(events)
	appr, err := a.Tracker.FindRecords(ctx, ref, ports.RecordApprovedCommits)
	if err != nil {
		return st, err
	}
	for _, r := range decodeRecords(appr) {
		st.ApprovedCommits = append(st.ApprovedCommits, r.Commits...)
	}
	ch, err := a.Host.ChangeForItem(ctx, ref)
	if err != nil {
		return st, err
	}
	if ch != nil && ch.State == ports.ChangeStateOpen {
		st.Change = &core.Change{Ref: string(ch.Ref), Head: string(ch.Head)}
		if st.Reviews, err = a.reviewRecords(ctx, ch.Ref); err != nil {
			return st, err
		}
		if n := branchNumber(a.BranchPrefix, req.Item, ch.Branch); n > 0 {
			st.ClosedChanges = n - 1
			return st, nil
		}
	}
	// No change on a loop branch: every loop branch already on the remote
	// was used by a change, so the next implement takes the next number
	// (D44, work plan D9).
	for n := 1; n <= 100; n++ {
		_, err := a.Git.RemoteHead(ctx, a.Repo, itemBranch(a.BranchPrefix, req.Item, n))
		if errors.Is(err, ports.ErrNotFound) {
			st.ClosedChanges = n - 1
			break
		}
		if err != nil {
			return st, err
		}
	}
	return st, nil
}

// branchNumber is n of a loop branch name (INTEGRATION-SPEC §3.3), or 0 for
// a branch outside the prefix.
func branchNumber(prefix, item, branch string) int {
	rest, ok := strings.CutPrefix(branch, prefix+item)
	if !ok {
		return 0
	}
	if rest == "" {
		return 1
	}
	var k int
	if _, err := fmt.Sscanf(rest, "-%d", &k); err == nil && fmt.Sprintf("-%d", k) == rest && k >= 2 {
		return k
	}
	return 0
}

func decodeRecords(recs []ports.Record) []contract.Record {
	var out []contract.Record
	for _, r := range recs {
		var rec contract.Record
		if json.Unmarshal(r.Data, &rec) == nil {
			out = append(out, rec)
		}
	}
	return out
}

// reviewRecords are the change's review records as the core reads them,
// oldest first, each finding with its thread (INTEGRATION-SPEC §6.3).
func (a *Activities) reviewRecords(ctx context.Context, ref ports.ChangeRef) ([]core.ReviewRecord, error) {
	rrs, err := a.Host.ReviewRecords(ctx, ref)
	if err != nil {
		return nil, err
	}
	var out []core.ReviewRecord
	for _, rr := range rrs {
		var rec contract.Record
		if json.Unmarshal(rr.Record.Data, &rec) != nil {
			continue
		}
		r := core.ReviewRecord{Commit: rec.Commit, Kind: contract.ReviewKind(rec.Kind), Stale: rec.Stale}
		for _, f := range rec.Findings {
			c := f.Comment
			if t, ok := rr.Threads[ports.FindingID(f.ID)]; ok && c == "" {
				c = string(t)
			}
			r.Findings = append(r.Findings, core.Finding{ID: f.ID, Score: f.Score, Status: f.Status, Comment: c})
		}
		out = append(out, r)
	}
	return out, nil
}

// Cursors are the project's change-feed cursors (TECHNICAL-SPEC §6.2).
type Cursors struct {
	Tracker ports.Cursor
	Host    ports.Cursor
}

// PollRequest is one poll: the cursors and the items with a running
// workflow.
type PollRequest struct {
	Cursors Cursors
	Items   []string
	// Proposals are the open plan proposals the project holds, whose
	// closes the poll reports (FR-12 AC4, work plan #158 D11).
	Proposals []string `json:",omitempty"`
	// Watch are the plans in materialise_escalated, whose latest version
	// the poll reads for their plan workflows (FR-17 AC8, work plan #159
	// D2).
	Watch []string `json:",omitempty"`
}

// PlanVersionAt is a watched plan's latest version.
type PlanVersionAt struct {
	PlanKey string
	Version PlanVersionReport
}

// Routed is one normalised event for an item's workflow.
type Routed struct {
	Item   string
	Signal ItemSignal
}

// PollReport is a poll's events, in feed order, and the new cursors.
type PollReport struct {
	Cursors Cursors
	Events  []Routed
	// ProposalsClosed are closes without merging of the requested
	// proposals, for the project's DecidePlan (work plan #158 D11).
	ProposalsClosed []core.ChangeClosed `json:",omitempty"`
	// ProposalsMerged are merges of the requested proposals, for the
	// project's DecidePlan (FR-17 AC1, FR-12 AC4).
	ProposalsMerged []core.ChangeMerged `json:",omitempty"`
	// PlanVersions are the watched plans' latest versions.
	PlanVersions []PlanVersionAt `json:",omitempty"`
}

// ReasonTrackerEventsMissed: the tracker's change feed no longer reached
// back to the last poll, so the poll started from a new cursor (work plan
// #550 D3).
const ReasonTrackerEventsMissed = "tracker_events_missed"

// Poll reads both change feeds from the cursors and turns each change into
// the core event for the claimed item it belongs to (TECHNICAL-SPEC §6.2
// step 1). Events for items with no running workflow are dropped: picking
// reads those items afresh (work plan D10). A closed item is also routed
// as DependencyClosed to each running item it blocks (FR-18, work plan
// D11). When the tracker's cursor is lost, the poll takes a new one and
// reports what the running items' state proves was missed (missedEvents).
func (a *Activities) Poll(ctx context.Context, req PollRequest) (PollReport, error) {
	running := map[string]bool{}
	for _, it := range req.Items {
		running[it] = true
	}
	rep := PollReport{Cursors: req.Cursors}
	evs, cur, err := a.Tracker.Changes(ctx, req.Cursors.Tracker)
	lost := errors.Is(err, ports.ErrCursorLost)
	if lost {
		// The new cursor is read before the items, so a change made
		// meanwhile is in their state or in the next poll (work plan #550).
		if evs, cur, err = a.Tracker.Changes(ctx, ""); err == nil {
			rep.Events, err = a.missedEvents(ctx, req.Items)
		}
	}
	if err != nil {
		return rep, err
	}
	for _, ev := range evs {
		item := string(ev.Item)
		at := core.At{Time: ev.At}
		if d, ok := ev.Detail.(ports.ItemClosed); ok {
			deps, err := a.dependencyClosed(ctx, req.Items, ev.Item, at)
			if err != nil {
				return rep, err
			}
			rep.Events = append(rep.Events, deps...)
			if running[item] {
				rep.Events = append(rep.Events, Routed{Item: item, Signal: MustSignal(core.ItemClosed{At: at, By: a.role(d.Actor)})})
			}
			continue
		}
		if !running[item] {
			continue
		}
		var e core.Event
		switch d := ev.Detail.(type) {
		case ports.MarkerChanged:
			if !d.On && (d.Marker == ports.MarkerNeedsOwner || d.Marker == ports.MarkerPaused) {
				// The owner pushes while the item is stopped and resumes
				// after, but the code host's feed can list the push late.
				// Read the head now and route it ahead of the resume, so
				// the push is the owner's however late the feed is (D47).
				hm, err := a.headBeforeResume(ctx, ev.Item, at)
				if err != nil {
					return rep, err
				}
				if hm != nil {
					rep.Events = append(rep.Events, Routed{Item: item, Signal: MustSignal(*hm)})
				}
			}
			e = core.MarkerChanged{At: at, By: a.role(d.Actor), Marker: string(d.Marker), Added: d.On}
		case ports.AssigneeChanged:
			if d.Human {
				e = core.Assigned{At: at, By: a.role(d.Actor)}
			}
		case ports.Commented:
			e = core.Commented{At: at, By: a.role(d.Actor)}
		}
		if e != nil {
			rep.Events = append(rep.Events, Routed{Item: item, Signal: MustSignal(e)})
		}
	}
	rep.Cursors.Tracker = cur

	cevs, hcur, err := a.Host.Changes(ctx, req.Cursors.Host)
	if err != nil {
		return rep, err
	}
	changes := map[ports.ChangeRef]ports.Change{}
	// The feed names every commit of a push. Only the last is the head: the
	// ones before it, listed after a resume, would look like the coder's
	// (D47, TECHNICAL-SPEC §8.5).
	last := map[ports.ChangeRef]int{}
	for i, ev := range cevs {
		if _, ok := ev.Detail.(ports.HeadMoved); ok {
			last[ev.Change] = i
		}
	}
	for i, ev := range cevs {
		if _, ok := ev.Detail.(ports.HeadMoved); ok && i != last[ev.Change] {
			continue
		}
		ch, ok := changes[ev.Change]
		if !ok {
			if ch, err = a.Host.Change(ctx, ev.Change); err != nil {
				return rep, err
			}
			changes[ev.Change] = ch
		}
		if slices.Contains(req.Proposals, string(ch.Ref)) {
			switch d := ev.Detail.(type) {
			case ports.ChangeClosed:
				rep.ProposalsClosed = append(rep.ProposalsClosed,
					core.ChangeClosed{At: core.At{Time: ev.At}, By: a.role(d.Actor), Change: string(ch.Ref)})
			case ports.Merged:
				rep.ProposalsMerged = append(rep.ProposalsMerged,
					core.ChangeMerged{At: core.At{Time: ev.At}, By: a.role(d.Actor), Change: string(ch.Ref)})
			}
			continue
		}
		item := string(ch.Item)
		if !running[item] {
			continue
		}
		routed, err := a.changeEvents(ctx, ch, ev)
		if err != nil {
			return rep, err
		}
		for _, e := range routed {
			rep.Events = append(rep.Events, Routed{Item: item, Signal: MustSignal(e)})
		}
	}
	rep.Cursors.Host = hcur
	for _, key := range req.Watch {
		v, err := a.PlanVersion(ctx, key)
		if err != nil {
			return rep, err
		}
		rep.PlanVersions = append(rep.PlanVersions, PlanVersionAt{PlanKey: key, Version: v})
	}
	if lost {
		// Last, so a poll that fails and is retried notifies once.
		a.notifyEventsMissed(ctx, req.Cursors.Tracker)
	}
	return rep, nil
}

// missedEvents reads every running item afresh after the tracker's cursor
// was lost, and reports the changes its state proves: closed, assigned to a
// human, or a blocking item closed. Label changes aren't inferred, because
// the state doesn't say who made them and only an owner's count (FR-13 AC7,
// work plan #550 D2).
func (a *Activities) missedEvents(ctx context.Context, items []string) ([]Routed, error) {
	var out []Routed
	at := core.At{Time: a.now()}
	for _, item := range items {
		it, err := a.Tracker.Item(ctx, ports.ItemRef(item))
		if errors.Is(err, ports.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if e, ok := a.closedByHand(it, at); ok {
			out = append(out, Routed{Item: item, Signal: MustSignal(e)})
			continue
		}
		if slices.ContainsFunc(it.Assignees, a.humanAssignee) {
			out = append(out, Routed{Item: item, Signal: MustSignal(core.Assigned{At: at, By: core.RoleOther})}) // the state doesn't say who assigned it
			continue
		}
		deps, err := a.Tracker.Dependencies(ctx, ports.ItemRef(item))
		if err != nil {
			return nil, err
		}
		for _, d := range deps {
			if d.CloseReason != ports.CloseOpen && d.CloseReason != "" {
				out = append(out, Routed{Item: item, Signal: MustSignal(a.dependencyEvent(d, at))})
			}
		}
	}
	return out, nil
}

// notifyEventsMissed tells the owner that the tracker's cursor was lost. A
// failed notification is only logged, as for the other project notices.
func (a *Activities) notifyEventsMissed(ctx context.Context, cur ports.Cursor) {
	err := a.NotifyProject(ctx, ProjectNotice{
		Key:    fmt.Sprintf("%s:%s:%s", ProjectID(a.Project), ReasonTrackerEventsMissed, cur),
		Reason: ReasonTrackerEventsMissed,
		Message: "Some issue changes since the last poll were missed, because the tracker no longer lists them. " +
			"The running items were read again, so closed and assigned ones, and closed blockers, are handled. " +
			"Any label change you made on a running item in that time (pause, resume, abort, release, escalate or unblock) had no effect. " +
			"Make it again: undo the label change and repeat it, or use agent-loop item pause, resume or abort. " +
			"Assigning an item to a person also releases it.",
	})
	if activity.IsActivity(ctx) {
		log := activity.GetLogger(ctx)
		log.Warn("tracker cursor lost: started from a new one", "cursor", string(cur))
		if err != nil {
			log.Warn("notification failed", "error", err)
		}
	}
}

// closedByHand is the ItemClosed event for a closed item, and false for an
// open one.
func (a *Activities) closedByHand(it ports.Item, at core.At) (core.ItemClosed, bool) {
	if it.CloseReason == ports.CloseOpen || it.CloseReason == "" {
		return core.ItemClosed{}, false
	}
	by := core.RoleOther
	if it.ClosedBy != nil {
		by = a.role(*it.ClosedBy)
	}
	return core.ItemClosed{At: at, By: by}, true
}

// humanAssignee: the assignee is a human other than the coder (FR-2 AC1).
func (a *Activities) humanAssignee(as ports.Actor) bool {
	return as.Kind == ports.ActorHuman && a.role(as) != core.RoleCoder
}

// dependencyEvent is DependencyClosed for a closed dependency, with done as
// its state says (work plan #20 D14).
func (a *Activities) dependencyEvent(d ports.Dependency, at core.At) core.DependencyClosed {
	done := d.ChangeMerged || (d.CloseReason == ports.CloseCompleted && a.isOwner(d.ClosedBy))
	return core.DependencyClosed{At: at, Dependency: string(d.Ref), Done: done}
}

// HeadBeforeResume is the activity form of headBeforeResume, for a resume by
// command, which reaches the item workflow without passing Poll. Its Commit
// is empty when the item has no open change.
func (a *Activities) HeadBeforeResume(ctx context.Context, item string) (core.HeadMoved, error) {
	hm, err := a.headBeforeResume(ctx, ports.ItemRef(item), core.At{Time: a.now()})
	if err != nil || hm == nil {
		return core.HeadMoved{}, err
	}
	return *hm, nil
}

// headBeforeResume is the item's change head as the code host reports it
// now, as a HeadMoved to route ahead of the resume; the core ignores it when
// the head is the one it knows. Nil when the item has no open change.
func (a *Activities) headBeforeResume(ctx context.Context, item ports.ItemRef, at core.At) (*core.HeadMoved, error) {
	ch, err := a.Host.ChangeForItem(ctx, item)
	if err != nil {
		return nil, err
	}
	if ch == nil || ch.State != ports.ChangeStateOpen || ch.Head == "" {
		return nil, nil
	}
	return &core.HeadMoved{At: at, Commit: string(ch.Head)}, nil
}

// changeEvents turns one code-host event into core events.
func (a *Activities) changeEvents(ctx context.Context, ch ports.Change, ev ports.ChangeEvent) ([]core.Event, error) {
	at := core.At{Time: ev.At}
	ref := string(ch.Ref)
	switch d := ev.Detail.(type) {
	case ports.HeadMoved:
		return []core.Event{core.HeadMoved{At: at, Commit: string(d.Commit)}}, nil
	case ports.Merged:
		return []core.Event{core.ChangeMerged{At: at, By: a.role(d.Actor), Change: ref}}, nil
	case ports.ChangeClosed:
		return []core.Event{core.ChangeClosed{At: at, By: a.role(d.Actor), Change: ref}}, nil
	case ports.ChangeReopened:
		rs, err := a.reviewRecords(ctx, ch.Ref)
		if err != nil {
			return nil, err
		}
		return []core.Event{core.ChangeReopened{At: at, Change: core.Change{Ref: ref, Head: string(ch.Head)}, Reviews: rs}}, nil
	case ports.ReviewSubmitted, ports.ThreadResolved, ports.ThreadUnresolved, ports.ReviewDismissed:
		return a.manualEvents(ctx, ch.Ref, at)
	}
	return nil, nil
}

// manualEvents reports every manual comment on the change with its
// clearing (FR-7 AC9). The item workflow sets Reopened when a comment a
// human had cleared is no longer cleared (work plan D13).
func (a *Activities) manualEvents(ctx context.Context, ref ports.ChangeRef, at core.At) ([]core.Event, error) {
	mcs, err := a.Host.ManualComments(ctx, ref)
	if err != nil {
		return nil, err
	}
	var out []core.Event
	for _, m := range mcs {
		out = append(out, core.ManualCommentChanged{
			At: at, Comment: m.ID,
			Empty:        m.Kind == ports.ManualCommentEmptyChangesRequested,
			HumanCleared: m.Cleared && m.ClearedBy != ports.ClearedByNone,
		})
	}
	return out, nil
}

// dependencyClosed routes DependencyClosed to each running item that the
// closed item blocks, with done as the dependency's state says (work plan
// #20 D14).
func (a *Activities) dependencyClosed(ctx context.Context, items []string, closed ports.ItemRef, at core.At) ([]Routed, error) {
	var out []Routed
	for _, it := range items {
		if it == string(closed) {
			continue
		}
		deps, err := a.Tracker.Dependencies(ctx, ports.ItemRef(it))
		if err != nil {
			return nil, err
		}
		for _, d := range deps {
			if d.Ref != closed {
				continue
			}
			out = append(out, Routed{Item: it, Signal: MustSignal(a.dependencyEvent(d, at))})
		}
	}
	return out, nil
}

// Candidates reads the open items with the ready marker as core.Pick sees
// them (FR-2 AC1).
func (a *Activities) Candidates(ctx context.Context) ([]core.Candidate, error) {
	items, err := a.Tracker.Candidates(ctx)
	if err != nil {
		return nil, err
	}
	var out []core.Candidate
	for _, it := range items {
		c := core.Candidate{Key: string(it.Ref), Created: it.CreatedAt, Closed: it.CloseReason != ports.CloseOpen && it.CloseReason != ""}
		for _, m := range it.Markers {
			switch m {
			case ports.MarkerReady:
				c.Ready = true
			case ports.MarkerInProgress:
				c.Claimed = true
			case ports.MarkerAborted:
				c.Aborted = true
			case ports.MarkerPaused:
				c.Paused = true
			case ports.MarkerNeedsOwner:
				c.NeedsOwner = true
			case ports.MarkerPlan:
				c.Plan = true
			default:
				if t, ok := strings.CutPrefix(string(m), "type:"); ok {
					c.Types = append(c.Types, t)
				}
			}
		}
		for _, as := range it.Assignees {
			if a.humanAssignee(as) {
				c.HumanAssignee = true
			}
		}
		deps, err := a.Tracker.Dependencies(ctx, it.Ref)
		if err != nil {
			return nil, err
		}
		for _, d := range deps {
			c.Dependencies = append(c.Dependencies, core.Dependency{Key: string(d.Ref), State: a.dependencyState(d)})
		}
		if len(c.Dependencies) > 0 {
			recs, err := a.Tracker.FindRecords(ctx, it.Ref, ports.RecordStatus)
			if err != nil {
				return nil, err
			}
			for _, r := range decodeRecords(recs) {
				if r.Reason == core.ReasonDependencyNotDone {
					c.DependencyRecords++
				}
			}
		}
		out = append(out, c)
	}
	return out, nil
}

// dependencyState is a dependency's state for the core (FR-2 AC6).
func (a *Activities) dependencyState(d ports.Dependency) core.DependencyState {
	switch {
	case d.ChangeMerged || (d.CloseReason == ports.CloseCompleted && a.isOwner(d.ClosedBy)):
		return core.DependencyDone
	case d.CloseReason == ports.CloseOpen || d.CloseReason == "":
		return core.DependencyOpen
	}
	return core.DependencyNotDone
}

// ClaimPlanReport is a planned claim: the item's version and claim number,
// and what its workflow needs.
type ClaimPlanReport struct {
	Plan     core.ClaimPlan
	Version  ports.Version
	URL      string
	ItemType string
}

// PlanClaim reads what claiming an item needs (TECHNICAL-SPEC §6.1): its
// version for the compare-and-set and its claim number, one more than its
// claim records. It writes nothing, so Claim's retries all use one key.
func (a *Activities) PlanClaim(ctx context.Context, item string) (ClaimPlanReport, error) {
	ref := ports.ItemRef(item)
	it, err := a.Tracker.Item(ctx, ref)
	if err != nil {
		return ClaimPlanReport{}, err
	}
	recs, err := a.Tracker.FindRecords(ctx, ref, ports.RecordStatus)
	if err != nil {
		return ClaimPlanReport{}, err
	}
	n := 0
	for _, r := range decodeRecords(recs) {
		if r.Event == contract.EventClaim {
			n++
		}
	}
	return a.claimPlan(it, n), nil
}

// claimPlan plans the claim of an item with n claim records.
func (a *Activities) claimPlan(it ports.Item, n int) ClaimPlanReport {
	rep := ClaimPlanReport{Plan: core.ClaimFor(a.Project, string(it.Ref), n), Version: it.Version, URL: it.URL, ItemType: "feature"}
	if slices.Contains(it.Markers, ports.MarkerTypeBug) {
		rep.ItemType = "bug"
	}
	return rep
}

// Claim claims the item with compare-and-set (FR-2 AC5, INTEGRATION-SPEC
// §9.3). False means the item changed since PlanClaim read it, and nothing
// starts. A retry with the same plan finds its own claim record.
func (a *Activities) Claim(ctx context.Context, p ClaimPlanReport) (bool, error) {
	_, err := a.Tracker.Claim(ctx, ports.ItemRef(p.Plan.Item), p.Version, ports.IdemKey(p.Plan.StatusKey))
	if errors.Is(err, ports.ErrConflict) {
		return false, nil
	}
	return err == nil, err
}

// EscalateDependency escalates an unclaimed item whose dependency was
// closed without being done: needs-owner and a comment naming the
// dependency (FR-2 AC6).
func (a *Activities) EscalateDependency(ctx context.Context, e core.DependencyEscalation) error {
	if err := a.Tracker.SetMarker(ctx, ports.ItemRef(e.Item), ports.MarkerNeedsOwner, true, ports.IdemKey(e.Key+":marker")); err != nil {
		return err
	}
	_, err := a.PostStatus(ctx, StatusRequest{Item: e.Item, Action: core.PostStatus{
		Key: e.Key, Event: contract.EventEscalate, Reason: core.ReasonDependencyNotDone, Dependency: e.Dependency,
	}})
	return err
}

// Reconcile reads every running item afresh and reports the ones closed
// meanwhile, so a missed event still stops their runs (FR-12 AC1).
func (a *Activities) Reconcile(ctx context.Context, items []string) ([]Routed, error) {
	var out []Routed
	for _, item := range items {
		it, err := a.Tracker.Item(ctx, ports.ItemRef(item))
		if errors.Is(err, ports.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if e, ok := a.closedByHand(it, core.At{Time: a.now()}); ok {
			out = append(out, Routed{Item: item, Signal: MustSignal(e)})
		}
	}
	return out, nil
}

// CloseRequest closes an item.
type CloseRequest struct {
	Item string
	Key  string
}

// CloseItem closes the item as completed, unless it is closed already
// (FR-12 AC4).
func (a *Activities) CloseItem(ctx context.Context, req CloseRequest) error {
	it, err := a.Tracker.Item(ctx, ports.ItemRef(req.Item))
	if err != nil {
		return err
	}
	if it.CloseReason != ports.CloseOpen && it.CloseReason != "" {
		return nil
	}
	return a.Tracker.Close(ctx, ports.ItemRef(req.Item), ports.CloseCompleted, ports.IdemKey(req.Key))
}

// DecisionRequest is one decision for the projection.
type DecisionRequest struct {
	State  core.ItemState
	Policy core.Policy
	Record core.DecisionRecord
	View   projection.View
}

// RecordDecision writes a decision and the item's board row (TECHNICAL-SPEC
// §10, NFR-5 AC1).
func (a *Activities) RecordDecision(ctx context.Context, req DecisionRequest) error {
	if a.Projection == nil {
		return nil
	}
	return a.Projection.RecordDecision(ctx, projection.NewDecision(a.Project, req.State, req.Policy, req.Record, req.View))
}

// RunStarted records a stage run's start (stage_runs, FR-11 AC2).
func (a *Activities) RunStarted(ctx context.Context, r projection.StageRun) error {
	if a.Projection == nil {
		return nil
	}
	r.Project = a.Project
	return a.Projection.StartRun(ctx, r)
}

// RunStartRequest is a stage run's start with the decision that scheduled
// it.
type RunStartRequest struct {
	Run      projection.StageRun
	Decision DecisionRequest
}

// RunStartedWithDecision records a stage run's start and the decision that
// scheduled it in one transaction, so the board never shows the run queued
// while the item still shows the stage before it (FR-11 AC1, work plan #255).
func (a *Activities) RunStartedWithDecision(ctx context.Context, req RunStartRequest) error {
	if a.Projection == nil {
		return nil
	}
	req.Run.Project = a.Project
	d := req.Decision
	return a.Projection.StartRunWithDecision(ctx,
		projection.NewDecision(a.Project, d.State, d.Policy, d.Record, d.View), req.Run)
}

// RunCaps are the capabilities that a run handed back waits for.
type RunCaps struct {
	RunID string
	Caps  []string
}

// RunHandedBack records the capabilities a run is queued again with, so the
// board names what it waits for and the workers find its queue (TECHNICAL-SPEC
// §6.4).
func (a *Activities) RunHandedBack(ctx context.Context, r RunCaps) error {
	if a.Projection == nil {
		return nil
	}
	err := a.Projection.SetRunCaps(ctx, r.RunID, r.Caps)
	if errors.Is(err, ports.ErrNotFound) {
		return nil
	}
	return err
}

// RunEnd is how a stage run ended.
type RunEnd struct {
	RunID   string
	Ended   time.Time
	Result  string
	LogPath string
}

// RunFinished records a stage run's end.
func (a *Activities) RunFinished(ctx context.Context, r RunEnd) error {
	if a.Projection == nil {
		return nil
	}
	err := a.Projection.FinishRun(ctx, r.RunID, r.Ended, r.Result, r.LogPath)
	if errors.Is(err, ports.ErrNotFound) {
		return nil
	}
	return err
}

// RecordRelease takes a released claim off the board (FR-11 AC1).
func (a *Activities) RecordRelease(ctx context.Context, r projection.Release) error {
	if a.Projection == nil {
		return nil
	}
	r.Project = a.Project
	return a.Projection.RecordRelease(ctx, r)
}

// DailyRequest asks for a day's agent-run count.
type DailyRequest struct {
	Day      time.Time
	Timezone string
	// ClockOffset is ProjectConfig.ClockOffset (#392).
	ClockOffset time.Duration `json:",omitempty"`
}

// DailyRuns rebuilds the day's agent-run count from stage_runs, for a
// ProjectWorkflow that starts with no state (TECHNICAL-SPEC §10).
func (a *Activities) DailyRuns(ctx context.Context, req DailyRequest) (int, error) {
	if a.Projection == nil {
		return 0, nil
	}
	loc, err := location(req.Timezone)
	if err != nil {
		return 0, err
	}
	return a.Projection.DailyCount(ctx, a.Project, req.Day, core.DayLocation(loc, req.ClockOffset, req.Day))
}

// ProjectNotice is a project-level notification: the daily limit was
// reached, or the day's count was reset (FR-16 AC3, AC4).
type ProjectNotice struct {
	Key     string
	Reason  string
	Message string
}

// NotifyProject notifies the owner of a project-level event.
func (a *Activities) NotifyProject(ctx context.Context, n ProjectNotice) error {
	if a.Notifier == nil {
		return nil
	}
	return a.Notifier.Notify(ctx, ports.Notification{Project: a.Project, Reason: n.Reason, Message: n.Message, Key: ports.IdemKey(n.Key)})
}

// location loads a profile time zone; empty is the server's local zone
// (FR-16 AC4).
func location(tz string) (*time.Location, error) {
	if tz == "" {
		return time.Local, nil
	}
	return time.LoadLocation(tz)
}
