package workflows

import (
	"context"
	"errors"
	"fmt"
	"slices"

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
		if rep, err := r.refusedTree(ctx); err != nil || rep != nil {
			return "", rep, err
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

// refusedTree says why nothing may be built from the run's tree, or nil when
// its commit passed the trust check (TECHNICAL-SPEC §7.2, §8.3). The check is
// made here, after the tree was made, for every build: only a report about
// the tree's own commit lets it be built, whatever the workflow checked
// before. An untrusted commit is the owner's to approve, and a head that
// moved starts the run again, so neither uses an attempt.
func (r *run) refusedTree(ctx context.Context) (*StageReport, error) {
	a, rs, at := r.a, r.req.Run, core.At{Time: r.a.now()}
	moved := func(head ports.Commit) *StageReport {
		return &StageReport{Moved: &core.RunMoved{At: at, RunID: rs.RunID, Head: string(head)}}
	}
	if rs.Head != "" && string(r.dir.Head) != rs.Head {
		return moved(r.dir.Head), nil
	}
	var rep *StageReport
	what := rs.Change
	err := a.retry(ctx, func() error {
		var tr ports.TrustReport
		var err error
		if rs.Change == "" {
			what = r.branch
			tr, err = a.trustBranch(ctx, r.req.Item, r.branch, r.dir.Head)
		} else {
			tr, err = a.Host.Trust(ctx, ports.ChangeRef(rs.Change))
		}
		if err != nil {
			return err
		}
		// A fork is never trusted, on any head, and its branch isn't here.
		fork := slices.Contains(tr.Causes, ports.TrustFork)
		if tr.Head != r.dir.Head && !fork {
			// The report is about another commit. The branch's tip says
			// whether the head moved, or the code host still shows the one
			// before a push (as movedFrom).
			tip, err := a.Git.RemoteHead(ctx, a.Repo, r.branch)
			if err != nil {
				return err
			}
			if tip != r.dir.Head {
				rep = moved(tip)
				return nil
			}
			return fmt.Errorf("%w: the code host checked %s, not the run's commit %s", ports.ErrTransient, tr.Head, r.dir.Head)
		}
		if cr := trustReport(tr); cr.Check(rs.Approved).Untrusted {
			logUntrusted(ctx, what, tr)
			rep = &StageReport{Refused: &core.TrustRefused{At: at, RunID: rs.RunID, Report: cr}}
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("workflows: trust check: %w", err)
	}
	return rep, nil
}
