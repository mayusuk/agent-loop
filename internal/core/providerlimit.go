package core

import (
	"fmt"
	"time"

	"github.com/mayusuk/agent-loop/contract"
)

// The reasons an item waits in waiting_limit (PRODUCT-SPEC §6, FR-16, v0.2
// plan D13): the project's daily limit, or its AI provider's rate or usage
// limit.
const (
	WaitDailyLimit    = "daily_limit"
	WaitProviderLimit = "provider_limit"
)

// ReasonProviderLimit escalates an item, or a mint, whose provider-limit
// waits used up limits.provider_wait (FR-16, work plan #178 D4).
const ReasonProviderLimit = "provider_limit"

// DefaultProviderWait is limits.provider_wait's default (TECHNICAL-SPEC §13).
const DefaultProviderWait = 7 * 24 * time.Hour

// MinProviderWait is the shortest provider-limit wait: a retry_at in the
// past, or nearer than this, waits this long (work plan #178 D4).
const MinProviderWait = time.Minute

// LimitWait is why an item in waiting_limit waits: Reason is WaitDailyLimit
// or WaitProviderLimit. A provider-limit wait names the limited scope and
// ends at Until.
type LimitWait struct {
	Reason string
	Scope  string    `json:",omitempty"`
	Until  time.Time `json:",omitzero"`
}

// ProviderLimitReached: the project refused the pending agent run because a
// provider-limit hold of its scope lasts until Until (D13, work plan #178
// D9).
type ProviderLimitReached struct {
	At
	RunID string
	Scope string
	Until time.Time
	// Pushed is as in DailyLimitReached.
	Pushed string `json:",omitempty"`
	// Fix is whether the record of the gate or environment fix that the run
	// does is posted, for a run refused when it asked again for its slot.
	// Empty is a refusal of its first request, as in every history before
	// #668: a gate fix is then counted as it was before (#688).
	Fix FixRecord `json:",omitempty"`
}

// FixRecord says whether the record of a refused run's fix is posted. A run
// asks again for a slot it gave back (TECHNICAL-SPEC §6.3), so a hold can
// refuse it after its record too.
type FixRecord string

const (
	FixNotPosted FixRecord = "not_posted"
	FixPosted    FixRecord = "posted"
)

// ProviderLimitEnded: the timer of a provider-limit wait fired. Only one at
// or after the wait's end ends it.
type ProviderLimitEnded struct{ At }

func (ProviderLimitReached) Name() string { return "provider_limit_reached" }
func (ProviderLimitEnded) Name() string   { return "provider_limit_ended" }

// ProviderHold tells the project that a stage's handler reported its
// provider limited until Until, so the project holds its other agent
// stages of Scope and stops picking (D13).
type ProviderHold struct {
	Stage contract.Stage
	Scope string
	Until time.Time
}

func (ProviderHold) Kind() string { return "provider_hold" }
func (ProviderHold) isAction()    {}

// The owner's bypass of the project's hold (FR-16 AC5, work plan #178 D7,
// #637 D1, D2). The owner's resume of a provider-limit wait gives it to the
// item's next agent stage, whose run asks for admission with it
// (RunStage.Bypass). It is used up when a handler starts, or may have: a run
// that ends before its handler gives it back (returnBypass), except to an
// environment check that then passes (#518 D14). An escalation
// drops it (Decide). Only the item keeps it; the project keeps the hold, for
// every other item.

// giveBypass keeps the bypass for the next agent stage. A held result has its
// own, for the environment fix: the check before it is no agent stage.
func (d *decision) giveBypass() {
	if d.s.Held != nil {
		d.s.Held.Bypass = true
	} else {
		d.s.HoldBypass = true
	}
}

// takeBypass moves the bypass, if there is one, to the run that starts.
func (d *decision) takeBypass() bool {
	had := d.s.HoldBypass || d.s.Held != nil && d.s.Held.Bypass
	d.dropBypass()
	return had
}

// returnBypass takes the bypass back from a run whose handler didn't start.
func (d *decision) returnBypass(r *Run) {
	if r.Bypass {
		r.Bypass = false
		d.giveBypass()
	}
}

func (d *decision) dropBypass() {
	d.s.HoldBypass = false
	if d.s.Held != nil {
		d.s.Held.Bypass = false
	}
	if d.s.Run != nil {
		d.s.Run.Bypass = false
	}
}

// ProviderWaitText is the board's text for a provider-limit wait (FR-11
// AC1, work plan #178 D10).
func ProviderWaitText(scope string, until time.Time) string {
	at := until.UTC().Format(time.RFC3339)
	if scope == "" {
		return "provider limit until " + at
	}
	return fmt.Sprintf("provider limit (%s) until %s", scope, at)
}

func (p Policy) providerWait() time.Duration {
	if p.ProviderWait > 0 {
		return p.ProviderWait
	}
	return DefaultProviderWait
}

// providerWindow is how long a wait for retryAt, decided at at, lasts: from
// MinProviderWait up to what is left of the budget after waited. ok is
// false when nothing is left (work plan #178 D4).
func providerWindow(at, retryAt time.Time, waited, budget time.Duration) (time.Duration, bool) {
	left := budget - waited
	if left <= 0 {
		return 0, false
	}
	return min(max(retryAt.Sub(at), MinProviderWait), left), true
}

// holdEnd is when the project's hold of a limited scope ends: retry_at,
// floored at MinProviderWait from now (work plan #178 D4, D15).
func holdEnd(at, retryAt time.Time) time.Time {
	return at.Add(max(retryAt.Sub(at), MinProviderWait))
}

// providerLimit moves the item to waiting_limit until its provider allows
// runs again. The limited run stays the pending run, so the next stage
// keeps its attempt (D13, work plan #178 D3). report tells the project.
// fix is ProviderLimitReached.Fix.
func (d *decision) providerLimit(scope string, retryAt time.Time, report bool, fix FixRecord) {
	r := d.s.Run
	// The project's hold lasts until retry_at, whatever the item's own
	// budget allows (FR-16 AC5, work plan #178 D15).
	if report {
		d.emit(ProviderHold{Stage: r.Stage, Scope: scope, Until: holdEnd(d.at, retryAt)})
	}
	wait, ok := providerWindow(d.at, retryAt, d.s.ProviderWaited, d.p.providerWait())
	if !ok {
		d.escalate(Escalation{Reason: ReasonProviderLimit, Stage: r.Stage},
			"FR-16 provider-limit waits used up limits.provider_wait (work plan #178 D4)")
		return
	}
	d.s.ProviderWaited += wait
	until := d.at.Add(wait)
	d.keepFix(report || fix == FixPosted) // a run that reported its limit was admitted
	switch fix {
	case FixPosted:
		d.keepGateFix()
	case FixNotPosted:
		d.uncountGateFix()
	}
	d.uncountBaseUpdate()
	d.s.State = StateWaitingLimit
	d.s.LimitWait = &LimitWait{Reason: WaitProviderLimit, Scope: scope, Until: until}
	d.emit(Wait{Reason: ProviderWaitText(scope, until)})
	d.rule = "FR-16 provider limit: wait until retry_at without using an attempt (v0.2 plan D13)"
}

func (d *decision) providerLimitReached(e ProviderLimitReached) {
	if d.current(e.RunID) == nil {
		return
	}
	d.seenHead(e.Pushed)
	d.providerLimit(e.Scope, e.Until, false, e.Fix)
	if d.s.State == StateWaitingLimit {
		d.rule = "D13 the project's provider-limit hold refused the agent stage: wait (work plan #178 D9)"
	}
}

// providerWaiting reports whether the item waits for its provider.
func (d *decision) providerWaiting() bool {
	w := d.s.LimitWait
	return d.s.State == StateWaitingLimit && w != nil && w.Reason == WaitProviderLimit
}

func (d *decision) providerLimitEnded() {
	if !d.providerWaiting() || d.at.Before(d.s.LimitWait.Until) {
		return
	}
	d.nextStage(false)
	if d.s.State != StateEscalated {
		d.rule = "FR-16 provider-limit wait ended at retry_at: next stage (FR-10 AC2)"
	}
}

// resumeProviderWait is the owner's resume of a provider-limit wait: it
// ends at once, the next stage gets a new attempt count and a new
// provider-wait total (FR-10 AC2, AC8), and it starts despite the
// project's hold (work plan #178 D6, D7).
func (d *decision) resumeProviderWait() bool {
	if !d.providerWaiting() {
		return false
	}
	d.s.Run = nil // a new attempt count and time limit (FR-10 AC8)
	if h := d.s.Held; h != nil && h.Fix != nil {
		h.Fix = &FixRun{Attempt: 1} // no resume record, so still the same fix
	}
	if f := d.s.GateFixKept; f != nil {
		f.FixRun = FixRun{Attempt: 1}
	}
	d.giveBypass()
	d.s.ProviderWaited = 0
	d.nextStage(false)
	if d.s.State != StateEscalated {
		d.rule = "FR-10 AC2 owner resume ends the provider-limit wait (work plan #178 D7)"
	}
	return true
}

// providerLimit keeps a limited mint run in minting until its provider
// allows runs again (work plan #178 D12).
func (d *planDecision) providerLimit(scope string, retryAt time.Time, report bool) {
	r := d.s.Run
	if report {
		d.emit(ProviderHold{Stage: r.Stage, Scope: scope, Until: holdEnd(d.at, retryAt)})
	}
	wait, ok := providerWindow(d.at, retryAt, d.s.ProviderWaited, d.p.providerWait())
	if !ok {
		d.escalateRun(ReasonProviderLimit, "FR-16 provider-limit waits used up limits.provider_wait (work plan #178 D12)")
		return
	}
	d.s.ProviderWaited += wait
	until := d.at.Add(wait)
	d.s.LimitWait = &LimitWait{Reason: WaitProviderLimit, Scope: scope, Until: until}
	d.emit(Wait{Reason: ProviderWaitText(scope, until)})
	d.rule = "FR-16 provider limit: the mint waits until retry_at without using an attempt (work plan #178 D12)"
}

func (d *planDecision) providerLimitReached(e ProviderLimitReached) {
	if r := d.current(e.RunID); r == nil || r.Stage != contract.StageMint {
		return
	}
	d.providerLimit(e.Scope, e.Until, false)
}

func (d *planDecision) providerLimitEnded() {
	w, r := d.s.LimitWait, d.s.Run
	if d.s.State != StateMinting || w == nil || r == nil || d.at.Before(w.Until) {
		return
	}
	d.s.LimitWait = nil
	d.start(r.Stage, r.Attempt, r.Crashes)
	d.rule = "FR-16 provider-limit wait ended at retry_at: the mint runs the same attempt again (work plan #178 D12)"
}
