package main

import (
	"context"
	"fmt"
	"io"
	"text/tabwriter"
	"time"

	"github.com/mayusuk/agent-loop/internal/api"
	"github.com/mayusuk/agent-loop/internal/projection"
)

// pinnedLister lists the pinned workflows; api.TemporalWorkflows is one.
type pinnedLister interface {
	Pinned(ctx context.Context) ([]api.PinnedWorkflow, error)
}

// hostLister is the projection's hosts table.
type hostLister interface {
	Hosts(ctx context.Context) ([]projection.Host, error)
}

// runHostCheck lists the workflows pinned to a build that no healthy host
// runs, and exits 1 when there are any (TECHNICAL-SPEC §6.4 "Build wait",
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
	code, err := hostCheck(ctx, api.TemporalWorkflows{Client: c}, db, resolvedVersion(), time.Now(), stdout)
	if err != nil {
		return fail(err)
	}
	return code
}

// hostCheck prints the workflows that wait for a build no healthy host
// runs, one per line sorted by workflow ID, and returns 1; or says that
// none waits and returns 0. current is this build, whose workflows never
// wait (work plan #529 D1, D7).
func hostCheck(ctx context.Context, wf pinnedLister, db hostLister, current string, now time.Time, stdout io.Writer) (int, error) {
	pinned, err := wf.Pinned(ctx)
	if err != nil {
		return 1, err
	}
	hosts, err := db.Hosts(ctx)
	if err != nil {
		return 1, err
	}
	stranded := api.Stranded(pinned, hosts, current, now)
	if len(stranded) == 0 {
		fmt.Fprintln(stdout, "No workflow waits for a build: every pinned workflow's build has a healthy host.")
		return 0, nil
	}
	fmt.Fprintln(stdout, "Waiting for a build no healthy host runs:")
	tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	for _, w := range stranded {
		fmt.Fprintf(tw, "  %s\t%s\t%s\n", w.WorkflowID, w.Type, api.BuildWait(w.BuildID))
	}
	return 1, tw.Flush()
}
