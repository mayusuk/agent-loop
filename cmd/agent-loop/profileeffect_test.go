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
	"github.com/mayusuk/agent-loop/internal/projection"
)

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
// effect" column for the keys it holds.
func TestFR12AC5_ProfileEffectsMatchTheSpec(t *testing.T) {
	spec := specEffects(t)
	for f, e := range profileEffects {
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
			if got != e.class {
				t.Errorf("%s (%s): class %q, §13 says %q", f, k, e.class, got)
			}
		}
	}
	// The paragraph names what the server reads of Stages.Command and
	// Stages.Contract, the reason they are both.
	b, _ := os.ReadFile("../../specs/TECHNICAL-SPEC.md")
	for _, s := range []string{
		"adding or removing the mint stage is a server change too",
		"`stages.address.contract` decides whether items get gate fixes",
	} {
		if !strings.Contains(string(b), s) {
			t.Errorf("§13 no longer says %q; revisit Stages.Command and Stages.Contract", s)
		}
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
	_, p, err := loadOnly(dep)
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

// TestFR15AC6_WorkerSettingsHashFollowsTheWorkerSettings (TECHNICAL-SPEC §6.4
// "Older settings", #665 D22): changing a worker or both field changes the hash
// that a worker records, changing any other field doesn't, and the same file
// gives the same hash every time.
func TestFR15AC6_WorkerSettingsHashFollowsTheWorkerSettings(t *testing.T) {
	hash := func(p *profile.Profile) string { return projection.SettingsHash(workerSettings(p)) }
	base := hash(loadEffectProfile(t))
	for range 20 {
		if got := hash(loadEffectProfile(t)); got != base {
			t.Fatalf("the same profile hashes to %s and %s", base, got)
		}
	}
	for f, e := range profileEffects {
		p := loadEffectProfile(t)
		if !mutateField(t, reflect.ValueOf(p).Elem(), strings.Split(f, ".")) {
			t.Errorf("%s: the test profile has no value to change", f)
			continue
		}
		if changed, want := hash(p) != base, e.class == effWorker || e.class == effBoth; changed != want {
			t.Errorf("%s is %q: hash changed %v, want %v", f, e.class, changed, want)
		}
	}
}
