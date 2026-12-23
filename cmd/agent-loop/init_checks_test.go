package main

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/mayusuk/agent-loop/internal/adapters/github"
	"github.com/mayusuk/agent-loop/internal/adapters/github/githubtest"
)

const offerChecks = `+ create ruleset "agent-loop: required checks"`

// newChecksEnv is a project that init has set up, on a base branch with no
// required checks. gates is the profile's top-level gates line, or "".
func newChecksEnv(t *testing.T, gates string) *initEnv {
	t.Helper()
	e := newInitEnv(t)
	e.srv.RequireNoChecks()
	if code, out, errOut := e.run(t, "", "--yes"); code != 0 || strings.Contains(out, offerChecks) {
		t.Fatalf("setup: code %d\n%s\n%s", code, out, errOut)
	}
	p := filepath.Join(e.repo, ".agent-loop.toml")
	text, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, append([]byte(gates+"\n"), text...), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, g := range []string{"build", "test"} {
		e.srv.AddCheckRun(e.srv.Branch("main"), g, "completed", "success")
	}
	return e
}

// checksRulesets are the stub's rulesets that hold required checks.
func checksRulesets(srv *githubtest.Server) []githubtest.Ruleset {
	var out []githubtest.Ruleset
	for _, rs := range srv.Rulesets() {
		if slices.Contains(rs.Rules, "required_status_checks") {
			out = append(out, rs)
		}
	}
	return out
}

// TestFR1AC5_RequiredChecksOfferAccepted: on "y", init creates one separate
// ruleset with the profile's gates and "up to date", which only repository
// admins bypass; validate is then clean, and a rerun changes nothing.
func TestFR1AC5_RequiredChecksOfferAccepted(t *testing.T) {
	for name, args := range map[string][]string{"Asked": nil, "Yes": {"--yes"}} {
		t.Run(name, func(t *testing.T) {
			e := newChecksEnv(t, `gates = ["test", "build"]`)
			from := len(e.srv.Requests())
			code, out, errOut := e.run(t, "y\n", args...)
			if code != 0 || errOut != "" {
				t.Fatalf("code %d\n%s\n%s", code, out, errOut)
			}
			if w := writes(e.srv, from); len(w) != 1 || !strings.HasPrefix(w[0], "POST ") || !strings.HasSuffix(w[0], "/rulesets") {
				t.Errorf("writes %v", w)
			}
			got := checksRulesets(e.srv)
			if len(got) != 1 {
				t.Fatalf("rulesets %+v", got)
			}
			rs := got[0]
			if rs.Name != github.RulesetNameChecks || rs.Target != "branch" || rs.Enforcement != "active" ||
				!slices.Equal(rs.Include, []string{"refs/heads/main"}) || !slices.Equal(rs.Rules, []string{"required_status_checks"}) {
				t.Errorf("ruleset %+v", rs)
			}
			// Nobody bypasses it on the loop's behalf.
			if !reflect.DeepEqual(rs.Bypass, []githubtest.Bypass{{Type: "RepositoryRole", ID: githubtest.AdminRole}}) {
				t.Errorf("bypass %+v", rs.Bypass)
			}
			want := map[string]any{"strict_required_status_checks_policy": true,
				"required_status_checks": []any{map[string]any{"context": "test"}, map[string]any{"context": "build"}}}
			if !reflect.DeepEqual(rs.Params["required_status_checks"], want) {
				t.Errorf("params %v", rs.Params)
			}
			if !strings.Contains(out, "required checks on main: build, test") || strings.Contains(out, "required_checks_missing") ||
				strings.Contains(out, "up_to_date_not_required") || strings.Contains(out, "ruleset_") {
				t.Errorf("output\n%s", out)
			}

			from = len(e.srv.Requests())
			code, out, _ = e.run(t, "", "--yes")
			if w := writes(e.srv, from); code != 0 || len(w) != 0 || strings.Contains(out, "   + ") {
				t.Errorf("rerun: code %d, writes %v\n%s", code, w, out)
			}
		})
	}
}

// TestFR1AC5_RequiredChecksOfferNotTaken: "n", no input (a non-interactive
// run without --yes) and --check write nothing to GitHub.
func TestFR1AC5_RequiredChecksOfferNotTaken(t *testing.T) {
	for _, tc := range []struct {
		name, input string
		args        []string
		says        string
	}{
		{"No", "n\n", nil, "1 were skipped"},
		{"NoInput", "", nil, "1 were skipped"},
		{"Check", "", []string{"--check"}, "1 change(s) to make"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newChecksEnv(t, `gates = ["test"]`)
			from := len(e.srv.Requests())
			code, out, _ := e.run(t, tc.input, tc.args...)
			if code != 1 || !strings.Contains(out, offerChecks) || !strings.Contains(out, tc.says) || !strings.Contains(out, "required_checks_missing") {
				t.Errorf("code %d\n%s", code, out)
			}
			// Step 7 doesn't say that merges wait only on review: the loop
			// waits for the gates.
			if !strings.Contains(out, "GitHub doesn't hold merges to any check") || !strings.Contains(out, "the loop waits for the profile's gates: test") ||
				strings.Contains(out, "merges wait only on review") {
				t.Errorf("step 7 in\n%s", out)
			}
			if w := writes(e.srv, from); len(w) != 0 {
				t.Errorf("writes %v", w)
			}
		})
	}
}

// TestFR1AC5_RequiredChecksNotOffered: there is no offer, and no write even
// with --yes, when the profile has no gates, when the base branch already
// requires a check (even one that isn't a gate), or when a ruleset of the
// offer's name exists that the owner turned off. The checks can come from
// classic protection too.
func TestFR1AC5_RequiredChecksNotOffered(t *testing.T) {
	add := func(name, enforcement string) func(*initEnv) {
		return func(e *initEnv) {
			e.srv.AddRuleset(githubtest.Ruleset{Name: name, Target: "branch", Enforcement: enforcement, Include: []string{"refs/heads/main"},
				Rules: []string{"required_status_checks"}, Params: map[string]map[string]any{"required_status_checks": {
					"strict_required_status_checks_policy": true, "required_status_checks": []any{map[string]any{"context": "lint"}}}}})
		}
	}
	none := func(*initEnv) {}
	for _, tc := range []struct {
		name, gates string
		setup       func(*initEnv)
		says        string
	}{
		{"GatesUnset", "", none, "merges wait only on review"},
		{"GatesEmpty", "gates = []", none, "merges wait only on review"},
		{"OwnersRuleset", `gates = ["test"]`, add("ci", "active"), "required checks on main: lint"},
		{"ClassicProtection", `gates = ["test"]`, func(e *initEnv) {
			e.srv.RequireClassicChecks("lint")
			e.srv.RequireUpToDate(true)
		}, "required checks on main: lint"},
		{"OwnRulesetEdited", `gates = ["test"]`, add(github.RulesetNameChecks, "active"), "required checks on main: lint"},
		{"OwnRulesetTurnedOff", `gates = ["test"]`, add(github.RulesetNameChecks, "disabled"), "exists (enforcement: disabled) but requires no check"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newChecksEnv(t, tc.gates)
			tc.setup(e)
			before := e.srv.Rulesets()
			from := len(e.srv.Requests())
			_, out, errOut := e.run(t, "", "--yes")
			if strings.Contains(out, offerChecks) || !strings.Contains(out, tc.says) || errOut != "" {
				t.Errorf("output\n%s\n%s", out, errOut)
			}
			if w := writes(e.srv, from); len(w) != 0 || !reflect.DeepEqual(before, e.srv.Rulesets()) {
				t.Errorf("writes %v", w)
			}
		})
	}
}

// TestFR1AC5_RequiredChecksRefused: when GitHub refuses the ruleset, for a
// missing permission or an invalid check, init reports the failed step,
// goes on to validate and exits 1. The next run offers it again.
func TestFR1AC5_RequiredChecksRefused(t *testing.T) {
	for name, status := range map[string]int{"Forbidden": 403, "Invalid": 422} {
		t.Run(name, func(t *testing.T) {
			e := newChecksEnv(t, `gates = ["test"]`)
			e.srv.Fail("POST", `/rulesets$`, status, nil, `{"message":"refused"}`, 1)
			code, out, _ := e.run(t, "y\n")
			if code != 1 || !strings.Contains(out, `error: create ruleset "agent-loop: required checks"`) ||
				!strings.Contains(out, "1 step(s) failed") || !strings.Contains(out, "required_checks_missing") {
				t.Errorf("code %d\n%s", code, out)
			}
			if got := checksRulesets(e.srv); len(got) != 0 {
				t.Errorf("rulesets %+v", got)
			}
			if code, out, _ = e.run(t, "y\n"); code != 0 || len(checksRulesets(e.srv)) != 1 {
				t.Errorf("next run: code %d\n%s", code, out)
			}
		})
	}
}

// TestFR1AC5_RequiredChecksWarnsAboutUnseenGates: a gate that the base tip
// has never reported is named before the question, since requiring a
// misspelt check blocks every merge.
func TestFR1AC5_RequiredChecksWarnsAboutUnseenGates(t *testing.T) {
	e := newChecksEnv(t, `gates = ["test", "biuld"]`)
	_, out, _ := e.run(t, "n\n")
	warn, offer := strings.Index(out, "no check run or status on the tip of main or its latest pull requests is named biuld:"), strings.Index(out, offerChecks)
	if warn < 0 || offer < warn {
		t.Errorf("warning at %d, offer at %d\n%s", warn, offer, out)
	}
}

// TestFR1AC5_RequiredChecksYesWithUnseenGate: --yes requires a gate nobody
// has seen, after naming it, and validate goes on warning about it, in that
// run and the next (work plan #612 D4, D9).
func TestFR1AC5_RequiredChecksYesWithUnseenGate(t *testing.T) {
	e := newChecksEnv(t, `gates = ["test", "biuld"]`)
	_, out, errOut := e.run(t, "", "--yes")
	if !strings.Contains(out, "is named biuld:") || errOut != "" {
		t.Errorf("output\n%s\n%s", out, errOut)
	}
	got := checksRulesets(e.srv)
	if len(got) != 1 {
		t.Fatalf("rulesets %+v", got)
	}
	want := []any{map[string]any{"context": "test"}, map[string]any{"context": "biuld"}}
	if !reflect.DeepEqual(got[0].Params["required_status_checks"]["required_status_checks"], want) {
		t.Errorf("params %v", got[0].Params)
	}
	_, check, _ := e.run(t, "", "--check")
	for name, out := range map[string]string{"--yes": out, "--check": check} {
		if !strings.Contains(out, "gate_unknown") || !strings.Contains(out, `gate "biuld"`) || strings.Contains(out, `gate "test"`) {
			t.Errorf("%s: step 8 doesn't warn about biuld alone\n%s", name, out)
		}
	}
}

// TestFR1AC5_RequiredChecksGatesChanged: when gates changes after init made
// the ruleset, init reports each difference and leaves the ruleset alone
// (work plan #612 D6, D10).
func TestFR1AC5_RequiredChecksGatesChanged(t *testing.T) {
	e := newChecksEnv(t, `gates = ["test"]`)
	if code, out, _ := e.run(t, "", "--yes"); code != 0 || len(checksRulesets(e.srv)) != 1 {
		t.Fatalf("setup: code %d\n%s", code, out)
	}
	p := filepath.Join(e.repo, ".agent-loop.toml")
	text, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(strings.Replace(string(text), `gates = ["test"]`, `gates = ["build"]`, 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, arg := range []string{"--check", "--yes"} {
		from := len(e.srv.Requests())
		_, out, _ := e.run(t, "", arg)
		for _, want := range []string{"required_check_not_in_gates", "gate_not_required", "the loop waits for the profile's gates: build"} {
			if !strings.Contains(out, want) {
				t.Errorf("%s doesn't say %q\n%s", arg, want, out)
			}
		}
		if w := writes(e.srv, from); len(w) != 0 {
			t.Errorf("%s: writes %v", arg, w)
		}
	}
}

// TestFR1AC5_RequiredChecksOfferedOnFirstRun: gates named in step 3 are
// offered in step 5 of the same run.
func TestFR1AC5_RequiredChecksOfferedOnFirstRun(t *testing.T) {
	e := newInitEnv(t)
	e.srv.RequireNoChecks()
	e.srv.AddCheckRun(e.srv.Branch("main"), "test", "completed", "success")
	// Three apps, three handlers, the gates, then yes to everything.
	_, out, errOut := e.run(t, "y\ny\ny\n\n\n\ntest\n"+strings.Repeat("y\n", 10))
	got := checksRulesets(e.srv)
	if len(got) != 1 || got[0].Name != github.RulesetNameChecks {
		t.Errorf("rulesets %+v\n%s\n%s", got, out, errOut)
	}
}

// TestFR1AC5_RequiredChecksMovedOutOfBaseRuleset: required checks in the
// ruleset the loop app bypasses are taken out by its repair, and the same
// run then offers the separate ruleset.
func TestFR1AC5_RequiredChecksMovedOutOfBaseRuleset(t *testing.T) {
	e := newChecksEnv(t, `gates = ["test"]`)
	requireInBaseRuleset(t, e, true)
	code, out, _ := e.run(t, "y\ny\n")
	got := checksRulesets(e.srv)
	if code != 0 || len(got) != 1 || got[0].Name != github.RulesetNameChecks {
		t.Errorf("code %d, rulesets %+v\n%s", code, got, out)
	}
}

// TestFR1AC5_RequiredChecksReadAgainAfterFailedStep: the same holds when a
// later push-rule change fails, since the repair is already made (work plan
// #612 D5).
func TestFR1AC5_RequiredChecksReadAgainAfterFailedStep(t *testing.T) {
	e := newChecksEnv(t, `gates = ["test"]`)
	requireInBaseRuleset(t, e, false)
	c, err := github.NewOwnerClient(e.srv.URL, "acme/widgets", ownerSecret)
	if err != nil {
		t.Fatal(err)
	}
	for _, rs := range e.srv.Rulesets() {
		if rs.Name == github.RulesetNameTags {
			if err := c.Send(context.Background(), github.AsOwner, "DELETE", c.RepoPath("/rulesets/%d", rs.ID), nil, nil); err != nil {
				t.Fatal(err)
			}
		}
	}
	e.srv.Fail("POST", `/rulesets$`, 403, nil, `{"message":"refused"}`, 1) // the tags ruleset
	code, out, _ := e.run(t, "", "--yes")
	got := checksRulesets(e.srv)
	if code != 1 || !strings.Contains(out, "1 step(s) failed") || strings.Contains(out, "+ turn on") ||
		len(got) != 1 || got[0].Name != github.RulesetNameChecks {
		t.Errorf("code %d, rulesets %+v\n%s", code, got, out)
	}
}

// requireInBaseRuleset puts the required check test in the ruleset that the
// loop app bypasses.
func requireInBaseRuleset(t *testing.T, e *initEnv, strict bool) {
	t.Helper()
	c, err := github.NewOwnerClient(e.srv.URL, "acme/widgets", ownerSecret)
	if err != nil {
		t.Fatal(err)
	}
	for _, rs := range e.srv.Rulesets() {
		if rs.Name != github.RulesetNameBase {
			continue
		}
		rules := []any{map[string]any{"type": "required_status_checks", "parameters": map[string]any{
			"strict_required_status_checks_policy": strict, "required_status_checks": []any{map[string]any{"context": "test"}}}}}
		for _, r := range rs.Rules {
			rules = append(rules, map[string]any{"type": r})
		}
		if err := c.Send(context.Background(), github.AsOwner, "PUT", c.RepoPath("/rulesets/%d", rs.ID), map[string]any{"rules": rules}, nil); err != nil {
			t.Fatal(err)
		}
	}
}
