package workflows

import (
	"context"
	"errors"
	"fmt"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/internal/core"
	"github.com/mayusuk/agent-loop/internal/ports"
)

// environmentImage is the image of a docker stage that names none: the
// project's environment, built if this host doesn't have it (TECHNICAL-SPEC
// §7.2 "What it is built from"). It builds from the run's fresh tree, or for
// a mint, for a commit with no such Dockerfile, and for the fix of an
// environment that didn't build, from the base branch's tip. A report means
// the run has ended without its handler; an error is a fault of the host, so
// the run is made again.
func (r *run) environmentImage(ctx context.Context, logPath string) (string, *StageReport, error) {
	a := r.a
	if a.Environment == nil || a.Environments == nil {
		return "", nil, fmt.Errorf("workflows: stage %s runs in docker with no image, and this worker has no project environment", r.stage)
	}
	tip := r.baseTip // set for a mint
	if tip == "" {
		var err error
		if tip, err = a.Git.FetchedHead(ctx, r.dir, a.Repo.BaseBranch); err != nil {
			return "", nil, fmt.Errorf("workflows: base tip: %w", err)
		}
	}
	mint := r.stage == contract.StageMint
	// An environment fix can't run in the environment it has to fix: nothing
	// is built from its tree then.
	c := r.req.Run.EnvironmentCheck
	broken := c != nil && c.Step == contract.StepBuild
	if !mint && !broken && r.dir.Head != tip {
		if cause, err := r.untrustedTree(ctx); err != nil {
			return "", nil, err
		} else if cause != "" {
			rep := r.failed("the project environment wasn't built: " + cause)
			return "", &rep, nil
		}
	}

	// The build counts against the run's time limit (§6.5).
	bctx, cancel := context.WithTimeout(ctx, max(r.deadline.Sub(a.now()), 0))
	defer cancel()
	stopBeat := a.heartbeat(ctx)
	defer stopBeat()

	build := func(tree, note string) (string, error) {
		return a.Environments.BuildEnvironment(bctx, ports.EnvironmentBuild{
			RunID: r.req.Run.RunID, Project: a.Project, Tree: tree, LogPath: logPath, Note: note,
			Dockerfile: a.Environment.Dockerfile, Context: a.Environment.Context,
		})
	}
	fromBase := func(note string) (string, error) {
		if r.dir.Head == tip {
			return build(r.dir.Path, note)
		}
		d, err := a.Workspace.Prepare(bctx, a.Repo, ports.Branch{Detach: tip})
		if err != nil {
			return "", fmt.Errorf("workflows: workspace of the base branch's tip: %w", err)
		}
		defer a.Workspace.Release(context.WithoutCancel(ctx), d)
		return build(d.Path, note)
	}

	var image string
	var err error
	switch {
	case mint:
		image, err = fromBase("")
	case broken:
		image, err = fromBase(fmt.Sprintf("the environment of %s didn't build, so its fix uses the environment of %s at %s",
			c.Head, a.Repo.BaseBranch, tip))
	default:
		image, err = build(r.dir.Path, "")
		var ee *ports.EnvironmentError
		if errors.As(err, &ee) && ee.NoDockerfile && r.dir.Head != tip {
			image, err = fromBase(fmt.Sprintf("%s has no %s, so the run uses the environment of %s at %s",
				r.dir.Head, a.Environment.Dockerfile, a.Repo.BaseBranch, tip))
		}
	}
	var ee *ports.EnvironmentError
	switch {
	case err == nil:
		return image, nil, nil
	case ctx.Err() != nil:
		return "", nil, err
	case bctx.Err() != nil:
		return "", &StageReport{TimedOut: &core.StageTimedOut{At: core.At{Time: a.now()}, RunID: r.req.Run.RunID}, LogPath: logPath}, nil
	case errors.As(err, &ee):
		rep := r.failed(ee.Error())
		rep.LogPath = logPath
		return "", &rep, nil
	}
	return "", nil, fmt.Errorf("workflows: project environment: %w", err)
}

// untrustedTree says why nothing may be built from the run's tree, or ""
// when its commit passed the trust check (TECHNICAL-SPEC §7.2, §8.3). The
// workflow made that check for the head it knew; a tree at another head, or
// a run it made no check for, is checked here, after the tree was made.
func (r *run) untrustedTree(ctx context.Context) (string, error) {
	rs := r.req.Run
	if rs.Trust != nil && rs.Head != "" && string(r.dir.Head) == rs.Head {
		return "", nil
	}
	what := "the change"
	var tr ports.TrustReport
	var err error
	if rs.Change == "" {
		what = "branch " + r.branch
		tr, err = r.a.trustBranch(ctx, r.req.Item, r.branch, r.dir.Head)
	} else if tr, err = r.a.Host.Trust(ctx, ports.ChangeRef(rs.Change)); err == nil {
		logUntrusted(ctx, rs.Change, tr)
	}
	if err != nil {
		return "", fmt.Errorf("workflows: trust check: %w", err)
	}
	var approved []string
	if rs.Trust != nil {
		approved = rs.Trust.Approved
	}
	if trustReport(tr).Check(approved).Untrusted {
		return what + " has untrusted commits", nil
	}
	return "", nil
}
