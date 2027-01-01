package workflows

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/internal/core"
	"github.com/mayusuk/agent-loop/internal/ports"
	"go.temporal.io/sdk/activity"
)

// The adapter activities: the writes and reads the core's actions need,
// made as the loop identity by the adapters. Each write passes on the
// action's idempotency key, which names the workflow ID and the claim
// number (TECHNICAL-SPEC §9), so these activities may be retried by
// Temporal (§6.5). They run no handler and issue no handler token.

// MarkerRequest is a SetMarker action on an item.
type MarkerRequest struct {
	Item   string
	Action core.SetMarker
	// Change is the item's change, for a marker that goes on the change
	// (Action.OnChange: aborted, FR-10 AC7).
	Change string
}

// SetMarker sets or clears a loop marker on the item, or on its change
// when the action says so.
func (a *Activities) SetMarker(ctx context.Context, req MarkerRequest) error {
	if req.Action.OnChange {
		if req.Change == "" {
			return nil // no change to mark
		}
		return a.Host.SetLabel(ctx, ports.ChangeRef(req.Change), ports.Marker(req.Action.Marker), req.Action.On, ports.IdemKey(req.Action.Key))
	}
	return a.Tracker.SetMarker(ctx, ports.ItemRef(req.Item), ports.Marker(req.Action.Marker), req.Action.On, ports.IdemKey(req.Action.Key))
}

// StatusRequest is a PostStatus action on an item.
type StatusRequest struct {
	Item   string
	Claim  int
	Action core.PostStatus
	// DetailFile is the StageReport's DetailFile when the status is for a
	// needs_owner or blocked result: the handler's question or reason,
	// quoted in the comment.
	DetailFile string
}

// PostStatus posts a loop status comment: plain language for the owner,
// then a status record (INTEGRATION-SPEC §6.5). An escalation mentions the
// owner accounts and says what they need to do (FR-10 AC1, FR-11 AC3).
func (a *Activities) PostStatus(ctx context.Context, req StatusRequest) (string, error) {
	act := req.Action
	rec, err := record(contract.Record{
		Type: contract.RecordStatus, Key: act.Key, Item: req.Item, Event: act.Event, Reason: act.Reason,
		Claim: req.Claim, FindingIDs: act.FindingIDs, CommentIDs: act.CommentIDs, Commits: act.Commits,
		RoundsAdded: act.RoundsAdded, TrustCauses: act.TrustCauses, Gates: act.Gates, Attempt: act.Attempt,
	})
	if err != nil {
		return "", err
	}
	body := a.statusText(req.Item, act)
	if req.DetailFile != "" {
		b, err := os.ReadFile(req.DetailFile)
		if err != nil {
			return "", fmt.Errorf("workflows: status detail: %w", err)
		}
		if q := strings.TrimSpace(string(b)); q != "" {
			body += "\n\nThe handler wrote:\n\n" + quote(q)
		}
	}
	if act.Event == contract.EventEscalate {
		if m := a.mention(); m != "" {
			body = m + " " + body
		}
	}
	ref, err := a.Tracker.Comment(ctx, ports.ItemRef(req.Item), rec, a.text(body), ports.IdemKey(act.Key))
	return string(ref), err
}

// mention is "@login" for each owner account with a login.
func (a *Activities) mention() string {
	var m []string
	for _, o := range a.Owners {
		if o.Login != "" {
			m = append(m, "@"+o.Login)
		}
	}
	return strings.Join(m, " ")
}

func quote(s string) string {
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		lines[i] = "> " + l
	}
	return strings.Join(lines, "\n")
}

// reasonText is the plain-language cause of each reason code.
var reasonText = map[string]string{
	core.ReasonRoundLimit:                "the review round allowance is used up and a blocking finding is still open",
	core.ReasonWorkerLost:                "the worker was lost during the stage three times",
	core.ReasonRetriesExhausted:          "the stage failed on every attempt",
	core.ReasonTimeLimit:                 "the stage reached its time limit",
	core.ReasonNeedsOwner:                "the handler has a question for the owner",
	core.ReasonBlockedNoDependency:       "the handler is blocked and named no dependency",
	core.ReasonDependencyNotDone:         "the dependency was closed without being done",
	core.ReasonBaseUpdateLimit:           "the change conflicts with its base branch, or is behind it, and the loop's base updates are used up; merge the base branch into the change before you resume, or the item comes straight back to you",
	core.ReasonUntrustedCommit:           "the change has commits the loop can't trust",
	core.ReasonBranchOutsidePrefix:       "the change's branch isn't under the loop's branch prefix; push it to the item's loop branch instead, or approve its commits by resuming",
	core.ReasonForkChange:                "the change is from a fork, which the loop never trusts",
	core.ReasonEmptyReviewNeedsDismissal: "an empty \"changes requested\" review blocks the merge; only dismissing it clears it",
	core.ReasonGateFailed:                "a required gate failed, and the coder has no gate fix left (or the address handler can't fix gates)",
	core.ReasonEnvironmentCheckFailed:    "the project's environment check failed, and the coder can't fix it any more",
	core.ReasonBaseGateFailed:            "a required gate failed, and it fails on the base branch too, so the change didn't cause it",
	core.ReasonGateNotStarted:            "a required gate's job never got a runner, so nothing was tested, and the loop can't run it again",
	core.ReasonMergeRefused:              "the code host refused the merge",
	core.ReasonMergeFailed:               "the merge call failed",
	core.ReasonInvalidTaskList:           "the plan's task list is invalid, so no item was created",
	core.ReasonPlanNotApproved:           "the latest change to the plan was not merged by an owner account, so no item was created",
	core.ReasonMergedByNonOwner:          "the plan or a change to it was merged by an account that is not an owner, so materialise didn't run",
}

// trustCauseText is what failed for each trust cause and what the owner
// does about it (INTEGRATION-SPEC §9.8, work plan #401 D3). The fork text
// follows FR-13 AC6 and the branch_outside_prefix text INTEGRATION-SPEC §6.2.
var trustCauseText = map[string]string{
	core.CauseFork:                "the change comes from a fork, and the loop never trusts or approves a fork's commits, so resuming doesn't approve them. Take the change over by hand, abort the item or close it",
	core.CauseBranchOutsidePrefix: "the change's branch isn't under the loop's branch prefix, so the loop can't tell who pushed to it. Push the branch to the item's loop branch (`<branch_prefix><item-key>`) instead, or check the commits and resume to approve them",
	core.CauseRulesetMissing:      "a required ruleset (loop branches, base branch or tags) is missing or not active. Restore it (`agent-loop init` creates it), check `agent-loop project validate`, then check the commits and resume to approve them",
	core.CauseRulesetChanged:      "a required ruleset changed, or its bypass list can't be verified. Run `agent-loop project validate --owner-login` so the loop reads the bypass lists again, then check the commits and resume to approve them",
	core.CauseAdminNotOwner:       "a repository admin isn't an owner account. Remove their admin permission or add them to the owners, check `agent-loop project validate`, then check the commits and resume to approve them",
	core.CausePushedBeforeRuleset: "commits were pushed before the loop-branch ruleset was in force. Check them and resume to approve them",
}

// rerunStopText says why the loop didn't run a never-started job (again).
var rerunStopText = map[core.RerunStop]string{
	core.RerunUsedUp:    "The loop's reruns for this head are used up (`max_gate_reruns`).",
	core.RerunRefused:   "The code host refused the rerun. The loop's identity may lack the permission to rerun jobs (on GitHub, `actions: write` on the loop app, which `agent-loop project validate` checks), or the job may be too old.",
	core.RerunCancelled: "The job's run was cancelled, by a person or by the workflow's concurrency group, so the loop leaves it alone.",
	core.RerunDeadline:  "The time limit for the wait was reached.",
}

// statusText is the comment's plain-language text. It names references
// only: reason codes, stages and IDs.
func (a *Activities) statusText(item string, act core.PostStatus) string {
	var b strings.Builder
	why := reasonText[act.Reason]
	if why == "" && act.Reason != "" {
		why = "reason `" + act.Reason + "`"
	}
	switch act.Event {
	case contract.EventEscalate:
		b.WriteString("agent-loop needs you: " + why + ".")
		if act.Stage != "" {
			b.WriteString(" Stage: " + string(act.Stage) + ".")
		}
	case contract.EventClaim:
		b.WriteString(claimText(act))
	case contract.EventBlocked:
		b.WriteString("agent-loop is waiting: the item is blocked")
		if act.Dependency != "" {
			b.WriteString(" by " + act.Dependency + ". It continues when that item is done")
		}
		b.WriteString(".")
	case contract.EventGateFix:
		fmt.Fprintf(&b, "agent-loop: a required gate failed, so the coder is fixing it before the review (gate fix %d).", act.Attempt)
	case contract.EventEnvironmentFix:
		fmt.Fprintf(&b, "agent-loop: the environment check failed at this commit, so the coder is fixing it before the result is posted (environment fix %d).", act.Attempt)
	case contract.EventResume:
		b.WriteString("agent-loop resumed this item.")
		if act.RoundsAdded != nil && *act.RoundsAdded > 0 {
			fmt.Fprintf(&b, " Review rounds added: %d.", *act.RoundsAdded)
		}
	default:
		fmt.Fprintf(&b, "agent-loop: %s", act.Event)
		if why != "" {
			b.WriteString(": " + why)
		}
		b.WriteString(".")
	}
	list := func(name string, ids []string) {
		if len(ids) > 0 {
			b.WriteString("\n\n" + name + ": " + strings.Join(ids, ", "))
		}
	}
	list("Findings", act.FindingIDs)
	list("Manual comments", act.CommentIDs)
	if len(act.TrustCauses) > 0 {
		b.WriteString("\n\nTrust checks that failed:")
		for _, c := range act.TrustCauses {
			b.WriteString("\n- `" + c + "`")
			if t := trustCauseText[c]; t != "" {
				b.WriteString(": " + t + ".")
			}
		}
	}
	list("Commits", act.Commits)
	list("Gates", act.Gates)
	if act.Event == contract.EventEscalate && act.Reason == core.ReasonGateFailed && act.Attempt > 0 {
		fmt.Fprintf(&b, "\n\nGate fixes tried: %d.", act.Attempt)
	}
	if c := act.EnvironmentCheck; c != nil {
		what := a.checkText(*c)
		b.WriteString("\n\n" + strings.ToUpper(what[:1]) + what[1:] + ".")
		if act.Event == contract.EventEscalate {
			if act.NoEnvironmentFixes {
				b.WriteString("\n\nThe " + string(act.Stage) + " handler doesn't support environment fixes (it declares a contract below 1.2).")
			}
			if act.Attempt > 0 {
				fmt.Fprintf(&b, "\n\nEnvironment fixes tried: %d.", act.Attempt)
			}
			b.WriteString("\n\nResuming runs the check again on the branch's head, so push a fix first if the change needs one.")
		}
		b.WriteString("\n\nThe check's log is on the worker: `agent-loop log " + item + "`.")
	}
	if l := act.LateHost; l != nil {
		fmt.Fprintf(&b, "\n\nNo handler ran. The whole limit went to a wait for the code host, which didn't show the pushed commit %s: it still showed %s. A longer time limit doesn't help. Resume once the code host shows that commit on the change.", l.Commit, l.Shown)
		b.WriteString("\n\nThe run's log is on the worker: `agent-loop log " + item + "`.")
	}
	if act.Event == contract.EventEscalate && act.Reason == core.ReasonGateNotStarted {
		list("Jobs that never started", act.Links)
		if act.Attempt > 0 {
			fmt.Fprintf(&b, "\n\nReruns done: %d.", act.Attempt)
		}
		for _, s := range act.RerunStops {
			b.WriteString("\n\n" + rerunStopText[s])
		}
		b.WriteString("\n\nThe coder didn't run. Run the job again yourself, then resume.")
	}
	if act.Event == contract.EventEscalate {
		b.WriteString("\n\nWhen it is settled, remove `needs-owner` to resume the item.")
	}
	return b.String()
}

// NotifyRequest is a Notify action on an item, or on a mint when Mint is
// set: Item is then the mint ID (work plan #158 D9). With Plan set, Item
// is the plan key, Detail names the problem (an invalid list) and Merge
// the merged change the escalation names (work plan #159 D5).
type NotifyRequest struct {
	Item   string
	URL    string
	Mint   bool   `json:",omitempty"`
	Plan   bool   `json:",omitempty"`
	Detail string `json:",omitempty"`
	Merge  string `json:",omitempty"`
	Action core.Notify
}

// mintText is a mint notification's message (work plan #158 D9).
func mintText(mint string, act core.Notify) string {
	switch act.Event {
	case core.EventMintRefused:
		return fmt.Sprintf("Mint %s was refused: the daily limit is reached. Run agent-loop mint again after 00:00.", mint)
	case core.EventComplete:
		return fmt.Sprintf("Mint %s: nothing is left to plan, so the project is complete.", mint)
	}
	if why := reasonText[act.Reason]; why != "" {
		return fmt.Sprintf("Mint %s needs you: %s. Run agent-loop mint again when it is settled.", mint, why)
	}
	return fmt.Sprintf("Mint %s: %s %s", mint, act.Event, act.Reason)
}

// Notify notifies the owner on every channel (FR-11 AC3, TECHNICAL-SPEC
// §12).
func (a *Activities) Notify(ctx context.Context, req NotifyRequest) error {
	if a.Notifier == nil {
		return nil
	}
	act := req.Action
	msg := fmt.Sprintf("Item %s: %s", req.Item, act.Event)
	if why := reasonText[act.Reason]; why != "" {
		msg = fmt.Sprintf("Item %s needs you: %s", req.Item, why)
	}
	n := ports.Notification{Project: a.Project, Item: ports.ItemRef(req.Item), Reason: act.Reason, Message: msg, URL: req.URL, Key: ports.IdemKey(act.Key)}
	if req.Plan {
		n.Item, n.Message = "", planText(req.Item, req)
	}
	if req.Mint {
		n.Item, n.Message = "", mintText(req.Item, act)
		if act.Event != contract.EventEscalate || n.Reason == "" {
			n.Reason = string(act.Event)
		}
	}
	return a.Notifier.Notify(ctx, n)
}

// TrustCheck runs the pre-stage trust check of a change (TECHNICAL-SPEC
// §8.3). The workflow applies the owner's approvals with Check.
func (a *Activities) TrustCheck(ctx context.Context, change string) (core.TrustReport, error) {
	tr, err := a.Host.Trust(ctx, ports.ChangeRef(change))
	if err != nil {
		return core.TrustReport{}, err
	}
	logUntrusted(ctx, change, tr)
	return trustReport(tr), nil
}

// logUntrusted logs the causes and commits of a trust report that has any,
// before the owner's approvals apply: the escalation's reason code doesn't
// name the cause (issue #398).
func logUntrusted(ctx context.Context, change string, tr ports.TrustReport) {
	if len(tr.Causes) == 0 || !activity.IsActivity(ctx) {
		return
	}
	r := trustReport(tr)
	activity.GetLogger(ctx).Warn("trust check found untrusted commits", "change", change,
		"causes", strings.Join(r.Causes, ","), "commits", strings.Join(r.Commits, ","))
}

func trustReport(tr ports.TrustReport) core.TrustReport {
	r := core.TrustReport{Head: string(tr.Head)}
	for _, c := range tr.Causes {
		r.Causes = append(r.Causes, string(c))
	}
	for _, c := range tr.Commits {
		r.Commits = append(r.Commits, string(c))
	}
	return r
}

// MergeCheckRequest is a CheckMerge action.
type MergeCheckRequest struct {
	Action core.CheckMerge
}

// CheckMerge reads the merge facts right before merging (FR-7): the head,
// trust, whether the head contains the base tip, the required gates on the
// head, and the manual comments (TECHNICAL-SPEC §8.1 cause 4, work plan
// #25 D3).
func (a *Activities) CheckMerge(ctx context.Context, req MergeCheckRequest) (core.MergeChecked, error) {
	ref := ports.ChangeRef(req.Action.Change)
	// The two are read apart, so a push can land between them. A trust
	// report counts only for the head it was made on (§8.3).
	var ch ports.Change
	var tr ports.TrustReport
	err := a.retry(ctx, func() (err error) {
		if ch, err = a.Host.Change(ctx, ref); err != nil {
			return err
		}
		if tr, err = a.Host.Trust(ctx, ref); err != nil {
			return err
		}
		if tr.Head != ch.Head {
			return fmt.Errorf("%w: change %s: the trust check was made on %s, not the head %s", ports.ErrTransient, ref, tr.Head, ch.Head)
		}
		return nil
	})
	if err != nil {
		return core.MergeChecked{}, err
	}
	logUntrusted(ctx, req.Action.Change, tr)
	hasBase, err := a.Host.ContainsBase(ctx, ref)
	if err != nil {
		return core.MergeChecked{}, err
	}
	gs, err := a.Host.Gates(ctx, ref, ch.Head)
	if err != nil {
		return core.MergeChecked{}, err
	}
	if moved, err := a.movedFrom(ctx, ref, ch.Head, gs); err != nil {
		return core.MergeChecked{}, err
	} else if moved != "" {
		// Read every fact again on the new head.
		return a.CheckMerge(ctx, req)
	}
	at := core.At{Time: a.now()}
	out := core.MergeChecked{At: at, Head: string(ch.Head), Trust: trustReport(tr), ContainsBase: hasBase}
	mcs, err := a.manualEvents(ctx, ref, at)
	if err != nil {
		return core.MergeChecked{}, err
	}
	for _, e := range mcs {
		out.Manual = append(out.Manual, e.(core.ManualCommentChanged))
	}
	out.Gates = coreGates(gs)
	return out, nil
}

// movedFrom returns the change's head if it is no longer head. It is read
// after the gates, and only when one failed or never started: a push
// cancels the old head's run in a workflow whose concurrency group does
// that, before the core hears of the push (TECHNICAL-SPEC §8.4, #581).
// When the change shows another head, the tip of its branch decides, since
// GitHub's pull request can still show the head before a push.
func (a *Activities) movedFrom(ctx context.Context, ref ports.ChangeRef, head ports.Commit, gs []ports.GateResult) (ports.Commit, error) {
	if !slices.ContainsFunc(gs, func(g ports.GateResult) bool { return g.State == ports.GateFail || g.State == ports.GateNotStarted }) {
		return "", nil
	}
	ch, err := a.Host.Change(ctx, ref)
	if err != nil || ch.Head == head {
		return "", err
	}
	if ch.Fork {
		return ch.Head, nil // its branch is in another repository
	}
	tip, err := a.Git.RemoteHead(ctx, a.Repo, ch.Branch)
	switch {
	case errors.Is(err, ports.ErrNotFound):
		return ch.Head, nil // the branch is gone
	case err != nil:
		return "", fmt.Errorf("workflows: branch tip of change %s: %w", ref, err)
	case tip == head:
		return "", nil
	}
	return tip, nil
}

// GateCheckRequest is a CheckGates action.
type GateCheckRequest struct {
	Action core.CheckGates
}

// CheckGates reads the required gates on the head the core is checking,
// before a review (TECHNICAL-SPEC §8.4, INTEGRATION-SPEC §8.3). It reads
// that commit, not the change's current head: a newer head reaches the core
// as HeadMoved, or as Moved when a gate there failed or never started, and
// the core then reads the new head's gates. When a gate
// failed it also reads the gates on the base tip (§8.4 rule 2); when none
// failed and one has no result yet, whether that head conflicts with the
// base (rule 5).
func (a *Activities) CheckGates(ctx context.Context, req GateCheckRequest) (core.GatesChecked, error) {
	ref := ports.ChangeRef(req.Action.Change)
	gs, err := a.Host.Gates(ctx, ref, ports.Commit(req.Action.Head))
	if err != nil {
		return core.GatesChecked{}, err
	}
	moved, err := a.movedFrom(ctx, ref, ports.Commit(req.Action.Head), gs)
	if err != nil {
		return core.GatesChecked{}, err
	}
	if moved != "" {
		return core.GatesChecked{At: core.At{Time: a.now()}, Head: req.Action.Head, Moved: string(moved)}, nil
	}
	out := core.GatesChecked{At: core.At{Time: a.now()}, Head: req.Action.Head, Gates: coreGates(gs)}
	if slices.ContainsFunc(gs, func(g ports.GateResult) bool { return g.State == ports.GateFail }) {
		tip, err := a.Git.RemoteHead(ctx, a.Repo, a.Repo.BaseBranch)
		if err != nil {
			return core.GatesChecked{}, fmt.Errorf("workflows: base tip: %w", err)
		}
		base, err := a.Host.Gates(ctx, ref, tip)
		if err != nil {
			return core.GatesChecked{}, err
		}
		out.Base = coreGates(base)
		return out, nil
	}
	if slices.ContainsFunc(gs, func(g ports.GateResult) bool { return g.State != ports.GatePass }) {
		c, err := a.Host.Conflicts(ctx, ref, ports.Commit(req.Action.Head))
		if err != nil {
			return core.GatesChecked{}, err
		}
		out.Conflicts = c == ports.ConflictYes
	}
	return out, nil
}

// coreGates are the code host's gate results as the core takes them.
func coreGates(gs []ports.GateResult) []core.Gate {
	var out []core.Gate
	for _, g := range gs {
		out = append(out, core.Gate{Name: g.Name, State: core.GateState(g.State), Conclusion: g.Conclusion,
			URL: g.URL, BuildSystem: g.BuildSystem, RunRef: g.RunRef, RerunRef: g.RerunRef})
	}
	return out
}

// RerunGate asks the code host to run a never-started gate's job again
// (TECHNICAL-SPEC §8.4 rule 4a). The code host's own run attempt makes a
// retry safe after a crash (INTEGRATION-SPEC §9.7). A rerun that can't ever
// succeed (no permission, or the job is gone or too old) comes back as
// Refused; any other error is returned for Temporal's retry. When the
// change's head is no longer the job's commit, nothing was sent, and the
// head comes back as Moved.
func (a *Activities) RerunGate(ctx context.Context, act core.RerunGate) (core.GateRerun, error) {
	out := core.GateRerun{Head: act.Head, Gate: act.Gate, Ref: act.Ref, URL: act.URL}
	err := a.Host.RerunGate(ctx, ports.ChangeRef(act.Change), act.Ref, ports.IdemKey(act.Key))
	switch {
	case errors.Is(err, ports.ErrHeadMoved):
		ch, err := a.Host.Change(ctx, ports.ChangeRef(act.Change))
		if err != nil {
			return core.GateRerun{}, err
		}
		out.Moved = string(ch.Head)
	case errors.Is(err, ports.ErrPermission), errors.Is(err, ports.ErrNotFound), errors.Is(err, ports.ErrConflict):
		out.Refused = true
		if activity.IsActivity(ctx) {
			activity.GetLogger(ctx).Warn("the code host refused to run a gate's job again", "gate", act.Gate, "job", act.Ref, "error", err)
		}
	case err != nil:
		return core.GateRerun{}, err
	}
	out.At = core.At{Time: a.now()}
	return out, nil
}

// Merge merges the change as the loop identity, pinned to the reviewed
// commit, with the profile's merge method (FR-7 AC5, AC7). A retry finds it
// merged at that commit (TECHNICAL-SPEC §9).
func (a *Activities) Merge(ctx context.Context, act core.Merge) (core.MergeResult, error) {
	m := a.MergeMethod
	if m == "" {
		m = ports.MergeMethodSquash
	}
	o, err := a.Host.Merge(ctx, ports.ChangeRef(act.Change), ports.Commit(act.Pinned), m, ports.IdemKey(act.Key))
	if err != nil {
		return core.MergeResult{}, err
	}
	return core.MergeResult{At: core.At{Time: a.now()}, Outcome: core.MergeOutcome(o)}, nil
}

// ResolveRequest is the finding threads to resolve on a change after a
// review (StageReport.Resolve).
type ResolveRequest struct {
	Change   string
	Findings []ResolveFinding
}

// ResolveFinding is one finding to resolve, with its idempotency key.
type ResolveFinding struct {
	ID  string
	Key string
}

// ResolveFindings resolves the threads of the findings a review record
// ruled addressed or withdrawn, as the loop identity (INTEGRATION-SPEC
// §6.3, §9.1, owner decision on #100). It tries every finding and returns
// the first error, so Temporal retries the whole request; resolving a
// resolved thread is a no-op.
func (a *Activities) ResolveFindings(ctx context.Context, req ResolveRequest) error {
	var first error
	for _, f := range req.Findings {
		err := a.Host.ResolveFinding(ctx, ports.ChangeRef(req.Change), ports.FindingID(f.ID), ports.IdemKey(f.Key))
		if err != nil && first == nil {
			first = fmt.Errorf("workflows: resolve %s on change %s: %w", f.ID, req.Change, err)
		}
	}
	return first
}

// FollowUpRequest is a FileFollowUp action.
type FollowUpRequest struct {
	Action core.FileFollowUp
}

// FileFollowUp files the follow-up item for the findings left open (FR-8):
// one row per finding with its ID, score, status and link, and no text from
// the review (AC1); the profile's type, follow-up and ready markers (AC2,
// AC5); links to the original item and change; the key followup:<change>
// (AC3). It then comments on the original item with a link to it (AC5),
// and returns the follow-up's ref.
func (a *Activities) FileFollowUp(ctx context.Context, req FollowUpRequest) (string, error) {
	act := req.Action
	ch, err := a.Host.Change(ctx, ports.ChangeRef(act.Change))
	if err != nil {
		return "", err
	}
	orig, err := a.Tracker.Item(ctx, ports.ItemRef(act.Item))
	if err != nil {
		return "", err
	}
	// Each finding links to its thread on the code host; one with no
	// thread, or none the host links, links to the change. The thread's
	// own ID is never written (#498 D2, D3).
	rrs, err := a.Host.ReviewRecords(ctx, ports.ChangeRef(act.Change))
	if err != nil {
		return "", err
	}
	links := map[ports.FindingID]string{}
	for _, rr := range rrs {
		for id, l := range rr.Links {
			if l != "" {
				links[id] = l
			}
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Findings left open when change %s (%s) for item %s (%s) merged.\n\n", ch.Ref, ch.URL, orig.Ref, orig.URL)
	b.WriteString("| Finding | Score | Status | Link |\n|---|---|---|---|\n")
	for _, r := range act.Rows {
		link, ok := links[ports.FindingID(r.ID)]
		if !ok {
			link = ch.URL
		}
		fmt.Fprintf(&b, "| %s | %d | %s | %s |\n", r.ID, r.Score, r.Status, link)
	}
	rec, err := record(contract.Record{Type: contract.RecordFollowup, Key: act.Key, Item: act.Item, Change: act.Change})
	if err != nil {
		return "", err
	}
	markers := []ports.Marker{ports.MarkerFollowUp}
	if t := a.FollowUpType; t != "" {
		markers = append([]ports.Marker{t}, markers...)
	} else {
		markers = append([]ports.Marker{ports.MarkerTypeFeature}, markers...)
	}
	if a.FollowUpReady {
		markers = append(markers, ports.MarkerReady)
	}
	n := ports.NewItem{
		Markers: markers,
		Title:   a.text(fmt.Sprintf("Follow-up: findings left open on change %s", ch.Ref)),
		Body:    a.text(b.String()),
		Record:  rec,
		Since:   ch.MergedAt,
	}
	ref, err := a.Tracker.CreateItem(ctx, n, ports.IdemKey(act.Key))
	if err != nil {
		return "", err
	}
	fu, err := a.Tracker.Item(ctx, ref)
	if err != nil {
		return "", err
	}
	ckey := act.Key + ":comment"
	crec, err := record(contract.Record{Type: contract.RecordFollowup, Key: ckey, Item: string(ref), Change: act.Change})
	if err != nil {
		return "", err
	}
	text := fmt.Sprintf("agent-loop filed follow-up %s (%s) for the findings left open on change %s.", ref, fu.URL, ch.Ref)
	if _, err := a.Tracker.Comment(ctx, ports.ItemRef(act.Item), crec, a.text(text), ports.IdemKey(ckey)); err != nil {
		return "", err
	}
	return string(ref), nil
}

// ApproveRequest is an ApproveCommits action on an item.
type ApproveRequest struct {
	Item   string
	Claim  int
	Action core.ApproveCommits
}

// ApproveCommits writes the approved_commits record of the owner's resume
// (FR-13 AC6, INTEGRATION-SPEC §9.8 step 4).
func (a *Activities) ApproveCommits(ctx context.Context, req ApproveRequest) error {
	act := req.Action
	rec, err := record(contract.Record{Type: contract.RecordApprovedCommits, Key: act.Key, Item: req.Item, Claim: req.Claim, Commits: act.Commits})
	if err != nil {
		return err
	}
	text := "The owner's resume approved these commits: " + strings.Join(act.Commits, ", ") + "."
	_, err = a.Tracker.Comment(ctx, ports.ItemRef(req.Item), rec, a.text(text), ports.IdemKey(act.Key))
	return err
}
