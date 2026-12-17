package stage

import (
	"context"
	"fmt"
	"io/fs"
	"strings"
	"testing/fstest"
	"time"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/contract/tasklist"
	"github.com/mayusuk/agent-loop/handlers/internal/gitx"
	"github.com/mayusuk/agent-loop/handlers/internal/prompt"
	"github.com/mayusuk/agent-loop/handlers/internal/run"
)

// Mint runs the mint stage (real-mint plan T3, INTEGRATION-SPEC §12.4).
// The workspace is on the plan branch, which starts from the base tip
// (§3.3). Claude writes the plan and a draft; the handler checks the plan
// branch as the worker will (§5.2 mint, real-mint plan D5, D6), pushes it
// and sets done.head. complete and needs_owner push nothing.
func Mint(ctx context.Context, r *run.Run, f prompt.Flags, env Env) contract.Result {
	in := r.Input
	ws := in.Workspace
	if in.Mint == nil {
		return run.Failed("the input has no mint object")
	}
	if dl, err := time.Parse(time.RFC3339, in.Deadline); err == nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, dl)
		defer cancel()
	}

	if err := checkWorkspace(ctx, ws); err != nil {
		return run.Failed(err.Error())
	}
	// The base tip is read before claude runs, since claude can move refs
	// (work plan D1).
	base, err := baseTip(ctx, ws, in.Repo.BaseBranch)
	if err != nil {
		return run.Failed(err.Error())
	}

	res := agent(ctx, r, f, env, nil, nil)
	head, problems, final := settleMint(ctx, ws, base, in.Mint.PlansDir, res)
	if final != nil {
		return *final
	}
	if len(problems) > 0 {
		// One fix pass with the problem list (real-mint plan D4). Only
		// plan.md and tasks.yaml problems get it; the branch checks above
		// fail at once (INTEGRATION-SPEC §12.4).
		r.Logf("the plan fails the self-check with %d problem(s); running claude once more to fix them", len(problems))
		for _, p := range prompt.FixProblems(problems) {
			r.Logf("  %s", p)
		}
		first := res.Usage
		res = agent(ctx, r, f, env, nil, problems)
		res.Usage = sumUsage(first, res.Usage)
		head, problems, final = settleMint(ctx, ws, base, in.Mint.PlansDir, res)
		if final != nil {
			return *final
		}
		if len(problems) > 0 {
			return withUsage(run.Failed(problems[0]+"; nothing was pushed"), res.Usage)
		}
	}
	d := res.Done.Mint

	if dirty, err := gitx.Dirty(ctx, ws.Path); err == nil && dirty {
		r.Logf("uncommitted changes in the workspace are not pushed")
	}
	if err := gitx.Push(ctx, ws.Path, head, ws.Branch, r.Log()); err != nil {
		return withUsage(run.Failed(fmt.Sprintf("push to %s failed: %v", ws.Branch, err)), res.Usage)
	}
	r.Logf("pushed %s to %s", head, ws.Branch)
	d.Head = head
	return res
}

// settleMint applies the checks to a claude run's result res. final is
// the result to return when there is nothing to push: res itself when it
// is not done, or failed when the plan branch is refused. Otherwise head
// is HEAD, and problems are the self-check's, empty when the plan is
// valid.
func settleMint(ctx context.Context, ws contract.Workspace, base, plansDir string, res contract.Result) (head string, problems []string, final *contract.Result) {
	fail := func(reason string) (string, []string, *contract.Result) {
		f := withUsage(run.Failed(reason), res.Usage)
		return "", nil, &f
	}
	switch res.Result {
	case contract.OutcomeComplete:
		// complete means nothing is left to plan: no commits on the plan
		// branch (real-mint plan D6, work plan #427 D2).
		head, err := gitx.Head(ctx, ws.Path)
		if err != nil {
			return fail(err.Error())
		}
		if head != base {
			return fail(fmt.Sprintf("the draft is complete, but the plan branch has commits since the base tip %s; nothing was pushed", base))
		}
		return "", nil, &res
	case contract.OutcomeDone:
	default:
		return "", nil, &res
	}
	key := res.Done.Mint.PlanKey
	dir := planDir(plansDir, key)
	head, problem, err := checkPlanBranch(ctx, ws, base, key, dir)
	if err != nil {
		return fail(err.Error())
	}
	if problem != "" {
		return fail(problem + "; nothing was pushed")
	}
	problems, err = selfCheck(ctx, ws.Path, head, key, dir)
	if err != nil {
		return fail(err.Error())
	}
	return head, problems, nil
}

// maxTasksFile is the largest tasks.yaml the worker reads (1 MiB, work
// plan #428 D2).
const maxTasksFile = 1 << 20

// mintTypes are the item types the handler checks tasks against: the
// mint input has no profile types (real-mint plan D1).
var mintTypes = []string{"feature", "bug"}

// selfCheck checks the plan directory dir as committed at head, as plan
// validate and the worker do (INTEGRATION-SPEC §7, real-mint plan D1–D3):
// plan.md and tasks.yaml are regular files and tasks.yaml passes
// ValidateTasks, with no lookup of external refs. It returns every
// problem, in the checks' order; an error means the check could not be
// made.
func selfCheck(ctx context.Context, wsPath, head, key, dir string) ([]string, error) {
	files, err := gitx.TreeFiles(ctx, wsPath, head, dir, maxTasksFile)
	if err != nil {
		return nil, fmt.Errorf("cannot read %s at %s: %v", dir, head, err)
	}
	tree := fstest.MapFS{}
	for _, f := range files {
		tree[f.Path] = &fstest.MapFile{Data: f.Data, Mode: f.Mode}
	}
	var problems []string
	if fi, err := fs.Lstat(tree, "plan.md"); err != nil || !fi.Mode().IsRegular() {
		problems = append(problems, dir+"plan.md is missing or not a regular file")
	}
	tf, ok := tree["tasks.yaml"]
	switch {
	case !ok || tf.Mode != 0:
		return append(problems, dir+"tasks.yaml is missing or not a regular file"), nil
	case len(tf.Data) > maxTasksFile:
		return append(problems, dir+"tasks.yaml is larger than 1 MiB"), nil
	}
	_, probs := tasklist.ValidateTasks(key, tf.Data, tree, mintTypes, nil)
	for _, p := range probs {
		problems = append(problems, dir+"tasks.yaml: "+p.Error())
	}
	return problems, nil
}

// sumUsage adds the usage of two claude runs (work plan #428 D5): cost
// and tokens are added, a field missing from one run counting as 0, and
// the currency is the first run's that has one.
func sumUsage(a, b *contract.Usage) *contract.Usage {
	if a == nil {
		return b
	}
	if b == nil {
		return a
	}
	addF := func(x, y *float64) *float64 {
		if x == nil {
			return y
		}
		if y == nil {
			return x
		}
		v := *x + *y
		return &v
	}
	addI := func(x, y *int64) *int64 {
		if x == nil {
			return y
		}
		if y == nil {
			return x
		}
		v := *x + *y
		return &v
	}
	cur := a.Currency
	if cur == nil {
		cur = b.Currency
	}
	return &contract.Usage{Cost: addF(a.Cost, b.Cost), Currency: cur, InputTokens: addI(a.InputTokens, b.InputTokens), OutputTokens: addI(a.OutputTokens, b.OutputTokens)}
}

// baseTip reads the base tip the plan branch starts from: the base
// branch's remote-tracking ref, as the worker reads it (work plan D1). The
// workspace head must build on it: it is the base tip on a new plan
// branch, or a rerun's earlier pushes on top of it.
func baseTip(ctx context.Context, ws contract.Workspace, branch string) (string, error) {
	out, err := gitx.Git(ctx, ws.Path, "rev-parse", "--verify", "--quiet", "refs/remotes/"+gitx.Remote+"/"+branch+"^{commit}")
	tip := strings.TrimSpace(string(out))
	if err != nil || tip == "" {
		return "", fmt.Errorf("the workspace has no %s/%s to read the base tip from", gitx.Remote, branch)
	}
	ok, err := gitx.IsAncestor(ctx, ws.Path, tip, ws.Head)
	if err != nil {
		return "", fmt.Errorf("the workspace is not usable: %v", err)
	}
	if !ok {
		return "", fmt.Errorf("the plan branch at %s does not start from the base tip %s", ws.Head, tip)
	}
	return tip, nil
}

// planDir is the plan's directory with a trailing slash, with plansDir
// read as the worker reads it (work plan D4).
func planDir(plansDir, key string) string {
	d := strings.Trim(plansDir, "/")
	if d == "" {
		d = "plans"
	}
	return d + "/" + key + "/"
}

// checkPlanBranch applies the worker's plan branch checks that need no
// plan files (INTEGRATION-SPEC §5.2 mint, real-mint plan D5): a commit
// since the base tip, dir absent at the base tip, and nothing changed
// outside dir, the plan directory of key. HEAD must also build on the workspace head (work plan D3).
// It returns HEAD, and why the branch is refused or "" when it passes; an
// error means the checks could not be made.
func checkPlanBranch(ctx context.Context, ws contract.Workspace, base, key, dir string) (head, problem string, err error) {
	head, err = gitx.Head(ctx, ws.Path)
	if err != nil {
		return "", "", err
	}
	if head == base {
		return head, "no new commit on the plan branch since the base tip " + base, nil
	}
	if ok, err := gitx.IsAncestor(ctx, ws.Path, ws.Head, head); err != nil {
		return "", "", err
	} else if !ok {
		return head, fmt.Sprintf("HEAD %s does not build on %s", head, ws.Head), nil
	}
	out, err := gitx.Git(ctx, ws.Path, "--literal-pathspecs", "ls-tree", "--name-only", base, "--", strings.TrimSuffix(dir, "/"))
	if err != nil {
		return "", "", err
	}
	if strings.TrimSpace(string(out)) != "" {
		return head, fmt.Sprintf("plan key %q is taken: %s exists at the base tip %s", key, dir, base), nil
	}
	out, err = gitx.Git(ctx, ws.Path, "-c", "core.quotePath=false", "diff", "--no-renames", "--name-only", base+"..."+head)
	if err != nil {
		return "", "", err
	}
	var outside []string
	for _, p := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if p != "" && !strings.HasPrefix(p, dir) {
			outside = append(outside, p)
		}
	}
	if len(outside) > 0 {
		return head, fmt.Sprintf("the plan branch changes %d path(s) outside %s: %s", len(outside), dir, firstFew(outside)), nil
	}
	return head, "", nil
}

// firstFew names up to three paths.
func firstFew(paths []string) string {
	if len(paths) <= 3 {
		return strings.Join(paths, ", ")
	}
	return strings.Join(paths[:3], ", ") + fmt.Sprintf(" and %d more", len(paths)-3)
}
