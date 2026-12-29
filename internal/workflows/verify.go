package workflows

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	enumspb "go.temporal.io/api/enums/v1"
	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/workflow"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/internal/core"
	"github.com/mayusuk/agent-loop/internal/ports"
	"github.com/mayusuk/agent-loop/internal/profile"
	"github.com/mayusuk/agent-loop/internal/projection"
)

// dockerCap is the capability of a worker that runs containers.
const dockerCap = "docker"

// withDockerCap is what a run of a stage with caps requires once it needs
// Docker: the stage's own capabilities and docker. The environment check after a
// coder stage does, and so does a run handed back for want of Docker
// (TECHNICAL-SPEC §6.4).
func withDockerCap(caps []string) []string {
	if len(caps) == 0 {
		caps = []string{"agent"}
	}
	return union(caps, []string{dockerCap})
}

// The workflow side: the environment check and the post of a held result
// (TECHNICAL-SPEC §8.5).

// onHold reports whether the item is held in a way that lets no new check
// start.
func (w *itemWF) onHold() bool {
	return w.s.State == core.StatePaused || w.s.State == core.StateEscalated
}

// checkEnvironment reads the branch's head, makes the trust check on it and
// checks the environment there. It takes no agent-run slot and no daily-limit
// unit, but waits out a pause of the project.
func (w *itemWF) checkEnvironment(ctx workflow.Context, a core.CheckEnvironment, dec *DecisionRequest) core.Event {
	cctx := w.coreCtx(ctx)
	ev := func(e core.EnvironmentChecked) core.Event {
		e.Time, e.RunID = workflow.Now(ctx), a.RunID
		return e
	}
	noAnswer := core.EnvironmentChecked{Answer: core.EnvironmentNoAnswer}
	if _, ok := w.admit(ctx, a.RunID, false); !ok {
		return nil
	}
	var head BranchHeadReport
	hreq := BranchHeadRequest{Item: w.in.Item, Change: a.Change, Branch: a.Branch}
	if err := workflow.ExecuteActivity(cctx, acts.TrustedHead, hreq).Get(ctx, &head); err != nil {
		return nil
	}
	var cc CoderCommitsReport
	if head.Head != "" && !w.onHold() && len(a.Unchecked) > 0 {
		req := CoderCommitsRequest{Head: head.Head, Passed: a.Passed, Unchecked: a.Unchecked}
		if err := workflow.ExecuteActivity(treeOpts(ctx, w.in.Settings.Project), acts.CoderCommits, req).Get(ctx, &cc); err != nil {
			return nil
		}
		// Every answer below says what this one found.
		plain := ev
		ev = func(e core.EnvironmentChecked) core.Event {
			e.Contains, e.Settled = cc.Contains, cc.Settled
			return plain(e)
		}
	}
	trust := head.Report.Check(a.Approved)
	switch {
	case w.onHold():
		return ev(core.EnvironmentChecked{Answer: core.EnvironmentNotStarted})
	case trust.Fork:
		// Before cc.Gone: this repository never has a fork's commits.
		return ev(core.EnvironmentChecked{Answer: core.EnvironmentUntrusted, Head: head.Head, Report: head.Report})
	case head.Head == "", cc.Gone:
		return ev(noAnswer) // no branch, or the head was replaced meanwhile
	case a.OnlyCoders && !cc.Needs:
		return ev(core.EnvironmentChecked{Answer: core.EnvironmentNotNeeded, Head: head.Head})
	case trust.Untrusted:
		return ev(core.EnvironmentChecked{Answer: core.EnvironmentUntrusted, Head: head.Head, Report: head.Report})
	case head.Head == a.Passed:
		return ev(core.EnvironmentChecked{Answer: core.EnvironmentPassed, Head: head.Head})
	}

	s := w.in.Settings
	run := projection.StageRun{RunID: a.RunID, Item: w.in.Item, Stage: core.StageEnvironmentCheck, Attempt: a.Attempt,
		Started: workflow.Now(ctx), Caps: withDockerCap(s.StageCaps[a.Stage])}
	if dec != nil {
		w.log(workflow.ExecuteActivity(cctx, acts.RunStartedWithDecision, RunStartRequest{Run: run, Decision: *dec}).Get(ctx, nil))
	} else {
		w.log(workflow.ExecuteActivity(cctx, acts.RunStarted, run).Get(ctx, nil))
	}
	opts := stageOptions(s, a.Stage)
	opts.TaskQueue = ProjectQueue(s.Project, CapabilityQueue(run.Caps))
	var rep EnvironmentReport
	err := workflow.ExecuteActivity(workflow.WithActivityOptions(ctx, opts), acts.CheckEnvironment,
		EnvironmentRequest{RunID: a.RunID, Head: head.Head, Stage: a.Stage}).Get(ctx, &rep)
	end := RunEnd{RunID: a.RunID, LogPath: rep.LogPath, Ended: workflow.Now(ctx)}
	if err != nil {
		rep.Answer = core.EnvironmentNoAnswer
		var te *temporal.TimeoutError
		if errors.As(err, &te) && te.TimeoutType() == enumspb.TIMEOUT_TYPE_START_TO_CLOSE {
			rep.Answer = core.EnvironmentTimedOut
		}
	}
	switch {
	case ctx.Err() != nil:
		end.Result = "stopped"
	case rep.Answer == core.EnvironmentNoAnswer:
		end.Result = contract.ReasonWorkerLost
	default:
		end.Result = string(rep.Answer)
	}
	dctx, _ := workflow.NewDisconnectedContext(ctx)
	w.log(workflow.ExecuteActivity(w.coreCtx(dctx), acts.RunFinished, end).Get(dctx, nil))
	if ctx.Err() != nil {
		return nil
	}
	if rep.Answer == core.EnvironmentNoAnswer {
		return ev(noAnswer)
	}
	// A head that moved while the check ran drops the answer (rule 1).
	var now string
	if err := workflow.ExecuteActivity(cctx, acts.BranchHead, head.Branch).Get(ctx, &now); err != nil {
		return nil
	}
	if now == "" {
		return ev(noAnswer)
	}
	e := core.EnvironmentChecked{Answer: rep.Answer, Head: head.Head, Step: rep.Step, ExitCode: rep.ExitCode, Reason: rep.Reason}
	if now != head.Head {
		e.Moved = now
	}
	return ev(e)
}

// refused adds to a run's refusal before its start the change's head, if the
// trust check found another one than the core knows: the core must hear of it
// before a pause or an escalation makes it the owner's (D47).
func (w *itemWF) refused(ctx workflow.Context, a core.RunStage, checked string, e core.Event) core.Event {
	if p := w.in.Settings.Policy; !p.Environment || p.NoPushCheck || a.Change == "" || checked == "" || checked == a.Head {
		return e
	}
	// The trust check reads the change, which can be behind the branch.
	var head string
	if err := workflow.ExecuteActivity(w.coreCtx(ctx), acts.PushedHead, BranchHeadRequest{Item: w.in.Item, Change: a.Change}).Get(ctx, &head); err != nil {
		return nil // the run was stopped meanwhile
	}
	if head == a.Head {
		return e
	}
	switch e := e.(type) {
	case core.DailyLimitReached:
		e.Pushed = head
		return e
	case core.ProviderLimitReached:
		e.Pushed = head
		return e
	case core.TrustRefused:
		e.Pushed = head
		return e
	}
	return e
}

// coderPush adds to the end of a coder run with no held result the commit the
// run left on the branch (pushedByCoder). started is the commit the run was
// started on. Only an item in a project with an environment reads it.
func (w *itemWF) coderPush(ctx workflow.Context, a core.RunStage, started string, first bool, e core.Event) core.Event {
	if p := w.in.Settings.Policy; !p.Environment || p.NoPushCheck || a.Stage != contract.StageImplement && a.Stage != contract.StageAddress {
		return e
	}
	switch e := e.(type) {
	case core.StageResult:
		if e.Held {
			return e
		}
	case core.StageCrashed, core.StageTimedOut:
	default:
		return e // stopped, refused or moved
	}
	var head string
	req := BranchHeadRequest{Item: w.in.Item, Change: a.Change, Branch: a.Branch}
	if err := workflow.ExecuteActivity(w.coreCtx(ctx), acts.PushedHead, req).Get(ctx, &head); err != nil {
		return nil // the run was stopped meanwhile
	}
	if !pushedByCoder(a, started, head, first) {
		return e
	}
	switch e := e.(type) {
	case core.StageResult:
		e.Pushed = head
		return e
	case core.StageCrashed:
		e.Pushed = head
		return e
	case core.StageTimedOut:
		e.Pushed = head
		return e
	}
	return e
}

// pushedByCoder reports whether head, the branch's after the coder run a, is a
// coder's commit: the run wasn't started on it. A run can also start on one that
// an earlier run pushed after its own read. With a change, that is a head the
// core doesn't know yet. With none it is any head an implement run finds, unless
// it is the claim's first, since no event names it (TECHNICAL-SPEC §8.5, work
// plan #640 D14).
func pushedByCoder(a core.RunStage, started, head string, first bool) bool {
	if a.Change != "" {
		return head != started || head != a.Head
	}
	return head != started || a.Stage == contract.StageImplement && !first
}

// postHeld posts the held result. It waits for no pause: a check that passes
// during one is posted (TECHNICAL-SPEC §8.5 "Holds").
func (w *itemWF) postHeld(ctx workflow.Context, a core.PostHeld) core.Event {
	var hp core.HeldPosted
	req := PostHeldRequest{WorkflowID: w.in.WorkflowID, Item: w.in.Item, Claim: w.in.Claim, Action: a}
	if err := workflow.ExecuteActivity(w.coreCtx(ctx), acts.PostHeld, req).Get(ctx, &hp); err != nil {
		return nil
	}
	hp.Time = workflow.Now(ctx)
	return hp
}

// The activities.

// BranchHeadRequest names the branch of an item: its change's, or with no
// change the implement branch with this number.
type BranchHeadRequest struct {
	Item   string
	Change string `json:",omitempty"`
	Branch int    `json:",omitempty"`
}

// BranchHeadReport is a branch's remote head and the trust check made on it.
// Head is empty when the branch isn't on the remote.
type BranchHeadReport struct {
	Branch string
	Head   string           `json:",omitempty"`
	Report core.TrustReport `json:",omitzero"`
}

// TrustedHead reads the branch's remote head and makes the trust check on
// that commit (TECHNICAL-SPEC §8.3, §8.5). It applies no approvals.
func (a *Activities) TrustedHead(ctx context.Context, req BranchHeadRequest) (BranchHeadReport, error) {
	if req.Change == "" {
		out := BranchHeadReport{Branch: itemBranch(a.BranchPrefix, req.Item, req.Branch)}
		head, err := a.BranchHead(ctx, out.Branch)
		if err != nil || head == "" {
			return out, err
		}
		out.Head = head
		tr, err := a.trustBranch(ctx, req.Item, out.Branch, ports.Commit(head))
		if err != nil {
			return out, err
		}
		logUntrusted(ctx, out.Branch, tr)
		out.Report = trustReport(tr)
		return out, nil
	}
	ref := ports.ChangeRef(req.Change)
	ch, err := a.Host.Change(ctx, ref)
	if err != nil {
		return BranchHeadReport{}, err
	}
	out := BranchHeadReport{Branch: ch.Branch, Head: string(ch.Head)}
	if !ch.Fork { // a fork's branch is elsewhere, and never trusted
		if out.Head, err = a.BranchHead(ctx, ch.Branch); err != nil || out.Head == "" {
			return out, err
		}
	}
	tr, err := a.Host.Trust(ctx, ref)
	if err != nil {
		return BranchHeadReport{}, err
	}
	if !ch.Fork && string(tr.Head) != out.Head {
		// The report must be about the branch's head: GitHub's pull request
		// can still show the one before a push.
		return BranchHeadReport{}, fmt.Errorf("workflows: the code host checked %s of change %s, not its branch's head %s: %w", tr.Head, ref, out.Head, ports.ErrTransient)
	}
	logUntrusted(ctx, req.Change, tr)
	out.Report = trustReport(tr)
	return out, nil
}

// PushedHead is the remote head of the item's branch after a coder run, empty
// when it has none. A fork's branch isn't read: no coder run pushes there.
func (a *Activities) PushedHead(ctx context.Context, req BranchHeadRequest) (string, error) {
	branch := itemBranch(a.BranchPrefix, req.Item, req.Branch)
	if req.Change != "" {
		ch, err := a.Host.Change(ctx, ports.ChangeRef(req.Change))
		if err != nil || ch.Fork {
			return "", err
		}
		branch = ch.Branch
	}
	return a.BranchHead(ctx, branch)
}

// CoderCommitsRequest asks what the branch's head has of the coder's unchecked
// commits. Passed is the last head that passed its environment check.
type CoderCommitsRequest struct {
	Head      string
	Passed    string `json:",omitempty"`
	Unchecked []core.CoderPush
}

// CoderCommitsReport is the answer. Contains and Settled are as in
// core.EnvironmentChecked. Needs: the head has a commit of a coder that still
// needs its environment check. Gone: the head is no longer in the repository.
type CoderCommitsReport struct {
	Contains []string `json:",omitempty"`
	Settled  []string `json:",omitempty"`
	Needs    bool     `json:",omitempty"`
	Gone     bool     `json:",omitempty"`
}

// CoderCommits looks for the coder's unchecked commits in the history of the
// branch's head (TECHNICAL-SPEC §8.5). A force-push can remove the commit the
// core knows and leave earlier ones of the same push: what counts is any commit
// the two histories share that wasn't there before the coder's push. When the
// repository no longer has the coder's commit nobody can tell, so the head
// counts as having it.
func (a *Activities) CoderCommits(ctx context.Context, req CoderCommitsRequest) (CoderCommitsReport, error) {
	defer a.heartbeat(ctx)()
	var rep CoderCommitsReport
	d, err := a.Workspace.Prepare(ctx, a.Repo, ports.Branch{Detach: ports.Commit(req.Head)})
	if errors.Is(err, ports.ErrNotFound) {
		return CoderCommitsReport{Gone: true}, nil
	}
	if err != nil {
		return rep, fmt.Errorf("workflows: workspace: %w", err)
	}
	defer a.Workspace.Release(context.WithoutCancel(ctx), d)
	base, err := a.Git.FetchedHead(ctx, d, a.Repo.BaseBranch)
	if err != nil {
		return rep, err
	}
	for _, u := range req.Unchecked {
		commit := ports.Commit(u.Head)
		if err := a.Git.FetchCommit(ctx, d, a.Repo, commit); errors.Is(err, ports.ErrNotFound) {
			rep.Contains, rep.Needs = append(rep.Contains, u.Head), true
			continue
		} else if err != nil {
			return rep, err
		}
		known := []ports.Commit{base}
		for _, k := range append([]string{req.Passed}, u.After...) {
			if k == "" {
				continue
			}
			if err := a.Git.FetchCommit(ctx, d, a.Repo, ports.Commit(k)); err == nil {
				known = append(known, ports.Commit(k))
			} else if !errors.Is(err, ports.ErrNotFound) {
				return rep, err
			}
		}
		if old, err := a.inHistory(ctx, d, commit, known...); err != nil {
			return rep, err
		} else if old {
			rep.Settled = append(rep.Settled, u.Head)
			continue
		}
		in, err := a.inHistory(ctx, d, commit, ports.Commit(req.Head))
		if err != nil {
			return rep, err
		}
		if in {
			rep.Contains, rep.Needs = append(rep.Contains, u.Head), true
			continue
		}
		shared, err := a.Git.MergeBases(ctx, d, ports.Commit(req.Head), commit)
		if err != nil {
			return rep, err
		}
		for _, c := range shared {
			old, err := a.inHistory(ctx, d, c, known...)
			if err != nil {
				return rep, err
			}
			rep.Needs = rep.Needs || !old
		}
	}
	return rep, nil
}

// inHistory reports whether one of heads has commit c in its history.
func (a *Activities) inHistory(ctx context.Context, d ports.Dir, c ports.Commit, heads ...ports.Commit) (bool, error) {
	for _, h := range heads {
		if ok, err := a.Git.IsAncestor(ctx, d, c, h); ok || err != nil {
			return ok, err
		}
	}
	return false, nil
}

// trustBranch is the trust check of a branch with no change: its commits
// count as pushed when the item was first claimed (INTEGRATION-SPEC §9.8 step
// 3a).
func (a *Activities) trustBranch(ctx context.Context, item, branch string, head ports.Commit) (ports.TrustReport, error) {
	recs, err := a.Tracker.FindRecords(ctx, ports.ItemRef(item), ports.RecordStatus)
	if err != nil {
		return ports.TrustReport{}, err
	}
	var claimed time.Time
	for _, r := range recs {
		var c contract.Record
		if json.Unmarshal(r.Data, &c) == nil && c.Event == contract.EventClaim && (claimed.IsZero() || r.At.Before(claimed)) {
			claimed = r.At
		}
	}
	return a.Host.TrustBranch(ctx, branch, head, claimed)
}

// BranchHead is the branch's remote head, empty when it has none.
func (a *Activities) BranchHead(ctx context.Context, branch string) (string, error) {
	head, err := a.Git.RemoteHead(ctx, a.Repo, branch)
	if errors.Is(err, ports.ErrNotFound) {
		return "", nil
	}
	return string(head), err
}

// EnvironmentRequest is one environment check of the commit Head, after a run
// of Stage.
type EnvironmentRequest struct {
	RunID string
	Head  string
	Stage contract.Stage
}

// EnvironmentReport is how a check ended (core.EnvironmentChecked).
type EnvironmentReport struct {
	Answer   core.EnvironmentAnswer
	Step     contract.EnvironmentStep `json:",omitempty"`
	ExitCode int                      `json:",omitempty"`
	Reason   string                   `json:",omitempty"`
	LogPath  string                   `json:",omitempty"`
}

// checkLogName is the failed step's log, in the check's run directory and
// beside the input.json of the fix (INTEGRATION-SPEC §3.6).
const checkLogName = "environment-check.log"

// maxCheckLog is how much of the failed step's output a fix gets.
const maxCheckLog = 256 << 10

// CheckEnvironment builds the project's environment from a fresh tree of the
// commit and runs the project's check in it (TECHNICAL-SPEC §7.2, §8.5). A
// fault of the host is no answer, with its reason at the end of the log.
func (a *Activities) CheckEnvironment(ctx context.Context, req EnvironmentRequest) (EnvironmentReport, error) {
	if a.Projection != nil && a.HostName != "" {
		_ = a.Projection.SetRunHost(ctx, req.RunID, a.HostName) // only for the board
	}
	limit := a.Stages[req.Stage].TimeLimit
	if limit <= 0 {
		limit = core.DefaultTimeLimit
	}
	deadline := a.now().Add(limit)
	dir, err := a.runDir(req.RunID)
	if err != nil {
		return EnvironmentReport{}, err
	}
	logPath := filepath.Join(dir, "run.log")
	stopBeat := a.heartbeat(ctx)
	defer stopBeat()
	rep, err := a.environmentAnswer(ctx, req, logPath, filepath.Join(dir, checkLogName), deadline)
	rep.LogPath = logPath
	if err == nil {
		return rep, nil
	}
	if ctx.Err() != nil {
		return EnvironmentReport{}, err
	}
	msg := a.redactor().Redact(err.Error())
	if activity.IsActivity(ctx) {
		activity.GetLogger(ctx).Warn("the environment check gave no answer", "run", req.RunID, "error", msg)
	}
	appendLine(logPath, "agent-loop: no answer: "+msg)
	return EnvironmentReport{Answer: core.EnvironmentNoAnswer, LogPath: logPath}, nil
}

func (a *Activities) environmentAnswer(ctx context.Context, req EnvironmentRequest, logPath, checkLog string, deadline time.Time) (EnvironmentReport, error) {
	if a.Environment == nil || a.Environments == nil {
		return EnvironmentReport{}, errors.New("this worker's profile has no [environment]: restart the worker so it reads the profile again")
	}
	bctx, cancel := context.WithTimeout(ctx, max(deadline.Sub(a.now()), 0))
	defer cancel()
	timedOut := func() bool { return ctx.Err() == nil && bctx.Err() != nil }
	tree, err := a.Workspace.Prepare(bctx, a.Repo, ports.Branch{Detach: ports.Commit(req.Head)})
	if timedOut() {
		return EnvironmentReport{Answer: core.EnvironmentTimedOut}, nil
	}
	if err != nil {
		return EnvironmentReport{}, fmt.Errorf("workspace: %w", err)
	}
	defer a.Workspace.Release(context.WithoutCancel(ctx), tree)

	failed := func(step contract.EnvironmentStep, code int, reason string, from int64) (EnvironmentReport, error) {
		if err := writeCheckLog(logPath, from, checkLog); err != nil {
			return EnvironmentReport{}, fmt.Errorf("the check's log: %w", err)
		}
		return EnvironmentReport{Answer: core.EnvironmentFailed, Step: step, ExitCode: code, Reason: reason}, nil
	}
	image, err := a.Environments.BuildEnvironment(bctx, ports.EnvironmentBuild{
		RunID: req.RunID, Project: a.Project, Tree: tree.Path, LogPath: logPath,
		Dockerfile: a.Environment.Dockerfile, Context: a.Environment.Context,
	})
	var ee *ports.EnvironmentError
	switch {
	case err == nil:
	case timedOut():
		return EnvironmentReport{Answer: core.EnvironmentTimedOut}, nil
	case errors.As(err, &ee):
		reason := ""
		if ee.ExitCode == contract.NoExitCode {
			reason = oneLine(a.redactor().Redact(ee.Reason))
		}
		return failed(contract.StepBuild, ee.ExitCode, reason, 0)
	default:
		return EnvironmentReport{}, fmt.Errorf("project environment: %w", err)
	}

	from := fileSize(logPath)
	left := deadline.Sub(a.now())
	if left <= 0 {
		return EnvironmentReport{Answer: core.EnvironmentTimedOut}, nil
	}
	out, err := a.Runner.Run(ctx, ports.RunSpec{
		Check: true, RunID: req.RunID, Command: a.Environment.Check, Dir: tree, LogPath: logPath, TimeLimit: left,
		Runner: profile.RunnerDocker, Image: image, Egress: a.Egress, Caches: a.Caches,
	})
	switch {
	case err != nil:
		return EnvironmentReport{}, err
	case out.TimedOut:
		return EnvironmentReport{Answer: core.EnvironmentTimedOut}, nil
	case out.ExitCode != 0:
		return failed(contract.StepCheck, out.ExitCode, "", from)
	}
	return EnvironmentReport{Answer: core.EnvironmentPassed}, nil
}

func fileSize(p string) int64 {
	fi, err := os.Stat(p)
	if err != nil {
		return 0
	}
	return fi.Size()
}

func appendLine(p, line string) {
	f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	fmt.Fprintln(f, line)
}

// writeCheckLog writes the failed step's part of a check's run log, which is
// redacted already, as INTEGRATION-SPEC §3.6 wants it: from is where the step
// began.
func writeCheckLog(runLog string, from int64, to string) error {
	f, err := os.Open(runLog)
	if err != nil {
		return err
	}
	defer f.Close()
	size := fileSize(runLog)
	cut := max(size-maxCheckLog, from)
	b, err := io.ReadAll(io.NewSectionReader(f, cut, size-cut))
	if err != nil {
		return err
	}
	if cut > from {
		if i := bytes.IndexByte(b, '\n'); i >= 0 && i+1 < len(b) {
			b = b[i+1:]
			cut += int64(i + 1)
		}
	}
	// A run of invalid bytes becomes one "?", so the text never grows.
	b = bytes.ToValidUTF8(b, []byte("?"))
	if cut > from {
		b = append(fmt.Appendf(nil, "[agent-loop: the first %d bytes were cut]\n", cut-from), b...)
	}
	return os.WriteFile(to, b, 0o600)
}

// fixInput fills in the input of an environment fix and puts the check's log
// beside input.json (INTEGRATION-SPEC §3.6). It returns the log's path.
func (r *run) fixInput(in *contract.Input) (string, error) {
	a, c := r.a, r.req.Run.EnvironmentCheck
	if a.Environment == nil {
		return "", errors.New("workflows: an environment fix on a worker whose profile has no [environment]: restart the worker")
	}
	in.Environment = a.Environment
	in.EnvironmentCheck = &contract.EnvironmentCheck{Head: c.Head, Step: c.Step, Command: slices.Clone(a.Environment.Check),
		ExitCode: c.ExitCode, Log: checkLogName}
	if r.stage == contract.StageImplement {
		in.Implement = &contract.ImplementInput{Mode: contract.ImplementEnvironmentFailed}
	}
	log, err := os.ReadFile(filepath.Join(a.runPath(c.RunID), checkLogName))
	if errors.Is(err, fs.ErrNotExist) {
		log = []byte("agent-loop: the check's log is gone from the worker\n")
		if c.Reason != "" {
			log = append(log, c.Reason+"\n"...)
		}
	} else if err != nil {
		return "", err
	}
	p := filepath.Join(r.runDir, checkLogName)
	if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	return p, os.WriteFile(p, log, 0o400)
}

// heldFile is what the worker needs to post a held result. Every text in it
// is redacted already: the worker that posts it may have started since and
// not know the run's secrets.
type heldFile struct {
	Title   string      `json:",omitempty"`
	Body    string      `json:",omitempty"`
	Replies []heldReply `json:",omitempty"`
}

// heldReply is one reply to post. Its record gets the head it is posted for.
type heldReply struct {
	To     ports.ThreadRef
	Record contract.Record
	Body   string
}

const heldName = "held.json"

// hold writes the held result into the run's directory, whole or not at all.
func (r *run) hold(h heldFile) error {
	red := r.a.redactor()
	h.Title, h.Body = red.Redact(h.Title), red.Redact(h.Body)
	h.Replies = slices.Clone(h.Replies)
	for i := range h.Replies {
		h.Replies[i].Body = red.Redact(h.Replies[i].Body)
	}
	b, err := json.Marshal(h)
	if err != nil {
		return err
	}
	p := filepath.Join(r.runDir, heldName)
	if err := os.WriteFile(p+".tmp", b, 0o600); err != nil {
		return err
	}
	return os.Rename(p+".tmp", p)
}

// PostHeldRequest is a PostHeld action on an item.
type PostHeldRequest struct {
	WorkflowID string
	Item       string
	Claim      int
	Action     core.PostHeld
}

// PostHeld posts a held result for the checked head, under the keys the coder
// run would have used, so a repeat posts nothing twice (TECHNICAL-SPEC §8.5,
// §9). It reads the branch's head right before.
func (a *Activities) PostHeld(ctx context.Context, req PostHeldRequest) (core.HeldPosted, error) {
	act := req.Action
	out := core.HeldPosted{At: core.At{Time: a.now()}, Key: act.Key, Change: act.Change}
	branch := itemBranch(a.BranchPrefix, req.Item, act.Branch)
	if act.Change != "" {
		ch, err := a.Host.Change(ctx, ports.ChangeRef(act.Change))
		if err != nil {
			return out, err
		}
		branch = ch.Branch
	}
	head, err := a.BranchHead(ctx, branch)
	switch {
	case err != nil:
		return out, err
	case head == "":
		out.Refused = "the branch is gone"
		return out, nil
	case head != act.Head:
		out.Moved = head
		return out, nil
	}
	if act.Mode == contract.ModeBaseUpdate || act.Mode == contract.ModeGateFailed {
		return out, nil // these runs answer nothing: the pushed head is all
	}
	var h heldFile
	b, err := os.ReadFile(filepath.Join(a.runPath(act.RunID), heldName))
	if err == nil {
		err = json.Unmarshal(b, &h)
	}
	if err != nil {
		if activity.IsActivity(ctx) {
			activity.GetLogger(ctx).Warn("the held result is lost", "run", act.RunID, "error", err)
		}
		out.Lost = true
		return out, nil
	}
	if act.Stage == contract.StageImplement {
		var ref ports.ChangeRef
		if ref, err = a.openHeld(ctx, req, branch, h, &out); err == nil {
			out.Change = string(ref)
		}
	} else {
		err = a.postReplies(ctx, ports.ChangeRef(act.Change), act.Head, h.Replies)
	}
	if err != nil && refused(err) {
		out.Refused = oneLine(a.redactor().Redact(err.Error()))
		if activity.IsActivity(ctx) {
			activity.GetLogger(ctx).Warn("the worker could not post the held result", "run", act.RunID, "error", out.Refused)
		}
		return out, nil
	}
	return out, err
}

// openHeld opens the change of a held implement result, or adopts the open
// one the item has by now.
func (a *Activities) openHeld(ctx context.Context, req PostHeldRequest, branch string, h heldFile, out *core.HeldPosted) (ports.ChangeRef, error) {
	ch, err := a.Host.ChangeForItem(ctx, ports.ItemRef(req.Item))
	if err != nil {
		return "", err
	}
	if ch != nil && ch.State == ports.ChangeStateOpen {
		if ch.Fork || ch.Branch != branch {
			out.Head = string(ch.Head)
		}
		return ch.Ref, nil
	}
	return a.openChange(ctx, req.Item, branch, req.Action.Branch, recordKey(req.WorkflowID, req.Claim, "open_change", branch), h.Title, h.Body)
}

// openChange opens the item's change as the coder identity.
func (a *Activities) openChange(ctx context.Context, item, branch string, n int, key ports.IdemKey, title, body string) (ports.ChangeRef, error) {
	rec, err := record(contract.Record{Type: contract.RecordChange, Key: string(key), Item: item, N: max(n, 1)})
	if err != nil {
		return "", err
	}
	c := ports.NewChange{Item: ports.ItemRef(item), Branch: branch, Base: a.Repo.BaseBranch,
		Title: a.text(title), Body: a.text(body), Record: rec}
	var ref ports.ChangeRef
	err = a.retry(ctx, func() (err error) {
		ref, err = a.Host.OpenChange(ctx, c, ports.IdentityCoder, key)
		return err
	})
	return ref, err
}

// postReplies posts an address run's replies as the coder identity, each
// under its record's key.
func (a *Activities) postReplies(ctx context.Context, change ports.ChangeRef, head string, replies []heldReply) error {
	for _, rp := range replies {
		if rp.Record.Type == contract.RecordReply {
			rp.Record.Head = head
		}
		rec, err := record(rp.Record)
		if err != nil {
			return err
		}
		text, key := a.text(rp.Body), ports.IdemKey(rp.Record.Key)
		if err := a.retry(ctx, func() error { return a.Host.PostReply(ctx, change, rp.To, rec, text, key) }); err != nil {
			return err
		}
	}
	return nil
}

// checkText says what failed in an environment check, for a status comment.
// The log is output of the change's code, so it is never quoted
// (INTEGRATION-SPEC §6.5).
func (a *Activities) checkText(c core.FailedCheck) string {
	if c.Step == contract.StepBuild {
		if c.ExitCode != contract.NoExitCode {
			return fmt.Sprintf("building the environment failed with exit code %d", c.ExitCode)
		}
		return "the environment couldn't be built: " + codeSpan(c.Reason)
	}
	cmd := ""
	if a.Environment != nil {
		cmd = " " + codeSpan(strings.Join(a.Environment.Check, " "))
	}
	return fmt.Sprintf("the check command%s failed with exit code %d", cmd, c.ExitCode)
}

// codeSpan is s on one line in a Markdown code span, so nothing in it is
// markup or a mention.
func codeSpan(s string) string {
	s = strings.ReplaceAll(oneLine(s), "`", "'")
	if rs := []rune(s); len(rs) > 300 {
		s = string(rs[:299]) + "…"
	}
	return "`" + s + "`"
}
