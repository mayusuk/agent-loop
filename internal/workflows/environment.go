package workflows

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"time"

	"go.temporal.io/sdk/activity"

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
	// is built from its tree then, and runStage checks the tree's commit
	// before the handler runs on it.
	c := r.req.Run.EnvironmentCheck
	broken := c != nil && c.Step == contract.StepBuild
	if !mint && !broken && r.dir.Head != tip {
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

// inputHead is the head that the failure in the run's input was found on: a
// gate fix's gates or an environment fix's check. Empty for other runs.
func (r *run) inputHead() string {
	rs := r.req.Run
	switch {
	case rs.EnvironmentCheck != nil:
		return rs.EnvironmentCheck.Head
	case rs.Address == nil || rs.Address.Mode != contract.ModeGateFailed:
		return ""
	case rs.Address.GatesHead != "":
		return rs.Address.GatesHead
	}
	return rs.Head
}

// inputMoved ends a fix whose tree isn't at that head, for any runner and
// whatever commit was checked, before anything is built: the core reads the
// new head's gates (FR-5 AC8, TECHNICAL-SPEC §8.4) or checks its environment
// (§8.5) first. Nil for other runs.
func (r *run) inputMoved() *StageReport {
	if head := r.inputHead(); head == "" || string(r.dir.Head) == head {
		return nil
	}
	return r.moved(r.dir.Head)
}

func (r *run) moved(head ports.Commit) *StageReport {
	return &StageReport{Moved: &core.RunMoved{At: core.At{Time: r.a.now()}, RunID: r.req.Run.RunID, Head: string(head)}}
}

// maxTrustDelay is the longest pause between two trust checks of a run that
// waits for the code host to show its commit.
const maxTrustDelay = 30 * time.Second

// maxReportTime is the most a run that waits for the code host keeps of its
// time limit to report that the wait failed. The activity's own deadline is a
// little before the run's, and an activity that reaches it reports nothing.
const maxReportTime = 10 * time.Second

// refusedTree says why the run's tree may not be used, or nil when its commit
// passed the trust check (TECHNICAL-SPEC §7.2, §8.3). The check is made here,
// after the tree was made, for every build, and before a handler whose tree
// isn't at the commit the workflow checked: only a report about the tree's
// own commit counts. With exact, the tree must also be at the head the run
// was started for; a handler may go on from a later one that is trusted, as
// a crash rerun does from its own push. An untrusted commit is the owner's to
// approve, and a head that moved starts the run again, so neither uses an
// attempt. A code host that still shows the head before a push is no fault:
// the run waits for it, within its time limit, and says so once in the
// worker's log and the run's.
func (r *run) refusedTree(ctx context.Context, exact bool) (*StageReport, error) {
	a, rs := r.a, r.req.Run
	if exact && rs.Head != "" && string(r.dir.Head) != rs.Head {
		return r.moved(r.dir.Head), nil
	}
	left := max(r.deadline.Sub(a.now()), 0)
	wctx, cancel := context.WithTimeout(ctx, left-min(left/10, maxReportTime))
	defer cancel()
	defer a.heartbeat(ctx)()
	logPath := ""
	var late *core.LateHost // as first seen
	delay := a.RetryDelay
	if delay <= 0 {
		delay = time.Second
	}
	for {
		var rep *StageReport
		var l *core.LateHost
		err := a.retry(wctx, func() (err error) {
			rep, l, err = r.checkTree(wctx)
			return err
		})
		if err == nil && l == nil {
			return rep, nil
		}
		if err == nil {
			if late == nil {
				late, logPath = l, filepath.Join(r.runDir, "run.log")
				r.logLate(ctx, logPath, l)
			}
			select {
			case <-wctx.Done():
			case <-time.After(delay):
			}
			delay = min(2*delay, maxTrustDelay)
		}
		switch {
		case ctx.Err() != nil:
			return nil, ctx.Err()
		case wctx.Err() != nil:
			return &StageReport{TimedOut: &core.StageTimedOut{At: core.At{Time: a.now()}, RunID: rs.RunID, LateHost: late}, LogPath: logPath}, nil
		case err != nil:
			return nil, fmt.Errorf("workflows: trust check: %w", err)
		}
	}
}

// logLate says that the run waits for the code host.
func (r *run) logLate(ctx context.Context, logPath string, l *core.LateHost) {
	what := r.req.Run.Change
	if what == "" {
		what = r.branch
	}
	if activity.IsActivity(ctx) {
		activity.GetLogger(ctx).Warn("the code host is late: the run waits until it shows the pushed commit",
			"run", r.req.Run.RunID, "change", what, "commit", l.Commit, "shown", l.Shown)
	}
	appendLine(logPath, fmt.Sprintf("agent-loop: the code host is late: %s is at %s, and the code host still shows %s. The run waits, within its time limit.", what, l.Commit, l.Shown))
}

// checkTree makes one trust check of the tree's commit. late is set when the
// code host still shows the head before the push of that commit.
func (r *run) checkTree(ctx context.Context) (rep *StageReport, late *core.LateHost, err error) {
	a, rs := r.a, r.req.Run
	what := rs.Change
	var tr ports.TrustReport
	if what == "" {
		what = r.branch
		tr, err = a.trustBranch(ctx, r.req.Item, what, r.dir.Head)
	} else {
		tr, err = a.Host.Trust(ctx, ports.ChangeRef(what))
	}
	if err != nil {
		return nil, nil, err
	}
	// A fork is never trusted, on any head, and its branch isn't here.
	if tr.Head != r.dir.Head && !slices.Contains(tr.Causes, ports.TrustFork) {
		// The report is about another commit. The branch's tip says whether
		// the head moved, or the code host is late (as movedFrom).
		tip, err := a.Git.RemoteHead(ctx, a.Repo, r.branch)
		if err != nil {
			return nil, nil, err
		}
		if tip != r.dir.Head {
			return r.moved(tip), nil, nil
		}
		return nil, &core.LateHost{Commit: string(r.dir.Head), Shown: string(tr.Head)}, nil
	}
	if cr := trustReport(tr); cr.Check(rs.Approved).Untrusted {
		logUntrusted(ctx, what, tr)
		return &StageReport{Refused: &core.TrustRefused{At: core.At{Time: a.now()}, RunID: rs.RunID, Report: cr}}, nil, nil
	}
	r.checked = r.dir.Head
	return nil, nil, nil
}
