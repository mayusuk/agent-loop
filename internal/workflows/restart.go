package workflows

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/workflow"

	"github.com/mayusuk/agent-loop/internal/core"
)

// This file is the project's side of `agent-loop restart` and of `item abort`
// on a stuck item (FR-12 AC5, TECHNICAL-SPEC §6.3 "Restart", #704). The API
// ended a run that couldn't move to the server's build. A terminated run
// tells the project nothing, so the signal does.

// ReasonMintStopping refuses a mint so soon after a restart that an agent of
// the ended mint may still run and open a proposal.
const ReasonMintStopping core.Reason = "mint_stopping"

// LostMint is a mint whose run was ended from outside, until the next mint
// starts.
type LostMint struct {
	RunID string
	// At is when it ended, or when the project heard of it.
	At time.Time
}

// restart handles SignalRestart in the project's main loop, so it never runs
// beside a supervisor pass. An item or plan is kept in the state until its
// new run is started, so what GitHub or the projection refused now is tried
// again at the next pass.
func (p *projectWF) restart(s RestartSignal) {
	if kind, _, _ := strings.Cut(s.WorkflowID, "/"); kind == "mint" {
		p.restartMint(s)
		return
	}
	if old := p.restarting(s.WorkflowID); old != nil {
		old.RunID, old.Abort = s.RunID, old.Abort || s.Abort
	} else {
		p.st.Restarts = append(p.st.Restarts, s)
	}
	p.finishRestarts()
}

// restarting is the workflow's restart that isn't finished, or nil.
func (p *projectWF) restarting(id string) *RestartSignal {
	if i := slices.IndexFunc(p.st.Restarts, func(s RestartSignal) bool { return s.WorkflowID == id }); i >= 0 {
		return &p.st.Restarts[i]
	}
	return nil
}

func (p *projectWF) restarted(id string) {
	p.st.Restarts = slices.DeleteFunc(p.st.Restarts, func(s RestartSignal) bool { return s.WorkflowID == id })
}

// finishRestarts starts the ended items and plans again. An item is a missing
// run like any other (missing.go).
func (p *projectWF) finishRestarts() {
	for _, s := range slices.Clone(p.st.Restarts) {
		if strings.HasPrefix(s.WorkflowID, "plan/") {
			p.restartPlan(s.WorkflowID, lastSegment(s.WorkflowID))
		}
	}
	if len(p.restartedItems()) > 0 {
		p.startMissing()
	}
}

// restartedItems are the items whose restart isn't finished.
func (p *projectWF) restartedItems() []string {
	var out []string
	for _, s := range p.st.Restarts {
		if strings.HasPrefix(s.WorkflowID, "item/") {
			out = append(out, lastSegment(s.WorkflowID))
		}
	}
	return out
}

// lastSegment is the item ref or plan key of a workflow ID.
func lastSegment(id string) string { return id[strings.LastIndex(id, "/")+1:] }

// unclaimedRestarts ends the restarts of the items the loop no longer claims,
// such as one that was released while it was stuck: there is no work to start,
// and what the lost run held is free.
func (p *projectWF) unclaimedRestarts(claimed []ClaimedItem) {
	for _, item := range p.restartedItems() {
		if slices.ContainsFunc(claimed, func(c ClaimedItem) bool { return c.Plan.Plan.Item == item }) {
			continue // its start failed: the next pass tries again
		}
		id := core.ClaimFor(p.cfg.Name, item, 0).WorkflowID
		delete(p.st.Items, item)
		p.freeItem(item, id)
		p.restarted(id)
	}
}

// restartPlan starts a plan's workflow again from the newer of its row in the
// plans table and the project's own copy. The row holds every decision of the
// lost run, the copy only what the run told the project, but a row that a
// build before 0.7.0 wrote lacks the finished items.
func (p *projectWF) restartPlan(id, key string) {
	var left PlanLeft
	if err := workflow.ExecuteActivity(p.coreCtx(), acts.PlanLeft, key).Get(p.ctx, &left); err != nil {
		p.logErr(err)
		return // the next pass tries again
	}
	var u UnfinishedPlan
	if left.Plan != nil {
		u = *left.Plan
	}
	i := slices.IndexFunc(p.st.Plans, func(x core.PlanState) bool { return x.PlanKey == key })
	if i >= 0 {
		switch own := p.st.Plans[i]; {
		case left.Found && left.Plan == nil && own.Seq <= left.Seq:
			p.st.Plans = slices.Delete(p.st.Plans, i, i+1) // it ended, and the project wasn't told
		case left.Plan == nil || own.Seq > left.Seq:
			u.Plan = own.Clone()
			if u.Seen == (PlanSeen{}) {
				u.Seen = PlanSeen{Change: own.Proposal}
			}
		default:
			for _, it := range own.Labelled {
				if !slices.Contains(u.Plan.Labelled, it) {
					u.Plan.Labelled = append(u.Plan.Labelled, it)
				}
			}
		}
	}
	var started bool
	var err error
	switch u.Plan.State {
	case core.StateMaterialising:
		started, err = p.materialiseAgain(u.Plan, u.Seen)
	case core.StateMaterialiseEscalated:
		if started, err = p.startPlan(u.Plan, nil, u.Seen); err == nil {
			p.keepPlan(u.Plan)
		}
	case core.StateMaterialised:
		// Only its tasks are left to close, which refuses no mint. The new run
		// never tells the project that state, so a copy that was behind goes
		// here (planState).
		if started, err = p.startPlan(u.Plan, nil, u.Seen); err == nil {
			p.st.Plans = slices.DeleteFunc(p.st.Plans, func(x core.PlanState) bool { return x.PlanKey == key })
		}
	default:
		workflow.GetLogger(p.ctx).Info("restarted plan needs nothing more", "plan", key)
	}
	if err != nil {
		p.logErr(err)
		return
	}
	if started {
		// A newer run that a late signal finds keeps what it waits for.
		p.st.Held = slices.DeleteFunc(p.st.Held, func(r AdmitRequest) bool { return r.WorkflowID == id })
		delete(p.planSent, key) // the new run has heard of no version yet
	}
	p.restarted(id)
}

// restartMint hears of an ended mint by the signal.
func (p *projectWF) restartMint(s RestartSignal) {
	p.lostMint(s.RunID, workflow.Now(p.ctx))
	p.freeLostMint()
}

// lostMint frees the minter of a mint whose run was ended. It only sets state,
// because the mint Update's handler calls it too: its slots are freed in the
// main loop (freeLostMint). Only the owner starts a mint (FR-9 AC1), so none is started here. An
// older run than the one that runs now changes nothing, and neither does a run
// the project heard of before: its wait doesn't start again.
func (p *projectWF) lostMint(runID string, at time.Time) {
	if m := p.st.Minting; m != nil && m.RunID != runID {
		return
	}
	if l := p.st.LostMint; l != nil && l.RunID == runID {
		return
	}
	p.st.Minting = nil
	p.st.MintSlots = true
	p.st.LostMint = &LostMint{RunID: runID, At: at}
}

// freeLostMint frees what a lost mint held or waited for. The main loop calls
// it before it admits anything, so the next mint's slot is never taken for the
// lost one's.
func (p *projectWF) freeLostMint() {
	if !p.st.MintSlots {
		return
	}
	p.st.MintSlots = false
	id := MintWorkflowID(p.cfg.Name)
	p.st.Held = slices.DeleteFunc(p.st.Held, func(r AdmitRequest) bool { return r.WorkflowID == id })
	p.workflowEnded(id)
}

// lostMintCheck bounds the look for a proposal, so that the owner's command
// gets an answer when GitHub or every worker is away.
const lostMintCheck = 20 * time.Second

// afterLostMint refuses a mint after a lost one while the ended mint may
// still open a proposal, which its worker stops only at a heartbeat, and
// then while a proposal is open that the project doesn't know: a new mint
// has a branch and key of its own, so it would open a twin (FR-9 AC3).
func (p *projectWF) afterLostMint(ctx workflow.Context) (MintReply, error) {
	if workflow.Now(ctx).Before(p.st.LostMint.At.Add(heartbeatTimeout)) {
		return MintReply{Refused: ReasonMintStopping}, nil
	}
	var known []string
	for _, pl := range p.st.Plans {
		known = append(known, pl.Proposal)
	}
	actx := workflow.WithActivityOptions(ctx, workflow.ActivityOptions{
		TaskQueue:              ProjectQueue(p.cfg.Name, CoreQueue),
		ScheduleToCloseTimeout: lostMintCheck,
		RetryPolicy:            &temporal.RetryPolicy{InitialInterval: time.Second},
	})
	var stray string
	if err := workflow.ExecuteActivity(actx, acts.StrayProposal, known).Get(ctx, &stray); err != nil {
		return MintReply{}, temporal.NewApplicationError(
			fmt.Sprintf("can't check whether the mint that was stopped had opened a plan proposal, so nothing was started: %v. Try again", err), "restart")
	}
	if stray != "" {
		return MintReply{Refused: core.ReasonOpenProposal, Proposal: stray}, nil
	}
	return MintReply{}, nil
}

// StrayProposal is an open plan proposal that isn't among known, or "".
func (a *Activities) StrayProposal(ctx context.Context, known []string) (string, error) {
	ps, err := a.Host.OpenProposals(ctx)
	if err != nil {
		return "", err
	}
	for _, c := range ps {
		if !slices.Contains(known, string(c.Ref)) {
			return string(c.Ref), nil
		}
	}
	return "", nil
}
