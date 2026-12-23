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
// a mint, and for a commit with no such Dockerfile, from the base branch's
// tip. A report means the run has ended without its handler; an error is a
// fault of the host, so the run is made again.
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
	if !mint && r.dir.Head != tip {
		if rep, err := r.refusedTree(ctx, true); err != nil || rep != nil {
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
	if mint {
		image, err = fromBase("")
	} else {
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

// refusedTree says why the run's tree may not be used, or nil when its commit
// passed the trust check (TECHNICAL-SPEC §7.2, §8.3). The check is made here,
// after the tree was made, for every build, and before a handler whose tree
// isn't at the commit the workflow checked: only a report about the tree's
// own commit counts. With exact, the tree must also be at the head the run
// was started for; a handler may go on from a later one that is trusted, as
// a crash rerun does from its own push. An untrusted commit is the owner's to approve, and a head that
// moved starts the run again, so neither uses an attempt.
func (r *run) refusedTree(ctx context.Context, exact bool) (*StageReport, error) {
	a, rs, at := r.a, r.req.Run, core.At{Time: r.a.now()}
	if rs.Change == "" {
		// CodeHost.TrustBranch, the check of a branch with no change, comes
		// with the environment check (#518).
		rep := r.failed(fmt.Sprintf("the project environment wasn't built: branch %s has commits but no change yet, and agent-loop can't check who pushed them", r.branch))
		return &rep, nil
	}
	moved := func(head ports.Commit) *StageReport {
		return &StageReport{Moved: &core.RunMoved{At: at, RunID: rs.RunID, Head: string(head)}}
	}
	if exact && rs.Head != "" && string(r.dir.Head) != rs.Head {
		return moved(r.dir.Head), nil
	}
	var rep *StageReport
	err := a.retry(ctx, func() error {
		tr, err := a.Host.Trust(ctx, ports.ChangeRef(rs.Change))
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
			logUntrusted(ctx, rs.Change, tr)
			rep = &StageReport{Refused: &core.TrustRefused{At: at, RunID: rs.RunID, Report: cr}}
			return nil
		}
		r.checked = r.dir.Head
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("workflows: trust check: %w", err)
	}
	return rep, nil
}
