package workflows

import (
	"fmt"
	"slices"

	"go.temporal.io/sdk/workflow"

	"github.com/mayusuk/agent-loop/internal/core"
)

// DefaultAgentRuns is a project's agent-run limit when none is set (FR-16
// AC2, limits.agent_runs).
const DefaultAgentRuns = 2

// SlotWait is the board's wait for a stage that waits for an agent-run
// slot (NFR-6 AC1, work plan #161 D7).
const SlotWait = "waiting for an agent-run slot"

// Slot is an agent-run slot a stage run holds (FR-16 AC2). Token is its
// deployment-wide slot, empty when the deployment couldn't be reached
// (work plan #161 D5).
type Slot struct {
	WorkflowID string
	Item       string
	RunID      string
	Mint       bool   `json:",omitempty"`
	Token      string `json:",omitempty"`
}

// SlotWaiter is a stage run waiting for an agent-run slot. Told: it was
// answered wait_slot.
type SlotWaiter struct {
	AdmitRequest
	Told bool `json:",omitempty"`
}

// SlotState is the project's agent-run slots: the ones held, the stage runs
// waiting for one in arrival order, and the deployment slot request in
// flight, which Queued says the deployment queued (work plan #161 D2).
type SlotState struct {
	Held    []Slot       `json:",omitempty"`
	Waiting []SlotWaiter `json:",omitempty"`
	Asking  string       `json:",omitempty"`
	Queued  bool         `json:",omitempty"`
	Seq     int          `json:",omitempty"`
}

// SlotWaiting reports whether a stage of the item, or the project's mint
// when mint is set, waits for an agent-run slot, for the board (NFR-6 AC1).
func (st ProjectState) SlotWaiting(item string, mint bool) bool {
	return slices.ContainsFunc(st.Slots.Waiting, func(w SlotWaiter) bool {
		return w.Mint == mint && (mint || w.Item == item)
	})
}

func (p *projectWF) slotLimit() int {
	if p.cfg.AgentRuns > 0 {
		return p.cfg.AgentRuns
	}
	return DefaultAgentRuns
}

func sameRun(wf, run string) func(SlotWaiter) bool {
	return func(w SlotWaiter) bool { return w.WorkflowID == wf && w.RunID == run }
}

// waitSlot puts an agent stage that passed the pause and the daily limit in
// line for a slot (FR-16 AC2). A run that holds its slot already is granted
// again.
func (p *projectWF) waitSlot(r AdmitRequest) {
	s := &p.st.Slots
	if slices.ContainsFunc(s.Held, func(h Slot) bool { return h.WorkflowID == r.WorkflowID && h.RunID == r.RunID }) {
		p.reply(r, core.AdmitGranted)
		return
	}
	if !slices.ContainsFunc(s.Waiting, sameRun(r.WorkflowID, r.RunID)) {
		s.Waiting = append(s.Waiting, SlotWaiter{AdmitRequest: r})
	}
	p.askSlot()
	p.tellWaiters()
}

// tellWaiters answers wait_slot, once, to every waiter that won't get the
// slot the deployment is asked for: all of them when no request is in
// flight or the deployment queued it, else all but the first (TECHNICAL-SPEC
// §6.3).
func (p *projectWF) tellWaiters() {
	s := &p.st.Slots
	next := -1
	if s.Asking != "" && !s.Queued && len(s.Waiting) > 0 {
		next = p.firstWaiter()
	}
	for i := range s.Waiting {
		if i == next || s.Waiting[i].Told {
			continue
		}
		s.Waiting[i].Told = true
		p.reply(s.Waiting[i].AdmitRequest, AdmitWaitSlot)
	}
}

// slotQueued is the deployment queueing the project's slot request: the
// deployment limit is reached (FR-16 AC2).
func (p *projectWF) slotQueued(t SlotToken) {
	if t.Token != "" && t.Token == p.st.Slots.Asking {
		p.st.Slots.Queued = true
		p.tellWaiters()
	}
}

// askSlot asks the deployment for one slot while the project has a waiter,
// a free project slot and no request in flight, and isn't paused. When the
// deployment can't be signalled, the project grants the slot on its own
// limit (work plan #161 D5).
func (p *projectWF) askSlot() {
	s := &p.st.Slots
	for !p.paused() && len(s.Waiting) > 0 && len(s.Held) < p.slotLimit() && s.Asking == "" {
		s.Seq++
		t := p.token(fmt.Sprintf("%s#%d", workflow.GetInfo(p.ctx).WorkflowExecution.ID, s.Seq))
		s.Asking = t.Token
		if err := workflow.SignalExternalWorkflow(p.ctx, DeploymentID, "", SignalSlotRequest, t).Get(p.ctx, nil); err != nil {
			workflow.GetLogger(p.ctx).Warn("deployment not asked for a slot; granting on the project limit", "error", err)
			s.Asking = ""
			p.giveSlot("")
		}
	}
}

func (p *projectWF) token(t string) SlotToken {
	return SlotToken{Project: workflow.GetInfo(p.ctx).WorkflowExecution.ID, Token: t}
}

// slotGranted is the deployment's grant of a slot request. The slot goes to
// the first waiter in pick-priority order. A grant nobody can use, or one
// the project isn't asking for, goes back.
func (p *projectWF) slotGranted(t SlotToken) {
	s := &p.st.Slots
	if t.Token != s.Asking || t.Token == "" {
		if !slices.ContainsFunc(s.Held, func(h Slot) bool { return h.Token == t.Token }) {
			p.returnToken(t.Token)
		}
		return
	}
	s.Asking, s.Queued = "", false
	if p.paused() || !p.giveSlot(t.Token) {
		p.returnToken(t.Token)
	}
	p.askSlot()
	p.tellWaiters()
}

// giveSlot grants a slot, with its deployment token, to the first waiter
// still within the daily limit, which takes its daily-limit unit now (work
// plan #161 D3). A waiter at the limit gets waiting_limit instead. It
// reports whether a waiter took the slot.
func (p *projectWF) giveSlot(token string) bool {
	s := &p.st.Slots
	for len(s.Waiting) > 0 {
		i := p.firstWaiter()
		r := s.Waiting[i].AdmitRequest
		s.Waiting = slices.Delete(s.Waiting, i, i+1)
		if p.admitUnit(r) != core.AdmitGranted {
			continue
		}
		s.Held = append(s.Held, Slot{WorkflowID: r.WorkflowID, Item: r.Item, RunID: r.RunID, Mint: r.Mint, Token: token})
		p.reply(r, core.AdmitGranted)
		return true
	}
	return false
}

// firstWaiter is the waiter the next slot goes to: items in pick-priority
// order, by the types and creation time they had when picked, then mints;
// the earliest on a tie (work plan #161 D2).
func (p *projectWF) firstWaiter() int {
	w := p.st.Slots.Waiting
	best := 0
	for i := 1; i < len(w); i++ {
		if p.compareWaiters(w[i].AdmitRequest, w[best].AdmitRequest) < 0 {
			best = i
		}
	}
	return best
}

func (p *projectWF) compareWaiters(a, b AdmitRequest) int {
	switch {
	case a.Mint && b.Mint:
		return 0
	case a.Mint:
		return 1
	case b.Mint:
		return -1
	}
	return p.cfg.Pick.Compare(p.candidate(a.Item), p.candidate(b.Item))
}

func (p *projectWF) candidate(item string) core.Candidate {
	ri := p.st.Items[item]
	return core.Candidate{Key: item, Types: ri.Types, Created: ri.Created}
}

func (p *projectWF) returnToken(token string) {
	if token == "" {
		return
	}
	if err := workflow.SignalExternalWorkflow(p.ctx, DeploymentID, "", SignalSlotRelease, p.token(token)).Get(p.ctx, nil); err != nil {
		workflow.GetLogger(p.ctx).Warn("deployment slot not given back", "error", err)
	}
}

// slotReleased frees a stage run's slot when its activity ended, or drops
// its wait when the run was stopped first (FR-16 AC2, TECHNICAL-SPEC §6.3).
func (p *projectWF) slotReleased(r SlotReleased) {
	p.freeSlots(func(wf, run string) bool { return wf == r.WorkflowID && run == r.RunID })
}

// workflowEnded frees every slot and wait of an item or mint workflow that
// ended.
func (p *projectWF) workflowEnded(id string) {
	p.freeSlots(func(wf, _ string) bool { return wf == id })
}

func (p *projectWF) freeSlots(match func(wf, run string) bool) {
	s := &p.st.Slots
	s.Waiting = slices.DeleteFunc(s.Waiting, func(w SlotWaiter) bool { return match(w.WorkflowID, w.RunID) })
	var freed []Slot
	s.Held = slices.DeleteFunc(s.Held, func(h Slot) bool {
		if match(h.WorkflowID, h.RunID) {
			freed = append(freed, h)
			return true
		}
		return false
	})
	for _, h := range freed {
		p.returnToken(h.Token)
	}
	p.askSlot()
	p.tellWaiters()
}

// resyncSlots asks the deployment again, on a full supervisor pass, for
// the slot request in flight and every slot the project holds. A
// deployment workflow that was replaced (terminated, or failed and started
// again by server start) has lost them; one that still has them answers a
// repeat without taking a second slot (work plan #161 D13).
func (p *projectWF) resyncSlots() {
	s := &p.st.Slots
	var tokens []string
	for _, h := range s.Held {
		if h.Token != "" {
			tokens = append(tokens, h.Token)
		}
	}
	if s.Asking != "" {
		tokens = append(tokens, s.Asking)
	}
	for _, t := range tokens {
		err := workflow.SignalExternalWorkflow(p.ctx, DeploymentID, "", SignalSlotRequest, p.token(t)).Get(p.ctx, nil)
		if err == nil {
			continue
		}
		workflow.GetLogger(p.ctx).Warn("deployment not asked again for a slot", "error", err)
		if t == s.Asking {
			// No deployment to wait for: ask again, which grants on
			// the project limit (work plan #161 D5).
			s.Asking, s.Queued = "", false
			p.askSlot()
			p.tellWaiters()
		}
	}
}
