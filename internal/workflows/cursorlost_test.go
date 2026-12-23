package workflows

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/mayusuk/agent-loop/internal/adapters/fake"
	"github.com/mayusuk/agent-loop/internal/core"
	"github.com/mayusuk/agent-loop/internal/ports"
)

// lostCursor is a cursor the fake tracker can't continue from.
const lostCursor = ports.Cursor("99999")

// TECHNICAL-SPEC §6.2, §10, #550: a poll whose tracker cursor is lost takes
// a new one, reports what the running items' state proves was missed, and
// tells the owner once.
func TestFR12AC1_LostTrackerCursorIsReplaced(t *testing.T) {
	w := newWF(t)
	ctx := context.Background()
	open, closed, assigned, blocked, notDone := w.item(), w.item(), w.item(), w.item(), w.item()
	dep, bad, pending, idle := w.item(), w.item(), w.item(), w.item()
	for _, d := range []struct{ item, on ports.ItemRef }{{blocked, dep}, {notDone, bad}, {open, pending}} {
		if err := w.f.Tracker().AddDependency(ctx, d.item, d.on, ports.IdemKey("d"+d.item)); err != nil {
			t.Fatal(err)
		}
	}
	human := fake.Owner
	for _, err := range []error{
		w.f.CloseItem(fake.Owner, closed, ports.CloseNotDone),
		w.f.CloseItem(fake.Owner, idle, ports.CloseNotDone),
		w.f.Assign(fake.Owner, assigned, &human),
		w.f.CloseItem(fake.Owner, dep, ports.CloseCompleted),
		w.f.CloseItem(fake.Owner, bad, ports.CloseNotDone),
		// Who changed a label isn't in the item's state, so it isn't
		// reported as the owner's (FR-13 AC7).
		w.f.SetMarker(fake.Owner, open, ports.MarkerPaused, true),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	items := []string{string(open), string(closed), string(assigned), string(blocked), string(notDone), "9999"}
	rep, err := w.a.Poll(ctx, PollRequest{Cursors: Cursors{Tracker: lostCursor}, Items: items})
	if err != nil {
		t.Fatalf("poll with a lost cursor: %v", err)
	}
	var got []string
	for _, r := range rep.Events {
		switch e := r.Signal.Event().(type) {
		case core.ItemClosed:
			got = append(got, fmt.Sprintf("%s closed by %s", r.Item, e.By))
		case core.Assigned:
			got = append(got, r.Item+" assigned")
		case core.DependencyClosed:
			got = append(got, fmt.Sprintf("%s dependency %s done=%t", r.Item, e.Dependency, e.Done))
		default:
			t.Errorf("unexpected event for %s: %+v", r.Item, e)
		}
	}
	want := []string{
		fmt.Sprintf("%s closed by %s", closed, core.RoleOwner),
		string(assigned) + " assigned",
		fmt.Sprintf("%s dependency %s done=true", blocked, dep),
		fmt.Sprintf("%s dependency %s done=false", notDone, bad),
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("events:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if rs := w.notes.reasons(); len(rs) != 1 || rs[0] != ReasonTrackerEventsMissed {
		t.Errorf("notifications %v, want one %s", rs, ReasonTrackerEventsMissed)
	}

	// The new cursor works: a later change is seen as usual, with no notice.
	if err := w.f.SetMarker(fake.Owner, open, ports.MarkerPaused, false); err != nil {
		t.Fatal(err)
	}
	rep, err = w.a.Poll(ctx, PollRequest{Cursors: rep.Cursors, Items: items})
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Events) != 1 || rep.Events[0].Signal.MarkerChanged == nil {
		t.Errorf("events after the reset: %+v, want the one label change", rep.Events)
	}
	if rs := w.notes.reasons(); len(rs) != 1 {
		t.Errorf("notifications after the next poll %v, want still one", rs)
	}
}

// feedTracker answers Changes with err when it has a cursor.
type feedTracker struct {
	ports.WorkTracker
	err, end error
	calls    []ports.Cursor
	onEnd    func()
}

func (f *feedTracker) Changes(ctx context.Context, since ports.Cursor) ([]ports.ItemEvent, ports.Cursor, error) {
	f.calls = append(f.calls, since)
	if since != "" {
		return nil, since, f.err
	}
	if f.end != nil {
		return nil, since, f.end
	}
	evs, cur, err := f.WorkTracker.Changes(ctx, since)
	if f.onEnd != nil {
		f.onEnd()
	}
	return evs, cur, err
}

type failingNotifier struct{}

func (failingNotifier) Notify(context.Context, ports.Notification) error {
	return errors.New("no display")
}

// #550: only a lost cursor is replaced. Any other failure, a plain conflict
// included, fails the poll and keeps the cursor; so does a failed read of
// the new one.
func TestFR12AC1_OnlyALostCursorIsReplaced(t *testing.T) {
	for _, c := range []struct {
		name     string
		err, end error
		calls    int
	}{
		{"conflict", fmt.Errorf("x: %w", ports.ErrConflict), nil, 1},
		{"transient", ports.ErrTransient, nil, 1},
		{"no new cursor", ports.ErrCursorLost, ports.ErrTransient, 2},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newWF(t)
			ft := &feedTracker{WorkTracker: w.a.Tracker, err: c.err, end: c.end}
			w.a.Tracker = ft
			rep, err := w.a.Poll(context.Background(), PollRequest{Cursors: Cursors{Tracker: "7"}})
			if err == nil || rep.Cursors.Tracker != "7" || len(ft.calls) != c.calls {
				t.Errorf("err %v, cursor %q, calls %q; want an error, the old cursor and %d calls", err, rep.Cursors.Tracker, ft.calls, c.calls)
			}
			if rs := w.notes.reasons(); len(rs) != 0 {
				t.Errorf("notifications %v, want none", rs)
			}
		})
	}
}

// #550: the new cursor is read before the items, so a close between the two
// reads is seen; and a failed notification doesn't fail the poll.
func TestFR12AC1_LostCursorMissesNoLaterChange(t *testing.T) {
	w := newWF(t)
	item := w.item()
	w.a.Notifier = failingNotifier{}
	w.a.Tracker = &feedTracker{WorkTracker: w.a.Tracker, err: ports.ErrCursorLost, onEnd: func() {
		if err := w.f.CloseItem(fake.Owner, item, ports.CloseNotDone); err != nil {
			t.Error(err)
		}
	}}
	rep, err := w.a.Poll(context.Background(), PollRequest{Cursors: Cursors{Tracker: "7"}, Items: []string{string(item)}})
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Events) != 1 || rep.Events[0].Signal.ItemClosed == nil {
		t.Errorf("events %+v, want the item closed", rep.Events)
	}
}

// #550: a project whose carried cursor is lost goes on: it carries a new
// cursor over its next continue-as-new and still picks.
func TestFR12AC1_ProjectGoesOnAfterALostCursor(t *testing.T) {
	w := newWF(t)
	w.cfg.SupervisorInterval = 10 * time.Minute
	st := &ProjectState{Cursors: Cursors{Tracker: lostCursor}, Daily: core.DailyCount{Day: w.f.Now().UTC().Format(time.DateOnly)}}
	in := w.runProjectInput(st)
	if c := in.State.Cursors.Tracker; c == lostCursor || c == "" {
		t.Errorf("the project carries the cursor %q, want a new one", c)
	}
	if rs := w.notes.reasons(); len(rs) != 1 || rs[0] != ReasonTrackerEventsMissed {
		t.Errorf("notifications %v, want one %s", rs, ReasonTrackerEventsMissed)
	}
}
