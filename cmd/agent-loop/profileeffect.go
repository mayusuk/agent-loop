package main

import (
	"encoding/json"
	"fmt"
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

// workerSettings are the profile's worker and both settings (TECHNICAL-SPEC
// §13 "Takes effect"), by key: they apply only when the workers restart. A key
// inside a stage or connector names it (stages.implement.command), and the
// other keys are named as §13 names them (work plan #525 D4). A value is the
// key's fields in JSON. A field without a value is left out, so a stage that
// one profile lacks compares as an empty one.
func workerSettings(p *profile.Profile) map[string]string {
	out := map[string]string{}
	for _, path := range slices.Sorted(maps.Keys(profileEffects)) {
		e := profileEffects[path]
		if e.class != effWorker && e.class != effBoth {
			continue
		}
		fields := map[string]any{} // by the stage, connector or marker it is in
		fieldValues(reflect.ValueOf(*p), strings.Split(path, "."), "", func(name string, v any) { fields[name] = v })
		for _, name := range slices.Sorted(maps.Keys(fields)) {
			b, err := json.Marshal(fields[name])
			if err != nil {
				panic(fmt.Sprintf("profile field %s: %v", path, err)) // every leaf is plain data
			}
			for _, k := range e.keys {
				k = strings.NewReplacer("<stage>", name, "<name>", name).Replace(k)
				out[k] += fmt.Sprintf("%s %q %s\n", path, name, b)
			}
		}
	}
	return out
}

// fieldValues calls found for each value at path in v that isn't its type's
// zero value, with the name of the map entry it is in. The values at a path
// through a slice of structs are one list.
func fieldValues(v reflect.Value, path []string, name string, found func(name string, v any)) {
	switch {
	case v.Kind() == reflect.Map && v.Type().Elem().Kind() == reflect.Struct:
		for _, k := range v.MapKeys() {
			fieldValues(v.MapIndex(k), path, k.String(), found)
		}
	case v.Kind() == reflect.Slice && v.Type().Elem().Kind() == reflect.Struct:
		list := make([]any, v.Len())
		for i := range list {
			fieldValues(v.Index(i), path, name, func(_ string, v any) { list[i] = v })
		}
		if len(list) > 0 {
			found(name, list)
		}
	case len(path) > 0:
		fieldValues(v.FieldByName(path[0]), path[1:], name, found)
	case !v.IsZero():
		found(name, v.Interface())
	}
}
