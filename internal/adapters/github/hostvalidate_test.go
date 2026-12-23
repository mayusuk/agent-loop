package github_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/mayusuk/agent-loop/internal/adapters/github"
	"github.com/mayusuk/agent-loop/internal/adapters/github/githubtest"
	"github.com/mayusuk/agent-loop/internal/ports"
	"github.com/mayusuk/agent-loop/internal/secrets"
)

// The secrets store reads the apps' installed permissions for Validate.
var _ github.AppPermissions = (*secrets.GitHubApps)(nil)

// cleanRepo adds what a repository needs beyond newStub's for Validate to
// find nothing: "up to date" and the optional ruleset for other branches,
// which the owner's login then reads (#101).
func (p *stubProject) cleanRepo(t *testing.T) {
	t.Helper()
	p.srv.RequireUpToDate(true)
	p.srv.AddRuleset(githubtest.Ruleset{Name: "other branches", Target: "branch", Include: []string{"~ALL"},
		Rules: []string{"update"}, Bypass: []githubtest.Bypass{{Type: "RepositoryRole", ID: githubtest.AdminRole}}})
	p.recordRulesets(t)
}

func goodHostProfile() ports.ProfileCodeHost {
	return ports.ProfileCodeHost{Adapter: "github", Repo: "acme/widgets", BaseBranch: "main", MergeMethod: ports.MergeMethodSquash,
		Owners: []ports.OwnerAccount{{Login: "owner", ID: "1001"}}}
}

// problems lists severity:code, and fails on a problem with no message or
// hint.
func problems(t *testing.T, ps []ports.Problem) string {
	t.Helper()
	var out []string
	for _, x := range ps {
		if x.Message == "" || x.Hint == "" {
			t.Errorf("%s has no message or hint: %+v", x.Code, x)
		}
		out = append(out, string(x.Severity)+":"+x.Code)
	}
	return strings.Join(out, " ")
}

// TestFR13AC4_ValidateReportsEachProblem: each ruleset, admin, permission
// and base-branch problem, with a fix hint (§9.7, §9.8, work plan #16 D9).
func TestFR13AC4_ValidateReportsEachProblem(t *testing.T) {
	cases := []struct {
		name  string
		setup func(p *stubProject)
		want  string
	}{
		{"Clean", func(*stubProject) {}, ""},
		{"RulesetMissing", func(p *stubProject) {
			must(t, p.driver.SetRuleset(githubtest.RulesetTags, "remove"))
		}, "error:ruleset_missing"},
		{"RulesetDisabled", func(p *stubProject) {
			must(t, p.driver.SetRuleset(githubtest.RulesetLoopBranches, "disable"))
		}, "error:ruleset_missing"},
		{"RulesetWrongBypass", func(p *stubProject) {
			rs := p.srv.Rulesets()[1] // base branch
			must(t, p.driverCall("PUT", "/rulesets/"+itoa(rs.ID), map[string]any{"bypass_actors": []any{
				map[string]any{"actor_type": "Integration", "actor_id": coderApp}}}))
		}, "error:ruleset_missing"},
		{"BypassMissing", func(p *stubProject) {
			rs := p.srv.Rulesets()[0] // loop branches
			must(t, p.driverCall("PUT", "/rulesets/"+itoa(rs.ID), map[string]any{"bypass_actors": []any{
				map[string]any{"actor_type": "RepositoryRole", "actor_id": githubtest.AdminRole}}}))
		}, "error:ruleset_bypass_missing"},
		{"RulesetsUnsupported", func(p *stubProject) {
			p.srv.Fail("GET", `/rulesets$`, 403, nil, `{"message":"Upgrade to GitHub Pro or make this repository public to enable this feature."}`, 0)
		}, "error:rulesets_unsupported"},
		{"OtherBranchesRulesetMissing", func(p *stubProject) {
			rs := p.srv.Rulesets()[3]
			must(t, p.driverCall("DELETE", "/rulesets/"+itoa(rs.ID), nil))
		}, "warning:ruleset_other_branches_missing"},
		{"AdminNotOwner", func(p *stubProject) {
			must(t, p.driver.AddAdmin(actorOf(p.human)))
		}, "error:admin_not_owner"},
		{"ConversationResolution", func(p *stubProject) {
			p.srv.RequireConversationResolution(true)
		}, "error:conversation_resolution_required"},
		{"ConversationResolutionRule", func(p *stubProject) {
			p.srv.SetPullRequestRule(map[string]any{"required_review_thread_resolution": true, "required_approving_review_count": 0})
		}, "error:conversation_resolution_required"},
		{"NotUpToDate", func(p *stubProject) {
			p.srv.RequireUpToDate(false)
		}, "warning:up_to_date_not_required"},
		{"ApprovalsAndCodeOwners", func(p *stubProject) {
			must(t, p.driver.RequireApprovals(1))
			p.srv.RequireCodeOwnerReviews(true)
		}, "warning:approvals_required warning:code_owner_review_required"},
		{"MissingPermission", func(p *stubProject) {
			p.perms[ports.IdentityLoop]["administration"] = ""
		}, "error:app_permission_missing"},
		{"PermissionsUnreadable", func(p *stubProject) {
			delete(p.perms, ports.IdentityReviewer)
		}, "error:app_permissions_unreadable"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := newStub(t, 100)
			p.cleanRepo(t)
			c.setup(p)
			// The owner validates with their login, which reads the
			// bypass lists the loop app's token can't see (#101).
			if got := problems(t, p.ownerHost(t).Validate(ctx, goodHostProfile())); got != c.want {
				t.Errorf("got %q, want %q", got, c.want)
			}
		})
	}
}

// #343: the reviewer app installed with contents: read (the old manifest)
// can't have its approval counted, so validate reports it missing.
func TestFR4AC7_ValidateReportsReviewerWithoutContentsWrite(t *testing.T) {
	p := newStub(t, 100)
	p.cleanRepo(t)
	p.perms[ports.IdentityReviewer]["contents"] = "read"
	ps := p.host.Validate(ctx, goodHostProfile())
	if got := problems(t, ps); got != "error:app_permission_missing" || !strings.Contains(ps[0].Message, "contents") {
		t.Fatalf("got %q %v", got, ps)
	}
}

// TestNFR4AC1_ValidateReportsExtraPermissions: a permission beyond §9.1,
// or a higher level than it gives, is reported for each app; metadata:
// read, which every app has, isn't (work plan #16 D8).
func TestNFR4AC1_ValidateReportsExtraPermissions(t *testing.T) {
	p := newStub(t, 100)
	p.cleanRepo(t)
	p.perms[ports.IdentityCoder]["workflows"] = "write"
	p.perms[ports.IdentityReviewer]["administration"] = "write"
	p.perms[ports.IdentityLoop]["administration"] = "write"
	ps := p.host.Validate(ctx, goodHostProfile())
	if got := problems(t, ps); got != "error:app_permission_extra error:app_permission_extra error:app_permission_extra" {
		t.Fatalf("got %q", got)
	}
	for i, want := range []string{"coder app has workflows: write", "reviewer app has administration: write", "loop app has administration: write"} {
		if !strings.Contains(ps[i].Message, want) {
			t.Errorf("problem %d: %q doesn't say %q", i, ps[i].Message, want)
		}
	}
}

// FR-4 AC7, work plan #22 D13: the worker reads the base branch's required
// approvals to decide whether the reviewer approves.
func TestFR4AC7_RequiredApprovals(t *testing.T) {
	p := newStub(t, 100)
	if n, err := p.host.RequiredApprovals(ctx); err != nil || n != 0 {
		t.Fatalf("no approvals required: %d, %v", n, err)
	}
	must(t, p.driver.RequireApprovals(2))
	if n, err := p.host.RequiredApprovals(ctx); err != nil || n != 2 {
		t.Fatalf("two required: %d, %v", n, err)
	}
	p.srv.Fail("GET", `/rules/branches/`, 500, nil, `{"message":"boom"}`, 0)
	if _, err := p.host.RequiredApprovals(ctx); err == nil {
		t.Fatal("unreadable rules gave no error")
	}
}

// TestFR1AC2_ValidateReadsEveryPageOfChecks: a gate whose only check run,
// or only status, is past the first page of 100 on the base tip is known,
// not gate_unknown (#68).
func TestFR1AC2_ValidateReadsEveryPageOfChecks(t *testing.T) {
	p := newStub(t, 100)
	p.cleanRepo(t)
	p.srv.RequireNoChecks()
	p.srv.RequireChecks("build")
	tip := p.srv.Branch("main")
	// Check runs list newest first, so the oldest is on the last page.
	p.srv.AddCheckRun(tip, "build", "completed", "success")
	for i := range 120 {
		p.srv.AddCheckRun(tip, fmt.Sprintf("noise-%d", i), "completed", "success")
	}
	// Statuses list oldest first, so the newest is on the last page.
	for i := range 120 {
		must(t, p.driverCall("POST", "/statuses/"+tip, map[string]any{"state": "success", "context": fmt.Sprintf("noise/%d", i)}))
	}
	must(t, p.driverCall("POST", "/statuses/"+tip, map[string]any{"state": "success", "context": "ci/status"}))

	prof := goodHostProfile()
	prof.Gates = []string{"build", "ci/status", "biuld"}
	ps := p.host.Validate(ctx, prof)
	if got := problems(t, ps); got != "warning:gate_unknown" {
		t.Fatalf("got %q", got)
	}
	if !strings.Contains(ps[0].Message, `gate "biuld"`) {
		t.Errorf("message %q doesn't name the gate", ps[0].Message)
	}

	p.srv.Fail("GET", `/commits/[^/]+/status$`, 500, nil, `{"message":"boom"}`, 0)
	if got := problems(t, p.host.Validate(ctx, prof)); got != "error:gates_unreadable" {
		t.Errorf("unreadable statuses: got %q", got)
	}
}

// TestFR1AC2_ValidateWarnsAboutUnknownGates: a profile gate with no check
// run or status on the base tip or a recent pull request is the warning
// gate_unknown, also when the base branch requires it (work plan #612 D9);
// known gates pass, and no gates means no check (work plan #23 D11).
func TestFR1AC2_ValidateWarnsAboutUnknownGates(t *testing.T) {
	p := newStub(t, 100)
	p.cleanRepo(t)
	tip := p.srv.Branch("main")
	p.srv.RequireNoChecks()
	p.srv.RequireChecks("required-ci")
	p.srv.AddCheckRun(tip, "build", "completed", "success")
	must(t, p.driverCall("POST", "/statuses/"+tip, map[string]any{"state": "success", "context": "ci/status"}))

	prof := goodHostProfile()
	prof.Gates = []string{"required-ci", "build", "ci/status", "biuld"}
	ps := p.host.Validate(ctx, prof)
	if got := problems(t, ps); got != "warning:gate_unknown warning:gate_unknown" {
		t.Fatalf("got %q", got)
	}
	if !strings.Contains(ps[0].Message, `gate "required-ci"`) || !strings.Contains(ps[1].Message, `gate "biuld"`) {
		t.Errorf("messages %q and %q don't name the gates", ps[0].Message, ps[1].Message)
	}

	prof.Gates = nil
	if got := problems(t, p.host.Validate(ctx, prof)); got != "" {
		t.Errorf("no gates: got %q", got)
	}

	p.srv.Fail("GET", `/commits/[^/]+/check-runs$`, 500, nil, `{"message":"boom"}`, 0)
	prof.Gates = []string{"build"}
	if got := problems(t, p.host.Validate(ctx, prof)); got != "error:gates_unreadable" {
		t.Errorf("unreadable: got %q", got)
	}
}

// requiringRuleset is an active ruleset on main that requires checks, with
// "up to date" on.
func requiringRuleset(name string, bypass []githubtest.Bypass, contexts ...string) githubtest.Ruleset {
	cs := []any{}
	for _, c := range contexts {
		cs = append(cs, map[string]any{"context": c})
	}
	return githubtest.Ruleset{Name: name, Target: "branch", Include: []string{"refs/heads/main"}, Bypass: bypass,
		Rules: []string{"required_status_checks"}, Params: map[string]map[string]any{"required_status_checks": {
			"strict_required_status_checks_policy": true, "required_status_checks": cs}}}
}

// TestFR1AC2_I612_RequiredGateNeverReported: that the base branch requires
// a gate doesn't show that it exists, since init copies the names from the
// profile. It is known only once it has reported, on the base tip or a
// recent pull request. While nothing at all has reported, as in a new
// repository, a required gate isn't warned about (work plan #612 D9).
func TestFR1AC2_I612_RequiredGateNeverReported(t *testing.T) {
	byRuleset := func(_ *testing.T, p *stubProject) {
		p.srv.AddRuleset(requiringRuleset(github.RulesetNameChecks, nil, "build", "biuld"))
	}
	byClassic := func(_ *testing.T, p *stubProject) {
		p.srv.RequireClassicChecks("build", "biuld")
		p.srv.RequireUpToDate(true)
	}
	onTip := func(name string) func(*testing.T, *stubProject) {
		return func(_ *testing.T, p *stubProject) {
			p.srv.AddCheckRun(p.srv.Branch("main"), name, "completed", "success")
		}
	}
	onPull := func(name string) func(*testing.T, *stubProject) {
		return func(t *testing.T, p *stubProject) {
			head, err := p.driver.Push(actorOf(p.owner), "agent/1-x")
			must(t, err)
			must(t, p.driverCall("POST", "/pulls", map[string]any{"title": "x", "head": "agent/1-x", "base": "main"}))
			p.srv.AddCheckRun(string(head), name, "completed", "failure")
		}
	}
	// pull opens a pull request from its own branch into base, on whose head
	// the check name, if any, has reported.
	pull := func(t *testing.T, p *stubProject, branch, base, name string) int {
		t.Helper()
		head, err := p.driver.Push(actorOf(p.owner), branch)
		must(t, err)
		var pr struct {
			Number int `json:"number"`
		}
		must(t, p.driver.Call(actorOf(p.owner), "POST", "/pulls", map[string]any{"title": branch, "head": branch, "base": base}, &pr))
		if name != "" {
			p.srv.AddCheckRun(string(head), name, "completed", "success")
		}
		return pr.Number
	}
	closePull := func(t *testing.T, p *stubProject, n int) {
		t.Helper()
		must(t, p.driverCall("PATCH", "/pulls/"+itoa(int64(n)), map[string]any{"state": "closed"}))
	}
	// closedThenNewer closes a pull request where biuld reported, then opens
	// newer ones without it.
	closedThenNewer := func(newer int) func(*testing.T, *stubProject) {
		return func(t *testing.T, p *stubProject) {
			closePull(t, p, pull(t, p, "agent/1-x", "main", "biuld"))
			for i := range newer {
				pull(t, p, fmt.Sprintf("agent/%d-y", i+2), "main", "")
			}
		}
	}
	for _, tc := range []struct {
		name  string
		setup []func(*testing.T, *stubProject)
		want  string
	}{
		{"Ruleset", []func(*testing.T, *stubProject){byRuleset, onTip("build")}, "warning:gate_unknown"},
		{"Classic", []func(*testing.T, *stubProject){byClassic, onTip("build")}, "warning:gate_unknown"},
		{"OthersReportedOnPullOnly", []func(*testing.T, *stubProject){byRuleset, onPull("build")}, "warning:gate_unknown"},
		{"ReportedOnPull", []func(*testing.T, *stubProject){byRuleset, onTip("build"), onPull("biuld")}, ""},
		// Known from the 5 pull requests into the base branch, open or
		// closed, that were updated last.
		{"ReportedOnFifthPullClosed", []func(*testing.T, *stubProject){byRuleset, onTip("build"), closedThenNewer(4)}, ""},
		{"ReportedOnSixthPull", []func(*testing.T, *stubProject){byRuleset, onTip("build"), closedThenNewer(5)}, "warning:gate_unknown"},
		{"ReportedOnOldPullUpdatedLast", []func(*testing.T, *stubProject){byRuleset, onTip("build"), func(t *testing.T, p *stubProject) {
			old := pull(t, p, "agent/1-x", "main", "biuld")
			for i := range 5 {
				pull(t, p, fmt.Sprintf("agent/%d-y", i+2), "main", "")
			}
			closePull(t, p, old)
		}}, ""},
		{"ReportedOnPullIntoOtherBranch", []func(*testing.T, *stubProject){byRuleset, onTip("build"), func(t *testing.T, p *stubProject) {
			_, err := p.driver.Push(actorOf(p.owner), "release")
			must(t, err)
			pull(t, p, "agent/1-x", "release", "biuld")
		}}, "warning:gate_unknown"},
		{"NothingReportedYet", []func(*testing.T, *stubProject){byRuleset}, ""},
		{"NothingReportedYetNotRequired", []func(*testing.T, *stubProject){func(_ *testing.T, p *stubProject) {
			p.srv.AddRuleset(requiringRuleset("ci", nil, "build"))
		}}, "warning:gate_unknown"},
		{"PullsUnreadable", []func(*testing.T, *stubProject){byRuleset, onTip("build"), func(_ *testing.T, p *stubProject) {
			p.srv.Fail("GET", `/pulls$`, 500, nil, `{"message":"boom"}`, 0)
		}}, "error:gates_unreadable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newStub(t, 100)
			p.cleanRepo(t)
			p.srv.RequireNoChecks()
			for _, f := range tc.setup {
				f(t, p)
			}
			p.recordRulesets(t)
			prof := goodHostProfile()
			prof.Gates = []string{"build", "biuld"}
			ps := p.host.Validate(ctx, prof)
			if got := problems(t, ps); got != tc.want {
				t.Fatalf("got %q, want %q: %+v", got, tc.want, ps)
			}
			if tc.want == "warning:gate_unknown" && !strings.Contains(ps[0].Message, `gate "biuld"`) {
				t.Errorf("message %q doesn't name the gate", ps[0].Message)
			}
		})
	}
}

// TestFR1AC2_I612_GatesDifferFromRequiredChecks: a check that GitHub
// requires and gates doesn't list is reported whoever requires it, and a
// gate that isn't required is reported when the ruleset init made requires
// others (work plan #612 D10).
func TestFR1AC2_I612_GatesDifferFromRequiredChecks(t *testing.T) {
	ours := func(contexts ...string) func(*stubProject) {
		return func(p *stubProject) { p.srv.AddRuleset(requiringRuleset(github.RulesetNameChecks, nil, contexts...)) }
	}
	const extra, less = "warning:required_check_not_in_gates", "warning:gate_not_required"
	for _, tc := range []struct {
		name  string
		setup func(*stubProject)
		gates []string
		want  string
		names []string // the check each problem names
	}{
		{"Same", ours("test", "build"), []string{"build", "test"}, "", nil},
		{"Renamed", ours("biuld"), []string{"build"}, extra + " " + less, []string{"biuld", "build"}},
		{"GateRemoved", ours("build", "test"), []string{"build"}, extra, []string{"test"}},
		{"GateAdded", ours("build"), []string{"build", "test"}, less, []string{"test"}},
		{"GateAddedRequiredElsewhere", func(p *stubProject) {
			ours("build")(p)
			p.srv.AddRuleset(requiringRuleset("ci", nil, "test"))
		}, []string{"build", "test"}, "", nil},
		{"NoGates", ours("build"), nil, "", nil},
		{"EmptyGates", ours("build"), []string{}, "", nil},
		{"OwnersRuleset", func(p *stubProject) { p.srv.AddRuleset(requiringRuleset("ci", nil, "lint")) }, []string{"test"}, extra, []string{"lint"}},
		{"OwnersRulesetRequiresFewer", func(p *stubProject) { p.srv.AddRuleset(requiringRuleset("ci", nil, "test")) }, []string{"build", "test"}, "", nil},
		{"Classic", func(p *stubProject) {
			p.srv.RequireClassicChecks("lint")
			p.srv.RequireUpToDate(true)
		}, []string{"test"}, extra, []string{"lint"}},
		// The loop app's merges skip this check, so GitHub doesn't refuse
		// them for it; the bypass is an error of its own.
		{"LoopAppBypasses", func(p *stubProject) {
			p.srv.AddRuleset(requiringRuleset("ci", []githubtest.Bypass{{Type: "Integration", ID: loopApp}}, "lint"))
		}, []string{"test"}, "error:ruleset_bypasses_base_rules", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newStub(t, 100)
			p.cleanRepo(t)
			p.srv.RequireNoChecks()
			tc.setup(p)
			for _, g := range []string{"build", "test"} {
				p.srv.AddCheckRun(p.srv.Branch("main"), g, "completed", "success")
			}
			p.recordRulesets(t)
			prof := goodHostProfile()
			prof.Gates = tc.gates
			ps := p.host.Validate(ctx, prof)
			if got := problems(t, ps); got != tc.want {
				t.Fatalf("got %q, want %q: %+v", got, tc.want, ps)
			}
			for i, n := range tc.names {
				if !strings.Contains(ps[i].Message, fmt.Sprintf("%q", n)) {
					t.Errorf("problem %+v doesn't name %s", ps[i], n)
				}
				// The hint also fits an owner who differs on purpose.
				keep := map[string]string{"required_check_not_in_gates": "if it runs on every push to a pull request", "gate_not_required": "if only the loop should wait for it"}[ps[i].Code]
				if !strings.Contains(ps[i].Hint, keep) {
					t.Errorf("hint %q doesn't say %q", ps[i].Hint, keep)
				}
			}
		})
	}
}

// TestFR13AC4_ValidateHiddenBypassLists: the loop app's token can't see
// bypass lists (#101). Validate with it takes them from the owner's last
// read, so right rulesets give no false ruleset_bypass_missing, and a
// ruleset changed since that read is ruleset_bypass_unverified. Validate
// with the owner's client records what it read (work plan #101 D1–D3).
func TestFR13AC4_ValidateHiddenBypassLists(t *testing.T) {
	t.Run("RecordedListsAreClean", func(t *testing.T) {
		p := newStub(t, 100)
		p.cleanRepo(t)
		if got := problems(t, p.host.Validate(ctx, goodHostProfile())); got != "" {
			t.Errorf("got %q, want no problems", got)
		}
	})
	t.Run("ChangedSinceTheOwnersRead", func(t *testing.T) {
		p := newStub(t, 100)
		p.cleanRepo(t)
		must(t, p.driver.SetRuleset(githubtest.RulesetBaseBranch, "disable"))
		must(t, p.driver.SetRuleset(githubtest.RulesetBaseBranch, "enable"))
		ps := p.host.Validate(ctx, goodHostProfile())
		if got := problems(t, ps); got != "error:ruleset_bypass_unverified" {
			t.Fatalf("got %q", got)
		}
		if !strings.Contains(ps[0].Message, `"base_branch"`) || !strings.Contains(ps[0].Hint, "--owner-login") {
			t.Errorf("problem %+v doesn't name the ruleset and the fix", ps[0])
		}
		// The owner's validate reads it again and records it.
		if got := problems(t, p.ownerHost(t).Validate(ctx, goodHostProfile())); got != "" {
			t.Errorf("owner's validate: got %q", got)
		}
		if got := problems(t, p.host.Validate(ctx, goodHostProfile())); got != "" {
			t.Errorf("after the owner's validate: got %q", got)
		}
	})
	t.Run("LoopAppMissingFromBase", func(t *testing.T) {
		p := newStub(t, 100)
		p.cleanRepo(t)
		rs := p.srv.Rulesets()[1] // base branch
		must(t, p.driverCall("PUT", "/rulesets/"+itoa(rs.ID), map[string]any{"bypass_actors": []any{
			map[string]any{"actor_type": "RepositoryRole", "actor_id": githubtest.AdminRole}}}))
		// The loop app's own token says it doesn't bypass the base ruleset.
		if got := problems(t, p.host.Validate(ctx, goodHostProfile())); got != "error:ruleset_bypass_unverified error:ruleset_bypass_missing" {
			t.Errorf("got %q", got)
		}
	})
	t.Run("NoRecordStore", func(t *testing.T) {
		p := newStub(t, 100)
		p.cleanRepo(t)
		h, err := github.NewHost(p.client, github.HostConfig{
			Identities:  github.Identities{Coder: actorOf(p.coder), Reviewer: actorOf(p.reviewer), Loop: actorOf(p.loop)},
			Owners:      []string{itoa(p.owner.ID)},
			Apps:        github.AppIDs{Coder: coderApp, Reviewer: reviewerApp, Loop: loopApp},
			Permissions: p.perms,
		})
		must(t, err)
		// The other-branches ruleset is unverified too, so it isn't
		// counted as keeping the coder app off other branches.
		want := "error:ruleset_bypass_unverified error:ruleset_bypass_unverified error:ruleset_bypass_unverified warning:ruleset_other_branches_missing"
		if got := problems(t, h.Validate(ctx, goodHostProfile())); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	})
}

// TestFR13AC4_I542_RequiredChecksMissing: a base branch with no required
// checks has nothing to turn "up to date" on in, so validate says to add
// the checks, in a ruleset the loop app doesn't bypass, and not to turn on
// the setting (#542).
func TestFR13AC4_I542_RequiredChecksMissing(t *testing.T) {
	checks := func(name string, bypass []githubtest.Bypass, rules []string, strict bool, contexts ...string) githubtest.Ruleset {
		cs := []any{}
		for _, c := range contexts {
			cs = append(cs, map[string]any{"context": c})
		}
		return githubtest.Ruleset{Name: name, Target: "branch", Include: []string{"~DEFAULT_BRANCH"},
			Rules: append(rules, "required_status_checks"), Bypass: bypass,
			Params: map[string]map[string]any{"required_status_checks": {"strict_required_status_checks_policy": strict, "required_status_checks": cs}}}
	}
	admin := []githubtest.Bypass{{Type: "RepositoryRole", ID: githubtest.AdminRole}}
	own := func(strict bool, contexts ...string) func(*testing.T, *stubProject) {
		return func(_ *testing.T, p *stubProject) {
			p.srv.AddRuleset(checks("widgets: required checks", admin, nil, strict, contexts...))
		}
	}
	const missing, notStrict = "warning:required_checks_missing", "warning:up_to_date_not_required"
	for _, tc := range []struct {
		name  string
		setup func(*testing.T, *stubProject)
		gates []string
		want  string
		hint  []string // each is in the hint
	}{
		{"None", func(*testing.T, *stubProject) {}, nil, missing, []string{"the checks a merge should wait for"}},
		{"NoneWithGates", func(*testing.T, *stubProject) {}, []string{"build", "test"}, missing, []string{"build, test", "agent-loop init offers to create such a ruleset"}},
		{"ClassicWithoutChecks", func(t *testing.T, p *stubProject) {
			must(t, p.driver.RequireApprovals(1)) // classic protection, no checks
		}, nil, missing + " warning:approvals_required", nil},
		{"StrictRuleWithoutChecks", own(true), nil, missing, nil},
		{"OwnRulesetNotStrict", own(false, "test"), nil, notStrict, []string{"turn on"}},
		{"OwnRulesetStrict", own(true, "test"), nil, "", nil},
		{"ClassicNotStrict", func(_ *testing.T, p *stubProject) { p.srv.RequireClassicChecks("test") }, nil, notStrict, []string{"turn on"}},
		{"ClassicStrict", func(_ *testing.T, p *stubProject) {
			p.srv.RequireClassicChecks("test")
			p.srv.RequireUpToDate(true)
		}, nil, "", nil},
		// "Up to date" on a rule with no checks doesn't count for the checks
		// of another rule.
		{"StrictWithoutChecksNextToNotStrict", func(t *testing.T, p *stubProject) {
			own(true)(t, p)
			p.srv.AddRuleset(checks("widgets: more checks", admin, nil, false, "test"))
		}, nil, notStrict, []string{"turn on"}},
		{"StrictRulesetWithoutChecksNextToClassic", func(t *testing.T, p *stubProject) {
			own(true)(t, p)
			p.srv.RequireClassicChecks("test")
		}, nil, notStrict, []string{"turn on"}},
		{"StrictClassicWithoutChecksNextToRuleset", func(t *testing.T, p *stubProject) {
			own(false, "test")(t, p)
			p.srv.Fail("GET", `/branches/main/protection$`, 200, nil, `{"required_status_checks":{"strict":true,"contexts":[]}}`, 0)
		}, nil, notStrict, []string{"turn on"}},
		{"StrictWithChecksNextToNotStrict", func(t *testing.T, p *stubProject) {
			own(true, "test")(t, p)
			p.srv.AddRuleset(checks("widgets: more checks", admin, nil, false, "lint"))
		}, nil, "", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newStub(t, 100)
			p.srv.RequireNoChecks()
			p.srv.AddRuleset(coveringOthers())
			tc.setup(t, p)
			for _, g := range tc.gates { // known, so not gate_unknown
				p.srv.AddCheckRun(p.srv.Branch("main"), g, "completed", "success")
			}
			p.recordRulesets(t)
			prof := goodHostProfile()
			prof.Gates = tc.gates
			ps := p.ownerHost(t).Validate(ctx, prof)
			if got := problems(t, ps); got != tc.want {
				t.Fatalf("got %q, want %q: %+v", got, tc.want, ps)
			}
			if len(ps) == 0 {
				return
			}
			want := tc.hint
			if ps[0].Code == "required_checks_missing" {
				want = append(want, `a ruleset other than "agent-loop: base branch"`, "the loop app bypasses", "Require branches to be up to date before merging")
			}
			for _, w := range want {
				if !strings.Contains(ps[0].Hint, w) {
					t.Errorf("hint %q doesn't say %q", ps[0].Hint, w)
				}
			}
		})
	}
	// Following the old hint into the loop's own ruleset is still an error
	// that names the rule (§9.8 step 1).
	t.Run("InTheLoopsBaseRuleset", func(t *testing.T) {
		p := newStub(t, 100)
		p.srv.RequireNoChecks()
		p.srv.AddRuleset(coveringOthers())
		for _, rs := range p.srv.Rulesets() {
			if rs.Name == githubtest.RulesetBaseBranch {
				must(t, p.driverCall("DELETE", "/rulesets/"+itoa(rs.ID), nil))
			}
		}
		p.srv.AddRuleset(checks(github.RulesetNameBase, append([]githubtest.Bypass{{Type: "Integration", ID: loopApp}}, admin...),
			[]string{"update", "deletion", "non_fast_forward"}, true, "test"))
		p.recordRulesets(t)
		ps := p.ownerHost(t).Validate(ctx, goodHostProfile())
		if got := problems(t, ps); got != "error:ruleset_missing" || !strings.Contains(ps[0].Message, "required_status_checks") {
			t.Errorf("got %q %v, want ruleset_missing naming required_status_checks", got, ps)
		}
	})
}
