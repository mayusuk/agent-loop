package api

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"time"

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

// Stranded returns the pinned workflows that wait for their build, sorted
// by workflow ID: the build isn't current (the server's own) and no worker
// of it heartbeated within the health window under any host name. A worker
// that records no build is older than 0.5.0 and may run any build, so
// while one heartbeats nothing is stranded (TECHNICAL-SPEC §6.4 "Build
// wait", work plan #529 D1, D2, D9).
func Stranded(pinned []PinnedWorkflow, hosts []projection.Host, current string, now time.Time) []PinnedWorkflow {
	for _, h := range hosts {
		if h.UnknownBuild(now) {
			return nil
		}
	}
	var out []PinnedWorkflow
	for _, w := range pinned {
		if w.BuildID != current && !slices.ContainsFunc(hosts, func(h projection.Host) bool { return h.RunsBuild(w.BuildID, now) }) {
			out = append(out, w)
		}
	}
	slices.SortFunc(out, func(a, b PinnedWorkflow) int { return cmp.Compare(a.WorkflowID, b.WorkflowID) })
	return out
}

// BuildWait is the board's wait reason for a workflow waiting for a worker
// of its build: build and the build ID, for example build 0.4.0
// (TECHNICAL-SPEC §6.4).
func BuildWait(build string) string { return "build " + build }
