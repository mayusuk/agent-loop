package workflows

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/workflow"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/internal/core"
	"github.com/mayusuk/agent-loop/internal/ports"
	"github.com/mayusuk/agent-loop/internal/projection"
)

// This file starts the runs that are missing (PRODUCT-SPEC FR-12 AC1,
// TECHNICAL-SPEC §6.2 step 3, work plan #705): of the items the loop claimed
// and whose workflow is gone, and, when a project starts with no state, of
// its unfinished plans. `agent-loop project remove` leaves both behind.

// startMissingVersion guards the step, so project histories recorded before
// it replay (work plan #705 D9).
const startMissingVersion = "start-missing-runs"

// reasonNotClaimed ends the workflow of an item that turned out to have no
// standing claim when the workflow looked itself.
const reasonNotClaimed = "not_claimed"

// ClaimedItem is an item whose claim by this project stands: what starting
// its workflow needs, and its pick-priority fields.
type ClaimedItem struct {
	Plan    ClaimPlanReport
	Types   []string  `json:",omitempty"`
	Created time.Time `json:",omitzero"`
}

// ClaimedRequest asks for the project's claimed items. Known are the items the
// project has a workflow for, as far as it knows. Board are items to look at
// besides the tracker's list: the dry run passes the server's board, because it
// has no projection, and a restart its item.
type ClaimedRequest struct {
	Known []string `json:",omitempty"`
	Board []string `json:",omitempty"`
}

// ClaimedItems lists the items that this project claimed by the loop's own
// records (FR-12 AC1, FR-13 AC7): the open ones with the in_progress marker,
// and the ones still on its board that were closed or lost the marker, whose
// claim has to end (FR-12 AC4). An item that only carries the marker is left
// alone: anyone with write access can set it. It writes nothing to the
// tracker. An item on the board whose claim ended, with no workflow to say so,
// is taken off the board.
func (a *Activities) ClaimedItems(ctx context.Context, req ClaimedRequest) ([]ClaimedItem, error) {
	its, err := a.Tracker.Claimed(ctx)
	if err != nil {
		return nil, err
	}
	board, rowClaim := req.Board, map[string]int{}
	if a.Projection != nil {
		rows, err := a.Projection.Board(ctx, a.Project, a.now())
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			board = append(board, r.Item)
			rowClaim[r.Item] = r.Claim
		}
	}
	for _, item := range board {
		if slices.ContainsFunc(its, func(it ports.Item) bool { return string(it.Ref) == item }) {
			continue
		}
		it, err := a.Tracker.Item(ctx, ports.ItemRef(item))
		if errors.Is(err, ports.ErrNotFound) {
			continue // deleted, moved, or not readable now
		}
		if err != nil {
			return nil, err
		}
		its = append(its, it)
	}
	var out []ClaimedItem
	for _, it := range its {
		claim, n, err := a.standingClaim(ctx, it)
		if errors.Is(err, ports.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if !claim.Stands {
			if c := rowClaim[string(it.Ref)]; c > 0 && !slices.Contains(req.Known, string(it.Ref)) {
				if err := a.Projection.RecordRelease(ctx, projection.Release{Project: a.Project, Item: string(it.Ref), Claim: c, At: a.now()}); err != nil {
					return nil, err
				}
			}
			continue
		}
		c := ClaimedItem{Plan: a.claimPlan(it, n), Created: it.CreatedAt}
		for _, m := range it.Markers {
			if t, ok := strings.CutPrefix(string(m), "type:"); ok {
				c.Types = append(c.Types, t)
			}
		}
		out = append(out, c)
	}
	return out, nil
}

// standingClaim reads the project's claim on the item, and the number of its
// claim records. The claim of an item the loop finished doesn't stand.
func (a *Activities) standingClaim(ctx context.Context, it ports.Item) (core.StandingClaim, int, error) {
	recs, err := a.Tracker.FindRecords(ctx, it.Ref, ports.RecordStatus)
	if err != nil {
		return core.StandingClaim{}, 0, err
	}
	var srs []core.StatusRecord
	n := 0
	for _, r := range recs {
		for _, rec := range decodeRecords([]ports.Record{r}) {
			srs = append(srs, core.StatusRecord{At: r.At, Record: rec})
			if rec.Event == contract.EventClaim {
				n++
			}
		}
	}
	claim := core.ReadClaim(core.ClaimFor(a.Project, string(it.Ref), 0).WorkflowID, srs)
	if claim.Stands {
		done, err := a.finished(ctx, it, claim)
		if err != nil {
			return core.StandingClaim{}, 0, err
		}
		claim.Stands = !done
	}
	return claim, n, nil
}

// finished reports whether the loop merged the item's change during the claim
// and finished the item. No record says so, but its workflow removes the
// in_progress marker and closes the item last, after the follow-up.
func (a *Activities) finished(ctx context.Context, it ports.Item, claim core.StandingClaim) (bool, error) {
	if !closed(it) || slices.Contains(it.Markers, ports.MarkerInProgress) {
		return false, nil
	}
	ch, err := a.Host.LastChange(ctx, it.Ref)
	if err != nil || ch == nil {
		return false, err
	}
	return ch.State == ports.ChangeStateMerged && !ch.MergedAt.Before(claim.Since) &&
		ch.MergedBy != nil && a.role(*ch.MergedBy) == core.RoleLoop, nil
}

// MissingReport is LoadMissing's answer: whether the project's claim on the
// item still stands, and then what its workflow starts from.
type MissingReport struct {
	Claimed bool
	Started core.Started
}

// LoadMissing reads what the workflow of an item claimed before starts from
// (FR-12 AC2): what LoadItem reads, with the next claim number, and the
// item's claim, markers, dependency, assignees and ended change. The item's
// workflow calls it, so the workflow ID already keeps a second run away.
func (a *Activities) LoadMissing(ctx context.Context, req LoadRequest) (MissingReport, error) {
	ref := ports.ItemRef(req.Item)
	it, err := a.Tracker.Item(ctx, ref)
	if errors.Is(err, ports.ErrNotFound) {
		return MissingReport{}, nil
	}
	if err != nil {
		return MissingReport{}, err
	}
	claim, n, err := a.standingClaim(ctx, it)
	if err != nil || !claim.Stands {
		return MissingReport{}, err
	}
	req.Claim = n + 1
	st, err := a.LoadItem(ctx, req)
	if err != nil {
		return MissingReport{}, err
	}
	m := core.Missing{Claim: claim, Closed: closed(it), Unmarked: !slices.Contains(it.Markers, ports.MarkerInProgress),
		Assigned: slices.ContainsFunc(it.Assignees, a.humanAssignee)}
	for _, mk := range it.Markers {
		switch mk {
		case ports.MarkerPaused:
			m.Paused = true
		case ports.MarkerAborted:
			m.Aborted = true
		case ports.MarkerNeedsOwner:
			m.NeedsOwner = true
		case ports.MarkerBlocked:
			m.Blocked = true
		}
	}
	if m.Blocked {
		if m.Dependency, err = a.blockedOn(ctx, ref); err != nil {
			return MissingReport{}, err
		}
	}
	last, err := a.Host.LastChange(ctx, ref)
	if err != nil {
		return MissingReport{}, err
	}
	if last != nil && last.State != ports.ChangeStateOpen {
		// Its branch is used, also when it was deleted since (D44).
		st.ClosedChanges = max(st.ClosedChanges, branchNumber(a.BranchPrefix, req.Item, last.Branch))
		if m.Ended, err = a.endedChange(ctx, *last, claim); err != nil {
			return MissingReport{}, err
		}
	}
	st.Missing = &m
	return MissingReport{Claimed: true, Started: st}, nil
}

// endedChange is the item's last change when it was merged or closed during
// the claim and the loop didn't record it, or nil. A change that ended
// before the claim belongs to an earlier one.
func (a *Activities) endedChange(ctx context.Context, ch ports.Change, claim core.StandingClaim) (*core.EndedChange, error) {
	e := &core.EndedChange{Change: core.Change{Ref: string(ch.Ref), Head: string(ch.Head)}}
	if ch.State != ports.ChangeStateMerged {
		if ch.ClosedAt.Before(claim.Since) || !claim.ChangeClosed.Before(ch.ClosedAt) {
			return nil, nil
		}
		return e, nil
	}
	if ch.MergedAt.Before(claim.Since) {
		return nil, nil
	}
	e.Merged, e.By = true, core.RoleOther
	if ch.MergedBy != nil {
		e.By = a.role(*ch.MergedBy)
	}
	var err error
	e.Reviews, err = a.reviewRecords(ctx, ch.Ref)
	return e, err
}

// blockedOn is the dependency a blocked item waits for: its first open one,
// or else one that closed without being done, or else a done one. The Key is
// empty when it has none.
func (a *Activities) blockedOn(ctx context.Context, ref ports.ItemRef) (core.Dependency, error) {
	deps, err := a.Tracker.Dependencies(ctx, ref)
	if err != nil {
		return core.Dependency{}, err
	}
	var out core.Dependency
	rank := map[core.DependencyState]int{"": 0, core.DependencyDone: 1, core.DependencyNotDone: 2, core.DependencyOpen: 3}
	for _, d := range deps {
		if st := a.dependencyState(d); rank[st] > rank[out.State] {
			out = core.Dependency{Key: string(d.Ref), State: st}
		}
	}
	return out, nil
}

// startMissing starts the workflow of every claimed item that has none
// (FR-12 AC1). The start comes before any write: Temporal refuses it while a
// workflow with the item's ID runs, on any build, so an item never gets a
// second run (FR-2 AC4). The items come in pick order and all of them
// start, also over the WIP limit, because each holds its claim's slot (FR-2
// AC3); pick then claims nothing until the limit has room. It reports whether
// the claimed items could be read. It also finishes the restarts that wait
// for it (restart.go).
func (p *projectWF) startMissing() bool {
	// The run of a restarted item is over, so it isn't a workflow that says
	// itself when its claim ended.
	restarts := p.restartedItems()
	req := ClaimedRequest{Known: slices.DeleteFunc(p.itemIDs(), func(item string) bool { return slices.Contains(restarts, item) }), Board: restarts}
	var items []ClaimedItem
	if err := workflow.ExecuteActivity(p.coreCtx(), acts.ClaimedItems, req).Get(p.ctx, &items); err != nil {
		p.logErr(err)
		return false
	}
	slices.SortStableFunc(items, func(a, b ClaimedItem) int { return p.cfg.Pick.Compare(a.candidate(), b.candidate()) })
	for _, it := range items {
		item, id := it.Plan.Plan.Item, it.Plan.Plan.WorkflowID
		_, known := p.st.Items[item]
		in := p.itemInput(it.Plan)
		in.Missing = true
		restart := p.restarting(id)
		in.Abort = restart != nil && restart.Abort
		err := p.startWorkflow(in)
		switch {
		case errors.Is(err, ErrItemRunning):
			if !known {
				// The project lost its state, not the item its workflow.
				p.st.Items[item] = RunningItem{WorkflowID: id, Claim: it.Plan.Plan.Claim - 1}
			}
			if in.Abort {
				// A full pass took the item up before the signal came.
				p.signal(item, MustSignal(core.OwnerCommand{At: core.At{Time: workflow.Now(p.ctx)}, Command: core.CommandAbort}))
			}
			p.restarted(id)
			if known {
				continue
			}
		case err != nil:
			p.logErr(err)
			continue
		default:
			workflow.GetLogger(p.ctx).Info("claimed item had no workflow: started again", "item", item)
			if known || restart != nil {
				p.freeItem(item, id)
			}
			p.restarted(id)
		}
		ri := p.st.Items[item]
		ri.Types, ri.Created = it.Types, it.Created
		p.st.Items[item] = ri
	}
	p.unclaimedRestarts(items)
	return true
}

// freeItem frees what the item's lost workflow held or waited for.
func (p *projectWF) freeItem(item, id string) {
	p.st.Held = slices.DeleteFunc(p.st.Held, func(r AdmitRequest) bool { return r.WorkflowID == id })
	delete(p.st.Waiting, item)
	p.takeBypass(item)
	p.workflowEnded(id)
}

func (c ClaimedItem) candidate() core.Candidate {
	return core.Candidate{Key: c.Plan.Plan.Item, Types: c.Types, Created: c.Created}
}

// loadMissing is the start of a claimed item whose workflow was gone. A
// handler of the lost run can still be alive: its worker hears that the
// workflow ended only at a heartbeat. So nothing is read or written until
// heartbeatTimeout has passed, as before a crash rerun (TECHNICAL-SPEC §6.5,
// work plan #705 D4). Then the item is read, its claim included.
func (w *itemWF) loadMissing(req LoadRequest) (MissingReport, error) {
	var rep MissingReport
	if err := workflow.Sleep(w.ctx, heartbeatTimeout); err != nil {
		return rep, err
	}
	err := workflow.ExecuteActivity(w.coreCtx(w.ctx), acts.LoadMissing, req).Get(w.ctx, &rep)
	return rep, err
}

// UnfinishedPlan is a plan of a project that starts with no state, and what
// happened to its proposal while no workflow watched it.
type UnfinishedPlan struct {
	Plan core.PlanState
	// Seen is the plan version its last workflow had seen.
	Seen   PlanSeen           `json:",omitzero"`
	Merged *core.ChangeMerged `json:",omitempty"`
	Closed *core.ChangeClosed `json:",omitempty"`
}

// UnfinishedPlans reads the project's plans that still need something from
// the plans table, oldest first: a proposal that waits for the owner, a plan
// that materialises or waits for a fix, and a materialised one whose tracking
// item is open. A mint isn't one of them: only the owner starts a mint (FR-9
// AC1). The last one is, when it escalated: the board shows it until the next
// mint, which continues it.
func (a *Activities) UnfinishedPlans(ctx context.Context) ([]UnfinishedPlan, error) {
	if a.Projection == nil {
		return nil, nil
	}
	rows, err := a.Projection.Plans(ctx, a.Project)
	if err != nil {
		return nil, err
	}
	var out []UnfinishedPlan
	for i, r := range rows {
		u, err := a.unfinishedPlan(ctx, r, i == len(rows)-1)
		if err != nil {
			return nil, err
		}
		if u != nil {
			out = append(out, *u)
		}
	}
	return out, nil
}

// PlanLeft is what the plans table has of one plan.
type PlanLeft struct {
	// Found: the table has the plan, and Seq is its last decision. Plan is nil
	// when it needs nothing more.
	Found bool
	Seq   int             `json:",omitempty"`
	Plan  *UnfinishedPlan `json:",omitempty"`
}

// PlanLeft reads one plan as UnfinishedPlans does, for a restart.
func (a *Activities) PlanLeft(ctx context.Context, key string) (PlanLeft, error) {
	if a.Projection == nil {
		return PlanLeft{}, nil
	}
	rows, err := a.Projection.Plans(ctx, a.Project)
	if err != nil {
		return PlanLeft{}, err
	}
	for _, r := range slices.Backward(rows) {
		if r.PlanKey == key {
			u, err := a.unfinishedPlan(ctx, r, false)
			return PlanLeft{Found: true, Seq: r.Seq, Plan: u}, err
		}
	}
	return PlanLeft{}, nil
}

// unfinishedPlan is a plan's row as what is left to do for it, or nil. last:
// it is the project's last row.
func (a *Activities) unfinishedPlan(ctx context.Context, r projection.PlanRow, last bool) (*UnfinishedPlan, error) {
	if r.State == core.StateMintEscalated && last {
		return &UnfinishedPlan{Plan: core.PlanState{State: r.State, WorkflowID: MintWorkflowID(a.Project), MintID: r.MintID,
			PlanKey: r.PlanKey, Proposal: r.Proposal, Seq: r.Seq, Starts: r.Seq, Escalation: &core.PlanEscalation{Reason: r.Reason, Stage: contract.StageMint}}}, nil
	}
	if r.PlanKey == "" || r.Proposal == "" {
		return nil, nil
	}
	u := UnfinishedPlan{Plan: core.PlanState{State: r.State, WorkflowID: MintWorkflowID(a.Project), MintID: r.MintID,
		PlanKey: r.PlanKey, Proposal: r.Proposal, Items: r.Items, Labelled: r.Labelled, Seq: r.Seq, Starts: r.Seq}, Seen: PlanSeen{Change: r.Proposal}}
	if r.Seen != "" {
		if err := json.Unmarshal([]byte(r.Seen), &u.Seen); err != nil {
			return nil, fmt.Errorf("workflows: plan %s: version seen: %w", r.PlanKey, err)
		}
	}
	switch r.State {
	case core.StatePlanProposed:
		ch, err := a.Host.Change(ctx, ports.ChangeRef(r.Proposal))
		if errors.Is(err, ports.ErrNotFound) {
			logMissingProposal(ctx, r.PlanKey, r.Proposal)
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		at := core.At{Time: a.now()}
		switch ch.State {
		case ports.ChangeStateMerged:
			by := core.RoleOther
			if ch.MergedBy != nil {
				by = a.role(*ch.MergedBy)
			}
			u.Merged = &core.ChangeMerged{At: at, By: by, Change: r.Proposal}
		case ports.ChangeStateClosed:
			u.Closed = &core.ChangeClosed{At: at, By: core.RoleOther, Change: r.Proposal}
		}
	case core.StateMaterialiseEscalated:
		u.Plan.Escalation = &core.PlanEscalation{Reason: r.Reason, Stage: core.StageMaterialise}
	case core.StateMaterialising:
	case core.StateMaterialised:
		ref, err := a.trackingItem(ctx, PlanCommentRequest{Action: core.RecordPlan{Proposal: r.Proposal}, WorkflowID: PlanWorkflowID(a.Project, r.PlanKey)})
		if errors.Is(err, ports.ErrNotFound) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		if ref == "" {
			return nil, nil
		}
		it, err := a.Tracker.Item(ctx, ports.ItemRef(ref))
		if errors.Is(err, ports.ErrNotFound) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		if closed(it) {
			return nil, nil
		}
		u.Plan.Tracking = ref
	default:
		return nil, nil
	}
	return &u, nil
}

func logMissingProposal(ctx context.Context, plan, proposal string) {
	if activity.IsActivity(ctx) {
		activity.GetLogger(ctx).Warn("plan proposal not found: the plan is left", "plan", plan, "proposal", proposal)
	}
}

// startPlans puts the unfinished plans back in the project's planning state
// and starts the plan workflows that are gone (FR-12 AC1, AC2, FR-17). It
// reports whether the plans could be read.
func (p *projectWF) startPlans() bool {
	var plans []UnfinishedPlan
	if err := workflow.ExecuteActivity(p.coreCtx(), acts.UnfinishedPlans).Get(p.ctx, &plans); err != nil {
		p.logErr(err)
		return false
	}
	for _, u := range plans {
		s := u.Plan
		if slices.ContainsFunc(p.st.Plans, func(x core.PlanState) bool { return x.PlanKey == s.PlanKey }) {
			continue
		}
		switch s.State {
		case core.StateMintEscalated:
			p.st.LastMint = &s
		case core.StateMaterialised:
			// Only its workflow watches it, until its tracking item closes
			// (FR-17 AC10).
			_, err := p.startPlan(s, nil, u.Seen)
			p.logErr(err)
		case core.StateMaterialiseEscalated:
			p.st.Plans = append(p.st.Plans, s)
			_, err := p.startPlan(s, nil, u.Seen)
			p.logErr(err)
		case core.StateMaterialising:
			_, err := p.materialiseAgain(s, u.Seen)
			p.logErr(err)
		default:
			p.st.Plans = append(p.st.Plans, s)
			if u.Merged != nil {
				p.proposalMerged(*u.Merged)
			}
			if u.Closed != nil {
				p.proposalClosed(*u.Closed)
			}
		}
	}
	return true
}

// keepPlan puts the plan in the planning state, in place of the one there.
func (p *projectWF) keepPlan(s core.PlanState) {
	if i := slices.IndexFunc(p.st.Plans, func(x core.PlanState) bool { return x.PlanKey == s.PlanKey }); i >= 0 {
		p.st.Plans[i] = s
		return
	}
	p.st.Plans = append(p.st.Plans, s)
}

// materialiseAgain runs a materialise whose workflow is gone once more, as
// after a crash (FR-16 AC1). Materialise creates each item once (FR-17 AC3);
// the new workflow waits, so that two runs never create side by side. started
// is false when a workflow of the plan runs already.
func (p *projectWF) materialiseAgain(s core.PlanState, seen PlanSeen) (started bool, err error) {
	lost := s
	lost.Run = &core.PlanRun{Stage: core.StageMaterialise, Attempt: 1, RunID: "lost"}
	next, actions := core.DecidePlan(lost, core.StageCrashed{At: core.At{Time: workflow.Now(p.ctx)}, RunID: lost.Run.RunID}, p.cfg.Item.Policy)
	i := slices.IndexFunc(actions, func(a core.Action) bool { _, ok := a.(core.Materialise); return ok })
	if i < 0 {
		return false, nil
	}
	run := actions[i].(core.Materialise)
	started, err = p.startPlan(next, &run, seen, afterHeartbeat)
	if !started {
		next = s // its workflow runs: the next plan_state signal updates it
	}
	p.keepPlan(next)
	if started {
		planActions(p.ctx, p.cfg.Name, next, seen, actions, "", PlanWorkflowID(p.cfg.Name, next.PlanKey))
	}
	return started, err
}

// claimText is the comment of a claim that takes an item up again.
func claimText(act core.PostStatus) string {
	s := "agent-loop took this item up again, because its earlier run was gone"
	return s + cmp.Or(map[core.State]string{
		core.StatePaused:    ". It stays paused: remove `paused` to resume it",
		core.StateAborted:   ". It stays aborted: remove `aborted` to release it",
		core.StateEscalated: ". It waits for you: when it is settled, remove `needs-owner` to resume it",
		core.StateBlocked:   ". It is still blocked by " + act.Dependency,
		core.StateMerged:    ". Its change was merged meanwhile, so it only finishes the item",
		core.StateClosed:    ". It was closed meanwhile, so the loop's claim ends",
		core.StateReleased:  ". It was assigned to a person or lost `in-progress` meanwhile, so the loop's claim ends",
	}[act.Hold], " and continues from its last completed stage") + "."
}
