package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"go.temporal.io/sdk/workflow"

	"github.com/mayusuk/agent-loop/internal/api"
	"github.com/mayusuk/agent-loop/internal/ports"
	"github.com/mayusuk/agent-loop/internal/projection"
	"github.com/mayusuk/agent-loop/internal/workflows"
)

// pinnedMover is what moving pinned workflows needs from Temporal.
// temporalMover is the real one.
type pinnedMover interface {
	Pinned(ctx context.Context) ([]api.PinnedWorkflow, error)
	// Check reads the run's history and replays it on this build: nil,
	// a *workflows.ReplayError, or an error reading it.
	Check(ctx context.Context, w api.PinnedWorkflow) error
	Move(ctx context.Context, w api.PinnedWorkflow, build string) error
}

// moveStore is the projection's move log.
type moveStore interface {
	RecordMove(ctx context.Context, m projection.Move) (bool, error)
}

// temporalMover is pinnedMover over a Temporal client.
type temporalMover struct{ api.TemporalWorkflows }

func (t temporalMover) Check(ctx context.Context, w api.PinnedWorkflow) error {
	h, err := workflows.FetchHistory(ctx, t.Client, w.WorkflowID, w.RunID)
	if err != nil {
		return err
	}
	return workflows.ReplayCheck(h, workflow.Execution{ID: w.WorkflowID, RunID: w.RunID})
}

func (t temporalMover) Move(ctx context.Context, w api.PinnedWorkflow, build string) error {
	return workflows.MoveToBuild(ctx, t.Client, w.WorkflowID, w.RunID, build)
}

// movable are the workflow types registered as pinned; only these are
// ever moved, never the auto-upgrade project and deployment workflows.
var movable = map[string]bool{"ItemWorkflow": true, "MintWorkflow": true, "MaterialiseWorkflow": true}

// movePinned moves every open item, mint and materialise workflow pinned
// to a build other than build to it, when its recorded history replays on
// this build's code, and prints each move (TECHNICAL-SPEC §6.3
// "Upgrades"). One that doesn't replay stays on its build: it is printed
// with the event that diverged and the owner's options, and the owner is
// notified once per workflow, its build and this one (work plan #530 D2,
// D4). Moves and refusals go to the projection's move log (D1). An error
// reading or moving one workflow is a warning on stderr and leaves it for
// the next start; an error listing them is returned (D5). A second start
// finds the moved workflows on build already, so it moves nothing again.
func movePinned(ctx context.Context, m pinnedMover, db moveStore, n ports.Notifier, build string, now func() time.Time, stdout, stderr io.Writer) error {
	pinned, err := m.Pinned(ctx)
	if err != nil {
		return fmt.Errorf("listing the workflows pinned to other builds: %w", err)
	}
	for _, w := range pinned {
		if w.BuildID == build || !movable[w.Type] {
			continue
		}
		err := m.Check(ctx, w)
		var re *workflows.ReplayError
		switch {
		case errors.As(err, &re):
			refuseMove(ctx, w, re, db, n, build, now(), stdout, stderr)
			continue
		case err != nil:
			fmt.Fprintf(stderr, "agent-loop server start: warning: can't check %s on build %s: %v. It stays on build %s; the next start tries again.\n", w.WorkflowID, build, err, w.BuildID)
			continue
		}
		if err := m.Move(ctx, w, build); err != nil {
			fmt.Fprintf(stderr, "agent-loop server start: warning: can't move %s to build %s: %v. It stays on build %s; the next start tries again.\n", w.WorkflowID, build, err, w.BuildID)
			continue
		}
		fmt.Fprintf(stdout, "moved %s from %s to %s\n", w.WorkflowID, w.BuildID, build)
		mv := projection.Move{WorkflowID: w.WorkflowID, RunID: w.RunID, From: w.BuildID, To: build, At: now(), Outcome: projection.MoveMoved}
		if _, err := db.RecordMove(ctx, mv); err != nil {
			fmt.Fprintf(stderr, "agent-loop server start: warning: recording the move of %s: %v\n", w.WorkflowID, err)
		}
	}
	return nil
}

// refuseMove prints a workflow that can't move with the diverging event
// and the owner's options, records it, and notifies the owner the first
// time it is recorded (work plan #530 D2, D4).
func refuseMove(ctx context.Context, w api.PinnedWorkflow, re *workflows.ReplayError, db moveStore, n ports.Notifier, build string, at time.Time, stdout, stderr io.Writer) {
	project, item := workflowOwner(w.WorkflowID)
	msg := fmt.Sprintf("can't move %s from build %s to %s: its history doesn't replay on %s: %s. Run an agent-loop %s worker until it ends",
		w.WorkflowID, w.BuildID, build, build, re.Event, w.BuildID)
	if item != "" {
		msg += fmt.Sprintf(", or abort it (agent-loop item abort %s)", item)
	}
	msg += "."
	fmt.Fprintln(stdout, msg)
	isNew, err := db.RecordMove(ctx, projection.Move{WorkflowID: w.WorkflowID, RunID: w.RunID, From: w.BuildID, To: build, At: at, Outcome: projection.MoveReplayFailed, Event: re.Event})
	if err != nil {
		fmt.Fprintf(stderr, "agent-loop server start: warning: recording the refused move of %s, so the owner isn't notified: %v\n", w.WorkflowID, err)
		return
	}
	if !isNew {
		return
	}
	note := ports.Notification{
		Project: project, Item: ports.ItemRef(item), Reason: "build_replay_failed", Message: msg,
		Key: ports.IdemKey(fmt.Sprintf("%s#move:%s:%s", w.WorkflowID, w.BuildID, build)),
	}
	if err := n.Notify(ctx, note); err != nil {
		fmt.Fprintf(stderr, "agent-loop server start: warning: notifying the owner about %s: %v\n", w.WorkflowID, err)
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
