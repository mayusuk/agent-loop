package api

import (
	"cmp"
	"context"
	"fmt"
	"slices"

	"github.com/mayusuk/agent-loop/internal/projection"
	"github.com/mayusuk/agent-loop/internal/workflows"
)

// PinnedWorkflow is an open item, mint or materialise workflow and the
// build it is pinned to (TECHNICAL-SPEC §6.4 "Build wait").
type PinnedWorkflow = workflows.PinnedWorkflow

// Pinned lists the running item, mint and materialise workflows pinned to
// a build in the agent-loop worker deployment (workflows.ListPinned, work
// plan #529 D4). A workflow that closed or went away between the list and
// its describe is left out; one that can't be described fails the list,
// since the board and host check can't say what waits without it.
func (t TemporalWorkflows) Pinned(ctx context.Context) ([]PinnedWorkflow, error) {
	out, failed, err := workflows.ListPinned(ctx, t.Client)
	if err != nil {
		return nil, err
	}
	if len(failed) > 0 {
		return nil, fmt.Errorf("describing %s: %w", failed[0].WorkflowID, failed[0].Err)
	}
	return out, nil
}

// Waiting is a pinned workflow that gets no further on the server's build.
type Waiting struct {
	PinnedWorkflow
	// Refused: server start couldn't move it, so only the owner's restart or
	// abort gets it going (TECHNICAL-SPEC §6.3 "The refusal"). Without it,
	// the next server start tries the move.
	Refused bool
}

// Stranded returns the pinned workflows that wait for a build, sorted by
// workflow ID: those on another build than current, the server's own, and
// those whose move to current was refused and that couldn't be moved back,
// which wait for the build they came from. No worker counts, whatever build
// it runs: only the server runs workflows, and only those of its own build
// (TECHNICAL-SPEC §6.4 "Build wait", work plan #704 D2).
func Stranded(pinned []PinnedWorkflow, refused map[projection.WorkflowRun]string, current string) []Waiting {
	var out []Waiting
	for _, w := range pinned {
		from, ok := refused[projection.WorkflowRun{WorkflowID: w.WorkflowID, RunID: w.RunID}]
		switch {
		case ok:
			w.BuildID = from
		case w.BuildID == current:
			continue
		}
		out = append(out, Waiting{PinnedWorkflow: w, Refused: ok})
	}
	slices.SortFunc(out, func(a, b Waiting) int { return cmp.Compare(a.WorkflowID, b.WorkflowID) })
	return out
}

// BuildWait is the board's wait reason for a workflow waiting for a worker
// of its build: build and the build ID, for example build 0.4.0
// (TECHNICAL-SPEC §6.4).
func BuildWait(build string) string { return "build " + build }

// RestartCommand is the command that gets a workflow going again whose move
// was refused (TECHNICAL-SPEC §11).
func RestartCommand(workflowID string) string { return "agent-loop restart " + workflowID }
