package workflows

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	enumspb "go.temporal.io/api/enums/v1"
	historypb "go.temporal.io/api/history/v1"
	"go.temporal.io/api/serviceerror"
	workflowpb "go.temporal.io/api/workflow/v1"
	"go.temporal.io/api/workflowservice/v1"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/converter"
	"go.temporal.io/sdk/workflow"

	"github.com/mayusuk/agent-loop/internal/ports"
	"github.com/mayusuk/agent-loop/internal/projection"
)

// PinnedWorkflow is an open item, mint or materialise workflow and the
// build it is pinned to (TECHNICAL-SPEC §6.4 "Build wait").
type PinnedWorkflow struct {
	WorkflowID string
	Type       string
	BuildID    string
	// RunID is the run that was described, so a move reads, replays and
	// overrides that run (work plan #530).
	RunID string
}

// PinnedFailure is a listed workflow that couldn't be described.
type PinnedFailure struct {
	WorkflowID, RunID string
	Err               error
}

// pinnedQuery lists the running workflows that are registered as pinned
// (RegisterWorkflows).
const pinnedQuery = "ExecutionStatus = 'Running' AND WorkflowType IN ('ItemWorkflow', 'MintWorkflow', 'MaterialiseWorkflow')"

// ListPinned lists the running item, mint and materialise workflows through
// Temporal's visibility, describes each, and returns those pinned to a
// build in the agent-loop worker deployment (work plan #529 D4), and those
// it couldn't describe. A workflow that closed or went away between the
// list and its describe is left out. The error is a failed list.
func ListPinned(ctx context.Context, c client.Client) ([]PinnedWorkflow, []PinnedFailure, error) {
	var out []PinnedWorkflow
	var failed []PinnedFailure
	var token []byte
	for {
		resp, err := c.ListWorkflow(ctx, &workflowservice.ListWorkflowExecutionsRequest{Query: pinnedQuery, NextPageToken: token})
		if err != nil {
			return nil, nil, fmt.Errorf("listing pinned workflows: %w", err)
		}
		for _, e := range resp.GetExecutions() {
			id, run := e.GetExecution().GetWorkflowId(), e.GetExecution().GetRunId()
			d, err := c.DescribeWorkflowExecution(ctx, id, run)
			var nf *serviceerror.NotFound
			switch {
			case errors.As(err, &nf):
				continue
			case err != nil:
				failed = append(failed, PinnedFailure{WorkflowID: id, RunID: run, Err: err})
				continue
			}
			info := d.GetWorkflowExecutionInfo()
			if info.GetStatus() != enumspb.WORKFLOW_EXECUTION_STATUS_RUNNING {
				continue
			}
			if build, ok := pinnedBuild(info.GetVersioningInfo()); ok {
				out = append(out, PinnedWorkflow{WorkflowID: id, Type: e.GetType().GetName(), BuildID: build, RunID: run})
			}
		}
		if token = resp.GetNextPageToken(); len(token) == 0 {
			return out, failed, nil
		}
	}
}

// RunInfo is a workflow's latest run.
type RunInfo struct {
	RunID   string
	Running bool
	// Terminated: it was ended from outside, as a restart does, at Closed.
	Terminated bool
	Closed     time.Time
	// BuildID is the build it is pinned to, as in PinnedWorkflow, or empty.
	BuildID string
}

// DescribeRun reads the latest run of a workflow.
func DescribeRun(ctx context.Context, c client.Client, id string) (RunInfo, error) {
	d, err := c.DescribeWorkflowExecution(ctx, id, "")
	if err != nil {
		return RunInfo{}, err
	}
	info := d.GetWorkflowExecutionInfo()
	build, _ := pinnedBuild(info.GetVersioningInfo())
	r := RunInfo{RunID: info.GetExecution().GetRunId(), Running: info.GetStatus() == enumspb.WORKFLOW_EXECUTION_STATUS_RUNNING, BuildID: build,
		Terminated: info.GetStatus() == enumspb.WORKFLOW_EXECUTION_STATUS_TERMINATED}
	if t := info.GetCloseTime(); t != nil {
		r.Closed = t.AsTime()
	}
	return r, nil
}

// pinnedBuild is the build a workflow is pinned to in the agent-loop
// deployment: a pinned override's version first, then the version of a
// workflow whose own behaviour is pinned. An auto-upgrade override, an
// unversioned workflow, one with no version yet (no workflow task
// completed) and one of another deployment aren't pinned here (work plan
// #529 D4).
func pinnedBuild(vi *workflowpb.WorkflowExecutionVersioningInfo) (string, bool) {
	v := vi.GetDeploymentVersion()
	switch o := vi.GetVersioningOverride(); {
	case o.GetPinned() != nil:
		v = o.GetPinned().GetVersion()
	case o.GetAutoUpgrade():
		return "", false
	case vi.GetBehavior() != enumspb.VERSIONING_BEHAVIOR_PINNED:
		return "", false
	}
	if v.GetDeploymentName() != DeploymentName || v.GetBuildId() == "" {
		return "", false
	}
	return v.GetBuildId(), true
}

// Checked is what a replay check read: the last event it replayed, and
// the item key or mint ID whose decision log the move goes in ("" when
// the history doesn't name one yet).
type Checked struct {
	Events int64
	Item   string
}

// Mover is what moving pinned workflows needs from Temporal.
// TemporalMover is the real one.
type Mover interface {
	ListPinned(ctx context.Context) ([]PinnedWorkflow, []PinnedFailure, error)
	// Check reads the run's history and replays it on this build: nil,
	// a *ReplayError (with what it read), or an error reading it.
	Check(ctx context.Context, w PinnedWorkflow) (Checked, error)
	// Move pins the run to build with an override.
	Move(ctx context.Context, w PinnedWorkflow, build string) error
	// Recheck reads the run's history after Move and replays it again
	// when events were added after the checked ones and before the
	// override, by a worker of the old build that was still running. It
	// reports whether it replayed, and a *ReplayError when that failed.
	Recheck(ctx context.Context, w PinnedWorkflow, checked Checked) (bool, error)
}

// MoveLog records moves (projection.DB).
type MoveLog interface {
	RecordMove(ctx context.Context, m projection.Move) (bool, error)
	RefusedFrom(ctx context.Context, workflowID, runID, to string) (string, bool, error)
}

// TemporalMover is Mover over a Temporal client.
type TemporalMover struct{ Client client.Client }

// ListPinned is ListPinned on t's client.
func (t TemporalMover) ListPinned(ctx context.Context) ([]PinnedWorkflow, []PinnedFailure, error) {
	return ListPinned(ctx, t.Client)
}

// Check fetches the run's history and replays it on this build.
func (t TemporalMover) Check(ctx context.Context, w PinnedWorkflow) (Checked, error) {
	h, err := FetchHistory(ctx, t.Client, w.WorkflowID, w.RunID)
	if err != nil {
		return Checked{}, err
	}
	ck := Checked{Item: logItem(w.Type, w.WorkflowID, h)}
	if n := len(h.Events); n > 0 {
		ck.Events = h.Events[n-1].GetEventId()
	}
	return ck, ReplayCheck(h, workflow.Execution{ID: w.WorkflowID, RunID: w.RunID})
}

// Move is MoveToBuild.
func (t TemporalMover) Move(ctx context.Context, w PinnedWorkflow, build string) error {
	return MoveToBuild(ctx, t.Client, w.WorkflowID, w.RunID, build)
}

// Recheck reads the history again and finds the override's
// WorkflowExecutionOptionsUpdated event after the checked ones. When it
// comes right after them, the old build added nothing, and nothing is
// replayed. Otherwise (or with no such event) the whole history is
// replayed again (work plan #530 D8).
func (t TemporalMover) Recheck(ctx context.Context, w PinnedWorkflow, checked Checked) (bool, error) {
	h, err := FetchHistory(ctx, t.Client, w.WorkflowID, w.RunID)
	if err != nil {
		return false, err
	}
	for _, e := range h.Events {
		if e.GetEventId() > checked.Events && e.GetEventType() == enumspb.EVENT_TYPE_WORKFLOW_EXECUTION_OPTIONS_UPDATED {
			if e.GetEventId() == checked.Events+1 {
				return false, nil
			}
			break
		}
	}
	return true, ReplayCheck(h, workflow.Execution{ID: w.WorkflowID, RunID: w.RunID})
}

// logItem is the item key or mint ID whose decision log a workflow's move
// goes in: an item's key from its workflow ID, a materialise workflow's
// mint ID from its input, and a mint's from its NextMintID activity's
// result. "" when the history doesn't hold it.
func logItem(typ, id string, h *historypb.History) string {
	dc := converter.GetDefaultDataConverter()
	switch typ {
	case "ItemWorkflow":
		_, item := workflowOwner(id)
		return item
	case "MaterialiseWorkflow":
		if len(h.Events) == 0 {
			return ""
		}
		var in MaterialiseInput
		if err := dc.FromPayloads(h.Events[0].GetWorkflowExecutionStartedEventAttributes().GetInput(), &in); err != nil {
			return ""
		}
		return in.Plan.MintID
	case "MintWorkflow":
		var sched int64
		for _, e := range h.Events {
			if a := e.GetActivityTaskScheduledEventAttributes(); a != nil && a.GetActivityType().GetName() == "NextMintID" {
				sched = e.GetEventId()
			}
			if a := e.GetActivityTaskCompletedEventAttributes(); a != nil && sched != 0 && a.GetScheduledEventId() == sched {
				var mint string
				if err := dc.FromPayloads(a.GetResult(), &mint); err != nil {
					return ""
				}
				return mint
			}
		}
	}
	return ""
}

// movable are the workflow types registered as pinned; only these are
// ever moved, never the auto-upgrade project and deployment workflows.
var movable = map[string]bool{"ItemWorkflow": true, "MintWorkflow": true, "MaterialiseWorkflow": true}

// warnPrefix starts each warning MovePinned prints.
const warnPrefix = "agent-loop server start: warning: "

// MovePinned moves every open item, mint and materialise workflow pinned
// to a build other than build to it, when its recorded history replays on
// this build's code, and prints each move (TECHNICAL-SPEC §6.3
// "Upgrades"). One that doesn't replay stays on its build: it is printed
// with the event that diverged and the owner's options, and the owner is
// notified once per workflow run, its build and this one (work plan #530 D2,
// D4). Each move and refusal is a decision in the item's or mint's log
// (D1). A workflow that changed on its old build between the check and the
// override is checked again, moved back if it no longer replays, and
// refused; one that can't be moved back is refused all the same, and
// each later start tries to move it back until that works (D8).
// An error describing, reading or moving one workflow is a warning on
// stderr and leaves it for the next start; an error listing them is
// returned (D5). A second start finds the moved workflows on build
// already, so it moves nothing again.
func MovePinned(ctx context.Context, m Mover, db MoveLog, n ports.Notifier, build string, now func() time.Time, stdout, stderr io.Writer) error {
	pinned, failed, err := m.ListPinned(ctx)
	if err != nil {
		return fmt.Errorf("listing the workflows pinned to other builds: %w", err)
	}
	for _, f := range failed {
		fmt.Fprintf(stderr, warnPrefix+"can't read %s: %v. If it is pinned to another build, it stays there; the next start tries again.\n", f.WorkflowID, f.Err)
	}
	for _, w := range pinned {
		switch {
		case !movable[w.Type]:
		case w.BuildID == build:
			moveBack(ctx, m, db, w, stdout, stderr)
		default:
			moveOne(ctx, m, db, n, w, build, now, stdout, stderr)
		}
	}
	return nil
}

// moveBack moves a run on build back to the build its move was refused
// from, when an earlier start moved it, found it no longer replays, and
// couldn't move it back (work plan #530 D8). A run on build with no such
// refusal is left alone.
func moveBack(ctx context.Context, m Mover, db MoveLog, w PinnedWorkflow, stdout, stderr io.Writer) {
	from, ok, err := db.RefusedFrom(ctx, w.WorkflowID, w.RunID, w.BuildID)
	switch {
	case err != nil:
		fmt.Fprintf(stderr, warnPrefix+"can't read the refused moves of %s: %v. If it waits to be moved back, the next start tries again.\n", w.WorkflowID, err)
		return
	case !ok:
		return
	}
	if err := m.Move(ctx, w, from); err != nil {
		fmt.Fprintf(stderr, warnPrefix+"can't move %s back to build %s: %v. It stays pinned to build %s, which can't replay it; the next start tries again.\n", w.WorkflowID, from, err, w.BuildID)
		return
	}
	fmt.Fprintf(stdout, "moved %s back from %s to %s, since its history doesn't replay on %s. %s\n", w.WorkflowID, w.BuildID, from, w.BuildID, OwnerOptions(w.WorkflowID))
}

// OwnerOptions is what the owner can do about a workflow that can't move to
// the server's build: nothing else gets it going, because only the server
// runs workflows, and only those of its own build (TECHNICAL-SPEC §6.3 "The
// refusal", #704).
func OwnerOptions(id string) string {
	restart := "agent-loop restart " + id
	project, _ := ProjectOfWorkflow(id)
	switch kind, _, _ := strings.Cut(id, "/"); kind {
	case "item":
		return fmt.Sprintf("To continue the item from its last completed stage, run %s. To abort it, run agent-loop item abort --project %s %s.",
			restart, project, id[strings.LastIndex(id, "/")+1:])
	case "mint":
		return fmt.Sprintf("To end the mint, run %s. To mint again after that, close its plan proposal if it opened one, and run agent-loop mint %s.", restart, project)
	}
	return fmt.Sprintf("To continue the plan from its saved state, run %s.", restart)
}

// moveOne checks, moves and records one workflow (MovePinned).
func moveOne(ctx context.Context, m Mover, db MoveLog, n ports.Notifier, w PinnedWorkflow, build string, now func() time.Time, stdout, stderr io.Writer) {
	stays := fmt.Sprintf("It stays on build %s; the next start tries again.", w.BuildID)
	ck, err := m.Check(ctx, w)
	var re *ReplayError
	switch {
	case errors.As(err, &re):
		refuseMove(ctx, w, ck, re, nil, db, n, build, now(), stdout, stderr)
		return
	case err != nil:
		fmt.Fprintf(stderr, warnPrefix+"can't check %s on build %s: %v. %s\n", w.WorkflowID, build, err, stays)
		return
	}
	if err := m.Move(ctx, w, build); err != nil {
		fmt.Fprintf(stderr, warnPrefix+"can't move %s to build %s: %v. %s\n", w.WorkflowID, build, err, stays)
		return
	}
	_, err = m.Recheck(ctx, w, ck)
	switch {
	case errors.As(err, &re):
		// Its old build ran on after the check, into code this build
		// can't replay: put it back.
		// When it can't be put back, it is refused all the same, and
		// the next start tries the move back again (moveBack).
		var backErr error
		if err := m.Move(ctx, w, w.BuildID); err != nil {
			backErr = err
		}
		refuseMove(ctx, w, ck, re, backErr, db, n, build, now(), stdout, stderr)
		return
	case err != nil:
		fmt.Fprintf(stderr, warnPrefix+"can't check %s again after moving it to build %s: %v\n", w.WorkflowID, build, err)
	}
	fmt.Fprintf(stdout, "moved %s from %s to %s\n", w.WorkflowID, w.BuildID, build)
	mv := projection.Move{WorkflowID: w.WorkflowID, RunID: w.RunID, From: w.BuildID, To: build, At: now(), Outcome: projection.MoveMoved}
	mv.Project, mv.Item = logOwner(w, ck)
	if _, err := db.RecordMove(ctx, mv); err != nil {
		fmt.Fprintf(stderr, warnPrefix+"recording the move of %s: %v\n", w.WorkflowID, err)
	}
}

// logOwner is the project and the item or mint ID whose log a move of w
// goes in.
func logOwner(w PinnedWorkflow, ck Checked) (project, item string) {
	project, _ = workflowOwner(w.WorkflowID)
	if ck.Item == "" {
		return "", ""
	}
	return project, ck.Item
}

// refuseMove prints a workflow that can't move with the diverging event
// and the owner's options, records it, and notifies the owner the first
// time it is recorded (work plan #530 D2, D4). backErr is the error of a
// move back that failed, which leaves it pinned to build until a later
// start moves it back (D8).
func refuseMove(ctx context.Context, w PinnedWorkflow, ck Checked, re *ReplayError, backErr error, db MoveLog, n ports.Notifier, build string, at time.Time, stdout, stderr io.Writer) {
	project, item := workflowOwner(w.WorkflowID)
	msg := fmt.Sprintf("can't move %s from build %s to %s: its history doesn't replay on %s: %s. ",
		w.WorkflowID, w.BuildID, build, build, re.Event)
	if backErr != nil {
		msg += fmt.Sprintf("It is still pinned to %s, because moving it back to %s failed (%v); the next start tries again. ", build, w.BuildID, backErr)
	}
	msg += OwnerOptions(w.WorkflowID)
	fmt.Fprintln(stdout, msg)
	mv := projection.Move{WorkflowID: w.WorkflowID, RunID: w.RunID, From: w.BuildID, To: build, At: at, Outcome: projection.MoveReplayFailed, Event: re.Event}
	if backErr != nil {
		mv.PinnedTo = build
	}
	mv.Project, mv.Item = logOwner(w, ck)
	isNew, err := db.RecordMove(ctx, mv)
	if err != nil {
		fmt.Fprintf(stderr, warnPrefix+"recording the refused move of %s, so the owner isn't notified: %v\n", w.WorkflowID, err)
		return
	}
	if !isNew {
		return
	}
	note := ports.Notification{
		Project: project, Item: ports.ItemRef(item), Reason: "build_replay_failed", Message: msg,
		Key: ports.IdemKey(fmt.Sprintf("%s#move:%s:%s:%s", w.WorkflowID, w.RunID, w.BuildID, build)),
	}
	if err := n.Notify(ctx, note); err != nil {
		fmt.Fprintf(stderr, warnPrefix+"notifying the owner about %s: %v\n", w.WorkflowID, err)
	}
}

// workflowOwner is the project of a workflow ID (item/<project>/<item>,
// mint/<project>, plan/<project>/<plan>), and the item key for an item.
func workflowOwner(id string) (project, item string) {
	parts := strings.SplitN(id, "/", 3)
	if len(parts) < 2 {
		return "", ""
	}
	if parts[0] == "item" && len(parts) == 3 {
		return parts[1], parts[2]
	}
	return parts[1], ""
}
