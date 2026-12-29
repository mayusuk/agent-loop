package workflows

import (
	"context"
	"errors"
	"time"

	enumspb "go.temporal.io/api/enums/v1"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/workflow"

	"github.com/mayusuk/agent-loop/internal/core"
)

// DefaultTakeLimit is how long a granted stage run waits for a worker to take
// one of its activities before it gives its agent-run slot back
// (TECHNICAL-SPEC §6.3 "A run that no worker takes").
const DefaultTakeLimit = 5 * time.Minute

// takeLimit is DefaultTakeLimit. Only the live tests change it.
var takeLimit = DefaultTakeLimit

// The two steps of "A run that no worker takes" have a version each, because
// they are read at different moments. Temporal keeps a version that was first
// read during a replay for the rest of the workflow run.
const (
	// releaseAtEndVersion guards the release of the slot before the run's end
	// is recorded. It is read when a run ends, so a workflow with runs that
	// ended on older code keeps the older order until it continues as new.
	releaseAtEndVersion = "release-slot-at-run-end"
	// untakenRunVersion guards the steps after the limit. It is read when
	// Temporal reports the limit, which only code with the limit can cause.
	// So every workflow follows them from its next run on.
	untakenRunVersion = "untaken-run"
)

// errRefusedAgain ends an activity of a run whose second request for a slot
// was refused.
var errRefusedAgain = errors.New("the run's second request for an agent-run slot was refused")

// runSlot is the agent-run slot of a granted stage run.
type runSlot struct {
	project, workflowID, runID string
	// on: the run takes slots (slotsOn). Without one there is nothing to
	// give back, so its activities wait with no limit.
	on bool
	// held: the slot is the run's, or the run waits in line for one.
	held bool
	// ask asks the project for a slot again. ok is false when the run was
	// stopped.
	ask func(workflow.Context) (AdmissionReply, bool)
	// refused is the answer that refused the second request.
	refused *AdmissionReply
}

// release gives the slot back, once.
func (s *runSlot) release(ctx workflow.Context) {
	if !s.on || !s.held {
		return
	}
	s.held = false
	releaseSlot(ctx, s.project, s.workflowID, s.runID)
}

// execute runs one of the activities between the grant and the end of
// RunStage, with the options ctx has. When no worker takes it within
// takeLimit, the run gives its slot back, waits for a host on the activity's
// queue, asks for a slot again and queues the activity again. It returns
// errRefusedAgain, and sets refused, when that request is refused, and then
// runs no later activity of the run.
func (s *runSlot) execute(ctx workflow.Context, out, activity, arg any) error {
	if s.refused != nil {
		return errRefusedAgain
	}
	if !s.on {
		return workflow.ExecuteActivity(ctx, activity, arg).Get(ctx, out)
	}
	lctx := workflow.WithScheduleToStartTimeout(ctx, takeLimit)
	for {
		err := workflow.ExecuteActivity(lctx, activity, arg).Get(ctx, out)
		if !untaken(err) || workflow.GetVersion(ctx, untakenRunVersion, workflow.DefaultVersion, 1) < 1 {
			return err
		}
		if err := s.wait(ctx); err != nil {
			return err
		}
	}
}

// wait gives the slot back until a worker takes an activity from the queue
// of ctx's options, and then gets a slot again.
func (s *runSlot) wait(ctx workflow.Context) error {
	workflow.GetLogger(ctx).Warn("no worker took the run; its agent-run slot is given back until a host is there", "run", s.runID)
	s.release(ctx)
	hctx := workflow.WithActivityOptions(ctx, workflow.ActivityOptions{
		TaskQueue:           workflow.GetActivityOptions(ctx).TaskQueue,
		StartToCloseTimeout: time.Minute,
	})
	if err := workflow.ExecuteActivity(hctx, acts.WaitForHost).Get(ctx, nil); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		// A worker took it, so a host is there.
		workflow.GetLogger(ctx).Warn("waiting for a host failed", "run", s.runID, "error", err)
	}
	s.held = true
	adm, ok := s.ask(ctx)
	switch {
	case !ok:
		return ctx.Err()
	case adm.Admission == core.AdmitWaitingLimit:
		s.held, s.refused = false, &adm
		return errRefusedAgain
	}
	return nil
}

// untaken reports whether err is an activity's schedule-to-start timeout,
// which Temporal gives only an activity that no worker has taken.
func untaken(err error) bool {
	var te *temporal.TimeoutError
	return errors.As(err, &te) && te.TimeoutType() == enumspb.TIMEOUT_TYPE_SCHEDULE_TO_START
}

// refusedAgain is the core's event for a run whose second request was
// refused. fix is whether the record of the fix it does, if it does one, is
// posted.
func (s *runSlot) refusedAgain(ctx workflow.Context, fix core.FixRecord) core.Event {
	e := s.refused.event(workflow.Now(ctx))
	if pl, ok := e.(core.ProviderLimitReached); ok {
		pl.Fix = fix
		return pl
	}
	return e
}

// WaitForHost does nothing. A worker that takes it shows that a host polls
// its queue (TECHNICAL-SPEC §6.3 "Waiting for a host").
func (a *Activities) WaitForHost(context.Context) error { return nil }
