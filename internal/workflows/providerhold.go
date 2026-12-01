package workflows

import (
	"fmt"
	"slices"
	"time"

	"go.temporal.io/sdk/workflow"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/internal/core"
)

// providerWait records a provider-limit wait reported by an item or mint
// run: the project holds the scope until the latest end reported for it,
// and the owner is told once when a hold of the scope starts (v0.2 plan
// D13, work plan #178 D8, D11). An owner resume of an item's wait lets that item's next agent stage start
// despite the hold, which stays until its end (work plan #178 D7).
func (p *projectWF) providerWait(s ProviderWaitSignal) {
	now := workflow.Now(p.ctx)
	p.pruneHolds(now)
	if s.Bypass {
		if !slices.Contains(p.st.HoldBypass, s.Item) {
			p.st.HoldBypass = append(p.st.HoldBypass, s.Item)
		}
		return
	}
	if s.Stage != "" {
		if p.st.StageScopes == nil {
			p.st.StageScopes = map[contract.Stage]string{}
		}
		if s.Scope == "" {
			delete(p.st.StageScopes, s.Stage)
		} else {
			p.st.StageScopes[s.Stage] = s.Scope
		}
	}
	if !s.Until.After(now) {
		return
	}
	if p.st.ProviderHolds == nil {
		p.st.ProviderHolds = map[string]time.Time{}
	}
	cur, live := p.st.ProviderHolds[s.Scope]
	if !live {
		scope := s.Scope
		if scope == "" {
			scope = "no scope"
		}
		p.notify(fmt.Sprintf("%s:provider_limit:%s:%s", ProjectID(p.cfg.Name), s.Scope, s.Until.UTC().Format(time.RFC3339)),
			core.ReasonProviderLimit,
			fmt.Sprintf("The AI provider's limit (%s) is reached: no agent stage of that scope starts and nothing is picked until %s.",
				scope, s.Until.UTC().Format(time.RFC3339)))
	}
	if s.Until.After(cur) {
		p.st.ProviderHolds[s.Scope] = s.Until
	}
}

// pruneHolds drops the holds that ended.
func (p *projectWF) pruneHolds(now time.Time) {
	for scope, until := range p.st.ProviderHolds {
		if !until.After(now) {
			delete(p.st.ProviderHolds, scope)
		}
	}
}

// providerLimited reports whether any provider-limit hold is live, which
// stops picking (D13).
func (p *projectWF) providerLimited(now time.Time) bool {
	p.pruneHolds(now)
	return len(p.st.ProviderHolds) > 0
}

// heldUntil is the latest end of the live holds that cover a stage: a
// hold of the stage's last reported scope, a hold with no scope, or any
// hold when the stage has reported none (work plan #178 D8).
func (p *projectWF) heldUntil(stage contract.Stage, now time.Time) (string, time.Time, bool) {
	p.pruneHolds(now)
	own := p.st.StageScopes[stage]
	scopes := make([]string, 0, len(p.st.ProviderHolds))
	for scope := range p.st.ProviderHolds {
		scopes = append(scopes, scope)
	}
	slices.Sort(scopes)
	var best string
	var until time.Time
	for _, scope := range scopes {
		if scope != "" && own != "" && scope != own {
			continue
		}
		if u := p.st.ProviderHolds[scope]; u.After(until) {
			best, until = scope, u
		}
	}
	return best, until, !until.IsZero()
}

// refuseHeld answers an agent stage that a provider-limit hold covers with
// waiting_limit, reason provider_limit, and reports whether it did (D13,
// work plan #178 D9).
func (p *projectWF) refuseHeld(r AdmitRequest) bool {
	if !r.Agent || r.Bypass {
		return false
	}
	scope, until, ok := p.heldUntil(r.Stage, workflow.Now(p.ctx))
	if !ok {
		return false
	}
	ctx := p.ctx
	rep := AdmissionReply{RunID: r.RunID, Admission: core.AdmitWaitingLimit, Reason: core.WaitProviderLimit, Scope: scope, Until: until}
	if err := workflow.SignalExternalWorkflow(ctx, r.WorkflowID, "", SignalAdmission, rep).Get(ctx, nil); err != nil {
		workflow.GetLogger(ctx).Warn("admission not delivered", "item", r.Item, "error", err)
	}
	return true
}

// takeBypass uses up an item's one-time bypass of the hold.
func (p *projectWF) takeBypass(item string) bool {
	i := slices.Index(p.st.HoldBypass, item)
	if i < 0 {
		return false
	}
	p.st.HoldBypass = slices.Delete(p.st.HoldBypass, i, i+1)
	return true
}
