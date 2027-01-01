package api

import (
	"context"
	"errors"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	apiv1 "github.com/mayusuk/agent-loop/internal/api/v1"
	"github.com/mayusuk/agent-loop/internal/workflows"
)

// The owner's restart of a workflow that can't move to the server's build
// (PRODUCT-SPEC FR-12 AC5, TECHNICAL-SPEC §6.3 "Restart", §11, #704). No
// worker runs workflows and the server runs only those of its own build, so
// such a workflow gets no further: its run is ended, and the project starts
// the work again from what is recorded.

// Run is a workflow's latest run.
type Run = workflows.RunInfo

// endReason is the termination reason Temporal records.
const endReason = "agent-loop restart"

// stuckRun is a run that is recorded as unable to move to the server's build,
// or a terminated one that was stuck.
type stuckRun struct {
	id, runID string
	// from is the build it came from, when the server's build refused it.
	from    string
	running bool
}

// stuck returns the workflow's latest run when server start recorded that it
// couldn't move it to this server's build, or nil. A run that was terminated
// counts too when its last move, to any build, was refused, so that repeating a
// command that stopped halfway finishes it, also after another upgrade (#704
// D4). Healthy work that was terminated, as project remove does, wasn't stuck,
// and a run that ended by itself isn't any more (#717 D1).
func (s *Service) stuck(ctx context.Context, id string) (*stuckRun, error) {
	r, err := s.Workflows.Run(ctx, id)
	if errors.Is(err, ErrNotRunning) {
		return nil, nil
	}
	if err != nil {
		return nil, status.Errorf(codes.Unavailable, "reading workflow %s: %v", id, err)
	}
	var from string
	var refused bool
	if r.Running || r.Terminated {
		from, refused, err = s.Projection.RefusedFrom(ctx, id, r.RunID, s.BuildID)
	}
	if err == nil && r.Terminated && !refused {
		refused, err = s.Projection.LastMoveRefused(ctx, id, r.RunID)
	}
	if err != nil {
		return nil, status.Errorf(codes.Internal, "%v", err)
	}
	if !refused {
		return nil, nil
	}
	return &stuckRun{id: id, runID: r.RunID, from: from, running: r.Running}, nil
}

// refuseStuck is an error for a workflow that is stuck, for the commands that
// would wait in it unread.
func (s *Service) refuseStuck(ctx context.Context, id string) error {
	st, err := s.stuck(ctx, id)
	if err != nil || st == nil || !st.running {
		return err
	}
	return status.Errorf(codes.FailedPrecondition, "%s is stuck on build %s, because its history doesn't replay on %s. %s",
		id, st.from, s.BuildID, workflows.OwnerOptions(id))
}

// endStuck ends the stuck run, by its run ID so that no newer run is ever
// hit, and then tells the project, which starts the work again, or aborts the
// item, and frees what the run held. The project is checked first: with no
// project to take the work up, nothing is ended.
func (s *Service) endStuck(ctx context.Context, project string, st stuckRun, abort bool) error {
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
		return status.Errorf(codes.Unavailable, "the stuck run of %s is ended, but project %s wasn't told: %v. Run the same command again to finish", st.id, project, err)
	}
	return nil
}

// Restart ends a stuck item, mint or plan workflow and has its project take
// the work up again. A workflow that isn't recorded as unable to move to this
// server's build is refused and left alone, so the command can't throw away
// healthy work.
func (s *Service) Restart(ctx context.Context, req *apiv1.RestartRequest) (*apiv1.RestartReply, error) {
	id := req.GetWorkflow()
	project, ok := workflows.ProjectOfWorkflow(id)
	if !ok || strings.HasPrefix(id, "project/") {
		return nil, status.Errorf(codes.InvalidArgument, "%q isn't an item, mint or plan workflow: name it as the server's message does, for example item/my-project/42", id)
	}
	if err := s.known(project); err != nil {
		return nil, err
	}
	st, err := s.stuck(ctx, id)
	if err != nil {
		return nil, err
	}
	if st == nil {
		return nil, s.notStuck(ctx, id)
	}
	if err := s.endStuck(ctx, project, *st, false); err != nil {
		return nil, err
	}
	return &apiv1.RestartReply{WorkflowId: id}, nil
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
