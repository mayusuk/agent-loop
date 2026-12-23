// Package stopwhen lets a test stop claude on an event, instead of at a
// fixed time that a busy machine may reach before claude has even started
// (#615, #624).
package stopwhen

import (
	"context"
	"time"
)

// Deadline returns a claude.Options.WithDeadline whose deadline passes as
// soon as ready is true, whatever time it is given.
func Deadline(ready func() bool) func(context.Context, time.Time) (context.Context, context.CancelFunc) {
	return func(parent context.Context, _ time.Time) (context.Context, context.CancelFunc) {
		ctx, cancel := context.WithCancel(parent)
		go Cancel(ctx, cancel, ready)
		return passedDeadline{ctx, parent}, cancel
	}
}

// Cancel calls cancel once ready is true, or returns when ctx ends.
func Cancel(ctx context.Context, cancel func(), ready func() bool) {
	for !ready() {
		select {
		case <-ctx.Done():
			return
		case <-time.After(5 * time.Millisecond):
		}
	}
	cancel()
}

// passedDeadline ends with DeadlineExceeded, as context.WithDeadline's
// context does, unless its parent ended first.
type passedDeadline struct {
	context.Context
	parent context.Context
}

func (c passedDeadline) Err() error {
	if c.Context.Err() == nil {
		return nil
	}
	if err := c.parent.Err(); err != nil {
		return err
	}
	return context.DeadlineExceeded
}
