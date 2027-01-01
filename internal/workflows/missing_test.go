package workflows

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/mock"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/workflow"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/internal/adapters/fake"
	"github.com/mayusuk/agent-loop/internal/core"
	"github.com/mayusuk/agent-loop/internal/ports"
	"github.com/mayusuk/agent-loop/internal/ports/untrusted"
	"github.com/mayusuk/agent-loop/internal/projection"
)

// claimed claims item as the supervisor does and starts no workflow: the
// state `agent-loop project remove` leaves behind (#705).
func (w *wfHarness) claimed(item ports.ItemRef) ClaimPlanReport {
	w.t.Helper()
	ctx := context.Background()
	plan, err := w.a.PlanClaim(ctx, string(item))
	if err != nil {
		w.t.Fatal(err)
	}
	if ok, err := w.a.Claim(ctx, plan); err != nil || !ok {
		w.t.Fatalf("claim %s: %v %v", item, ok, err)
	}
	return plan
}

// status is the item's status records, as "<claim>:<event>[:<reason>]".
func (w *wfHarness) status(item ports.ItemRef) []string {
	w.t.Helper()
	recs, err := w.f.Tracker().FindRecords(context.Background(), item, ports.RecordStatus)
	if err != nil {
		w.t.Fatal(err)
	}
	var out []string
	for _, r := range decodeRecords(recs) {
		_, k, _ := strings.Cut(r.Key, "#")
		n, _, _ := strings.Cut(k, ":")
		s := n + ":" + string(r.Event)
		if r.Reason != "" {
			s += ":" + r.Reason
		}
		out = append(out, s)
	}
	return out
}

func (w *wfHarness) must(err error) {
	w.t.Helper()
	if err != nil {
		w.t.Fatal(err)
	}
}

// PRODUCT-SPEC FR-12 AC1, AC2, TECHNICAL-SPEC §6.2 step 3 and §11 "Project
// remove" (#705): a project that starts with no state takes up an item the
// loop claimed earlier and whose workflow is gone, and works it to its merge.
// It claims again with a new number, and starts nothing while a handler of
// the lost run can still be alive.
func TestFR12AC1_AFreshProjectStartsAClaimedItemsMissingRun(t *testing.T) {
	w := newWF(t)
	item := w.item()
	w.claimed(item)
	w.must(w.f.SetMarker(fake.Owner, item, ports.MarkerReady, true)) // ignored, FR-12 AC4
	w.handle(contract.StageImplement, passing("agent/"+string(item)))
	w.handle(contract.StageReview, approving())
	start := w.env.Now()

	st := w.runProject()

	started, _ := w.rec.stages()
	if !slices.Equal(started, []contract.Stage{contract.StageImplement, contract.StageReview}) {
		t.Fatalf("stages started %v", started)
	}
	if ts := w.rec.startTimes(); ts[0].Before(start.Add(heartbeatTimeout)) {
		t.Errorf("first stage at %s, want none within %s of the start", ts[0].Sub(start), heartbeatTimeout)
	}
	if !slices.Contains(w.rec.states(), core.StateMerged) {
		t.Fatalf("states %v, want merged", w.rec.states())
	}
	if it := w.itemState(item); it.CloseReason != ports.CloseCompleted || hasMarker(it, ports.MarkerInProgress) || !hasMarker(it, ports.MarkerReady) {
		t.Fatalf("item after merge: %+v", it)
	}
	if got := w.status(item); !slices.Equal(got, []string{"1:claim", "2:claim:taken_up"}) {
		t.Errorf("status records %v", got)
	}
	for _, s := range w.rec.starts {
		if !strings.HasPrefix(s.RunID, "item/p/"+string(item)+"#2:") {
			t.Errorf("run ID %s, want claim 2", s.RunID)
		}
	}
	if len(st.Items) != 0 {
		t.Fatalf("WIP still holds %v", st.Items)
	}
}

// FR-13 AC7, FR-2 AC5: the in-progress label alone is no claim. An item that
// a person labelled, one another project claimed and one the loop released
// are left alone: no run, no write, no WIP slot.
func TestFR12AC1_ALabelAloneIsNotAClaim(t *testing.T) {
	w := newWF(t)
	labelled, other, released := w.item(), w.item(), w.item()
	w.must(w.f.SetMarker(fake.Owner, labelled, ports.MarkerInProgress, true))
	_, err := w.f.Tracker().Claim(context.Background(), other, w.itemState(other).Version, "item/q/"+ports.IdemKey(other)+"#1:claim")
	w.must(err)
	w.claimed(released)
	_, err = w.a.PostStatus(context.Background(), StatusRequest{Item: string(released), Claim: 1, Action: core.PostStatus{
		Key: "item/p/" + string(released) + "#1:release:2", Event: contract.EventRelease, Reason: core.ReasonReleased}})
	w.must(err)
	before := []ports.Item{w.itemState(labelled), w.itemState(other), w.itemState(released)}

	st := w.runProject()

	if started, _ := w.rec.stages(); len(started) != 0 {
		t.Fatalf("stages started %v", started)
	}
	if len(st.Items) != 0 {
		t.Fatalf("items taken over: %v", st.Items)
	}
	for _, b := range before {
		if a := w.itemState(b.Ref); a.Version != b.Version {
			t.Errorf("item %s was written: %+v, was %+v", b.Ref, a, b)
		}
	}
}

// commentLog keeps the text of each comment the loop posts on an item.
type commentLog struct {
	ports.WorkTracker
	mu  sync.Mutex
	got []string
}

func (c *commentLog) Comment(ctx context.Context, ref ports.ItemRef, rec ports.Record, body ports.UntrustedText, key ports.IdemKey) (ports.CommentRef, error) {
	c.mu.Lock()
	c.got = append(c.got, string(rec.Data)+"\n"+untrusted.Read(body))
	c.mu.Unlock()
	return c.WorkTracker.Comment(ctx, ref, rec, body, key)
}

// takenUp is the one comment that took an item up again.
func (c *commentLog) takenUp(t *testing.T) string {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []string
	for _, b := range c.got {
		if strings.Contains(b, core.ReasonTakenUp) {
			out = append(out, b)
		}
	}
	if len(out) != 1 {
		t.Fatalf("taken-up comments %q, want one", out)
	}
	return out[0]
}

func (w *wfHarness) comments() *commentLog {
	c := &commentLog{WorkTracker: w.a.Tracker}
	w.a.Tracker = c
	return c
}

// onBoard gives the item the board row that its first workflow left.
func (w *wfHarness) onBoard(item ports.ItemRef, st core.State) {
	w.rec.mu.Lock()
	defer w.rec.mu.Unlock()
	w.rec.addDecision(projection.Decision{WorkflowID: "item/p/" + string(item), Claim: 1, Record: core.DecisionRecord{Seq: 1, To: st},
		Item: projection.ItemRow{Project: "p", Item: string(item), State: st}})
}

func (w *wfHarness) board() []string {
	w.t.Helper()
	rows, err := w.rec.Board(context.Background(), "p", time.Time{})
	w.must(err)
	var out []string
	for _, r := range rows {
		out = append(out, r.Item)
	}
	return out
}

// leave writes what the item's first workflow wrote when it put the item on
// hold, and nothing else of it is left.
func (w *wfHarness) leave(item ports.ItemRef, m ports.Marker, act core.PostStatus) {
	w.t.Helper()
	ctx := context.Background()
	w.claimed(item)
	w.must(w.a.SetMarker(ctx, MarkerRequest{Item: string(item), Action: core.SetMarker{Key: "m", Marker: string(m), On: true}}))
	act.Key = "item/p/" + string(item) + "#1:" + string(act.Event) + ":2"
	_, err := w.a.PostStatus(ctx, StatusRequest{Item: string(item), Claim: 1, Action: act})
	w.must(err)
}

// FR-12 AC2, FR-10 (#705): an item left escalated, paused, aborted or
// blocked starts no run when it is taken up again, and the owner's usual
// action continues or releases it. The comment names that action.
func TestFR12AC2_AHeldItemStaysHeldWhenTakenUp(t *testing.T) {
	for _, tc := range []struct {
		marker  ports.Marker
		act     core.PostStatus
		state   core.State
		merged  bool
		comment string
		before  ports.Marker // of a hold that the later one replaced
	}{
		{ports.MarkerNeedsOwner, core.PostStatus{Event: contract.EventEscalate, Reason: core.ReasonNeedsOwner}, core.StateEscalated, true, "remove `needs-owner`", ""},
		{ports.MarkerPaused, core.PostStatus{Event: contract.EventPause}, core.StatePaused, true, "remove `paused`", ""},
		{ports.MarkerAborted, core.PostStatus{Event: contract.EventAbort}, core.StateAborted, false, "remove `aborted`", ""},
		{ports.MarkerAborted, core.PostStatus{Event: contract.EventAbort}, core.StateAborted, false, "remove `aborted`", ports.MarkerNeedsOwner},
		{ports.MarkerAborted, core.PostStatus{Event: contract.EventAbort}, core.StateAborted, false, "remove `aborted`", ports.MarkerPaused},
		{ports.MarkerBlocked, core.PostStatus{Event: contract.EventBlocked}, core.StateBlocked, true, "still blocked by", ""},
	} {
		t.Run(strings.TrimSuffix(string(tc.marker)+" after "+string(tc.before), " after "), func(t *testing.T) {
			w := newWF(t)
			item := w.item()
			dep, err := w.f.NewItem(fake.Owner, "blocker", "body")
			w.must(err)
			if tc.state == core.StateBlocked {
				w.must(w.f.Tracker().AddDependency(context.Background(), item, dep, "d"))
			}
			w.leave(item, tc.marker, tc.act)
			if tc.before != "" {
				w.must(w.a.SetMarker(context.Background(), MarkerRequest{Item: string(item), Action: core.SetMarker{Key: "b", Marker: string(tc.before), On: true}}))
			}
			posted := w.comments()
			w.handle(contract.StageImplement, passing("agent/"+string(item)))
			w.handle(contract.StageReview, approving())
			w.env.RegisterDelayedCallback(func() {
				if n := len(w.rec.startTimes()); n != 0 {
					t.Errorf("%d runs started for a held item", n)
				}
				if s := w.rec.states(); !slices.Equal(s, []core.State{tc.state}) {
					t.Errorf("states %v, want %s", s, tc.state)
				}
				if got := w.status(item); len(got) != 3 || got[2] != "2:claim:taken_up" {
					t.Errorf("records %v, want the new claim alone after the hold", got)
				}
				if n := w.notes.reasons(); len(n) != 0 {
					t.Errorf("the owner was notified again: %v", n)
				}
				if tc.state == core.StateBlocked {
					w.must(w.f.CloseItem(fake.Owner, dep, ports.CloseCompleted))
				} else {
					w.must(w.f.SetMarker(fake.Owner, item, tc.marker, false))
				}
			}, 30*time.Minute)
			w.runProject()

			s := w.rec.states()
			if got := s[len(s)-1]; tc.merged && got != core.StateMerged || !tc.merged && got != core.StateReleased {
				t.Fatalf("after the hold: %s", got)
			}
			if it := w.itemState(item); hasMarker(it, ports.MarkerInProgress) || hasMarker(it, tc.marker) || tc.before != "" && hasMarker(it, tc.before) {
				t.Errorf("markers left: %v", it.Markers)
			}
			if got := posted.takenUp(t); !strings.Contains(got, tc.comment) {
				t.Errorf("comment %q, want %q in it", got, tc.comment)
			}
		})
	}
}

// reviewedChange gives the claimed item a change with one review that left
// a finding below the merge's bar.
func (w *wfHarness) reviewedChange(item ports.ItemRef) ports.Change {
	w.t.Helper()
	next := w.next
	defer func() { w.next = next }()
	ch := w.implemented(item)
	w.must(w.f.SetGate(ch.Head, "ci", ports.GatePass))
	if rep := w.review(item, ch, nil, reviewer(nil, []newF{{score: 1}})); rep.Result == nil || rep.Result.Outcome != contract.OutcomeDone {
		w.t.Fatalf("review: %+v", rep)
	}
	return ch
}

// FR-12 AC2, FR-8 AC1, AC4, FR-12 AC4 (#705): an item whose change was
// merged or closed while no workflow ran is finished from there: never
// implemented again, with the follow-up of the loop's own merge filed once.
func TestFR12AC2_TheItemsChangeEndedWhileNoWorkflowRan(t *testing.T) {
	merge := func(w *wfHarness, ch ports.Change) {
		out, err := w.f.Host().Merge(context.Background(), ch.Ref, ch.Head, ports.MergeMethodSquash, "m")
		if err != nil || out != ports.MergeMerged {
			w.t.Fatalf("merge: %v %v", out, err)
		}
	}
	for _, tc := range []struct {
		name     string
		end      func(w *wfHarness, ch ports.Change)
		state    core.State
		followup int
		records  []string
	}{
		{"merged by the loop", merge, core.StateMerged, 1, nil},
		{"merged by the loop, follow-up filed", func(w *wfHarness, ch ports.Change) {
			merge(w, ch)
			_, err := w.a.FileFollowUp(context.Background(), FollowUpRequest{Action: core.FileFollowUp{Key: "followup:" + string(ch.Ref),
				Item: string(ch.Item), Change: string(ch.Ref), Rows: []core.FollowUpRow{{ID: "F1", Score: 1, Status: contract.StatusOpen}}}})
			w.must(err)
		}, core.StateMerged, 1, nil},
		{"merged by hand", func(w *wfHarness, ch ports.Change) { w.must(w.f.MergeChange(fake.Owner, ch.Ref)) }, core.StateMerged, 0, []string{"2:manual_action:merged_by_hand"}},
		{"closed by hand", func(w *wfHarness, ch ports.Change) { w.must(w.f.CloseChange(fake.Owner, ch.Ref)) }, core.StateEscalated, 0, []string{"2:escalate:change_closed"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWF(t)
			item := w.item()
			w.claimed(item)
			ch := w.reviewedChange(item)
			tc.end(w, ch)
			var mid ProjectView
			w.env.RegisterDelayedCallback(func() {
				mid = w.projectView(t)
				// Let the test end: a test environment waits for every workflow.
				if it := w.itemState(item); it.CloseReason == ports.CloseOpen {
					w.must(w.f.CloseItem(fake.Owner, item, ports.CloseNotDone))
				}
			}, time.Hour)
			states := []core.State{}
			w.env.RegisterDelayedCallback(func() { states = w.rec.states() }, 59*time.Minute)
			var got []string
			w.env.RegisterDelayedCallback(func() { got = w.status(item) }, 59*time.Minute)
			w.runProject()

			if started, _ := w.rec.stages(); len(started) != 0 {
				t.Fatalf("stages started %v", started)
			}
			if !slices.Equal(states, []core.State{tc.state}) {
				t.Fatalf("states %v, want %s", states, tc.state)
			}
			if n := len(w.f.CreatedItems()) - 1; n != tc.followup {
				t.Errorf("%d follow-ups, want %d", n, tc.followup)
			}
			if want := append([]string{"1:claim", "2:claim:taken_up"}, tc.records...); !slices.Equal(got, want) {
				t.Errorf("records %v, want %v", got, want)
			}
			if it := w.itemState(item); hasMarker(it, ports.MarkerInProgress) || (tc.state == core.StateMerged) != (it.CloseReason == ports.CloseCompleted) {
				t.Errorf("item %+v", it)
			}
			if done := tc.state == core.StateMerged; done != (len(mid.State.Items) == 0) {
				t.Errorf("project items %v", mid.State.Items)
			}
		})
	}
}

// D44, work plan #705 D2: a change that ended before the claim is an earlier
// claim's, a close the loop recorded isn't decided twice, and the branch of
// a closed change stays used after it is deleted.
func TestFR12AC2_LoadMissingReadsTheLastChange(t *testing.T) {
	w := newWF(t)
	ctx := context.Background()
	item := w.item()
	load := func() *core.Started {
		t.Helper()
		rep, err := w.a.LoadMissing(ctx, LoadRequest{WorkflowID: "item/p/" + string(item), Item: string(item)})
		if err != nil || !rep.Claimed {
			t.Fatalf("LoadMissing: %+v %v", rep, err)
		}
		return &rep.Started
	}
	w.claimed(item)
	ch := w.reviewedChange(item)
	if st := load(); st.Claim != 2 || st.Change == nil || st.Change.Ref != string(ch.Ref) || len(st.Reviews) != 1 || st.Missing.Ended != nil {
		t.Fatalf("open change: %+v", st)
	}
	w.must(w.f.CloseChange(fake.Owner, ch.Ref))
	if st := load(); st.Missing.Ended == nil || st.Missing.Ended.Merged || st.ClosedChanges != 1 {
		t.Fatalf("closed change: %+v", st)
	}
	_, err := w.a.PostStatus(ctx, StatusRequest{Item: string(item), Claim: 1, Action: core.PostStatus{
		Key: "item/p/" + string(item) + "#1:escalate:9", Event: contract.EventEscalate, Reason: core.ReasonChangeClosed}})
	w.must(err)
	if st := load(); st.Missing.Ended != nil || st.Missing.Claim.Escalation == nil || st.ClosedChanges != 1 {
		t.Fatalf("recorded close: %+v", st)
	}
	// A new claim, after the owner put the item back to ready by hand.
	w.must(w.f.SetMarker(fake.Owner, item, ports.MarkerInProgress, false))
	w.must(w.f.SetMarker(fake.Owner, item, ports.MarkerReady, true))
	w.claimed(item)
	if st := load(); st.Claim != 3 || st.Missing.Ended != nil || st.Missing.Claim.Escalation != nil {
		t.Fatalf("a later claim: %+v", st)
	}
	w.must(w.f.SetMarker(fake.Owner, item, ports.MarkerInProgress, false))
	if st := load(); !st.Missing.Unmarked || st.Missing.Closed {
		t.Fatalf("marker removed: %+v", st.Missing)
	}
	_, err = w.a.PostStatus(ctx, StatusRequest{Item: string(item), Claim: 3, Action: core.PostStatus{
		Key: "item/p/" + string(item) + "#3:release:9", Event: contract.EventRelease, Reason: core.ReasonReleased}})
	w.must(err)
	for _, it := range []string{string(item), "999"} {
		if rep, err := w.a.LoadMissing(ctx, LoadRequest{WorkflowID: "item/p/" + it, Item: it}); err != nil || rep.Claimed {
			t.Fatalf("%s, released or not there: %+v %v, want not claimed", it, rep, err)
		}
	}
}

// FR-2 AC3, AC2, FR-12 AC1, FR-16 AC2: every claimed item comes back, also
// above the WIP limit, and no new item is claimed until they left room. Of the
// taken-up items that wait for a slot, the first in pick order gets it. Which
// of them asks first isn't fixed, and the first to ask takes a free slot, so
// the project is paused until both have asked.
func TestFR2AC3_MissingRunsComeBeforeNewPicks(t *testing.T) {
	w := newWF(t)
	w.cfg.Pick.WIP = 1
	w.cfg.AgentRuns = 1
	feature := w.item()
	bug, err := w.f.NewItem(fake.Owner, "t", "b", ports.MarkerReady, ports.MarkerTypeBug)
	w.must(err)
	w.claimed(feature)
	w.claimed(bug)
	ready := w.item()
	var order []string
	w.handle(contract.StageImplement, func(h *harness, in contract.Input, out string) string {
		order = append(order, in.Item.Ref)
		if in.Item.Ref == string(ready) {
			for _, it := range []ports.ItemRef{feature, bug} {
				if w.itemState(it).CloseReason == ports.CloseOpen {
					t.Errorf("item %s was picked while %s held the WIP slot", ready, it)
				}
			}
		}
		w.must(w.f.CloseItem(fake.Owner, ports.ItemRef(in.Item.Ref), ports.CloseNotDone)) // frees its WIP slot
		return implementer("agent/"+in.Item.Ref)(h, in, out)
	})
	w.signalAt(time.Minute, SignalPause, PauseSignal{Paused: true})
	w.env.RegisterDelayedCallback(func() {
		if st := w.projectView(t).State; len(st.Held) != 2 || len(order) != 0 {
			t.Errorf("held %+v, implemented %v, want both taken-up items held", st.Held, order)
		}
		w.env.SignalWorkflow(SignalPause, PauseSignal{Paused: false})
	}, 10*time.Minute)
	w.runProject()
	if want := []string{string(bug), string(feature), string(ready)}; !slices.Equal(order, want) {
		t.Fatalf("implemented in order %v, want %v (bug first, then the new pick)", order, want)
	}
}

// FR-2 AC4, TECHNICAL-SPEC §6.1 (#705): an item whose workflow runs gets no
// second one, whatever the project knows, and nothing is written. A project
// that lost its state learns of the item instead.
func TestFR2AC4_ARunningItemIsNotStartedAgain(t *testing.T) {
	w := newWF(t)
	item := w.item()
	asked := func(h *harness, in contract.Input, out string) string {
		write(h.t, out, "q.md", "Which API?")
		return resultJSON(in, "needs_owner", map[string]any{"question_file": "q.md"})
	}
	w.handle(contract.StageImplement, asked)
	plan := w.claimed(item)
	var learned, known ProjectState
	w.env.RegisterWorkflowWithOptions(func(ctx workflow.Context) error {
		first := &projectWF{ctx: ctx, cfg: w.cfg, st: ProjectState{Items: map[string]RunningItem{}}}
		if err := first.startItem(plan); err != nil {
			return err
		}
		if err := workflow.Sleep(ctx, time.Hour); err != nil {
			return err
		}
		first.startMissing()
		known = first.st
		again := &projectWF{ctx: ctx, cfg: w.cfg, st: ProjectState{Items: map[string]RunningItem{}}}
		again.startMissing()
		learned = again.st
		closed := MustSignal(core.ItemClosed{At: core.At{Time: workflow.Now(ctx)}, By: core.RoleOwner})
		return workflow.SignalExternalWorkflow(ctx, plan.Plan.WorkflowID, "", SignalEvent, closed).Get(ctx, nil)
	}, workflow.RegisterOptions{Name: "twice"})
	w.deployment()
	w.env.ExecuteWorkflow("twice")
	w.must(w.env.GetWorkflowError())
	for name, st := range map[string]ProjectState{"known": known, "learned": learned} {
		if ri := st.Items[string(item)]; ri.WorkflowID != plan.Plan.WorkflowID || ri.Claim != 1 || (name == "learned") != (len(ri.Types) == 1) {
			t.Errorf("%s: %+v", name, st.Items)
		}
	}
	if got := w.status(item); slices.ContainsFunc(got, func(s string) bool { return strings.HasPrefix(s, "2:") }) {
		t.Errorf("records %v, want nothing from a second run", got)
	}
}

// FR-12 AC1: a full pass also starts an item of a running project whose
// workflow died without telling it.
func TestFR12AC1_ARunningProjectStartsADeadItemAgain(t *testing.T) {
	w := newWF(t)
	w.cfg.SupervisorInterval = time.Hour
	item := w.item()
	w.handle(contract.StageImplement, passing("agent/"+string(item)))
	w.handle(contract.StageReview, approving())
	var missing []bool
	w.standIn("ItemWorkflow", func(ctx workflow.Context, in ItemInput) error {
		missing = append(missing, in.Missing)
		if !in.Missing {
			return temporal.NewApplicationError("boom", "test")
		}
		return nil
	})
	st := w.runProject()
	if !slices.Equal(missing, []bool{false, true}) {
		t.Fatalf("item workflows started (missing) %v, want the claim and one more", missing)
	}
	if _, ok := st.Items[string(item)]; !ok {
		t.Fatalf("items %v", st.Items)
	}
}

// flakyTracker fails its first calls of Claimed and Item, as when the code
// host can't be reached.
type flakyTracker struct {
	ports.WorkTracker
	mu     sync.Mutex
	failed map[string]int
	fails  int
}

func (f *flakyTracker) fail(call string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failed[call] >= f.fails {
		return nil
	}
	f.failed[call]++
	return fmt.Errorf("%s: %w", call, ports.ErrTransient)
}

func (f *flakyTracker) Claimed(ctx context.Context) ([]ports.Item, error) {
	if err := f.fail("Claimed"); err != nil {
		return nil, err
	}
	return f.WorkTracker.Claimed(ctx)
}

func (f *flakyTracker) FindRecords(ctx context.Context, ref ports.ItemRef, t ports.RecordType) ([]ports.Record, error) {
	if err := f.fail("FindRecords"); err != nil {
		return nil, err
	}
	return f.WorkTracker.FindRecords(ctx, ref, t)
}

// NFR-2, FR-2 AC3, AC4 (#705): while the tracker can't be read, nothing
// starts, and nothing new is picked, because the WIP in use isn't known. Then
// the item is taken up once. The test environment gives up after ten tries of
// an activity, so this covers the retries and the next pass.
func TestFR12AC1_NothingStartsWhileTheTrackerIsUnreachable(t *testing.T) {
	w := newWF(t)
	w.cfg.Pick.WIP = 1
	item := w.item()
	w.claimed(item)
	ready := w.item()
	tr := &flakyTracker{WorkTracker: w.a.Tracker, failed: map[string]int{}, fails: 12}
	w.a.Tracker = tr
	var order []string
	w.handle(contract.StageImplement, func(h *harness, in contract.Input, out string) string {
		order = append(order, in.Item.Ref)
		w.must(w.f.CloseItem(fake.Owner, ports.ItemRef(in.Item.Ref), ports.CloseNotDone)) // frees its WIP slot
		return implementer("agent/"+in.Item.Ref)(h, in, out)
	})
	w.runProject()
	if tr.failed["Claimed"] != 12 || tr.failed["FindRecords"] != 12 {
		t.Fatalf("failed calls %v", tr.failed)
	}
	if want := []string{string(item), string(ready)}; !slices.Equal(order, want) {
		t.Fatalf("implemented %v, want %v", order, want)
	}
	if got := w.status(item); len(got) < 2 || !slices.Equal(got[:2], []string{"1:claim", "2:claim:taken_up"}) || slices.Contains(got[2:], "3:claim:taken_up") {
		t.Fatalf("records %v", got)
	}
}

// again is the project set up again after `agent-loop project remove`: no
// workflow runs, and the plans table is what the first one left.
func (w *wfHarness) again() {
	w.newEnv()
	w.env.SetDetachedChildWait(false)
	w.env.OnSignalExternalWorkflow(mock.Anything, mock.Anything, "", SignalPlanVersion, mock.Anything).Return(nil).Maybe()
}

// plans are the project's plans in a state, as "<plan>:<state>".
func planList(st ProjectState) []string {
	var out []string
	for _, p := range st.Plans {
		out = append(out, p.PlanKey+":"+string(p.State))
	}
	return out
}

// FR-12 AC1, AC2, FR-9 AC1, FR-17 (#705): a project that starts with no state
// takes its open proposal back, so mint is refused and the owner's merge is
// noticed, also when it was merged or closed while no workflow ran. The plan
// materialises once, and no mint runs by itself.
func TestFR12AC1_AFreshProjectTakesItsPlansBack(t *testing.T) {
	setup := func(t *testing.T) (*wfHarness, ports.ChangeRef) {
		w := newMaterialiseWF(t)
		w.handle(contract.StageMint, minter("003-auth", twoTaskPlan("plans/003-auth", "003-auth")))
		w.mintAt(time.Minute)
		if st := w.runProject(); !slices.Equal(planList(st), []string{"003-auth:" + string(core.StatePlanProposed)}) {
			t.Fatalf("first project's plans %v", planList(st))
		}
		prop := w.proposal()
		w.again()
		return w, prop
	}
	t.Run("open, then merged", func(t *testing.T) {
		w, prop := setup(t)
		refused := w.mintAt(time.Minute)
		w.at(10*time.Minute, func() { w.merge(fake.Owner, prop) })
		w.runProject()
		refused.want(t, core.ReasonOpenProposal)
		if n := len(w.loopItems()); n != 3 {
			t.Fatalf("loop items %d, want two tasks and the tracking item", n)
		}
		if n := len(w.mintRuns()); n != 1 {
			t.Fatalf("%d mint runs, want the owner's one", n)
		}
	})
	t.Run("merged while away", func(t *testing.T) {
		w, prop := setup(t)
		w.merge(fake.Owner, prop)
		w.runProject()
		if n := len(w.loopItems()); n != 3 {
			t.Fatalf("loop items %d, want two tasks and the tracking item", n)
		}
	})
	t.Run("closed while away", func(t *testing.T) {
		w, prop := setup(t)
		w.must(w.f.CloseChange(fake.Owner, prop))
		allowed := w.mintAt(time.Minute)
		w.runProject()
		allowed.want(t, "")
		if n := len(w.loopItems()); n != 0 {
			t.Fatalf("loop items %d, want none", n)
		}
	})
	t.Run("materialise stopped", func(t *testing.T) {
		w, prop := setup(t)
		w.merge(fake.Owner, prop)
		if _, err := w.materialise("003-auth", prop); err != nil {
			t.Fatal(err)
		}
		w.planLeft(core.StateMaterialising, "")
		at := w.recordMaterialise(nil)
		w.runProject()
		if got := at.list(); !slices.Equal(got, []int{1}) {
			t.Fatalf("materialise attempts %v, want one rerun", got)
		}
		if n := len(w.loopItems()); n != 3 {
			t.Fatalf("loop items %d, want the first run's three and no more", n)
		}
	})
	t.Run("escalated", func(t *testing.T) {
		w, prop := setup(t)
		w.merge(fake.Owner, prop)
		w.planLeft(core.StateMaterialiseEscalated, core.ReasonInvalidTaskList)
		at := w.recordMaterialise(nil)
		refused := w.mintAt(time.Minute)
		st := w.runProject()
		refused.want(t, core.ReasonMaterialiseUnfinished)
		if got := at.list(); len(got) != 0 {
			t.Fatalf("materialise attempts %v, want none before the owner's fix", got)
		}
		if want := []string{"003-auth:" + string(core.StateMaterialiseEscalated)}; !slices.Equal(planList(st), want) {
			t.Fatalf("plans %v, want %v", planList(st), want)
		}
	})
	t.Run("materialised", func(t *testing.T) {
		w, prop := setup(t)
		w.cfg.SupervisorInterval = 24 * time.Hour
		w.cfg.Item.SupervisorInterval = 10 * time.Minute
		w.merge(fake.Owner, prop)
		if _, err := w.materialise("003-auth", prop); err != nil {
			t.Fatal(err)
		}
		w.planLeft(core.StateMaterialised, "")
		items := w.loopItems()
		for _, it := range items[:2] {
			w.must(w.f.CloseItem(fake.Owner, it.Ref, ports.CloseCompleted))
		}
		allowed := w.mintAt(time.Minute)
		w.runProject()
		allowed.want(t, "")
		if got := w.itemState(items[2].Ref).CloseReason; got != ports.CloseCompleted {
			t.Fatalf("tracking item %q, want it closed after its tasks", got)
		}
	})
}

// planLeft records the plan's row as the first project's plan workflow left
// it when it was stopped.
func (w *wfHarness) planLeft(s core.State, reason string) {
	w.t.Helper()
	w.rec.mu.Lock()
	defer w.rec.mu.Unlock()
	d := w.rec.plans[len(w.rec.plans)-1]
	d.Plan.State, d.Plan.Reason = s, reason
	d.Record.Seq++
	w.rec.plans = append(w.rec.plans, d)
}

// FR-12 AC2, work plan #705 D4: the claim is read again when the wait for
// the old run's handler is over. An item whose claim the loop's records ended
// in between is left without a write, and one assigned to a person is released.
func TestFR12AC2_TheClaimIsReadAgainAfterTheWait(t *testing.T) {
	w := newWF(t)
	gone, assigned := w.item(), w.item()
	w.claimed(gone)
	w.claimed(assigned)
	var before ports.Item
	w.env.RegisterDelayedCallback(func() {
		_, err := w.a.PostStatus(context.Background(), StatusRequest{Item: string(gone), Claim: 1, Action: core.PostStatus{
			Key: "item/p/" + string(gone) + "#1:release:2", Event: contract.EventRelease, Reason: core.ReasonReleased}})
		w.must(err)
		before = w.itemState(gone)
		w.must(w.f.Assign(fake.Owner, assigned, &fake.Owner))
	}, time.Minute)
	st := w.runProject()
	if started, _ := w.rec.stages(); len(started) != 0 {
		t.Fatalf("stages started %v", started)
	}
	if a := w.itemState(gone); a.Version != before.Version || !slices.Equal(w.status(gone), []string{"1:claim", "1:release:released"}) {
		t.Errorf("item without a claim was written: %+v, was %+v", a, before)
	}
	if got := w.status(assigned); !slices.Equal(got, []string{"1:claim", "2:claim:taken_up", "2:release:released"}) || hasMarker(w.itemState(assigned), ports.MarkerInProgress) {
		t.Errorf("assigned item: records %v, markers %v", got, w.itemState(assigned).Markers)
	}
	if len(st.Items) != 0 {
		t.Errorf("WIP still holds %v", st.Items)
	}
}

// FR-12 AC4, FR-11 AC1, FR-8 AC1 (#705, work plan D13): an item that was closed
// or lost in-progress while no workflow ran is found from its board row. Its
// claim ends as if that happened now, its labels go, and so does the row. An
// item that closed with its change's merge still gets its follow-up.
func TestFR12AC4_AClaimThatHadToEndMeanwhileEnds(t *testing.T) {
	mergeByLoop := func(w *wfHarness, item ports.ItemRef, ch ports.Change) {
		out, err := w.f.Host().Merge(context.Background(), ch.Ref, ch.Head, ports.MergeMethodSquash, "m")
		if err != nil || out != ports.MergeMerged {
			w.t.Fatalf("merge: %v %v", out, err)
		}
		w.must(w.f.CloseItem(fake.Loop, item, ports.CloseCompleted)) // "Closes #n" in the change
	}
	for _, tc := range []struct {
		name     string
		act      func(w *wfHarness, item ports.ItemRef, ch ports.Change)
		state    core.State
		records  []string
		comment  string
		followup int
		open     bool // the change stays open
	}{
		{"closed by the owner", func(w *wfHarness, item ports.ItemRef, _ ports.Change) {
			w.must(w.f.CloseItem(fake.Owner, item, ports.CloseNotDone))
		}, core.StateClosed, []string{"2:manual_action:item_closed"}, "was closed meanwhile", 0, true},
		{"closed by the owner's merge", func(w *wfHarness, item ports.ItemRef, ch ports.Change) {
			w.must(w.f.MergeChange(fake.Owner, ch.Ref))
			w.must(w.f.CloseItem(fake.Owner, item, ports.CloseCompleted))
		}, core.StateMerged, []string{"2:manual_action:merged_by_hand"}, "change was merged meanwhile", 0, false},
		{"closed by the owner's merge, in-progress removed", func(w *wfHarness, item ports.ItemRef, ch ports.Change) {
			w.must(w.f.MergeChange(fake.Owner, ch.Ref))
			w.must(w.f.CloseItem(fake.Owner, item, ports.CloseCompleted))
			w.must(w.f.SetMarker(fake.Owner, item, ports.MarkerInProgress, false))
		}, core.StateMerged, []string{"2:manual_action:merged_by_hand"}, "change was merged meanwhile", 0, false},
		{"closed by the loop's merge", mergeByLoop, core.StateMerged, nil, "change was merged meanwhile", 1, false},
		{"merged by the loop, not closed yet", func(w *wfHarness, item ports.ItemRef, ch ports.Change) {
			mergeByLoop(w, item, ch)
			w.must(w.f.SetMarker(fake.Loop, item, ports.MarkerInProgress, false))
			w.must(w.f.ReopenItem(fake.Owner, item))
		}, core.StateMerged, nil, "change was merged meanwhile", 1, false},
		{"in-progress removed", func(w *wfHarness, item ports.ItemRef, _ ports.Change) {
			w.must(w.f.SetMarker(fake.Owner, item, ports.MarkerInProgress, false))
		}, core.StateReleased, []string{"2:release:released"}, "lost `in-progress`", 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWF(t)
			item := w.item()
			w.leave(item, ports.MarkerPaused, core.PostStatus{Event: contract.EventPause})
			w.must(w.a.SetMarker(context.Background(), MarkerRequest{Item: string(item), Action: core.SetMarker{Key: "n", Marker: string(ports.MarkerNeedsOwner), On: true}}))
			ch := w.reviewedChange(item)
			tc.act(w, item, ch)
			w.onBoard(item, core.StatePaused)
			items := len(w.f.CreatedItems())
			posted := w.comments()

			st := w.runProject()

			if started, _ := w.rec.stages(); len(started) != 0 {
				t.Fatalf("stages started %v", started)
			}
			if s := w.rec.states(); s[len(s)-1] != tc.state {
				t.Fatalf("states %v, want %s", s, tc.state)
			}
			if got, want := w.status(item), append([]string{"1:claim", "1:pause", "2:claim:taken_up"}, tc.records...); !slices.Equal(got, want) {
				t.Errorf("records %v, want %v", got, want)
			}
			if got := posted.takenUp(t); !strings.Contains(got, tc.comment) {
				t.Errorf("comment %q, want %q in it", got, tc.comment)
			}
			it := w.itemState(item)
			if hasMarker(it, ports.MarkerInProgress) || tc.comment != "change was merged meanwhile" && (hasMarker(it, ports.MarkerPaused) || hasMarker(it, ports.MarkerNeedsOwner)) {
				t.Errorf("markers left: %v", it.Markers)
			}
			if n := len(w.f.CreatedItems()) - items; n != tc.followup {
				t.Errorf("%d follow-ups, want %d", n, tc.followup)
			}
			now, err := w.f.Host().Change(context.Background(), ch.Ref)
			if err != nil || (now.State == ports.ChangeStateOpen) != tc.open {
				t.Errorf("change %+v, %v", now, err)
			}
			if b := w.board(); len(b) != 0 || len(st.Items) != 0 {
				t.Errorf("board %v, project items %v, want none", b, st.Items)
			}
		})
	}
}

// FR-11 AC1 (#705, work plan D13): a board row whose claim the records already
// ended goes, unless the project has a workflow for it, which then says so
// itself. One whose item can't be read stays. Nothing is written to the item.
func TestFR11AC1_AnEndedClaimLeavesTheBoard(t *testing.T) {
	w := newWF(t)
	ctx := context.Background()
	// labelled has in-progress from a person, so the tracker lists it.
	released, labelled := w.item(), w.item()
	for _, item := range []ports.ItemRef{released, labelled} {
		w.claimed(item)
		_, err := w.a.PostStatus(ctx, StatusRequest{Item: string(item), Claim: 1, Action: core.PostStatus{
			Key: "item/p/" + string(item) + "#1:release:2", Event: contract.EventRelease, Reason: core.ReasonReleased}})
		w.must(err)
		w.must(w.f.SetMarker(fake.Loop, item, ports.MarkerInProgress, false))
		w.onBoard(item, core.StateInReview)
	}
	w.must(w.f.SetMarker(fake.Owner, labelled, ports.MarkerInProgress, true))
	w.onBoard("999", core.StateInReview)
	before, beforeLabelled := w.itemState(released), w.itemState(labelled)
	for _, tc := range []struct {
		known []string
		want  []string
	}{{[]string{string(released), string(labelled)}, []string{string(released), string(labelled), "999"}}, {nil, []string{"999"}}} {
		its, err := w.a.ClaimedItems(ctx, ClaimedRequest{Known: tc.known})
		if err != nil || len(its) != 0 {
			t.Fatalf("claimed items %v, %v, want none", its, err)
		}
		if got := w.board(); !slices.Equal(got, tc.want) {
			t.Errorf("known %v: board %v, want %v", tc.known, got, tc.want)
		}
	}
	if a, b := w.itemState(released), w.itemState(labelled); a.Version != before.Version || b.Version != beforeLabelled.Version {
		t.Errorf("an item was written: %+v, %+v", a, b)
	}
}

// staleList is a tracker whose first list of claimed items was read before the
// loop finished one.
type staleList struct {
	ports.WorkTracker
	first atomic.Pointer[[]ports.Item]
}

func (s *staleList) Claimed(ctx context.Context) ([]ports.Item, error) {
	if its := s.first.Swap(nil); its != nil {
		return *its, nil
	}
	return s.WorkTracker.Claimed(ctx)
}

// FR-12 AC2, FR-11 AC1 (#705, work plan D13): the loop's own merge leaves no
// record that ends the claim. An item it merged, closed and took in-progress
// off is finished all the same: one that a full pass still saw as claimed is
// left without a write, and a board row that stayed goes without a run.
func TestFR12AC2_AnItemTheLoopFinishedIsNotTakenUp(t *testing.T) {
	w := newWF(t)
	ctx := context.Background()
	item := w.item()
	w.claimed(item)
	ch := w.reviewedChange(item)
	stale := w.itemState(item)
	out, err := w.f.Host().Merge(ctx, ch.Ref, ch.Head, ports.MergeMethodSquash, "m")
	if err != nil || out != ports.MergeMerged {
		t.Fatalf("merge: %v %v", out, err)
	}
	w.must(w.f.SetMarker(fake.Loop, item, ports.MarkerInProgress, false))
	w.must(w.f.CloseItem(fake.Loop, item, ports.CloseCompleted))
	before, items := w.itemState(item), len(w.f.CreatedItems())
	list := &staleList{WorkTracker: w.a.Tracker}
	list.first.Store(&[]ports.Item{stale})
	w.a.Tracker = list

	st := w.runProject()

	if got := w.status(item); !slices.Equal(got, []string{"1:claim"}) {
		t.Errorf("records %v, want the first claim alone", got)
	}
	if a := w.itemState(item); a.Version != before.Version {
		t.Errorf("the item was written: %+v", a)
	}
	if n := len(w.f.CreatedItems()); n != items || len(st.Items) != 0 {
		t.Errorf("%d follow-ups, project items %v, want none", n-items, st.Items)
	}

	if list.first.Load() != nil {
		t.Error("the list of claimed items wasn't read")
	}
	w.onBoard(item, core.StateMerging)
	its, err := w.a.ClaimedItems(ctx, ClaimedRequest{})
	if err != nil || len(its) != 0 || len(w.board()) != 0 {
		t.Errorf("claimed items %v, %v, board %v, want none", its, err, w.board())
	}
}

// FR-12 AC4 "Owner closes the item" (#705, work plan D13, review R11): the
// loop merged and finished the item in an earlier claim. Reopened and claimed
// again, then closed while no workflow ran, its new claim ends as any other: the
// old merge doesn't make it finished.
func TestFR12AC4_AnEarlierClaimsMergeDoesNotFinishTheItem(t *testing.T) {
	w := newWF(t)
	ctx := context.Background()
	item := w.item()
	w.claimed(item)
	ch := w.reviewedChange(item)
	out, err := w.f.Host().Merge(ctx, ch.Ref, ch.Head, ports.MergeMethodSquash, "m")
	if err != nil || out != ports.MergeMerged {
		t.Fatalf("merge: %v %v", out, err)
	}
	w.must(w.f.SetMarker(fake.Loop, item, ports.MarkerInProgress, false))
	w.must(w.f.CloseItem(fake.Loop, item, ports.CloseCompleted))
	w.must(w.f.ReopenItem(fake.Owner, item))
	w.must(w.f.SetMarker(fake.Owner, item, ports.MarkerReady, true))
	w.claimed(item)
	w.onBoard(item, core.StateImplementing)
	w.must(w.f.CloseItem(fake.Owner, item, ports.CloseNotDone))
	w.must(w.f.SetMarker(fake.Owner, item, ports.MarkerInProgress, false))

	w.runProject()

	if got := w.status(item); !slices.Equal(got, []string{"1:claim", "2:claim", "3:claim:taken_up", "3:manual_action:item_closed"}) {
		t.Errorf("records %v", got)
	}
	if b := w.board(); len(b) != 0 {
		t.Errorf("board %v, want none", b)
	}
}

// FR-12 AC4 "Owner reopens a closed change" (#705): reopened while no workflow
// ran, the change is adopted and the item goes on to its merge.
func TestFR12AC4_AChangeReopenedMeanwhileIsAdopted(t *testing.T) {
	w := newWF(t)
	item := w.item()
	w.leave(item, ports.MarkerNeedsOwner, core.PostStatus{Event: contract.EventEscalate, Reason: core.ReasonChangeClosed})
	next := w.next
	ch := w.implemented(item)
	w.next = next // the workflow's handlers again
	w.must(w.f.SetGate(ch.Head, "ci", ports.GatePass))
	w.must(w.f.CloseChange(fake.Owner, ch.Ref))
	w.must(w.f.ReopenChange(fake.Owner, ch.Ref))
	posted := w.comments()
	runs := len(w.rec.startTimes())
	w.handle(contract.StageReview, approving())
	w.runProject()
	if started, _ := w.rec.stages(); !slices.Equal(started[runs:], []contract.Stage{contract.StageReview}) {
		t.Fatalf("stages started %v, want the review alone", started[runs:])
	}
	if got := w.status(item); !slices.Equal(got[2:], []string{"2:claim:taken_up", "2:manual_action:change_reopened"}) {
		t.Errorf("records %v", got)
	}
	if got := posted.takenUp(t); !strings.Contains(got, "continues from its last completed stage") {
		t.Errorf("comment %q", got)
	}
	if it := w.itemState(item); it.CloseReason != ports.CloseCompleted || hasMarker(it, ports.MarkerNeedsOwner) {
		t.Errorf("item %+v", it)
	}
}

// FR-17 AC8 (#705, work plan D10): what the plan's workflow knew survives a
// removal. The owner's hold on a task item that materialise had finished
// stays after a fix, also one merged while the project was gone, and the version
// that the last run already read isn't taken for a fix.
func TestFR17AC8_APlanTakenBackKeepsAnOwnersHold(t *testing.T) {
	for _, meanwhile := range []bool{false, true} {
		t.Run(fmt.Sprintf("fixed meanwhile %v", meanwhile), func(t *testing.T) { planTakenBack(t, meanwhile) })
	}
}

func planTakenBack(t *testing.T, meanwhile bool) {
	w := newMaterialiseWF(t)
	w.handle(contract.StageMint, minter("003-auth", twoTaskPlan("plans/003-auth", "003-auth")))
	down := true
	w.a.Tracker = failTask{WorkTracker: w.a.Tracker, key: "login-ui", on: &down}
	w.mintAt(time.Minute)
	w.at(20*time.Minute, func() { w.merge(fake.Owner, w.proposal()) })
	// A first fix, which fails in the same way.
	w.at(40*time.Minute, func() {
		files := twoTaskPlan("plans/003-auth", "003-auth")
		files["plans/003-auth/plan.md"] = "# Plan, fixed\n"
		w.fix(fake.Owner, "fix-0", files)
	})
	if st := w.runProject(); !slices.Equal(planList(st), []string{"003-auth:" + string(core.StateMaterialiseEscalated)}) {
		t.Fatalf("first project's plans %v", planList(st))
	}
	its := w.loopItems()
	if len(its) != 1 || !slices.Contains(its[0].Markers, ports.MarkerReady) {
		t.Fatalf("loop items %+v, want the first task, ready", its)
	}
	held := its[0].Ref
	w.must(w.f.SetMarker(fake.Owner, held, ports.MarkerReady, false))

	fix := func() {
		files := twoTaskPlan("plans/003-auth", "003-auth")
		files["plans/003-auth/plan.md"] = "# Plan, fixed again\n"
		w.fix(fake.Owner, "fix-1", files)
	}
	if meanwhile {
		fix()
	}
	w.newEnv()
	w.env.SetDetachedChildWait(false)
	down = false
	at := w.recordMaterialise(nil)
	w.at(30*time.Minute, func() {
		if meanwhile {
			return
		}
		if got := at.list(); len(got) != 0 {
			t.Errorf("materialise attempts %v before the owner's fix", got)
		}
		fix()
	})
	w.runProject()
	if got := at.list(); !slices.Equal(got, []int{1}) {
		t.Fatalf("materialise attempts %v, want one after the fix", got)
	}
	if hasMarker(w.itemState(held), ports.MarkerReady) {
		t.Error("ready is back on the item the owner held")
	}
	if its := w.loopItems(); len(its) != 3 || !hasMarker(w.itemState(its[1].Ref), ports.MarkerReady) {
		t.Errorf("loop items %+v, want the second task, ready, and the tracking item", its)
	}
}

// FR-10 AC1, FR-9 AC1 (#705, work plan D10): an escalated mint is still shown
// by a project that is set up again, and only the owner mints again.
func TestFR10AC1_AnEscalatedMintIsStillShown(t *testing.T) {
	w := newMaterialiseWF(t)
	w.handle(contract.StageMint, needsOwner())
	w.mintAt(time.Minute)
	w.runProject()
	runs := len(w.mintRuns())
	w.again()
	st := w.runProject()
	if m := st.LastMint; m == nil || m.State != core.StateMintEscalated || m.MintID != "mint-1" || m.Escalation == nil || m.Escalation.Reason != core.ReasonNeedsOwner {
		t.Fatalf("last mint %+v", m)
	}
	if n := len(w.mintRuns()); n != runs {
		t.Fatalf("%d mint runs started by themselves", n-runs)
	}
}
