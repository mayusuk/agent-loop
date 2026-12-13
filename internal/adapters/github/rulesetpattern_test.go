package github_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/mayusuk/agent-loop/internal/adapters/github"
	"github.com/mayusuk/agent-loop/internal/adapters/github/githubtest"
)

// TestI329_RulesetsCreatedReachNestedBranches: the rulesets init creates
// use patterns that reach every depth under the prefix and under tags.
func TestI329_RulesetsCreatedReachNestedBranches(t *testing.T) {
	srv, _, c := setupStub(t)
	req, other, err := newSetup(t, c).Rulesets(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	apply(t, req)
	apply(t, other)
	got := map[string][]string{}
	for _, rs := range srv.Rulesets() {
		got[rs.Name] = rs.Include
	}
	if !slices.Equal(got[github.RulesetNameLoop], []string{"refs/heads/agent/**/*"}) || !slices.Equal(got[github.RulesetNameTags], []string{"refs/tags/**/*"}) {
		t.Errorf("includes %v", got)
	}
}

// TestI329_RulesetsOldPatternsAreRepaired: rulesets with the old
// patterns are drift: init repairs them in place (no duplicates), and
// afterwards nothing is left to do.
func TestI329_RulesetsOldPatternsAreRepaired(t *testing.T) {
	srv, _, c := setupStub(t)
	admin := githubtest.Bypass{Type: "RepositoryRole", ID: githubtest.AdminRole}
	srv.AddRuleset(githubtest.Ruleset{Name: githubtest.RulesetLoopBranches, Target: "branch", Include: []string{"refs/heads/agent/**"},
		Rules:  []string{"creation", "update", "deletion", "non_fast_forward"},
		Bypass: []githubtest.Bypass{{Type: "Integration", ID: coderApp}, admin}})
	srv.AddRuleset(githubtest.Ruleset{Name: githubtest.RulesetBaseBranch, Target: "branch", Include: []string{"refs/heads/main"},
		Rules:  []string{"update", "deletion", "non_fast_forward"},
		Bypass: []githubtest.Bypass{{Type: "Integration", ID: loopApp}, admin}})
	srv.AddRuleset(githubtest.Ruleset{Name: githubtest.RulesetTags, Target: "tag", Include: []string{"refs/tags/**"},
		Rules: []string{"creation", "update", "deletion"}, Bypass: []githubtest.Bypass{admin}})
	srv.AddRuleset(githubtest.Ruleset{Name: "others", Target: "branch", Include: []string{"~ALL"}, Rules: []string{"update"}})
	s := newSetup(t, c)
	req, _, err := s.Rulesets(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(req) != 2 || !strings.HasPrefix(req[0].Summary, "repair ruleset") || !strings.Contains(req[0].Summary, "misses nested branches") ||
		!strings.HasPrefix(req[1].Summary, "repair ruleset") {
		t.Fatalf("changes %+v", req)
	}
	n := len(srv.Rulesets())
	apply(t, req)
	if len(srv.Rulesets()) != n {
		t.Errorf("repair added rulesets")
	}
	for _, rs := range srv.Rulesets() {
		if rs.Name == githubtest.RulesetLoopBranches && !slices.Equal(rs.Include, []string{"refs/heads/agent/**/*"}) {
			t.Errorf("loop include %v", rs.Include)
		}
		if rs.Name == githubtest.RulesetTags && !slices.Equal(rs.Include, []string{"refs/tags/**/*"}) {
			t.Errorf("tags include %v", rs.Include)
		}
	}
	if req, _, err = s.Rulesets(context.Background()); err != nil || len(req) != 0 {
		t.Errorf("second run: %+v %v", req, err)
	}
}
