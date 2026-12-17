package stage

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/mayusuk/agent-loop/contract"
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

	res := agent(ctx, r, f, env, nil)
	switch res.Result {
	case contract.OutcomeComplete:
		// complete means nothing is left to plan: no commits on the plan
		// branch (real-mint plan D6, work plan D2).
		head, err := gitx.Head(ctx, ws.Path)
		if err != nil {
			return withUsage(run.Failed(err.Error()), res.Usage)
		}
		if head != base {
			return withUsage(run.Failed(fmt.Sprintf("the draft is complete, but the plan branch has commits since the base tip %s; nothing was pushed", base)), res.Usage)
		}
		return res
	case contract.OutcomeDone:
	default:
		return res
	}

	d := res.Done.Mint
	head, problem, err := checkPlanBranch(ctx, ws, base, d.PlanKey, planDir(in.Mint.PlansDir, d.PlanKey))
	if err != nil {
		return withUsage(run.Failed(err.Error()), res.Usage)
	}
	if problem != "" {
		return withUsage(run.Failed(problem+"; nothing was pushed"), res.Usage)
	}

	// T4 (#428) hooks in here: the self-check of plan.md and tasks.yaml,
	// with one fix pass on problems (real-mint plan D1–D4), before the
	// push. A fix pass runs checkPlanBranch again on its new HEAD.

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
