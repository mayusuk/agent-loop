package core

import (
	"slices"
	"strings"

	"github.com/mayusuk/agent-loop/contract"
)

// The trust causes a code host reports (INTEGRATION-SPEC §9.8). They mirror
// ports.TrustCause, which core can't import.
const (
	CauseFork                = "fork"
	CauseBranchOutsidePrefix = "branch_outside_prefix"
	CauseRulesetMissing      = "ruleset_missing"
	CauseRulesetChanged      = "ruleset_changed"
	CauseAdminNotOwner       = "admin_not_owner"
	CausePushedBeforeRuleset = "pushed_before_ruleset"
)

// TrustReport is the code host's pre-stage trust check (CodeHost.Trust): the
// causes, and the commits not reachable from the base tip that they make
// untrusted. A report with no causes is trusted. It applies no approvals.
type TrustReport struct {
	// Head is the change's head the check was made on. A report recorded
	// before this field existed has none.
	Head    string `json:",omitempty"`
	Causes  []string
	Commits []string
}

// TrustVerdict is a report with the owner's approvals applied.
type TrustVerdict struct {
	Untrusted bool
	Fork      bool
	// Commits are the named commits the owner hasn't approved.
	Commits []string
	// Reason is the escalation's reason code (work plan #11 D4).
	Reason string
	// Causes are the report's trust causes, in its order, which the
	// escalation names (TECHNICAL-SPEC §8.3, work plan #401 D2).
	Causes []string
}

// Check applies the owner's approvals to the report (FR-13 AC5, AC6). A fork
// is always untrusted and never approved. Otherwise the change is untrusted
// when a cause names at least one commit that isn't approved (work plan #11
// D3). The workflow uses it for the pre-stage check; the core uses it again
// on TrustRefused and on every merge check.
func (t TrustReport) Check(approved []string) TrustVerdict {
	if len(t.Causes) == 0 {
		return TrustVerdict{}
	}
	v := TrustVerdict{Fork: slices.Contains(t.Causes, CauseFork)}
	for _, c := range t.Commits {
		if !slices.Contains(approved, c) && !slices.Contains(v.Commits, c) {
			v.Commits = append(v.Commits, c)
		}
	}
	v.Untrusted = v.Fork || len(v.Commits) > 0
	if !v.Untrusted {
		return TrustVerdict{}
	}
	v.Reason = trustReason(t.Causes)
	v.Causes = slices.Clone(t.Causes)
	return v
}

// trustReason picks the reason code by a fixed precedence (work plan #11 D4).
func trustReason(causes []string) string {
	switch {
	case slices.Contains(causes, CauseFork):
		return ReasonForkChange
	case slices.Contains(causes, CauseBranchOutsidePrefix):
		return ReasonBranchOutsidePrefix
	}
	return ReasonUntrustedCommit
}

// TrustRefused: a trust check found the change untrusted, so the handler of
// the run RunID names didn't start: the workflow's pre-stage check (work plan
// #11 D2), or the worker's before it builds the project's environment or runs
// a handler on another commit than the checked one (TECHNICAL-SPEC §8.3).
type TrustRefused struct {
	At
	RunID  string
	Report TrustReport
	// Pushed is as in DailyLimitReached.
	Pushed string `json:",omitempty"`
}

// needsTrust reports whether a stage start needs the pre-stage trust check:
// implement on an existing change, address, and in a project with an
// environment also review, and implement with no change (FR-13 AC5,
// TECHNICAL-SPEC §8.3).
func (d *decision) needsTrust(st contract.Stage) bool {
	if d.s.Change == nil {
		// The environment would be built from a branch that has commits.
		return st == contract.StageImplement && d.p.Environment
	}
	return st == contract.StageImplement || st == contract.StageAddress ||
		// The review's environment is built from the change itself.
		st == contract.StageReview && d.p.Environment
}

func (d *decision) trustRefused(e TrustRefused) {
	r := d.current(e.RunID)
	if r == nil || d.s.Change == nil && r.Stage != contract.StageImplement {
		return
	}
	d.seenHead(e.Pushed)
	v := e.Report.Check(d.s.ApprovedCommits)
	if !v.Untrusted {
		// Every named commit is approved: start the run after all.
		d.emit(d.runStageAction(r))
		d.rule = "FR-13 AC6 named commits approved: start"
		return
	}
	d.uncountBaseUpdate()
	d.keepFix(false)
	d.escalateUntrusted(v, e.Report.Causes, r.Stage, "FR-13 AC5 untrusted change before "+string(r.Stage))
}

// escalateUntrusted escalates an untrusted change, naming its trust causes
// and commits (FR-13 AC5, TECHNICAL-SPEC §8.3). The decision's rule also
// names the code host's trust causes, which the reason code doesn't (issue
// #398).
func (d *decision) escalateUntrusted(v TrustVerdict, causes []string, st contract.Stage, rule string) {
	d.escalate(Escalation{Reason: v.Reason, Stage: st, Trust: true, Fork: v.Fork, Commits: v.Commits, TrustCauses: v.Causes}, rule+causesText(causes))
}

// causesText is " (causes: a, b)" for a rule, or "" when there are none.
func causesText(causes []string) string {
	if len(causes) == 0 {
		return ""
	}
	return " (causes: " + strings.Join(causes, ", ") + ")"
}

// approve records the owner's approval of a trust escalation's commits on
// resume. A fork is never approved (FR-13 AC6, work plan #11 D5).
func (d *decision) approve(esc Escalation) {
	if !esc.Trust || esc.Fork || len(esc.Commits) == 0 {
		return
	}
	for _, c := range esc.Commits {
		if !slices.Contains(d.s.ApprovedCommits, c) {
			d.s.ApprovedCommits = append(d.s.ApprovedCommits, c)
		}
	}
	d.emit(ApproveCommits{Key: d.key("approve"), Commits: slices.Clone(esc.Commits)})
}
