package workflows

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"time"

	"go.temporal.io/sdk/workflow"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/internal/core"
)

// configSignalVersion guards the project's config signal (TECHNICAL-SPEC
// §6.2 "Profile changes", work plan #524 D2). A run whose history has a
// config signal but no version marker was recorded by code that ignored
// the signal, and ignores it again on replay.
const configSignalVersion = "project-config-signal"

// limitRaiseVersion guards the wake of a raised daily limit (TECHNICAL-SPEC
// §6.5, work plan #532). It is asked only when a config would wake items,
// so a run with no such config records no marker; a run recorded before
// the change took the raise without waking anyone, and does so again on
// replay.
const limitRaiseVersion = "project-config-raises-daily-limit"

// configSignal takes a config signal: it reports whether the run took it.
// The version check is made at the first signal, not at the start of the
// run, so a run that started on the code before the change takes the
// signal at once (work plan #524 D2).
func (p *projectWF) configSignal(s ConfigSignal) bool {
	if workflow.GetVersion(p.ctx, configSignalVersion, workflow.DefaultVersion, 1) < 1 {
		workflow.GetLogger(p.ctx).Warn("config signal ignored by a run recorded before the project took it")
		return false
	}
	return p.applyConfig(s.Config)
}

// applyConfig replaces the project's config (TECHNICAL-SPEC §6.2, #523
// D-a, D-b). Items, mints and materialise runs started from now on take
// their settings from it; running ones keep the settings they started
// with. A config whose time zone doesn't load is refused whole (work plan
// #524 D4). A raised agent-run limit gives waiting stages a slot at once
// (D6), and a raised daily limit wakes the items waiting for it (§6.5,
// work plan #532).
func (p *projectWF) applyConfig(c ProjectConfig) bool {
	log := workflow.GetLogger(p.ctx)
	old := p.cfg
	wasReached := p.limitReached(workflow.Now(p.ctx))
	changed := ConfigChanges(old, c)
	if c.Timezone != old.Timezone || c.ClockOffset != old.ClockOffset {
		loc, err := location(c.Timezone)
		if err != nil {
			log.Error("config refused: bad time zone", "timezone", c.Timezone, "error", err)
			return false
		}
		p.loc = core.DayLocation(loc, c.ClockOffset, workflow.Now(p.ctx))
	}
	p.cfg = c
	p.tookConfig(workflow.Now(p.ctx))
	log.Info("config applied", "changed", changed)
	if c.AgentRuns != old.AgentRuns {
		p.askSlot()
	}
	if (c.DailyRuns != old.DailyRuns || c.DailySpend != old.DailySpend) && wasReached &&
		!p.limitReached(workflow.Now(p.ctx)) && len(p.st.Waiting) > 0 &&
		workflow.GetVersion(p.ctx, limitRaiseVersion, workflow.DefaultVersion, 1) >= 1 {
		p.wakeWaiting(MustSignal(core.DailyLimitRaised{At: core.At{Time: workflow.Now(p.ctx)}}))
	}
	return true
}

// ConfigHash is the first 12 hex digits of the SHA-256 of the config's
// JSON, as the server sends it (TECHNICAL-SPEC §10, work plan #532 D4).
func ConfigHash(c ProjectConfig) string {
	b, err := json.Marshal(c)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])[:12]
}

// tookConfig records the running config's hash, and at is when it was
// taken, unless the project already runs with that config: a continue-as-
// new, a restart or a config signal with the same settings keeps the time
// (work plan #532 D4). It writes only the state, so it needs no version.
func (p *projectWF) tookConfig(at time.Time) {
	if h := ConfigHash(p.cfg); h != p.st.ConfigHash {
		p.st.ConfigHash, p.st.ConfigApplied = h, at
	}
}

// ConfigChanges names the profile keys whose values differ between two
// project configs (TECHNICAL-SPEC §6.2, §13), sorted. The project logs
// them when it takes a config.
func ConfigChanges(a, b ProjectConfig) []string {
	var out []string
	add := func(changed bool, key string) {
		if changed {
			out = append(out, key)
		}
	}
	add(a.Name != b.Name || a.Item.Project != b.Item.Project, "project")
	add(!slices.Equal(a.Pick.Types, b.Pick.Types), "types")
	add(!slices.Equal(a.Pick.Priority, b.Pick.Priority), "priority")
	add(a.Pick.WIP != b.Pick.WIP, "wip")
	add(a.DailyRuns != b.DailyRuns, "limits.daily_agent_runs")
	add(a.DailySpend != b.DailySpend, "limits.daily_spend")
	add(a.AgentRuns != b.AgentRuns, "limits.agent_runs")
	add(a.Timezone != b.Timezone, "timezone")
	add(a.ClockOffset != b.ClockOffset, "live test clock")
	add(a.PollInterval != b.PollInterval || a.Item.PollInterval != b.Item.PollInterval, "intervals.poll")
	add(a.SupervisorInterval != b.SupervisorInterval || a.Item.SupervisorInterval != b.Item.SupervisorInterval, "intervals.supervisor")
	add(a.MintEnabled != b.MintEnabled, "source_of_truth or stages.mint.command")
	add(a.Item.EventLimit != b.Item.EventLimit, "item event limit")
	pa, pb := a.Item.Policy, b.Item.Policy
	add(pa.MaxRounds != pb.MaxRounds, "max_rounds")
	add(pa.ResumeRounds != pb.ResumeRounds, "resume_rounds")
	add(pa.BlockingThreshold != pb.BlockingThreshold, "blocking_threshold")
	add(pa.AddressThreshold != pb.AddressThreshold, "address_threshold")
	add(pa.MaxBaseUpdates != pb.MaxBaseUpdates, "max_base_updates")
	add(pa.MaxGateFixes != pb.MaxGateFixes, "max_gate_fixes")
	add(pa.MaxGateReruns != pb.MaxGateReruns, "max_gate_reruns")
	add(pa.NoGateFixes != pb.NoGateFixes, "stages.address.contract")
	add(pa.Environment != pb.Environment, "environment.dockerfile")
	add(pa.MaxEnvironmentFixes != pb.MaxEnvironmentFixes, "environment.max_fixes")
	for _, st := range slices.Concat(pa.EnvironmentFixStages, pb.EnvironmentFixStages) {
		add(slices.Contains(pa.EnvironmentFixStages, st) != slices.Contains(pb.EnvironmentFixStages, st), "stages."+string(st)+".contract")
	}
	add(pa.ProviderWait != pb.ProviderWait, "limits.provider_wait")
	add(pa.NoGateCheck != pb.NoGateCheck, "gate check before review")
	add(pa.NoPushCheck != pb.NoPushCheck, "environment check of a coder's push")
	add(pa.OldFixCount != pb.OldFixCount, "count of a fix that a limit stops")
	for _, st := range stageUnion(pa.Stages, pb.Stages) {
		la, lb := pa.Stages[st], pb.Stages[st]
		add(la.TimeLimit != lb.TimeLimit, "stages."+string(st)+".time_limit")
		add(la.Attempts != lb.Attempts, "stages."+string(st)+".attempts")
	}
	for _, st := range stageUnion(a.Item.StageCaps, b.Item.StageCaps) {
		add(!slices.Equal(a.Item.StageCaps[st], b.Item.StageCaps[st]), "stages."+string(st)+".capabilities")
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// stageUnion is the stages either map has, sorted.
func stageUnion[V any](a, b map[contract.Stage]V) []contract.Stage {
	var out []contract.Stage
	for st := range a {
		out = append(out, st)
	}
	for st := range b {
		out = append(out, st)
	}
	slices.Sort(out)
	return slices.Compact(out)
}
