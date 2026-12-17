package github_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/mayusuk/agent-loop/internal/adapters/github"
	"github.com/mayusuk/agent-loop/internal/adapters/github/githubtest"
	"github.com/mayusuk/agent-loop/internal/ports"
)

var adminOnly = []githubtest.Bypass{{Type: "RepositoryRole", ID: githubtest.AdminRole}}

func othersRuleset(exclude ...string) githubtest.Ruleset {
	return githubtest.Ruleset{Name: github.RulesetNameOther, Target: "branch", Include: []string{"~ALL"}, Exclude: exclude,
		Rules: []string{"creation", "update", "deletion", "non_fast_forward"}, Bypass: adminOnly}
}

// TestI329_NestedPlanBranchCoderPushesHumanRefused: with the rulesets init
// creates, the coder pushes agent/plan/<key> and a non-bypass, non-admin
// account is refused. With the old exclude the coder is refused too, so
// the test fails if the patterns go back (#329 AC3).
func TestI329_NestedPlanBranchCoderPushesHumanRefused(t *testing.T) {
	files := map[string]string{"plans/k/plan.md": "p\n"}
	for _, tc := range []struct {
		name      string
		exclude   string
		coderPush bool
	}{
		{"NewPatterns", "refs/heads/agent/**/*", true},
		{"OldPatterns", "refs/heads/agent/**", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newStub(t, 100)
			p.srv.AddRuleset(othersRuleset(tc.exclude, "refs/heads/main"))
			_, err := p.driver.PushFiles(actorOf(p.coder), "agent/plan/k", files)
			if got := err == nil; got != tc.coderPush {
				t.Errorf("coder push nested plan branch: err %v, want success %v", err, tc.coderPush)
			}
			_, err = p.driver.PushFiles(actorOf(p.human), "agent/plan/h", files)
			if err == nil {
				t.Errorf("human pushed agent/plan/h, want refused")
			}
		})
	}
}

// TestI329_OthersRulesetOldExcludeRepaired: the "other branches" ruleset an
// earlier init created excludes agent/** : init repairs it in place (PUT,
// no duplicate), after which the coder pushes agent/plan/<key> and a
// second run offers nothing (R1).
func TestI329_OthersRulesetOldExcludeRepaired(t *testing.T) {
	p := newStub(t, 100)
	srv := p.srv
	srv.AddRuleset(othersRuleset("refs/heads/agent/**", "refs/heads/main"))
	owner, err := github.NewOwnerClient(srv.URL, "acme/widgets", p.owner.Token)
	if err != nil {
		t.Fatal(err)
	}
	s := newSetup(t, owner)
	files := map[string]string{"plans/k/plan.md": "p\n"}
	if _, err := p.driver.PushFiles(actorOf(p.coder), "agent/plan/before", files); err == nil {
		t.Fatal("coder pushed with the old exclude, the stub no longer reproduces #329")
	}
	req, other, err := s.Rulesets(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(req) != 0 || len(other) != 1 || !strings.HasPrefix(other[0].Summary, "repair the optional ruleset") {
		t.Fatalf("required %+v other %+v", req, other)
	}
	n := len(srv.Rulesets())
	apply(t, other)
	if len(srv.Rulesets()) != n {
		t.Errorf("repair added a ruleset")
	}
	for _, rs := range srv.Rulesets() {
		if rs.Name == github.RulesetNameOther && !slices.Equal(rs.Exclude, []string{"refs/heads/agent/**/*", "refs/heads/main"}) {
			t.Errorf("exclude %v", rs.Exclude)
		}
	}
	if _, err := p.driver.PushFiles(actorOf(p.coder), "agent/plan/after", files); err != nil {
		t.Errorf("coder push after repair: %v", err)
	}
	if req, other, err = s.Rulesets(context.Background()); err != nil || len(req) != 0 || len(other) != 0 {
		t.Errorf("second run: %+v %+v %v", req, other, err)
	}
}

// TestI329_ValidateOtherBranchesPatterns: validate warns about an "other
// branches" ruleset with the old exclude, and counts include
// refs/heads/**/* (not refs/heads/**) as covering every branch (D4, R1,
// R3).
func TestI329_ValidateOtherBranchesPatterns(t *testing.T) {
	const warn = "warning:ruleset_other_branches_missing"
	for _, tc := range []struct {
		name string
		rs   githubtest.Ruleset
		want string
	}{
		{"IncludeAllNested", githubtest.Ruleset{Name: "o", Target: "branch", Include: []string{"refs/heads/**/*"}, Rules: []string{"update"}, Bypass: adminOnly}, ""},
		{"IncludeOldPattern", githubtest.Ruleset{Name: "o", Target: "branch", Include: []string{"refs/heads/**"}, Rules: []string{"update"}, Bypass: adminOnly}, warn},
		{"OldExclude", othersRuleset("refs/heads/agent/**", "refs/heads/main"), warn},
		{"NewExclude", othersRuleset("refs/heads/agent/**/*", "refs/heads/main"), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newStub(t, 100)
			p.srv.RequireUpToDate(true)
			p.srv.AddRuleset(tc.rs)
			p.recordRulesets(t)
			if got := problems(t, p.ownerHost(t).Validate(context.Background(), goodHostProfile())); got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}

// TestI329_ValidateOldPatternRulesetNotInPlace: the loop and tags rulesets
// with the old patterns are reported as missing with a message that fits
// the kind: nested branches for the loop, nested tags for tags (D2, R3,
// R5).
func TestI329_ValidateOldPatternRulesetNotInPlace(t *testing.T) {
	for _, tc := range []struct {
		name, ruleset, old, want, notWant string
	}{
		{"Loop", githubtest.RulesetLoopBranches, "refs/heads/agent/**", "misses nested branches such as agent/plan/<key>", "nested tags"},
		{"Tags", githubtest.RulesetTags, "refs/tags/**", "misses nested tags such as rel/v1", "nested branches"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newStub(t, 100)
			p.cleanRepo(t)
			var id int64
			for _, rs := range p.srv.Rulesets() {
				if rs.Name == tc.ruleset {
					id = rs.ID
				}
			}
			must(t, p.driverCall("PUT", "/rulesets/"+itoa(id), map[string]any{"conditions": map[string]any{"ref_name": map[string]any{"include": []string{tc.old}, "exclude": []string{}}}}))
			p.recordRulesets(t)
			ps := p.ownerHost(t).Validate(context.Background(), goodHostProfile())
			var msgs []string
			for _, x := range ps {
				if x.Severity == ports.SeverityError && x.Code == "ruleset_missing" {
					msgs = append(msgs, x.Message)
				}
			}
			if len(msgs) != 1 || !strings.Contains(msgs[0], tc.want) || strings.Contains(msgs[0], tc.notWant) {
				t.Errorf("ruleset_missing %q, want %q and not %q (all: %v)", msgs, tc.want, tc.notWant, ps)
			}
		})
	}
}

// coveringOthers is an owner's ruleset that keeps the coder app off every
// branch outside the loop's prefix and the base branch.
func coveringOthers() githubtest.Ruleset {
	return githubtest.Ruleset{Name: "owner: other branches", Target: "branch", Include: []string{"~ALL"},
		Exclude: []string{"refs/heads/agent/**/*", "refs/heads/main"}, Rules: []string{"update"}, Bypass: adminOnly}
}

// TestI336_StaleOthersRepairedWhenCovered: another ruleset covers other
// branches and the "agent-loop: other branches" ruleset still has the old
// exclude: init repairs the stale one in place, the owner's ruleset is
// untouched, and a second run offers nothing (#336 AC, D1).
func TestI336_StaleOthersRepairedWhenCovered(t *testing.T) {
	p := newStub(t, 100)
	srv := p.srv
	srv.AddRuleset(coveringOthers())
	srv.AddRuleset(othersRuleset("refs/heads/agent/**", "refs/heads/main"))
	owner, err := github.NewOwnerClient(srv.URL, "acme/widgets", p.owner.Token)
	if err != nil {
		t.Fatal(err)
	}
	s := newSetup(t, owner)
	req, other, err := s.Rulesets(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(req) != 0 || len(other) != 1 || !strings.HasPrefix(other[0].Summary, "repair the optional ruleset") {
		t.Fatalf("required %+v other %+v", req, other)
	}
	n := len(srv.Rulesets())
	apply(t, other)
	if len(srv.Rulesets()) != n {
		t.Errorf("repair added a ruleset")
	}
	for _, rs := range srv.Rulesets() {
		switch rs.Name {
		case github.RulesetNameOther:
			if !slices.Equal(rs.Exclude, []string{"refs/heads/agent/**/*", "refs/heads/main"}) {
				t.Errorf("repaired exclude %v", rs.Exclude)
			}
		case coveringOthers().Name:
			if !slices.Equal(rs.Exclude, coveringOthers().Exclude) || !slices.Equal(rs.Include, coveringOthers().Include) {
				t.Errorf("owner's ruleset changed: %+v", rs)
			}
		}
	}
	if req, other, err = s.Rulesets(context.Background()); err != nil || len(req) != 0 || len(other) != 0 {
		t.Errorf("second run: %+v %+v %v", req, other, err)
	}
}

// TestI336_ValidateStaleOthersWhenCovered: validate warns
// ruleset_other_branches_stale about a stale "agent-loop: other branches"
// ruleset when another ruleset covers other branches, and not about an
// owner's ruleset with the old exclude or a repaired one; without cover
// only ruleset_other_branches_missing is warned (#336, D1).
func TestI336_ValidateStaleOthersWhenCovered(t *testing.T) {
	ownersOld := othersRuleset("refs/heads/agent/**", "refs/heads/main")
	ownersOld.Name = "owner: legacy"
	for _, tc := range []struct {
		name string
		rs   []githubtest.Ruleset
		want string
	}{
		{"CoveredStale", []githubtest.Ruleset{coveringOthers(), othersRuleset("refs/heads/agent/**", "refs/heads/main")}, "warning:ruleset_other_branches_stale"},
		{"CoveredRepaired", []githubtest.Ruleset{coveringOthers(), othersRuleset("refs/heads/agent/**/*", "refs/heads/main")}, ""},
		{"CoveredOwnersOld", []githubtest.Ruleset{coveringOthers(), ownersOld}, ""},
		{"UncoveredStale", []githubtest.Ruleset{othersRuleset("refs/heads/agent/**", "refs/heads/main")}, "warning:ruleset_other_branches_missing"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newStub(t, 100)
			p.srv.RequireUpToDate(true)
			for _, rs := range tc.rs {
				p.srv.AddRuleset(rs)
			}
			p.recordRulesets(t)
			if got := problems(t, p.ownerHost(t).Validate(context.Background(), goodHostProfile())); got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}
