package github

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/mayusuk/agent-loop/internal/ports"
)

// permLevel orders GitHub App permission levels.
var permLevel = map[string]int{"": 0, "none": 0, "read": 1, "write": 2, "admin": 3}

// wantPermissions are the installation permissions each app needs: the
// union of its rows in INTEGRATION-SPEC §9.1 (work plan #16 D8).
var wantPermissions = map[ports.Identity]map[string]string{
	ports.IdentityCoder:    {"contents": "write", "issues": "read", "pull_requests": "write", "metadata": "read"},
	ports.IdentityReviewer: {"contents": "write", "issues": "read", "pull_requests": "write", "metadata": "read"},
	ports.IdentityLoop: {"issues": "write", "pull_requests": "write", "contents": "write", "checks": "read",
		"statuses": "read", "administration": "read", "metadata": "read"},
}

// optionalPermissions are the installation permissions an app may have and
// works without: new apps are created with them, and Validate warns when
// one is missing. The loop reruns a gate's job that never got a runner with
// actions: write (§9.1, TECHNICAL-SPEC §8.4 rule 4a).
var optionalPermissions = map[ports.Identity]map[string]string{
	ports.IdentityLoop: {"actions": "write"},
}

// Validate checks the code-host part of the profile against the
// repository: the profile itself (#15 D13), the apps' permissions, the
// rulesets, the admins and the base-branch rules (#16 D8–D10).
func (h *Host) Validate(ctx context.Context, p ports.ProfileCodeHost) []ports.Problem {
	var out []ports.Problem
	add := func(sev ports.Severity, code, msg, hint string) {
		out = append(out, ports.Problem{Severity: sev, Code: code, Message: msg, Hint: hint})
	}
	if p.Adapter != "github" {
		add(ports.SeverityError, "wrong_adapter", fmt.Sprintf("the profile names code-host adapter %q, not github", p.Adapter), `set code_host.adapter = "github"`)
		return out
	}
	if !strings.EqualFold(p.Repo, h.c.Repo()) {
		add(ports.SeverityError, "wrong_repo", fmt.Sprintf("the profile names repository %q, but the adapter is for %q", p.Repo, h.c.Repo()), "use the repository the GitHub Apps are installed on")
	}
	switch p.MergeMethod {
	case "", ports.MergeMethodSquash, ports.MergeMethodMerge, ports.MergeMethodRebase:
	default:
		add(ports.SeverityError, "merge_method_unsupported", fmt.Sprintf("merge_method %q isn't squash, merge or rebase", p.MergeMethod), `set merge_method = "squash"`)
	}
	base := p.BaseBranch
	if base == "" {
		base = h.base
	}
	var branch struct {
		Commit struct {
			SHA string `json:"sha"`
		} `json:"commit"`
	}
	err := h.c.Get(ctx, asLoop, h.c.RepoPath("/branches/%s", url.PathEscape(base)), nil, &branch)
	switch {
	case errors.Is(err, ports.ErrNotFound):
		add(ports.SeverityError, "base_branch_missing", fmt.Sprintf("base branch %q doesn't exist in %s", base, h.c.Repo()), "set base_branch to the repository's default branch")
		return out
	case err != nil:
		add(ports.SeverityError, "branches_unreadable", fmt.Sprintf("can't read branch %q: %v", base, err), "check the loop app is installed with contents: write")
		return out
	}
	out = append(out, h.validatePermissions(ctx)...)
	out = append(out, h.validateRulesets(ctx, base)...)
	out = append(out, h.validateAdmins(ctx, p.Owners)...)
	out = append(out, h.validateBaseRules(ctx, base, p.Gates)...)
	out = append(out, h.validateGates(ctx, p.Gates, base, branch.Commit.SHA)...)
	return out
}

// validateGates warns about each profile gate that the repository has
// never reported (FR-1 AC2, work plan #23 D11), and about differences
// between the gates and the checks GitHub requires (gateDifferences). A
// misspelt gate would otherwise hold an item in merging until the merge
// stage's time limit.
//
// That the base branch requires a gate doesn't show that it exists: init
// copies the names from the profile. But while the repository has reported
// no check at all, its CI may just not have run yet, so a required gate
// isn't warned about then (work plan #612 D9).
func (h *Host) validateGates(ctx context.Context, gates []string, base, tip string) []ports.Problem {
	if len(gates) == 0 {
		return nil
	}
	unreadable := func(err error) []ports.Problem {
		return []ports.Problem{{Severity: ports.SeverityError, Code: "gates_unreadable",
			Message: fmt.Sprintf("can't read the checks reported on branch %q: %v", base, err),
			Hint:    "check the loop app has checks: read, statuses: read and pull_requests: write"}}
	}
	required, err := h.baseRequiredChecks(ctx, base)
	if err != nil {
		return unreadable(err)
	}
	unseen, anySeen, err := h.unseenGates(ctx, gates, base, tip)
	if err != nil {
		return unreadable(err)
	}
	var out []ports.Problem
	for _, g := range unseen {
		where, hint := "", "check the name against the checks a pull request shows, or remove it from gates"
		if slices.ContainsFunc(required, func(c requiredCheck) bool { return c.name == g }) {
			if !anySeen {
				continue
			}
			where = ", although the branch requires it"
			hint = "check the name against the checks a pull request shows, and correct it both in gates and in the ruleset or branch protection that requires it"
		}
		out = append(out, ports.Problem{Severity: ports.SeverityWarning, Code: "gate_unknown",
			Message: fmt.Sprintf("gate %q has no check run or status on the tip of branch %q or its latest pull requests%s, so it may be misspelt; an item waits in merging for a gate that never reports, until the merge stage's time limit", g, base, where),
			Hint:    hint})
	}
	return append(out, h.gateDifferences(ctx, gates, base, required)...)
}

// gateDifferences warns where a non-empty gates and the base branch's
// required checks disagree (work plan #612 D10). GitHub refuses a merge
// until every required check passes, but the loop waits only for its gates.
// The other way round, a gate that GitHub doesn't require is fine next to
// rules the owner wrote, and is reported only when the ruleset that init
// made for the gates requires others.
func (h *Host) gateDifferences(ctx context.Context, gates []string, base string, required []requiredCheck) []ports.Problem {
	names := map[string]bool{}
	for _, c := range required {
		names[c.name] = true
	}
	same := len(names) == len(gates)
	for _, g := range gates {
		same = same && names[g]
	}
	if len(required) == 0 || same {
		return nil
	}
	// validateRulesets reports rulesets that can't be read. Every check
	// then counts as binding.
	ds, _, _ := readRulesets(ctx, h.c)
	ours, bypassed := map[int64]bool{}, map[int64]bool{}
	for _, d := range ds {
		ours[d.ID] = d.Name == RulesetNameChecks && isRepoRuleset(d)
		bypassed[d.ID] = h.loopBypasses(d)
	}
	var out []ports.Problem
	fromInit, reported := false, map[string]bool{}
	for _, c := range required {
		fromInit = fromInit || ours[c.ruleset]
		// A check the loop app bypasses doesn't hold its merges, and
		// validateRulesets reports the bypass.
		if bypassed[c.ruleset] || slices.Contains(gates, c.name) || reported[c.name] {
			continue
		}
		reported[c.name] = true
		out = append(out, ports.Problem{Severity: ports.SeverityWarning, Code: "required_check_not_in_gates",
			Message: fmt.Sprintf("branch %q requires the check %q, which isn't in the profile's gates: the loop doesn't wait for it, and GitHub refuses the loop's merges until it passes", base, c.name),
			Hint:    "add it to gates if it runs on every push to a pull request, or remove it from the ruleset or branch protection that requires it; a check that runs only later, such as after an approval, must stay out of gates, or every item waits for it until the time limit"})
	}
	if !fromInit {
		return out
	}
	for _, g := range gates {
		if !names[g] {
			out = append(out, ports.Problem{Severity: ports.SeverityWarning, Code: "gate_not_required",
				Message: fmt.Sprintf("ruleset %q doesn't require the gate %q on branch %q, so only the loop waits for it, not GitHub", RulesetNameChecks, g, base),
				Hint:    fmt.Sprintf("add it to the ruleset's checks on GitHub (agent-loop init never changes them), or delete ruleset %q and run agent-loop init again; if only the loop should wait for it, ignore this warning", RulesetNameChecks)})
		}
	}
	return out
}

// recentPulls is how many pull requests unseenGates reads.
const recentPulls = 5

// unseenGates returns the gates with no check run or status on the base
// branch's tip or, for those the tip doesn't have, on the heads of the
// pull requests into it that were updated last: a gate that runs only on
// pull requests never reports on the tip. anySeen says whether any of the
// commits it read has a check at all.
func (h *Host) unseenGates(ctx context.Context, gates []string, base, tip string) (unseen []string, anySeen bool, err error) {
	unseen = slices.Clone(gates)
	read := func(sha string) error {
		runs, statuses, err := h.commitChecks(ctx, sha)
		if err != nil {
			return err
		}
		anySeen = anySeen || len(runs)+len(statuses) > 0
		unseen = slices.DeleteFunc(unseen, func(g string) bool {
			return slices.ContainsFunc(runs, func(r checkRun) bool { return r.Name == g }) ||
				slices.ContainsFunc(statuses, func(s commitStatus) bool { return s.Context == g })
		})
		return nil
	}
	if tip != "" {
		if err := read(tip); err != nil {
			return nil, false, err
		}
	}
	if len(unseen) == 0 {
		return nil, anySeen, nil
	}
	var pulls []pullRequest
	q := url.Values{"state": {"all"}, "base": {base}, "sort": {"updated"}, "direction": {"desc"}, "per_page": {strconv.Itoa(recentPulls)}}
	if err := h.c.Get(ctx, asLoop, h.c.RepoPath("/pulls"), q, &pulls); err != nil {
		return nil, false, err
	}
	for _, p := range pulls[:min(len(pulls), recentPulls)] {
		if len(unseen) == 0 {
			break
		}
		if err := read(p.Head.SHA); err != nil {
			return nil, false, err
		}
	}
	return unseen, anySeen, nil
}

// validatePermissions compares each app's installed permissions with §9.1
// (FR-13 AC4, NFR-4 AC1).
func (h *Host) validatePermissions(ctx context.Context) []ports.Problem {
	var out []ports.Problem
	for _, id := range []ports.Identity{ports.IdentityCoder, ports.IdentityReviewer, ports.IdentityLoop} {
		if h.perms == nil {
			out = append(out, ports.Problem{Severity: ports.SeverityError, Code: "app_permissions_unreadable",
				Message: fmt.Sprintf("can't read the %s app's installed permissions: no app credentials", id),
				Hint:    "store the app's ID and private key, as agent-loop init does"})
			continue
		}
		got, err := h.perms.InstalledPermissions(ctx, id, h.c.Repo())
		if err != nil {
			out = append(out, ports.Problem{Severity: ports.SeverityError, Code: "app_permissions_unreadable",
				Message: fmt.Sprintf("can't read the %s app's installed permissions: %v", id, err),
				Hint:    fmt.Sprintf("check the %s app is installed on %s and its key is stored", id, h.c.Repo())})
			continue
		}
		want, optional := wantPermissions[id], optionalPermissions[id]
		names := map[string]bool{}
		for k := range got {
			names[k] = true
		}
		for k := range want {
			names[k] = true
		}
		keys := make([]string, 0, len(names))
		for k := range names {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if o, ok := optional[k]; ok && permLevel[got[k]] <= permLevel[o] {
				continue
			}
			g, w := permLevel[got[k]], permLevel[want[k]]
			switch {
			case g > w:
				out = append(out, ports.Problem{Severity: ports.SeverityError, Code: "app_permission_extra",
					Message: fmt.Sprintf("the %s app has %s: %s, beyond the %s it needs", id, k, got[k], levelName(want[k])),
					Hint:    fmt.Sprintf("set %s to %s in the %s app's permissions and accept the change on the installation", k, levelName(want[k]), id)})
			case g < w:
				out = append(out, ports.Problem{Severity: ports.SeverityError, Code: "app_permission_missing",
					Message: fmt.Sprintf("the %s app has %s: %s, but needs %s", id, k, levelName(got[k]), want[k]),
					Hint:    fmt.Sprintf("grant %s: %s to the %s app and accept the change on the installation", k, want[k], id)})
			}
		}
		for _, k := range slices.Sorted(maps.Keys(optional)) {
			if permLevel[got[k]] < permLevel[optional[k]] {
				out = append(out, ports.Problem{Severity: ports.SeverityWarning, Code: "app_permission_optional",
					Message: fmt.Sprintf("the %s app has %s: %s, so %s", id, k, levelName(got[k]), optionalUse(id, k)),
					Hint:    fmt.Sprintf("optional: grant %s: %s to the %s app and accept the change on the installation", k, optional[k], id)})
			}
		}
	}
	return out
}

// optionalUse is what an installation without an optional permission lacks.
func optionalUse(id ports.Identity, perm string) string {
	if id == ports.IdentityLoop && perm == "actions" {
		return "the loop can't rerun a CI job that never got a runner and escalates the item instead"
	}
	return "a feature is off"
}

func levelName(l string) string {
	if l == "" {
		return "none"
	}
	return l
}

// validateRulesets checks the three required rulesets and the optional
// fourth (§9.8 steps 1 and 5, #16 D3, D9, D10).
func (h *Host) validateRulesets(ctx context.Context, base string) []ports.Problem {
	var out []ports.Problem
	add := func(sev ports.Severity, code, msg, hint string) {
		out = append(out, ports.Problem{Severity: sev, Code: code, Message: msg, Hint: hint})
	}
	ds, refused, err := h.rulesets(ctx)
	switch {
	case refused:
		add(ports.SeverityError, "rulesets_unsupported", fmt.Sprintf("GitHub refuses to list the rulesets of %s: rulesets need a public repository or a paid plan, and the loop app needs administration: read", h.c.Repo()),
			"make the repository public or move it to a plan with rulesets; agent-loop has no weaker fallback on GitHub")
		return out
	case err != nil:
		add(ports.SeverityError, "rulesets_unreadable", fmt.Sprintf("can't read the rulesets of %s: %v", h.c.Repo(), err), "check the loop app has administration: read")
		return out
	}
	fit := [3]*rulesetDetail{}
	for k := rulesetLoop; k <= rulesetTags; k++ {
		var why []string
		for i := range ds {
			if m := h.misfit(ds[i], k, base); m == "" {
				fit[k] = &ds[i]
				break
			} else if h.aimsAt(ds[i], k, base) {
				why = append(why, m)
			}
		}
		if fit[k] != nil {
			continue
		}
		msg := fmt.Sprintf("no active ruleset for the %s (%s)", k, strings.Join(h.includes(k, base), " or "))
		if len(why) > 0 {
			msg += ": " + strings.Join(why, "; ")
		}
		add(ports.SeverityError, "ruleset_missing", msg, "run agent-loop init to create or repair it (INTEGRATION-SPEC §9.8 step 1)")
	}
	for k, d := range fit {
		if d != nil && d.unverified {
			add(ports.SeverityError, "ruleset_bypass_unverified", fmt.Sprintf("the loop app's token can't see the bypass list of ruleset %q (the %s), and the owner's login hasn't read it since the ruleset last changed, so trust treats every open change as untrusted", d.Name, rulesetKind(k)),
				"run agent-loop project validate --owner-login, which reads the bypass lists with your login and records them for the loop")
		}
	}
	if d := fit[rulesetLoop]; d != nil && !d.unverified && !d.bypasses("Integration", h.apps.Coder) {
		add(ports.SeverityError, "ruleset_bypass_missing", fmt.Sprintf("the coder app isn't in the bypass list of ruleset %q, so it can't push to the loop's branches", d.Name),
			fmt.Sprintf("add the coder app (app ID %d) to the ruleset's bypass list", h.apps.Coder))
	}
	if d := fit[rulesetBase]; d != nil && !h.loopBypasses(*d) {
		add(ports.SeverityError, "ruleset_bypass_missing", fmt.Sprintf("the loop app isn't in the bypass list of ruleset %q, so it can't merge", d.Name),
			fmt.Sprintf("add the loop app (app ID %d) to the ruleset's bypass list", h.apps.Loop))
	}
	out = append(out, h.loopBypassProblems(ds, fit[rulesetBase], base)...)
	if !h.othersCovered(ds, fit) {
		add(ports.SeverityWarning, "ruleset_other_branches_missing", "no ruleset keeps the coder app off branches outside the loop's prefix, so it can push to them (they stay untrusted until the owner approves them)",
			"let agent-loop init create the optional ruleset for other branches")
	} else if d := h.staleOthersRuleset(ds); d != nil {
		add(ports.SeverityWarning, "ruleset_other_branches_stale", fmt.Sprintf("ruleset %q excludes %s, which on GitHub misses nested branches such as %splan/<key>, so it keeps the coder app off them", d.Name, h.legacyIncludes(rulesetLoop)[0], h.prefix),
			fmt.Sprintf("run agent-loop init to repair it, or change the exclude to %s", loopInclude(h.prefix)))
	}
	return out
}

// validateAdmins fails on each admin who isn't an owner account (§9.8 step
// 2).
func (h *Host) validateAdmins(ctx context.Context, owners []ports.OwnerAccount) []ports.Problem {
	ids := map[string]bool{}
	for _, o := range owners {
		ids[o.ID] = true
	}
	if len(owners) == 0 {
		ids = h.owners
	}
	admins, err := h.admins(ctx)
	if err != nil {
		return []ports.Problem{{Severity: ports.SeverityError, Code: "admins_unreadable",
			Message: fmt.Sprintf("can't list the admins of %s: %v", h.c.Repo(), err), Hint: "check the loop app is installed on the repository"}}
	}
	var out []ports.Problem
	for _, a := range admins {
		if !ids[strconv.FormatInt(a.ID, 10)] {
			out = append(out, ports.Problem{Severity: ports.SeverityError, Code: "admin_not_owner",
				Message: fmt.Sprintf("%s (ID %d) is an admin of %s but not an owner account, and admins bypass the loop's rulesets", a.Login, a.ID, h.c.Repo()),
				Hint:    fmt.Sprintf("lower %s to write access, or add them to owners in the profile", a.Login)})
		}
	}
	return out
}

// baseRules are the base branch's merge rules, from its rulesets and
// classic protection together.
type baseRules struct {
	checks              bool // at least one required status check
	strict              bool // "up to date", on a rule that has checks
	threads, codeOwners bool
	approvals           int
}

// readBaseRules reads the base branch's rules. A rule set it can't read is
// the problem it returns.
func (h *Host) readBaseRules(ctx context.Context, base string) (baseRules, *ports.Problem) {
	var br baseRules
	type rule struct {
		Type       string `json:"type"`
		Parameters struct {
			Strict     bool `json:"strict_required_status_checks_policy"`
			Approvals  int  `json:"required_approving_review_count"`
			CodeOwners bool `json:"require_code_owner_review"`
			Threads    bool `json:"required_review_thread_resolution"`
			Checks     []struct {
				Context string `json:"context"`
			} `json:"required_status_checks"`
		} `json:"parameters"`
	}
	rules, err := List[rule](ctx, h.c, asLoop, h.c.RepoPath("/rules/branches/%s", url.PathEscape(base)), nil)
	if err != nil {
		return br, &ports.Problem{Severity: ports.SeverityError, Code: "branch_rules_unreadable",
			Message: fmt.Sprintf("can't read the rules of branch %q: %v", base, err), Hint: "check the loop app is installed on the repository"}
	}
	for _, r := range rules {
		switch r.Type {
		case "required_status_checks":
			if len(r.Parameters.Checks) > 0 { // GitHub ignores strict without checks
				br.checks = true
				br.strict = br.strict || r.Parameters.Strict
			}
		case "pull_request":
			br.threads = br.threads || r.Parameters.Threads
			br.codeOwners = br.codeOwners || r.Parameters.CodeOwners
			br.approvals = max(br.approvals, r.Parameters.Approvals)
		}
	}
	var classic struct {
		Checks *struct {
			Strict   bool     `json:"strict"`
			Contexts []string `json:"contexts"`
		} `json:"required_status_checks"`
		Reviews *struct {
			Approvals  int  `json:"required_approving_review_count"`
			CodeOwners bool `json:"require_code_owner_reviews"`
		} `json:"required_pull_request_reviews"`
		Conversation *struct {
			Enabled bool `json:"enabled"`
		} `json:"required_conversation_resolution"`
	}
	err = h.c.Get(ctx, asLoop, h.c.RepoPath("/branches/%s/protection", url.PathEscape(base)), nil, &classic)
	switch {
	case errors.Is(err, ports.ErrNotFound): // no classic protection
	case err != nil:
		return br, &ports.Problem{Severity: ports.SeverityError, Code: "branch_rules_unreadable",
			Message: fmt.Sprintf("can't read the protection of branch %q: %v", base, err), Hint: "check the loop app has administration: read"}
	default:
		if classic.Checks != nil && len(classic.Checks.Contexts) > 0 {
			br.checks = true
			br.strict = br.strict || classic.Checks.Strict
		}
		if classic.Reviews != nil {
			br.approvals = max(br.approvals, classic.Reviews.Approvals)
			br.codeOwners = br.codeOwners || classic.Reviews.CodeOwners
		}
		if classic.Conversation != nil {
			br.threads = br.threads || classic.Conversation.Enabled
		}
	}
	return br, nil
}

// RequiredApprovals is how many approving reviews the base branch's rules
// and protection require (FR-4 AC7): the worker approves with the reviewer
// only when it is more than zero (work plan #22 D13).
func (h *Host) RequiredApprovals(ctx context.Context) (int, error) {
	br, p := h.readBaseRules(ctx, h.base)
	if p != nil {
		return 0, errors.New("github: " + p.Message)
	}
	return br.approvals, nil
}

// validateBaseRules reports the base-branch rules the loop can't meet, and
// a missing "up to date" rule (§9.7). With no required checks there is
// nothing to turn "up to date" on in, and GitHub ignores the setting, so
// that is a warning of its own; its fix names gates, the profile's (#542).
func (h *Host) validateBaseRules(ctx context.Context, base string, gates []string) []ports.Problem {
	var out []ports.Problem
	add := func(sev ports.Severity, code, msg, hint string) {
		out = append(out, ports.Problem{Severity: sev, Code: code, Message: msg, Hint: hint})
	}
	br, p := h.readBaseRules(ctx, base)
	if p != nil {
		return []ports.Problem{*p}
	}
	strict, threads, codeOwners, approvals := br.strict, br.threads, br.codeOwners, br.approvals
	if threads {
		add(ports.SeverityError, "conversation_resolution_required", fmt.Sprintf("branch %q requires conversation resolution, which refuses merges the loop makes with open findings below the threshold or manual comments cleared by a ruling", base),
			"turn off \"Require conversation resolution before merging\" on the base branch (owner decision N4a)")
	}
	switch {
	case !br.checks:
		which, offer := "the checks a merge should wait for", ""
		if len(gates) > 0 {
			which = "the profile's gates (" + strings.Join(gates, ", ") + ")"
			offer = "; agent-loop init offers to create such a ruleset"
		}
		add(ports.SeverityWarning, "required_checks_missing", fmt.Sprintf("branch %q has no required status checks, so GitHub can't require branches to be up to date before merging either, and a base that moves during a merge can merge a head without the base tip", base),
			fmt.Sprintf("require %s, with \"Require branches to be up to date before merging\" on, in a ruleset other than %q or in classic branch protection; the loop app bypasses that ruleset, so a check added there wouldn't apply to its merges%s", which, RulesetNameBase, offer))
	case !strict:
		add(ports.SeverityWarning, "up_to_date_not_required", fmt.Sprintf("branch %q doesn't require branches to be up to date before merging, so a base that moves during a merge can merge a head without the base tip", base),
			"turn on \"Require branches to be up to date before merging\" in the base branch's required status checks")
	}
	if approvals > 0 {
		add(ports.SeverityWarning, "approvals_required", fmt.Sprintf("branch %q requires %d approving review(s); the reviewer app's approval counts only because the app is installed with contents: write (#343), so it must stay installed with it", base, approvals),
			"if the loop can't merge, raise the reviewer app's Contents permission to write in its GitHub settings and accept the installation update (conformance C14)")
	}
	if codeOwners {
		add(ports.SeverityWarning, "code_owner_review_required", fmt.Sprintf("branch %q requires review from code owners, which the reviewer app can't give unless it is one", base),
			"turn off \"Require review from Code Owners\", or make the reviewer app a code owner")
	}
	return out
}

// othersCovered reports whether a ruleset other than the loop and base
// ones keeps the coder app off every branch (§9.8 step 1, #16 D10).
func (h *Host) othersCovered(ds []rulesetDetail, fit [3]*rulesetDetail) bool {
	for i := range ds {
		d := &ds[i]
		if d == fit[rulesetLoop] || d == fit[rulesetBase] || d.Target != "branch" || d.Enforcement != "active" || !d.hasRule("update") ||
			d.BypassActors == nil || d.bypasses("Integration", h.apps.Coder) || h.staleOthers(*d) {
			continue
		}
		for _, p := range d.Conditions.RefName.Include {
			if p == "~ALL" || p == "refs/heads/**/*" {
				return true
			}
		}
	}
	return false
}

// loopBypassProblems reports each active branch ruleset on the base branch,
// other than the loop's base ruleset, that holds rules beyond the push
// rules and lets the loop app bypass it: the loop's merges would skip the
// project's own rules, which still apply to them (§9.8 step 1, work plan
// #71 D1, D2). The loop's own base ruleset, found by its name (#24 D18),
// must keep the loop app in its bypass list, so its fix is to drop the
// other rules; when no ruleset fits the base branch, ruleset_missing
// already says that, so it isn't reported twice (work plan #71 D3).
func (h *Host) loopBypassProblems(ds []rulesetDetail, baseRS *rulesetDetail, base string) []ports.Problem {
	if h.apps.Loop == 0 {
		return nil
	}
	ref := "refs/heads/" + base
	var out []ports.Problem
	for i := range ds {
		d := &ds[i]
		if d == baseRS || d.Target != "branch" || d.Enforcement != "active" || !h.loopBypasses(*d) ||
			!slices.ContainsFunc(d.Conditions.RefName.Include, func(p string) bool { return refMatches(p, ref) }) ||
			slices.ContainsFunc(d.Conditions.RefName.Exclude, func(p string) bool { return refMatches(p, ref) }) {
			continue
		}
		var skipped []string
		for _, r := range d.Rules {
			if !slices.Contains(basePushRules, r.Type) && !slices.Contains(skipped, r.Type) {
				skipped = append(skipped, r.Type)
			}
		}
		if len(skipped) == 0 {
			continue
		}
		hint := fmt.Sprintf("remove the loop app from the bypass list of ruleset %q; the loop app bypasses only the ruleset agent-loop init creates for the base branch (INTEGRATION-SPEC §9.8 step 1)", d.Name)
		if d.Name == RulesetNameBase && isRepoRuleset(*d) {
			if baseRS == nil && h.aimsAt(*d, rulesetBase, base) {
				continue // ruleset_missing reports it, with init's repair
			}
			hint = fmt.Sprintf("remove the rules %s from ruleset %q and keep them in a ruleset the loop app doesn't bypass: the loop app bypasses this ruleset to merge, so it may hold only the push rules (INTEGRATION-SPEC §9.8 step 1)", strings.Join(skipped, ", "), d.Name)
		}
		out = append(out, ports.Problem{Severity: ports.SeverityError, Code: "ruleset_bypasses_base_rules",
			Message: fmt.Sprintf("the loop app (app ID %d) is in the bypass list of ruleset %q on branch %q, so its merges skip the rules %s, which must still apply to them", h.apps.Loop, d.Name, base, strings.Join(skipped, ", ")),
			Hint:    hint})
	}
	return out
}

// refMatches reports whether the ruleset ref pattern p selects ref: ~ALL,
// or an fnmatch-style pattern where * matches within one path segment and
// **/ zero or more whole segments. A ** not followed by / behaves like *,
// as GitHub's rulesets do (live probes, work plan #329 D3, which corrects
// #71 D2). ~DEFAULT_BRANCH was resolved by rulesets.
func refMatches(p, ref string) bool {
	if p == "~ALL" || p == ref {
		return true
	}
	if !strings.ContainsAny(p, "*?") {
		return false
	}
	var b strings.Builder
	b.WriteString("^")
	for i := 0; i < len(p); i++ {
		switch {
		case strings.HasPrefix(p[i:], "**/"):
			b.WriteString("(?:.*/)?")
			i += 2
		case strings.HasPrefix(p[i:], "**"):
			b.WriteString("[^/]*")
			i++
		case p[i] == '*':
			b.WriteString("[^/]*")
		case p[i] == '?':
			b.WriteString("[^/]")
		default:
			b.WriteString(regexp.QuoteMeta(p[i : i+1]))
		}
	}
	b.WriteString("$")
	re, err := regexp.Compile(b.String())
	return err == nil && re.MatchString(ref)
}
