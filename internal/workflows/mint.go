package workflows

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"regexp"
	"strconv"
	"strings"
	"testing/fstest"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/contract/tasklist"
	"github.com/mayusuk/agent-loop/internal/core"
	"github.com/mayusuk/agent-loop/internal/ports"
)

// mintIDRe is a provisional mint ID, mint-<n> (INTEGRATION-SPEC §5.2).
var mintIDRe = regexp.MustCompile(`^mint-[1-9][0-9]*$`)

// NextMintID returns the provisional ID of the project's next mint:
// mint-<n>, n one more than the highest number among the plan proposals on
// the code host (open, closed or merged) and the remote's
// <branch_prefix>plan/mint-* branches, so a failed mint's leftover branch
// is skipped and the next mint starts from the base tip (plan D6, #157 D3).
// MintWorkflow calls it once per mint, so the mint's retries and crash
// reruns keep its branch and keys (#157 D2).
func (a *Activities) NextMintID(ctx context.Context) (string, error) {
	var ps []ports.Change
	err := a.retry(ctx, func() (err error) {
		ps, err = a.Host.Proposals(ctx)
		return err
	})
	if err != nil {
		return "", err
	}
	prefix := a.BranchPrefix + "plan/"
	var bs []string
	if err := a.retry(ctx, func() (err error) {
		bs, err = a.Git.RemoteBranches(ctx, a.Repo, prefix+"mint-")
		return err
	}); err != nil {
		return "", err
	}
	for _, p := range ps {
		bs = append(bs, p.Branch)
	}
	n := 0
	for _, b := range bs {
		id, ok := strings.CutPrefix(b, prefix)
		if !ok || !mintIDRe.MatchString(id) {
			continue
		}
		// A number that doesn't parse, or whose next one would overflow,
		// is ignored like any other unusable name (#157 D10).
		if k, err := strconv.Atoi(strings.TrimPrefix(id, "mint-")); err == nil && k < math.MaxInt && k > n {
			n = k
		}
	}
	return "mint-" + strconv.Itoa(n+1), nil
}

// plansDir is the profile's plans_dir with one trailing slash.
func (a *Activities) plansDir() string {
	d := strings.Trim(a.PlansDir, "/")
	if d == "" {
		d = "plans"
	}
	return d + "/"
}

// adoptProposal returns a done mint for the proposal already on the run's
// plan branch, after setting its label again, so a rerun after the proposal
// opened runs no handler and opens nothing (FR-9 AC3, #157 D7).
func (r *run) adoptProposal(ctx context.Context) (StageReport, bool, error) {
	var ps []ports.Change
	err := r.a.retry(ctx, func() (err error) {
		ps, err = r.a.Host.Proposals(ctx)
		return err
	})
	if err != nil {
		return StageReport{}, false, err
	}
	for _, p := range ps {
		if p.Branch != r.branch {
			continue
		}
		rep, err := r.mintDone(ctx, p.Ref, p.Plan)
		return rep, err == nil, err
	}
	return StageReport{}, false, nil
}

// mintDone labels the proposal plan_proposal as the loop identity and
// returns the done mint (INTEGRATION-SPEC §5.2).
func (r *run) mintDone(ctx context.Context, ref ports.ChangeRef, plan string) (StageReport, error) {
	key := r.key("label_proposal", string(ref))
	if err := r.a.retry(ctx, func() error {
		return r.a.Host.SetLabel(ctx, ref, ports.MarkerPlanProposal, true, key)
	}); err != nil {
		return StageReport{}, err
	}
	res := r.result(contract.OutcomeDone)
	res.Mint = &core.MintOutcome{Proposal: string(ref), PlanKey: plan}
	return StageReport{Result: res}, nil
}

// postMint checks a done mint's plan branch and opens its proposal as the
// coder identity (INTEGRATION-SPEC §5.2 mint, FR-9 AC7). Every failed check
// makes the result failed, and nothing is opened.
func (r *run) postMint(ctx context.Context, d *contract.MintDone) (StageReport, error) {
	a := r.a
	head, err := a.Git.RemoteHead(ctx, a.Repo, r.branch)
	if errors.Is(err, ports.ErrNotFound) {
		return r.failed(fmt.Sprintf("done.head %s: the branch %s is not on the remote", d.Head, r.branch)), nil
	}
	if err != nil {
		return StageReport{}, err
	}
	if string(head) != d.Head {
		return r.failed(fmt.Sprintf("done.head %s is not the remote head %s of %s", d.Head, head, r.branch)), nil
	}
	if reason, err := r.checkPlan(ctx, d.PlanKey, head); err != nil || reason != "" {
		if err != nil {
			return StageReport{}, err
		}
		return r.failed(reason), nil
	}

	body, err := readOut(r.outDir, d.Proposal.BodyFile)
	if err != nil {
		return StageReport{}, err
	}
	key := r.key("open_proposal", r.branch)
	rec, err := record(contract.Record{Type: contract.RecordProposal, Key: string(key), Plan: d.PlanKey})
	if err != nil {
		return StageReport{}, err
	}
	n := ports.NewChange{Branch: r.branch, Base: a.Repo.BaseBranch, Title: a.text(d.Proposal.Title), Body: a.text(body), Record: rec}
	var ref ports.ChangeRef
	if err := a.retry(ctx, func() (err error) {
		ref, err = a.Host.OpenChange(ctx, n, ports.IdentityCoder, key)
		return err
	}); err != nil {
		return StageReport{}, err
	}
	return r.mintDone(ctx, ref, d.PlanKey)
}

// checkPlan applies the plan branch checks of INTEGRATION-SPEC §5.2 in the
// run's tree (#157 D5, D6). It returns why the plan is refused, or "" when
// it passes; an error means the checks could not be made.
func (r *run) checkPlan(ctx context.Context, plan string, head ports.Commit) (string, error) {
	a := r.a
	dir := a.plansDir() + plan
	// The base tip recorded before the handler ran: the run's tree is the
	// handler's to change, its refs included (#157 D5).
	base := r.baseTip
	onBase, err := a.Git.TreeFiles(ctx, r.dir, base, dir)
	if err != nil {
		return "", err
	}
	if len(onBase) > 0 {
		return fmt.Sprintf("plan key %q is taken: %s/ exists on %s", plan, dir, a.Repo.BaseBranch), nil
	}
	changed, err := a.Git.ChangedPaths(ctx, r.dir, base, head)
	if errors.Is(err, ports.ErrNotFound) {
		return fmt.Sprintf("done.head %s or the base tip %s is not in the run's workspace", head, base), nil
	}
	if err != nil {
		return "", err
	}
	var outside []string
	for _, p := range changed {
		if !strings.HasPrefix(p, dir+"/") {
			outside = append(outside, p)
		}
	}
	if len(outside) > 0 {
		return fmt.Sprintf("the plan branch changes %d path(s) outside %s/: %s", len(outside), dir, firstFew(outside)), nil
	}
	files, err := a.Git.TreeFiles(ctx, r.dir, head, dir)
	if err != nil {
		return "", err
	}
	tree := fstest.MapFS{}
	for _, f := range files {
		tree[f.Path] = &fstest.MapFile{Data: f.Data, Mode: f.Mode}
	}
	if fi, err := fs.Lstat(tree, "plan.md"); err != nil || !fi.Mode().IsRegular() {
		return fmt.Sprintf("%s/plan.md is missing or not a regular file", dir), nil
	}
	tf, ok := tree["tasks.yaml"]
	switch {
	case !ok || tf.Mode != 0:
		return fmt.Sprintf("%s/tasks.yaml is missing or not a regular file", dir), nil
	case len(tf.Data) > ports.MaxPlanFile:
		return fmt.Sprintf("%s/tasks.yaml is larger than 1 MiB", dir), nil
	}
	_, probs, err := a.validateTasks(ctx, plan, tf.Data, tree)
	if err != nil {
		return "", err
	}
	if len(probs) > 0 {
		return problemText(dir, probs), nil
	}
	return "", nil
}

// validateTasks runs ValidateTasks with the profile's types. An external
// depends_on ref must name an item that exists: "#17" is looked up as "17"
// (#166 D3). A lookup that fails for another reason is an error, which
// makes the run a crash (#157 D6).
func (a *Activities) validateTasks(ctx context.Context, plan string, file []byte, tree fs.FS) (contract.TaskList, []tasklist.Problem, error) {
	var lookupErr error
	exists := func(ref string) bool {
		err := a.retry(ctx, func() error { _, err := a.Tracker.Item(ctx, externalRef(ref)); return err })
		if err == nil {
			return true
		}
		if !errors.Is(err, ports.ErrNotFound) && lookupErr == nil {
			lookupErr = err
		}
		return false
	}
	tl, probs := tasklist.ValidateTasks(plan, file, tree, a.Types, exists)
	if lookupErr != nil {
		return contract.TaskList{}, nil, fmt.Errorf("workflows: task list item lookup: %w", lookupErr)
	}
	return tl, probs, nil
}

// externalRef is the item an external depends_on ref names: one leading
// "#" removed (#166 D3).
func externalRef(ref string) ports.ItemRef { return ports.ItemRef(strings.TrimPrefix(ref, "#")) }

// problemText names a task list's problems: their count and the first few.
func problemText(dir string, probs []tasklist.Problem) string {
	msgs := make([]string, len(probs))
	for i, p := range probs {
		msgs[i] = p.Error()
	}
	return fmt.Sprintf("%s/tasks.yaml is invalid (%d problem(s)): %s", dir, len(probs), firstFew(msgs))
}

// firstFew joins the first three entries of list, noting how many more
// there are.
func firstFew(list []string) string {
	if len(list) <= 3 {
		return strings.Join(list, "; ")
	}
	return strings.Join(list[:3], "; ") + fmt.Sprintf("; and %d more", len(list)-3)
}
