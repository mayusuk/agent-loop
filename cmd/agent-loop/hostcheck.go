package main

import (
	"context"
	"fmt"
	"io"
	"text/tabwriter"

	"github.com/mayusuk/agent-loop/internal/api"
	"github.com/mayusuk/agent-loop/internal/projection"
)

// pinnedLister lists the pinned workflows; api.TemporalWorkflows is one.
type pinnedLister interface {
	Pinned(ctx context.Context) ([]api.PinnedWorkflow, error)
}

// refusedLister is the projection's record of refused moves.
type refusedLister interface {
	RefusedRuns(ctx context.Context, to string) (map[projection.WorkflowRun]string, error)
}

// runHostCheck lists the workflows that wait for a build, and exits 1 when there are any (TECHNICAL-SPEC §6.4 "Build wait",
// §11). The rest of host check, the host bootstrap, is v0.3 (FR-14 AC4).
// It runs locally, like the board's reading of Temporal and the
// projection, so it works without the server.
func runHostCheck(args []string, stdout, stderr io.Writer) int {
	const usage = "host check [--config <path>]"
	if len(args) == 0 || args[0] != "check" {
		return usageErr(stderr, usage)
	}
	fl, cfg := newFlags("host check", stderr)
	if fl.Parse(args[1:]) != nil || fl.NArg() != 0 {
		return usageErr(stderr, usage)
	}
	fail := func(err error) int {
		fmt.Fprintf(stderr, "agent-loop host check: %v\n", err)
		return 1
	}
	dep, err := loadDeployment(*cfg)
	if err != nil {
		return fail(err)
	}
	ctx, stop := untilSignal()
	defer stop()
	db, err := projection.Open(ctx, dep.Projection.Path)
	if err != nil {
		return fail(err)
	}
	defer db.Close()
	c, err := dialTemporal(dep)
	if err != nil {
		return fail(err)
	}
	defer c.Close()
	code, err := hostCheck(ctx, api.TemporalWorkflows{Client: c}, db, resolvedVersion(), stdout)
	if err != nil {
		return fail(err)
	}
	return code
}

// hostCheck prints the workflows that wait for a build, one per line sorted by
// workflow ID with what gets each going, and returns 1; or says that none
// waits and returns 0. current is this build, the one the server runs once
// it is started (work plans #529 D7, #704 D2).
func hostCheck(ctx context.Context, wf pinnedLister, db refusedLister, current string, stdout io.Writer) (int, error) {
	pinned, err := wf.Pinned(ctx)
	if err != nil {
		return 1, err
	}
	refused, err := db.RefusedRuns(ctx, current)
	if err != nil {
		return 1, err
	}
	stranded := api.Stranded(pinned, refused, current)
	if len(stranded) == 0 {
		fmt.Fprintln(stdout, "No workflow waits for a build.")
		return 0, nil
	}
	fmt.Fprintf(stdout, "Waiting for another build than %s, which no worker can help with:\n", current)
	tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	for _, w := range stranded {
		next := "start the server: it moves it, or says that it can't"
		if w.Refused {
			next = "run " + api.RestartCommand(w.WorkflowID)
		}
		fmt.Fprintf(tw, "  %s\t%s\t%s\t%s\n", w.WorkflowID, w.Type, api.BuildWait(w.BuildID), next)
	}
	return 1, tw.Flush()
}
