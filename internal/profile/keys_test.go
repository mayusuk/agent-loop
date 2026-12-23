package profile

import (
	"encoding/json"
	"strings"
	"testing"
)

// TestD3_FloatOwnerIDIsRejected is review R1: a whole-number float id used to
// pass the schema and load with an empty ID.
func TestD3_FloatOwnerIDIsRejected(t *testing.T) {
	for _, owners := range []string{
		`[{ login = "a", id = 1234567.0 }]`,
		`[{ login = "a", id = 1.5 }]`,
	} {
		t.Run(owners, func(t *testing.T) {
			src := strings.Replace(minimalTables, `owners   = [{ login = "mayur-github-login", id = 1234567 }]`, "owners = "+owners, 1)
			_, err := parseProfile(testFile, []byte(src), nil)
			wantProblem(t, err, testFile, "identities.owners[0].id", "whole number")
			if n := len(problemsOf(t, err)); n != 1 {
				t.Errorf("got %d problems, want 1:\n%v", n, err)
			}
		})
	}
}

// TestD17_FloatInIntegerKeyNamesTheKey is review R2: a float where a whole
// number belongs is a problem at its own key, in the file: key: message form.
func TestD17_FloatInIntegerKeyNamesTheKey(t *testing.T) {
	cases := []struct{ top, extra, key, msg string }{
		{"wip = 2.0", "", "wip", "must be a whole number"},
		{"wip = 2.5", "", "wip", "must be a whole number"},
		{"release_apps = [1.0]", "", "release_apps[0]", "must be a whole number"},
		{"", "[stages.merge]\nattempts = 2.0", "stages.merge.attempts", "must be a whole number"},
		{"", "[limits]\ndaily_agent_runs = 20.0", "limits.daily_agent_runs", "FR-16 AC3"},
	}
	for _, c := range cases {
		t.Run(c.top+c.extra, func(t *testing.T) {
			_, err := load(t, c.top, c.extra+"\n")
			wantProblem(t, err, testFile, c.key, c.msg)
			if n := len(problemsOf(t, err)); n != 1 {
				t.Errorf("got %d problems, want 1:\n%v", n, err)
			}
		})
	}
	// daily_spend is the one number that may have a fraction.
	if p := mustLoad(t, "", "[limits]\ndaily_spend = 2.0\n"); p.Limits.DailySpend != 2 {
		t.Errorf("daily_spend = %v", p.Limits.DailySpend)
	}
}

// TestD17_NumericProjectNameIsAKeyNotAnIndex is review R5.
func TestD17_NumericProjectNameIsAKeyNotAnIndex(t *testing.T) {
	path := writeDeployment(t, "[projects.\"2024\"]\n")
	_, err := LoadDeployment(path)
	wantProblem(t, err, path, "projects.2024.profile", "required")
}

// A float in an array of tables ([[identities.owners]]) is caught too.
func TestD3_FloatOwnerIDInArrayOfTables(t *testing.T) {
	src := strings.Replace(minimalTables, `owners   = [{ login = "mayur-github-login", id = 1234567 }]`, "", 1) +
		"\n[[identities.owners]]\nlogin = \"a\"\nid = 7.0\n"
	_, err := parseProfile(testFile, []byte(src), nil)
	wantProblem(t, err, testFile, "identities.owners[0].id", "whole number")
}

// An id of a type the schema already rejects is still never stored empty.
func TestD3_OwnerIDOfAnotherTypeIsAProblem(t *testing.T) {
	ps := &problems{file: testFile}
	identities(rawIdentities{Coder: "a", Reviewer: "b", Loop: "c", Owners: []rawOwner{{Login: "x", ID: 1.0}}}, ps)
	wantProblem(t, ps.err(), testFile, "identities.owners[0].id", "positive whole number or a non-empty string")
}

func TestKeyPath(t *testing.T) {
	inst := map[string]any{
		"projects": map[string]any{"2024": map[string]any{}},
		"types":    []any{"a"},
		"wip":      2,
	}
	cases := []struct {
		tokens []string
		want   string
	}{
		{[]string{"projects", "2024", "profile"}, "projects.2024.profile"},
		{[]string{"types", "0"}, "types[0]"},
		{[]string{"types", "5", "x"}, "types[5].x"},
		{[]string{"wip", "x"}, "wip.x"},
		{nil, ""},
	}
	for _, c := range cases {
		if got := keyPath(inst, c.tokens); got != c.want {
			t.Errorf("keyPath(%v) = %q, want %q", c.tokens, got, c.want)
		}
	}
}

// TestD17_FloatKeepsTheSchemaTypeError is review R6 (#36): only a key that
// wants an integer says "must be a whole number"; any other key keeps the
// schema's type error.
func TestD17_FloatKeepsTheSchemaTypeError(t *testing.T) {
	cases := []struct{ top, extra, key, msg string }{
		{`timezone = 1.5`, "", "timezone", "got number, want string"},
		{`timezone = 2.0`, "", "timezone", "got number, want string"},
		{"", "[follow_up]\nready = 1.0", "follow_up.ready", "got number, want boolean"},
		{`merge_method = 1.0`, "", "merge_method", "must be one of"},
		{`release_apps = [1.5]`, "", "release_apps[0]", "must be a whole number"},
	}
	for _, c := range cases {
		t.Run(c.top+c.extra, func(t *testing.T) {
			_, err := load(t, c.top, c.extra+"\n")
			wantProblem(t, err, testFile, c.key, c.msg)
			ps := problemsOf(t, err)
			if len(ps) != 1 {
				t.Errorf("got %d problems, want 1:\n%v", len(ps), err)
			}
			if c.msg != "must be a whole number" && strings.Contains(err.Error(), "whole number") {
				t.Errorf("non-integer key reported as whole number:\n%v", err)
			}
		})
	}
}

// TestD17_OneProblemPerBadFloat is review R7 (#36): a rejected float adds no
// problem at its parent, and none under a key that is already a problem.
func TestD17_OneProblemPerBadFloat(t *testing.T) {
	cases := []struct {
		top, extra string
		want       []Problem
	}{
		{`release_apps = [1.0, 2.0]`, "", []Problem{
			{File: testFile, Key: "release_apps[0]", Message: "must be a whole number"},
			{File: testFile, Key: "release_apps[1]", Message: "must be a whole number"},
		}},
		{`release_apps = [1.0, 1.5]`, "", []Problem{
			{File: testFile, Key: "release_apps[0]", Message: "must be a whole number"},
			{File: testFile, Key: "release_apps[1]", Message: "must be a whole number"},
		}},
		{`release_apps = [inf, inf]`, "", []Problem{
			{File: testFile, Key: "release_apps[0]", Message: "must be a finite number"},
			{File: testFile, Key: "release_apps[1]", Message: "must be a finite number"},
		}},
		{`bogus = 1.5`, "", []Problem{{File: testFile, Key: "bogus", Message: "unknown key"}}},
		{`bogus = { a = 1.0 }`, "", []Problem{{File: testFile, Key: "bogus", Message: "unknown key"}}},
		{`bogus = nan`, "", []Problem{{File: testFile, Key: "bogus", Message: "unknown key"}}},
		{"", "[follow_up]\nready = inf", []Problem{{File: testFile, Key: "follow_up.ready", Message: "must be a finite number"}}},
		{"", "[limits]\ndaily_spend = inf", []Problem{{File: testFile, Key: "limits.daily_spend", Message: "must be a finite number"}}},
	}
	for _, c := range cases {
		t.Run(c.top+c.extra, func(t *testing.T) {
			_, err := load(t, c.top, c.extra+"\n")
			got := problemsOf(t, err)
			if len(got) != len(c.want) {
				t.Fatalf("got %d problems, want %d:\n%v", len(got), len(c.want), err)
			}
			for i := range got {
				if got[i] != c.want[i] {
					t.Errorf("problem %d = %v, want %v", i, got[i], c.want[i])
				}
			}
		})
	}
}

// A float in the deployment file, which has no overrides, follows the same
// rules.
// TestD17_HugeWholeFloatStillFails is review R2 on #85: a whole float too
// large to hold a fraction (notWhole's fallback) still fails the integer
// check, and still gets the schema's type error elsewhere.
func TestD17_HugeWholeFloatStillFails(t *testing.T) {
	cases := []struct{ top, key, msg string }{
		{`wip = 1e300`, "wip", "must be a whole number"},
		{`wip = -1e300`, "wip", "must be a whole number"},
		{`release_apps = [1e300]`, "release_apps[0]", "must be a whole number"},
		{`timezone = 1e300`, "timezone", "got number, want string"},
	}
	for _, c := range cases {
		t.Run(c.top, func(t *testing.T) {
			_, err := load(t, c.top, "\n")
			got := problemsOf(t, err)
			want := Problem{File: testFile, Key: c.key, Message: c.msg}
			if len(got) != 1 || got[0] != want {
				t.Errorf("got:\n%v\nwant exactly %v", err, want)
			}
		})
	}
}

// TestD17_FloatKeepsRealDuplicates is review R1 on #85: a float in a list
// doesn't hide a real duplicate between its other items, and two floats never
// read as equal to each other or to another item.
func TestD17_FloatKeepsRealDuplicates(t *testing.T) {
	cases := []struct {
		top  string
		want []string // keys with a problem, in order
	}{
		{`release_apps = [1, 1, 1.5]`, []string{"release_apps", "release_apps[2]"}},
		{`release_apps = [1.5, 1, 1]`, []string{"release_apps", "release_apps[0]"}},
		{`release_apps = [1.5, 1.5, 2, 2]`, []string{"release_apps", "release_apps[0]", "release_apps[1]"}},
		{`release_apps = [inf, nan, 1e300, 1e300, 3, 3]`, []string{"release_apps", "release_apps[0]", "release_apps[1]", "release_apps[2]", "release_apps[3]"}},
		{`release_apps = [2.0, 2.5, 3.0]`, []string{"release_apps[0]", "release_apps[1]", "release_apps[2]"}},
	}
	for _, c := range cases {
		t.Run(c.top, func(t *testing.T) {
			_, err := load(t, c.top, "\n")
			got := problemsOf(t, err)
			var keys []string
			for _, p := range got {
				keys = append(keys, p.Key)
			}
			if strings.Join(keys, " ") != strings.Join(c.want, " ") {
				t.Fatalf("problem keys = %v, want %v:\n%v", keys, c.want, err)
			}
			if len(c.want) > 0 && c.want[0] == "release_apps" && !strings.Contains(got[0].Message, "equal") {
				t.Errorf("release_apps problem = %q, want a duplicate", got[0].Message)
			}
		})
	}
}

func TestD17_DeploymentFloatProblems(t *testing.T) {
	path := writeDeployment(t, "bogus = 1.0\n")
	_, err := LoadDeployment(path)
	if ps := problemsOf(t, err); len(ps) != 1 || ps[0].Message != "unknown key" {
		t.Errorf("got:\n%v", err)
	}
}

// TestD17_NestedFloatListsNotDuplicate is #86: a float placeholder inside a
// nested list never makes two distinct items look equal, and a real
// duplicate among nested items with no float is still reported, even when
// the schema first pairs two items with floats in them (review R1, R2 on #88).
func TestD17_NestedFloatListsNotDuplicate(t *testing.T) {
	cases := []struct {
		top string
		dup string // the one duplicate problem expected, or ""
	}{
		{`release_apps = [[1.0], [1.5]]`, ""},
		{`release_apps = [[1.0], [1.0]]`, ""},
		{`release_apps = [{a = 1.0}, {a = 1.5}]`, ""},
		{`release_apps = [[[2.0]], [[2.5]]]`, ""},
		{`release_apps = [[1], [1]]`, "items at 0 and 1 are equal"},
		{`release_apps = [[1.0], [1.5], [3], [3]]`, "items at 2 and 3 are equal"},
		{`release_apps = [[1.0], [3], [1.5], [3]]`, "items at 1 and 3 are equal"},
		{`release_apps = [[3], [1.0], [3]]`, "items at 0 and 2 are equal"},
		{`release_apps = [{a = 1.0}, {a = 1.5}, {a = 2}, {a = 2}]`, "items at 2 and 3 are equal"},
		{`release_apps = [[1.0], [1.5], [3], [4]]`, ""},
	}
	for _, c := range cases {
		t.Run(c.top, func(t *testing.T) {
			_, err := load(t, c.top, "\n")
			got := problemsOf(t, err)
			if len(got) == 0 {
				t.Fatalf("got no problems, want type errors")
			}
			var dups []string
			for _, p := range got {
				if strings.Contains(p.Message, "equal") {
					if p.Key != "release_apps" {
						t.Errorf("duplicate at %q, want release_apps", p.Key)
					}
					dups = append(dups, p.Message)
				}
			}
			switch {
			case c.dup == "" && len(dups) != 0:
				t.Errorf("got duplicates %q, want none:\n%v", dups, err)
			case c.dup != "" && (len(dups) != 1 || dups[0] != c.dup):
				t.Errorf("got duplicates %q, want only %q:\n%v", dups, c.dup, err)
			}
		})
	}
}

// TestD17_FloatFreeDuplicateCompare covers the Go duplicate check behind
// review R1 on #88: it compares the way the schema's uniqueItems does.
func TestD17_FloatFreeDuplicateCompare(t *testing.T) {
	n := func(s string) json.Number { return json.Number(s) }
	same := []struct{ a, b any }{
		{n("3"), n("3.0")},
		{"x", "x"},
		{true, true},
		{nil, nil},
		{[]any{n("1"), "a"}, []any{n("1"), "a"}},
		{map[string]any{"a": n("2")}, map[string]any{"a": n("2")}},
	}
	for _, c := range same {
		if !sameValue(c.a, c.b) {
			t.Errorf("sameValue(%v, %v) = false, want true", c.a, c.b)
		}
	}
	differ := []struct{ a, b any }{
		{n("3"), n("4")},
		{n("3"), "3"},
		{"x", "y"},
		{true, false},
		{nil, false},
		{[]any{n("1")}, []any{n("1"), n("2")}},
		{[]any{n("1")}, []any{n("2")}},
		{[]any{n("1")}, map[string]any{}},
		{map[string]any{"a": n("2")}, map[string]any{"b": n("2")}},
		{map[string]any{"a": n("2")}, map[string]any{"a": n("3")}},
		{map[string]any{}, []any{}},
		{float64(1), float64(1)}, // the instance never holds a bare float
	}
	for _, c := range differ {
		if sameValue(c.a, c.b) {
			t.Errorf("sameValue(%v, %v) = true, want false", c.a, c.b)
		}
	}

	inst := map[string]any{"l": []any{[]any{n("1")}, map[string]any{"k": n("2")}}}
	for _, c := range []struct {
		tokens []string
		want   any
	}{
		{[]string{"l", "1", "k"}, n("2")},
		{[]string{"l", "x"}, nil},
		{[]string{"l", "9"}, nil},
		{[]string{"l", "-1"}, nil},
		{[]string{"l", "1", "k", "z"}, nil},
		{[]string{"nope"}, nil},
	} {
		if got := valueAt(inst, c.tokens); !sameValue(got, c.want) {
			t.Errorf("valueAt(%v) = %v, want %v", c.tokens, got, c.want)
		}
	}

	if got, ok := valueAt(inst, nil).(map[string]any); !ok || len(got) != 1 {
		t.Errorf("valueAt(nil) = %v, want the instance", got)
	}

	floats := map[string]floatKind{"l[0][0]": floatNotAllowed}
	list := []any{[]any{n("1")}, []any{n("1")}, n("5"), n("5")}
	if d, ok := floatFreeDuplicate(list, "l", floats); !ok || d != [2]int{2, 3} {
		t.Errorf("floatFreeDuplicate = %v, %v; want [2 3], true", d, ok)
	}
	if _, ok := floatFreeDuplicate("not a list", "l", floats); ok {
		t.Error("floatFreeDuplicate on a non-list found a duplicate")
	}
}
