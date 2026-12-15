package github

import (
	"testing"
	"time"

	"github.com/mayusuk/agent-loop/internal/ports"
)

// TestC15_PusherInMarginBoundary: another item's run counts when its token
// was live at or after from - ports.PushWindowMargin, so a run that ends
// exactly at the margin is Unknown and one that ends a nanosecond before it
// is Owner (§9.8 step 6, #360 D1).
func TestC15_PusherInMarginBoundary(t *testing.T) {
	from := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	to := from.Add(time.Minute)
	edge := from.Add(-ports.PushWindowMargin)
	for _, tc := range []struct {
		name string
		end  time.Time
		want ports.Pusher
	}{
		{"EndsExactlyAtTheMargin", edge, ports.PusherUnknown},
		{"EndsJustPastTheMargin", edge.Add(-time.Nanosecond), ports.PusherOwner},
		{"EndsInsideTheMargin", edge.Add(time.Second), ports.PusherUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runs := []CoderRun{{Item: "b", Start: edge.Add(-time.Minute), End: tc.end}}
			if got := pusherIn(runs, "sha", "a", from, to); got != tc.want {
				t.Errorf("pusher %q, want %q", got, tc.want)
			}
		})
	}
}

// TestC15_PusherInOwnLiveRunIsNotUndoneByTheMargin: this item's run is live
// from 20 s before the poll, another item's run ended 25 s before it: the
// margin only separates Owner from Unknown, so the item's push is the coder's
// (#360 D3, review R1).
func TestC15_PusherInOwnLiveRunIsNotUndoneByTheMargin(t *testing.T) {
	poll := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	from := poll.Add(time.Nanosecond)
	to := poll.Add(20 * time.Second)
	runs := []CoderRun{
		{Item: "b", Start: poll.Add(-40 * time.Second), End: poll.Add(-25 * time.Second)},
		{Item: "a", Start: poll.Add(-20 * time.Second)}, // live
	}
	if got := pusherIn(runs, "sha", "a", from, to); got != ports.PusherCoder {
		t.Errorf("pusher %q, want coder", got)
	}
	// Another item's run inside the unmargined window still makes it Unknown.
	runs = append(runs, CoderRun{Item: "c", Start: poll.Add(5 * time.Second), End: poll.Add(6 * time.Second)})
	// a's run covers all of it, so c's run is in no gap: still Coder.
	if got := pusherIn(runs, "sha", "a", from, to); got != ports.PusherCoder {
		t.Errorf("pusher %q with a run inside the window, want coder", got)
	}
	// a's run ended before c's started: c's run is in a gap.
	runs[1].End = poll.Add(2 * time.Second)
	if got := pusherIn(runs, "sha", "a", from, to); got != ports.PusherUnknown {
		t.Errorf("pusher %q with another run in a gap, want unknown", got)
	}
}

// TestC15_PusherInOwnRunInsideTheMarginIsOwner: this item's own run that
// ended just before the poll is not widened by the margin (#360 D3).
func TestC15_PusherInOwnRunInsideTheMarginIsOwner(t *testing.T) {
	poll := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	runs := []CoderRun{{Item: "a", Start: poll.Add(-40 * time.Second), End: poll.Add(-5 * time.Second), Head: "other"}}
	if got := pusherIn(runs, "sha", "a", poll.Add(time.Nanosecond), poll.Add(time.Minute)); got != ports.PusherOwner {
		t.Errorf("pusher %q, want owner", got)
	}
}

// TestC15_PusherInOwnEndedRunInWindowIsCoder: an owner push first seen in a
// window that holds this item's own coder run, already ended, with no other
// run, is attributed to the coder. This is the accepted gap of §9.8 step 6
// that the owner kept (#366 D1, B5's timeline: run 11 s to 25 s into a 69 s
// window).
func TestC15_PusherInOwnEndedRunInWindowIsCoder(t *testing.T) {
	from := time.Date(2026, 12, 14, 12, 16, 50, 0, time.UTC)
	to := from.Add(69 * time.Second)
	runs := []CoderRun{{Item: "a", Start: from.Add(11 * time.Second), End: from.Add(25 * time.Second), Head: "other"}}
	if got := pusherIn(runs, "sha", "a", from, to); got != ports.PusherCoder {
		t.Errorf("pusher %q, want coder", got)
	}
}
