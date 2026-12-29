package main

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/mayusuk/agent-loop/internal/workflows"
)

// The shared queues of 0.6.0 (TECHNICAL-SPEC §6.4, 0.7.0 plan D2). Up to
// 0.6.0 every activity went to core and cap:<set>, and one scheduled there
// stays there. The first 0.7.0 server records the one project that 0.6.0 ran,
// and that project's workers poll those queues too. 0.8.0 drops this file.

// sharedQueueStore is the projection's record of who owns the queues.
type sharedQueueStore interface {
	SharedQueues(ctx context.Context) (project string, recorded bool, err error)
	RecordSharedQueues(ctx context.Context, project string, now time.Time) error
}

// recordSharedQueues records the owner of the shared queues, once: the project
// whose workflow already runs, or none. The server calls it before it starts
// any workflow, so a project that is new in 0.7.0 never counts.
func recordSharedQueues(ctx context.Context, c temporalWorkflows, db sharedQueueStore, now time.Time, stderr io.Writer) error {
	if _, recorded, err := db.SharedQueues(ctx); err != nil || recorded {
		return err
	}
	ids, err := runningWorkflowIDs(ctx, c)
	if err != nil {
		return err
	}
	owner := ""
	switch running := runningProjects(ids); len(running) {
	case 0:
	case 1:
		owner = running[0]
	default:
		fmt.Fprintf(stderr, "agent-loop server start: warning: the workflows of %s run, and 0.6.0 ran only one project, so no worker takes the work that 0.6.0 may have left on its queues (core and cap:<capabilities>)\n", strings.Join(running, ", "))
	}
	return db.RecordSharedQueues(ctx, owner, now)
}

// sharedQueues has a worker poll the shared queues once a server has recorded
// that its project owns them.
type sharedQueues struct {
	project string
	profile []string // the project's queues that the worker polls until it stops
	store   sharedQueueStore
	start   func(queue string) error

	recorded, owned bool
	polled          []string
	stdout, stderr  io.Writer
}

// poll looks for the record until there is one, starts the shared queue beside
// each of the profile's, and reports whether the project owns them. A failure
// is logged and the next heartbeat tries again.
func (s *sharedQueues) poll(ctx context.Context) bool {
	if !s.recorded {
		owner, recorded, err := s.store.SharedQueues(ctx)
		if err != nil {
			fmt.Fprintf(s.stderr, "agent-loop worker: reading which project owns the queues of 0.6.0: %v\n", err)
			return false
		}
		s.recorded, s.owned = recorded, recorded && owner == s.project
	}
	if !s.owned {
		return false
	}
	for _, q := range workflows.SharedQueues(s.project, s.profile) {
		if slices.Contains(s.polled, q) {
			continue
		}
		if err := s.start(q); err != nil {
			fmt.Fprintf(s.stderr, "agent-loop worker: %v\n", err)
			continue
		}
		s.polled = append(s.polled, q)
		fmt.Fprintf(s.stdout, "agent-loop worker: also polls %s, for work that agent-loop 0.6.0 queued\n", q)
	}
	return true
}
