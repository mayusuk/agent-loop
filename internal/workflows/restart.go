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
	"github.com/mayusuk/agent-loop/internal/ports"
)

// This file is the project's side of `agent-loop restart` and of `item abort`
// on a stuck item (FR-12 AC5, TECHNICAL-SPEC §6.3 "Restart", #704). The API
// ended a run that couldn't move to the server's build. A terminated run
// tells the project nothing, so the signal does.

// ReasonMintStopping refuses a mint so soon after a restart that an agent of
// the ended mint may still run and open a proposal.
const ReasonMintStopping core.Reason = "mint_stopping"

// LostMint is a mint whose run the owner ended.
type LostMint struct {
	// At is when the project heard of it.
	At time.Time
}

// restart handles SignalRestart in the project's main loop, so it never runs
// beside a supervisor pass.
func (p *projectWF) restart(s RestartSignal) {
	if kind, _, _ := strings.Cut(s.WorkflowID, "/"); kind == "mint" {
		p.restartMint(s)
	}
}

// restartMint frees the minter and the agent-run slot of an ended mint. Only
// the owner starts a mint (FR-9 AC1), so none is started here. A signal for
// an older run than the one that runs now changes nothing.
func (p *projectWF) restartMint(s RestartSignal) {
	if m := p.st.Minting; m != nil && m.RunID != s.RunID {
		return
	}
	p.st.Minting = nil
	p.st.Held = slices.DeleteFunc(p.st.Held, func(r AdmitRequest) bool { return r.WorkflowID == s.WorkflowID })
	p.workflowEnded(s.WorkflowID)
	p.st.LostMint = &LostMint{At: workflow.Now(p.ctx)}
}

// lostMintCheck bounds the look for a proposal, so that the owner's command
// gets an answer when GitHub or every worker is away.
const lostMintCheck = 20 * time.Second

// afterLostMint refuses a mint after a restart while the ended mint may
// still open a proposal, which its worker stops only at a heartbeat, and
// then while a proposal is open that the project doesn't know: a new mint
// has a branch and key of its own, so it would open a twin (FR-9 AC3).
func (p *projectWF) afterLostMint(ctx workflow.Context) (MintReply, error) {
	lost := p.st.LostMint
	if lost == nil {
		return MintReply{}, nil
	}
	if workflow.Now(ctx).Before(lost.At.Add(heartbeatTimeout)) {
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
			fmt.Sprintf("can't check whether the mint you restarted had opened a plan proposal, so nothing was started: %v. Try again", err), "restart")
	}
	if stray != "" {
		return MintReply{Refused: core.ReasonOpenProposal, Proposal: stray}, nil
	}
	if p.st.LostMint == lost {
		p.st.LostMint = nil
	}
	return MintReply{}, nil
}

// StrayProposal is an open plan proposal that isn't among known, or "".
func (a *Activities) StrayProposal(ctx context.Context, known []string) (string, error) {
	ps, err := a.Host.Proposals(ctx)
	if err != nil {
		return "", err
	}
	for _, c := range ps {
		if c.State == ports.ChangeStateOpen && !slices.Contains(known, string(c.Ref)) {
			return string(c.Ref), nil
		}
	}
	return "", nil
}
