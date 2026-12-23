package main

import (
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/mayusuk/agent-loop/internal/profile"
)

// effect is when a change to a profile setting takes effect (TECHNICAL-SPEC
// §13 "Takes effect", PRODUCT-SPEC FR-12 AC5, #523 D-a).
type effect string

const (
	// server: in the ProjectConfig, applied on server start or project
	// reload.
	effServer effect = "server"
	// worker: read by the worker, applied when the worker restarts.
	effWorker effect = "worker"
	// effBoth: read by both.
	effBoth effect = "both"
	// effNone: not a setting (where the profile was read from) or derived
	// from another field.
	effNone effect = ""
)

// fieldEffect is a profile.Profile leaf field's class and the §13 keys it
// holds.
type fieldEffect struct {
	class effect
	keys  []string
}

func eff(c effect, keys ...string) fieldEffect { return fieldEffect{class: c, keys: keys} }

// profileEffects classifies every leaf field of profile.Profile. A field
// inside a map or slice of structs is named by the path to it, without the
// map key or index (Stages.TimeLimit is every stage's time_limit).
var profileEffects = map[string]fieldEffect{
	"Path":                  eff(effNone),
	"Tracker.Adapter":       eff(effWorker, "tracker.*"),
	"Tracker.Repo":          eff(effWorker, "tracker.*"),
	"CodeHost.Adapter":      eff(effWorker, "code_host.*"),
	"CodeHost.Repo":         eff(effWorker, "code_host.*"),
	"BaseBranch":            eff(effWorker, "base_branch"),
	"BranchPrefix":          eff(effWorker, "branch_prefix"),
	"PlansDir":              eff(effWorker, "plans_dir"),
	"Types":                 eff(effBoth, "types"),
	"Priority":              eff(effServer, "priority"),
	"WIP":                   eff(effServer, "wip"),
	"MaxRounds":             eff(effServer, "max_rounds"),
	"BlockingThreshold":     eff(effServer, "blocking_threshold"),
	"AddressThreshold":      eff(effServer, "address_threshold"),
	"ResumeRounds":          eff(effServer, "resume_rounds"),
	"MaxBaseUpdates":        eff(effServer, "max_base_updates"),
	"MaxGateFixes":          eff(effServer, "max_gate_fixes"),
	"MaxGateReruns":         eff(effServer, "max_gate_reruns"),
	"MergeMethod":           eff(effWorker, "merge_method"),
	"FollowUp.Type":         eff(effWorker, "follow_up.type"),
	"FollowUp.Ready":        eff(effWorker, "follow_up.ready"),
	"Limits.DailyAgentRuns": eff(effServer, "limits.daily_agent_runs"),
	"Limits.DailySpend":     eff(effServer, "limits.daily_spend"),
	"Limits.AgentRuns":      eff(effServer, "limits.agent_runs"),
	"Limits.ProviderWait":   eff(effServer, "limits.provider_wait"),
	"TimezoneName":          eff(effServer, "timezone"),
	// Location is loaded from TimezoneName; the server sends the name.
	"Location":             eff(effNone),
	"Intervals.Supervisor": eff(effServer, "intervals.supervisor"),
	"Intervals.Poll":       eff(effServer, "intervals.poll"),
	// The server reads whether a stages.mint.command exists (mint enabled).
	"Stages.Command": eff(effBoth, "stages.<stage>.command"),
	// The server reads whether stages.address.contract allows gate fixes,
	// and stages.implement.contract and it environment fixes.
	"Stages.Contract":     eff(effBoth, "stages.<stage>.contract"),
	"Stages.Capabilities": eff(effServer, "stages.<stage>.capabilities"),
	"Stages.Runner":       eff(effWorker, "stages.<stage>.runner"),
	"Stages.Image":        eff(effWorker, "stages.<stage>.image"),
	"Stages.TimeLimit":    eff(effServer, "stages.<stage>.time_limit"),
	"Stages.Attempts":     eff(effServer, "stages.<stage>.attempts"),
	"Stages.AgentSecrets": eff(effWorker, "stages.<stage>.agent_secrets"),
	// The server reads whether there is an environment at all.
	"Environment.Dockerfile":  eff(effBoth, "environment.dockerfile"),
	"Environment.Context":     eff(effWorker, "environment.context"),
	"Environment.Check":       eff(effWorker, "environment.check"),
	"Environment.MaxFixes":    eff(effServer, "environment.max_fixes"),
	"SourceOfTruth":           eff(effBoth, "source_of_truth"),
	"Markers.Label":           eff(effWorker, "markers"),
	"Markers.Status":          eff(effWorker, "markers"),
	"Identities.Coder":        eff(effWorker, "identities"),
	"Identities.Reviewer":     eff(effWorker, "identities"),
	"Identities.Loop":         eff(effWorker, "identities"),
	"Identities.Owners.Login": eff(effWorker, "identities"),
	"Identities.Owners.ID":    eff(effWorker, "identities"),
	"Gates":                   eff(effWorker, "gates"),
	"GatesFromBase":           eff(effWorker, "gates"),
	"ManualCommentBots":       eff(effWorker, "manual_comment_bots"),
	"Egress.Allow":            eff(effWorker, "egress"),
	"Egress.Replace":          eff(effWorker, "egress"),
	"Egress.Effective":        eff(effWorker, "egress"),
	"Connectors.BuildSystems": eff(effWorker, "connectors.<name>.build_systems"),
	"Connectors.AgentSecrets": eff(effWorker, "connectors.<name>.agent_secrets"),
	"Connectors.Egress":       eff(effWorker, "connectors.<name>.egress"),
	"Connectors.Hint":         eff(effWorker, "connectors.<name>.hint"),
	"Caches":                  eff(effWorker, "caches"),
	"ReleaseApps":             eff(effWorker, "release_apps"),
}

// workerChanges names the worker and both settings whose values differ
// between two profiles, for `project reload` (TECHNICAL-SPEC §11, §13,
// #525): they apply only when the workers restart. A key inside a stage or
// connector names it (stages.implement.command); the other keys are named
// as §13 names them (work plan #525 D4). Sorted, without repeats.
func workerChanges(a, b *profile.Profile) []string {
	var out []string
	for path, e := range profileEffects {
		if e.class != effWorker && e.class != effBoth {
			continue
		}
		diffField(reflect.ValueOf(*a), reflect.ValueOf(*b), strings.Split(path, "."), "", func(name string) {
			for _, k := range e.keys {
				k = strings.NewReplacer("<stage>", name, "<name>", name).Replace(k)
				out = append(out, k)
			}
		})
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// diffField calls changed for each value at path that differs between a
// and b, with the name of the map entry it is in. A map entry one side
// doesn't have compares as its zero value, and slices of structs of other
// lengths differ.
func diffField(a, b reflect.Value, path []string, name string, changed func(name string)) {
	switch {
	case a.Kind() == reflect.Map && a.Type().Elem().Kind() == reflect.Struct:
		keys := map[string]reflect.Value{}
		for _, k := range append(a.MapKeys(), b.MapKeys()...) {
			keys[k.String()] = k
		}
		for _, n := range slices.Sorted(maps.Keys(keys)) {
			k := keys[n]
			diffField(mapValue(a, k), mapValue(b, k), path, n, changed)
		}
	case a.Kind() == reflect.Slice && a.Type().Elem().Kind() == reflect.Struct:
		if a.Len() != b.Len() {
			changed(name)
			return
		}
		for i := range a.Len() {
			diffField(a.Index(i), b.Index(i), path, name, changed)
		}
	case len(path) > 0:
		diffField(a.FieldByName(path[0]), b.FieldByName(path[0]), path[1:], name, changed)
	default:
		if !reflect.DeepEqual(a.Interface(), b.Interface()) {
			changed(name)
		}
	}
}

func mapValue(m, k reflect.Value) reflect.Value {
	if v := m.MapIndex(k); v.IsValid() {
		return v
	}
	return reflect.Zero(m.Type().Elem())
}
