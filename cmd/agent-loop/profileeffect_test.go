package main

import (
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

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
// holds. spec is the class §13 gives those keys when it differs from
// class, and why is the reason they differ.
type fieldEffect struct {
	class effect
	keys  []string
	spec  effect
	why   string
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
	"ResumeRounds":          eff(effServer, "resume_rounds"),
	"MaxBaseUpdates":        eff(effServer, "max_base_updates"),
	"MaxGateFixes":          eff(effServer, "max_gate_fixes"),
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
	"Stages.Command": {class: effBoth, keys: []string{"stages.<stage>.command"}, spec: effWorker,
		why: "§13: whether a stages.mint.command exists is a server change too (mint enabled)"},
	"Stages.Contract": {class: effBoth, keys: []string{"stages.<stage>.contract"}, spec: effWorker,
		why: "the address stage's contract decides whether items get gate fixes; PRODUCT-SPEC FR-12 AC5 wins over §13 until §13 is amended (work plan #524 D8, #545)"},
	"Stages.Capabilities":     eff(effServer, "stages.<stage>.capabilities"),
	"Stages.Runner":           eff(effWorker, "stages.<stage>.runner"),
	"Stages.Image":            eff(effWorker, "stages.<stage>.image"),
	"Stages.TimeLimit":        eff(effServer, "stages.<stage>.time_limit"),
	"Stages.Attempts":         eff(effServer, "stages.<stage>.attempts"),
	"Stages.AgentSecrets":     eff(effWorker, "stages.<stage>.agent_secrets"),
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

// profileLeaves are the leaf field paths of a type: a struct's fields, and
// the fields of the structs a map or slice holds.
func profileLeaves(t reflect.Type, prefix string) []string {
	switch t.Kind() {
	case reflect.Map, reflect.Slice:
		if t.Elem().Kind() == reflect.Struct {
			return profileLeaves(t.Elem(), prefix)
		}
	case reflect.Struct:
		var out []string
		for i := range t.NumField() {
			f := t.Field(i)
			if f.IsExported() {
				out = append(out, profileLeaves(f.Type, prefix+f.Name+".")...)
			}
		}
		return out
	}
	return []string{strings.TrimSuffix(prefix, ".")}
}

// FR-12 AC5, TECHNICAL-SPEC §13, #523, #524: every field of profile.Profile
// has a class in profileEffects, so a new setting can't be added without
// saying when it takes effect.
func TestFR12AC5_EveryProfileFieldHasAnEffect(t *testing.T) {
	leaves := profileLeaves(reflect.TypeOf(profile.Profile{}), "")
	for _, l := range leaves {
		if _, ok := profileEffects[l]; !ok {
			t.Errorf("profile field %s has no class in profileEffects: say when a change to it takes effect (TECHNICAL-SPEC §13)", l)
		}
	}
	for f := range profileEffects {
		if !slices.Contains(leaves, f) {
			t.Errorf("profileEffects names %s, which profile.Profile doesn't have", f)
		}
	}
}

// specEffects reads TECHNICAL-SPEC §13: the "Takes effect" column of the
// profile key table, by key, and the keys the paragraph after it names as
// worker keys.
func specEffects(t *testing.T) map[string]effect {
	t.Helper()
	b, err := os.ReadFile("../../specs/TECHNICAL-SPEC.md")
	if err != nil {
		t.Fatal(err)
	}
	text := string(b)
	start := strings.Index(text, "| Key | Default | Range or values | Product | Takes effect |")
	if start < 0 {
		t.Fatal("TECHNICAL-SPEC §13 has no profile key table with a Takes effect column")
	}
	rest := text[start:]
	end := strings.Index(rest, "\n\n")
	table, after := rest[:end], rest[end:]
	ticked := regexp.MustCompile("`([^`]+)`")
	out := map[string]effect{}
	for _, row := range strings.Split(table, "\n")[2:] {
		cols := strings.Split(strings.Trim(row, "|"), " | ")
		last := strings.TrimSpace(cols[len(cols)-1])
		var keys []string
		for _, m := range ticked.FindAllStringSubmatch(cols[0], -1) {
			keys = append(keys, m[1])
		}
		switch effect(last) {
		case effServer, effWorker, effBoth:
			for _, k := range keys {
				out[k] = effect(last)
			}
			continue
		}
		// A row of several sub-keys: "`a`, `b`: server. The rest: worker".
		head, tail, ok := strings.Cut(last, ": server.")
		if len(keys) != 1 || !strings.HasSuffix(keys[0], ".*") || !ok || strings.TrimSpace(tail) != "The rest: worker" {
			t.Fatalf("§13 row %q: Takes effect %q is not server, worker or both", cols[0], last)
		}
		base := strings.TrimSuffix(keys[0], "*")
		for _, m := range ticked.FindAllStringSubmatch(head, -1) {
			out[base+m[1]] = effServer
		}
		out[keys[0]] = effWorker
	}
	para, _, _ := strings.Cut(strings.TrimSpace(after), "\n")
	if !strings.HasPrefix(para, "**Takes effect**") {
		t.Fatalf("no Takes effect paragraph after the key table: %q", para)
	}
	_, listed, ok := strings.Cut(para, "The keys not listed here (")
	listed, _, ok2 := strings.Cut(listed, ") are worker keys")
	if !ok || !ok2 {
		t.Fatalf("the Takes effect paragraph doesn't list the unlisted worker keys: %q", para)
	}
	for _, m := range ticked.FindAllStringSubmatch(listed, -1) {
		k := m[1]
		if !strings.Contains(k, ".") && !strings.HasSuffix(k, "*") && k != "release_apps" {
			k = "stages.<stage>." + k // "and stages.<stage>.command, runner and contract"
		}
		if _, dup := out[k]; !dup {
			out[k] = effWorker
		}
	}
	return out
}

// FR-12 AC5, TECHNICAL-SPEC §13: each field's class matches the "Takes
// effect" column for the keys it holds; where it can't, the table says why.
func TestFR12AC5_ProfileEffectsMatchTheSpec(t *testing.T) {
	spec := specEffects(t)
	for f, e := range profileEffects {
		want := e.class
		if e.spec != effNone {
			if e.why == "" {
				t.Errorf("%s: a class that differs from §13 needs a reason", f)
			}
			want = e.spec
		}
		if e.class == effNone {
			if len(e.keys) != 0 {
				t.Errorf("%s is not a setting but names keys %v", f, e.keys)
			}
			continue
		}
		if len(e.keys) == 0 {
			t.Errorf("%s names no §13 key", f)
		}
		for _, k := range e.keys {
			got, ok := spec[k]
			if !ok {
				if base, _, cut := strings.Cut(k, "<stage>."); cut {
					got, ok = spec[base+"<stage>.*"]
				}
			}
			if !ok {
				t.Errorf("%s: §13 has no key %s", f, k)
				continue
			}
			if got != want {
				t.Errorf("%s (%s): class %q, §13 says %q", f, k, want, got)
			}
		}
	}
	// The paragraph names the mint command, the reason Stages.Command is
	// both.
	b, _ := os.ReadFile("../../specs/TECHNICAL-SPEC.md")
	if !strings.Contains(string(b), "adding or removing the mint stage is a server change too") {
		t.Error("§13 no longer says the mint stage's command is a server change; revisit Stages.Command")
	}
}

// effectProfile is a profile with a value in every field the server reads
// and in every map, so a change to any field can be seen.
const effectProfile = `
source_of_truth = ["specs/"]
types    = ["feature", "bug"]
priority = ["type:bug", "oldest"]
timezone = "Europe/Berlin"
caches   = ["GOCACHE_EXTRA"]
` + testProfile + `

[stages.mint]
command      = ["agent-loop-claude", "mint"]
contract     = "1.0"
capabilities = ["agent", "docs"]
time_limit   = "1h"
attempts     = 2

[stages.merge]
time_limit = "1h"
attempts   = 2

[connectors.buildkite]
build_systems = ["buildkite"]
agent_secrets = ["BUILDKITE_API_TOKEN"]
egress        = ["api.buildkite.com"]
hint          = "Read the Buildkite log."
`

func loadEffectProfile(t *testing.T) *profile.Profile {
	t.Helper()
	prof := strings.Replace(effectProfile, "[stages.address]\ncommand  = [\"agent-loop-claude\", \"address\"]\ncontract = \"1.0\"",
		"[stages.address]\ncommand  = [\"agent-loop-claude\", \"address\"]\ncontract = \"1.1\"", 1)
	dep, err := profile.LoadDeployment(writeDeployment(t, map[string]string{"widgets": prof}))
	if err != nil {
		t.Fatal(err)
	}
	_, p, err := onlyProject(dep)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// mutateField changes the leaf at path inside v, in every map value and
// slice element on the way. It reports whether it found a value to change.
func mutateField(t *testing.T, v reflect.Value, path []string) bool {
	t.Helper()
	switch {
	case v.Kind() == reflect.Map && v.Type().Elem().Kind() == reflect.Struct:
		found := false
		for _, k := range v.MapKeys() {
			e := reflect.New(v.Type().Elem()).Elem()
			e.Set(v.MapIndex(k))
			if mutateField(t, e, path) {
				found = true
			}
			v.SetMapIndex(k, e)
		}
		return found
	case v.Kind() == reflect.Slice && v.Type().Elem().Kind() == reflect.Struct:
		found := false
		for i := range v.Len() {
			if mutateField(t, v.Index(i), path) {
				found = true
			}
		}
		return found
	case len(path) > 0:
		return mutateField(t, v.FieldByName(path[0]), path[1:])
	}
	switch v.Kind() {
	case reflect.Bool:
		v.SetBool(!v.Bool())
	case reflect.Int, reflect.Int64:
		v.SetInt(v.Int() + 1)
	case reflect.Float64:
		v.SetFloat(v.Float() + 1)
	case reflect.String:
		v.SetString(v.String() + "x")
	case reflect.Slice:
		// Emptying a list, or filling an empty one, is the change that
		// turns a feature on or off (mint enabled).
		if v.Len() > 0 {
			v.Set(reflect.Zero(v.Type()))
		} else {
			e := reflect.New(v.Type().Elem()).Elem()
			if e.Kind() == reflect.String {
				e.SetString("x")
			} else {
				e.SetInt(1)
			}
			v.Set(reflect.Append(v, e))
		}
	case reflect.Map:
		v.Set(reflect.Zero(v.Type()))
	case reflect.Pointer:
		v.Set(reflect.ValueOf(time.FixedZone("changed", 3600)))
	default:
		t.Fatalf("no change for %s", v.Type())
	}
	return true
}

// FR-12 AC5, #523 D-a, TECHNICAL-SPEC §6.2: changing a server or both
// field changes the ProjectConfig the server sends the project, and
// changing a worker field (or one that isn't a setting) doesn't. So the
// classes in profileEffects are what the server really reads.
func TestFR12AC5_ServerFieldsAreInTheProjectConfig(t *testing.T) {
	base := projectConfig("widgets", loadEffectProfile(t))
	for f, e := range profileEffects {
		p := loadEffectProfile(t)
		if !mutateField(t, reflect.ValueOf(p).Elem(), strings.Split(f, ".")) {
			t.Errorf("%s: the test profile has no value to change", f)
			continue
		}
		changed := !reflect.DeepEqual(projectConfig("widgets", p), base)
		switch e.class {
		case effServer, effBoth:
			if !changed {
				t.Errorf("%s is %s, but changing it doesn't change the project config", f, e.class)
			}
		default:
			if changed {
				t.Errorf("%s is %q, but changing it changes the project config", f, e.class)
			}
		}
	}
}
