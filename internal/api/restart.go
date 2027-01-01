package api

import (
	"context"
	"errors"
	"slices"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	apiv1 "github.com/mayusuk/agent-loop/internal/api/v1"
	"github.com/mayusuk/agent-loop/internal/core"
	"github.com/mayusuk/agent-loop/internal/projection"
	"github.com/mayusuk/agent-loop/internal/workflows"
)

// The owner's restart of a workflow that can't move to the server's build
// (PRODUCT-SPEC FR-12 AC5, TECHNICAL-SPEC §6.3 "Restart", §11, #704). No
// worker runs workflows and the server runs only those of its own build, so
// such a workflow gets no further: its run is ended, and the project starts
// the work again from what is recorded.

// Run is a workflow's latest run.
type Run = workflows.RunInfo

// endReason is the termination reason Temporal records. It tells a run that
// this command or `item abort` ended from one that something else ended, also
// for the server of a later release, so it must not change.
const endReason = "agent-loop restart"

// endedRun is a run that the project can take up again: one that is recorded
// as unable to move to the server's build, or one that is over.
type endedRun struct {
	id, runID string
	// from is the build that a run which still runs came from.
	from    string
	running bool
}

// latest returns the workflow's latest run, or nil when it has none.
func (s *Service) latest(ctx context.Context, id string) (*Run, error) {
	r, err := s.Workflows.Run(ctx, id)
	if errors.Is(err, ErrNotRunning) {
		return nil, nil
	}
	if err != nil {
		return nil, status.Errorf(codes.Unavailable, "reading workflow %s: %v", id, err)
	}
	return &r, nil
}

// stuck returns the build that a run came from which runs, and which server
// start recorded as unable to move to this server's build (#704 D1).
func (s *Service) stuck(ctx context.Context, id string, r *Run) (from string, stuck bool, err error) {
	if r == nil || !r.Running {
		return "", false, nil
	}
	from, stuck, err = s.Projection.RefusedFrom(ctx, id, r.RunID, s.BuildID)
	if err != nil {
		return "", false, status.Errorf(codes.Internal, "%v", err)
	}
	return from, stuck, nil
}

// restartable returns the workflow's latest run when a restart or an abort may
// take its work up again, or nil. That is a stuck run, or one that is over in
// one of two ways (#717 D1, D2):
//   - An earlier restart or abort ended it and may have stopped before it told
//     the project. Temporal keeps who ended a run, so a repeat works whatever
//     builds ran since.
//   - It is a plan's, and it was stopped before the plan was finished. Nothing
//     else starts a plan again, while an item is taken up by the next full
//     pass and a mint by the next mint.
func (s *Service) restartable(ctx context.Context, id string) (*endedRun, error) {
	r, err := s.latest(ctx, id)
	if err != nil || r == nil {
		return nil, err
	}
	from, ok, err := s.stuck(ctx, id, r)
	switch {
	case err != nil:
		return nil, err
	case r.Running:
	case strings.HasPrefix(id, "plan/"):
		ok, err = s.planStopped(ctx, id, r)
	case r.Terminated:
		var reason string
		if reason, err = s.Workflows.TerminationReason(ctx, id, r.RunID); err != nil {
			err = status.Errorf(codes.Unavailable, "reading how the last run of %s ended: %v", id, err)
		}
		ok = reason == endReason
	}
	if err != nil || !ok {
		return nil, err
	}
	return &endedRun{id: id, runID: r.RunID, from: from, running: r.Running}, nil
}

// planStopped reports whether a plan's run, which is over, was stopped from
// outside: it was terminated, or it was cancelled, which completes it with the
// plan unfinished. A materialised plan is finished once its log has that every
// task is closed (FR-17 AC10). The project decides what is left to do.
func (s *Service) planStopped(ctx context.Context, id string, r *Run) (bool, error) {
	if r.Terminated {
		return true, nil
	}
	project, _ := workflows.ProjectOfWorkflow(id)
	rows, err := s.Projection.Plans(ctx, project)
	if err != nil {
		return false, status.Errorf(codes.Internal, "%v", err)
	}
	for _, row := range slices.Backward(rows) {
		if workflows.PlanWorkflowID(project, row.PlanKey) == id {
			switch row.State {
			case core.StateMaterialising, core.StateMaterialiseEscalated:
				return true, nil
			case core.StateMaterialised:
				closed, err := s.tasksClosed(ctx, project, row.MintID)
				return !closed, err
			}
			return false, nil
		}
	}
	return false, nil
}

// tasksClosed reports whether the decision log of a plan's mint has that every
// task of the plan is closed, which its run records before it ends.
func (s *Service) tasksClosed(ctx context.Context, project, mintID string) (bool, error) {
	ds, err := s.Projection.Decisions(ctx, project, mintID)
	if err != nil {
		return false, status.Errorf(codes.Internal, "%v", err)
	}
	return slices.ContainsFunc(ds, func(d projection.DecisionRow) bool {
		return d.Record.Event == core.PlanTasksClosed{}.Name()
	}), nil
}

// refuseStuck is an error for a workflow that is stuck, for the commands that
// would wait in it unread.
func (s *Service) refuseStuck(ctx context.Context, id string) error {
	r, err := s.latest(ctx, id)
	if err != nil {
		return err
	}
	from, stuck, err := s.stuck(ctx, id, r)
	if err != nil || !stuck {
		return err
	}
	return status.Errorf(codes.FailedPrecondition, "%s is stuck on build %s, because its history doesn't replay on %s. %s",
		id, from, s.BuildID, workflows.OwnerOptions(id))
}

// takeUp ends the run if it still runs, by its run ID so that no newer run is
// ever hit, and then tells the project, which starts the work again, or aborts the
// item, and frees what the run held. The project is checked first: with no
// project to take the work up, nothing is ended.
func (s *Service) takeUp(ctx context.Context, project string, st endedRun, abort bool) error {
	if p, _ := s.projects.get(project); p.NotLoaded != "" {
		return status.Errorf(codes.FailedPrecondition, "nothing was ended, because the server couldn't load project %s: %s", project, p.NotLoaded)
	}
	pid := workflows.ProjectID(project)
	switch r, err := s.Workflows.Run(ctx, pid); {
	case errors.Is(err, ErrNotRunning), err == nil && !r.Running:
		return status.Errorf(codes.FailedPrecondition, "nothing was ended: %s", notRunning(ErrNotRunning, "project "+project))
	case err != nil:
		return status.Errorf(codes.Unavailable, "nothing was ended: reading workflow %s: %v", pid, err)
	}
	if st.running {
		if err := s.Workflows.End(ctx, st.id, st.runID, endReason); err != nil {
			return status.Errorf(codes.Unavailable, "ending the stuck run of %s: %v", st.id, err)
		}
	}
	sig := workflows.RestartSignal{WorkflowID: st.id, RunID: st.runID, Abort: abort}
	if err := s.Workflows.Signal(ctx, pid, workflows.SignalRestart, sig); err != nil {
		return status.Errorf(codes.Unavailable, "the run of %s is ended, but project %s wasn't told: %v. Run the same command again to finish", st.id, project, err)
	}
	return nil
}

// Restart ends a stuck item, mint or plan workflow and has its project take
// the work up again, also when its run is over already (restartable). Any other
// workflow is refused and left alone, so the command can't throw away healthy
// work.
func (s *Service) Restart(ctx context.Context, req *apiv1.RestartRequest) (*apiv1.RestartReply, error) {
	id := req.GetWorkflow()
	project, ok := workflows.ProjectOfWorkflow(id)
	if !ok || strings.HasPrefix(id, "project/") {
		return nil, status.Errorf(codes.InvalidArgument, "%q isn't an item, mint or plan workflow: name it as the server's message does, for example item/my-project/42", id)
	}
	if err := s.known(project); err != nil {
		return nil, err
	}
	st, err := s.restartable(ctx, id)
	if err != nil {
		return nil, err
	}
	if st == nil {
		return nil, s.notStuck(ctx, id)
	}
	if err := s.takeUp(ctx, project, *st, false); err != nil {
		return nil, err
	}
	return &apiv1.RestartReply{WorkflowId: id, AlreadyEnded: !st.running}, nil
}

// notStuck says why a workflow isn't restarted.
func (s *Service) notStuck(ctx context.Context, id string) error {
	r, err := s.Workflows.Run(ctx, id)
	switch {
	case errors.Is(err, ErrNotRunning), err == nil && !r.Running:
		return status.Errorf(codes.FailedPrecondition, "%s isn't running, so there is nothing to restart", id)
	case err != nil:
		return status.Errorf(codes.Unavailable, "reading workflow %s: %v", id, err)
	case r.BuildID != "" && r.BuildID != s.BuildID:
		return status.Errorf(codes.FailedPrecondition, "nothing was ended: %s is on build %s, and the server hasn't found that it can't move it to %s. Start the server again: it tries the move, and says so when it can't", id, r.BuildID, s.BuildID)
	}
	return status.Errorf(codes.FailedPrecondition, "nothing was ended: %s isn't stuck, because it runs on the server's build", id)
}
