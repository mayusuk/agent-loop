package workflows

import (
	"context"
	"testing"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/internal/adapters/fake"
	"github.com/mayusuk/agent-loop/internal/core"
	"github.com/mayusuk/agent-loop/internal/ports"
)

// D47: the owner pushes while the item is stopped and resumes after, so a
// resume is routed after the head as the host reports it now, however late
// the change feed lists the push.
func TestFR12AC4_ResumeIsRoutedAfterTheCurrentHead(t *testing.T) {
	w := newWF(t)
	ctx := context.Background()
	item := w.item()
	ch := w.implemented(item)
	rep, err := w.a.Poll(ctx, PollRequest{Items: []string{string(item)}})
	if err != nil {
		t.Fatal(err)
	}
	if err := w.f.SetMarker(fake.Owner, ports.ItemRef(item), ports.MarkerNeedsOwner, true); err != nil {
		t.Fatal(err)
	}
	pushed, err := w.f.Push(fake.Owner, ch.Branch)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.f.SetMarker(fake.Owner, ports.ItemRef(item), ports.MarkerNeedsOwner, false); err != nil {
		t.Fatal(err)
	}
	rep, err = w.a.Poll(ctx, PollRequest{Cursors: rep.Cursors, Items: []string{string(item)}})
	if err != nil {
		t.Fatal(err)
	}
	moved, resumed := -1, -1
	for i, r := range rep.Events {
		if r.Signal.HeadMoved != nil && r.Signal.HeadMoved.Commit == string(pushed) && moved < 0 {
			moved = i
		}
		if m := r.Signal.MarkerChanged; m != nil && m.Marker == core.MarkerNeedsOwner && !m.Added {
			resumed = i
		}
	}
	if moved < 0 || resumed < 0 || moved > resumed {
		t.Fatalf("head move at %d, resume at %d in %+v; want the head first", moved, resumed, rep.Events)
	}
}

// FR-12 AC4, FR-13 AC7: tracker events reach only running items, with the
// actor's role; a closed dependency is routed to the item it blocks.
func TestFR12AC4_PollRoutesEventsWithRoles(t *testing.T) {
	w := newWF(t)
	ctx := context.Background()
	item, dep, idle := w.item(), w.item(), w.item()
	if err := w.f.Tracker().AddDependency(ctx, item, dep, "k"); err != nil {
		t.Fatal(err)
	}
	rep, err := w.a.Poll(ctx, PollRequest{Items: []string{string(item)}})
	if err != nil {
		t.Fatal(err)
	}
	w.f.SetMarker(fake.Owner, item, ports.MarkerPaused, true)
	w.f.SetMarker(fake.Owner, idle, ports.MarkerPaused, true)
	w.f.CloseItem(fake.Owner, dep, ports.CloseCompleted)
	rep, err = w.a.Poll(ctx, PollRequest{Cursors: rep.Cursors, Items: []string{string(item)}})
	if err != nil {
		t.Fatal(err)
	}
	var marker, closed bool
	for _, r := range rep.Events {
		if r.Item != string(item) {
			t.Fatalf("event for %s, which has no workflow: %+v", r.Item, r.Signal)
		}
		if m := r.Signal.MarkerChanged; m != nil && m.Marker == core.MarkerPaused && m.By == core.RoleOwner && m.Added {
			marker = true
		}
		if d := r.Signal.DependencyClosed; d != nil && d.Dependency == string(dep) && d.Done {
			closed = true
		}
	}
	if !marker || !closed {
		t.Fatalf("events %+v: owner pause %v, dependency done %v", rep.Events, marker, closed)
	}
}

// D44, work plan D9: a new claim takes the next branch number from the
// change's branch, or from the loop branches already on the remote.
func TestD44_LoadItemCountsClosedChanges(t *testing.T) {
	w := newWF(t)
	ctx := context.Background()
	item := w.item()
	st, err := w.a.LoadItem(ctx, LoadRequest{WorkflowID: "item/p/" + string(item), Item: string(item), Claim: 1})
	if err != nil || st.ClosedChanges != 0 || st.Change != nil {
		t.Fatalf("fresh item: %+v %v", st, err)
	}
	end, err := w.f.StartCoderRun(item)
	if err != nil {
		t.Fatal(err)
	}
	w.push("agent/" + string(item))
	w.push("agent/" + string(item) + "-2")
	end()
	st, _ = w.a.LoadItem(ctx, LoadRequest{WorkflowID: "w", Item: string(item), Claim: 2})
	if st.ClosedChanges != 2 {
		t.Fatalf("closed changes %d, want 2", st.ClosedChanges)
	}
	for b, n := range map[string]int{"agent/7": 1, "agent/7-3": 3, "agent/7-x": 0, "agent/70": 0, "feature-x": 0, "agent/7-1": 0} {
		if got := branchNumber("agent/", "7", b); got != n {
			t.Errorf("branchNumber(%s) = %d, want %d", b, got, n)
		}
	}
}

// D47: Poll reads the head ahead of a resume only for an item with an open
// change, whichever marker the owner removes.
func TestFR12AC4_HeadBeforeResumeBranches(t *testing.T) {
	cases := []struct {
		name   string
		marker ports.Marker
		setup  func(w *wfHarness, item ports.ItemRef) (ports.Commit, bool)
		want   bool // a HeadMoved to the pushed head precedes the resume
	}{
		{"paused removed, open change", ports.MarkerPaused, func(w *wfHarness, item ports.ItemRef) (ports.Commit, bool) {
			ch := w.implemented(item)
			c, err := w.f.Push(fake.Owner, ch.Branch)
			if err != nil {
				t.Fatal(err)
			}
			return c, true
		}, true},
		{"no change", ports.MarkerNeedsOwner, func(w *wfHarness, item ports.ItemRef) (ports.Commit, bool) { return "", false }, false},
		{"closed change", ports.MarkerNeedsOwner, func(w *wfHarness, item ports.ItemRef) (ports.Commit, bool) {
			ch := w.implemented(item)
			c, err := w.f.Push(fake.Owner, ch.Branch)
			if err != nil {
				t.Fatal(err)
			}
			if err := w.f.CloseChange(fake.Owner, ch.Ref); err != nil {
				t.Fatal(err)
			}
			return c, true
		}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			w := newWF(t)
			ctx := context.Background()
			item := w.item()
			pushed, _ := c.setup(w, item)
			rep, err := w.a.Poll(ctx, PollRequest{Items: []string{string(item)}})
			if err != nil {
				t.Fatal(err)
			}
			if err := w.f.SetMarker(fake.Owner, item, c.marker, true); err != nil {
				t.Fatal(err)
			}
			if err := w.f.SetMarker(fake.Owner, item, c.marker, false); err != nil {
				t.Fatal(err)
			}
			rep, err = w.a.Poll(ctx, PollRequest{Cursors: rep.Cursors, Items: []string{string(item)}})
			if err != nil {
				t.Fatal(err)
			}
			resumed, moved := -1, -1
			for i, r := range rep.Events {
				if m := r.Signal.MarkerChanged; m != nil && m.Marker == string(c.marker) && !m.Added {
					resumed = i
				}
				if h := r.Signal.HeadMoved; h != nil && h.Commit == string(pushed) && moved < 0 {
					moved = i
				}
			}
			if resumed < 0 {
				t.Fatalf("no resume in %+v", rep.Events)
			}
			if c.want && (moved < 0 || moved > resumed) {
				t.Fatalf("head move at %d, resume at %d: want the head first", moved, resumed)
			}
			if !c.want && moved >= 0 && moved < resumed {
				t.Fatalf("a head move at %d precedes the resume at %d", moved, resumed)
			}
		})
	}
}

// TECHNICAL-SPEC §10, plan #481 D6: a new claim rebuilds the gate-fix count
// from the gate_fix records after the item's last resume record.
func TestFR6AC11_LoadItemCountsGateFixesSinceTheLastResume(t *testing.T) {
	w := newWF(t)
	ctx := context.Background()
	item := w.item()
	post := func(key string, ev contract.StatusEvent) {
		t.Helper()
		zero := 0
		act := core.PostStatus{Key: key, Event: ev, Attempt: 1, Gates: []string{"ci"}}
		if ev == contract.EventResume {
			act = core.PostStatus{Key: key, Event: ev, RoundsAdded: &zero}
		}
		if _, err := w.a.PostStatus(ctx, StatusRequest{Item: string(item), Claim: 1, Action: act}); err != nil {
			t.Fatal(err)
		}
	}
	post("k1", contract.EventGateFix)
	post("k2", contract.EventGateFix)
	st, err := w.a.LoadItem(ctx, LoadRequest{WorkflowID: "w", Item: string(item), Claim: 2})
	if err != nil || st.GateFixes != 2 {
		t.Fatalf("gate fixes %d, %v; want 2", st.GateFixes, err)
	}
	post("k3", contract.EventResume)
	post("k4", contract.EventGateFix)
	if st, _ = w.a.LoadItem(ctx, LoadRequest{WorkflowID: "w", Item: string(item), Claim: 2}); st.GateFixes != 1 {
		t.Fatalf("gate fixes %d after a resume and one more fix, want 1", st.GateFixes)
	}
}
