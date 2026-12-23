package workflows

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/mock"
	"go.temporal.io/sdk/workflow"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/internal/adapters/fake"
	"github.com/mayusuk/agent-loop/internal/core"
	"github.com/mayusuk/agent-loop/internal/ports"
)

// The test environment only finishes a project run whose items all ended,
// so tests that leave an item escalated close it from a callback.

// limitedThen is a handler whose first n runs stop at the provider's limit,
// reporting retry_at (from the run's start) and scope, and whose later runs
// are next.
func limitedThen(n int, after time.Duration, scope string, next handler) handler {
	var mu sync.Mutex
	runs := 0
	return func(h *harness, in contract.Input, out string) string {
		mu.Lock()
		runs++
		limited := runs <= n
		mu.Unlock()
		if !limited {
			return next(h, in, out)
		}
		f := map[string]any{"reason": "usage limit", "retry_at": h.a.Now().Add(after).UTC().Format(time.RFC3339)}
		if scope != "" {
			f["scope"] = scope
		}
		return resultJSON(in, "failed", f)
	}
}

// together makes a handler's first n runs start before any of them
// returns, so n items that start together all run before the first one's
// limit reaches the project. Without it, an item that asks for admission
// after the first limit is refused by the hold and runs only after it,
// where the limited-run count can start a second hold, a second notice
// (issue #244). A run that waits more than 5 s goes on, and the test's own
// assertions then fail.
func together(n int, next handler) handler {
	var mu sync.Mutex
	started := 0
	all := make(chan struct{})
	return func(h *harness, in contract.Input, out string) string {
		mu.Lock()
		started++
		if started == n {
			close(all)
		}
		mu.Unlock()
		select {
		case <-all:
		case <-time.After(5 * time.Second):
		}
		return next(h, in, out)
	}
}

// asking is a handler that escalates with a question.
func asking(h *harness, in contract.Input, out string) string {
	write(h.t, out, "q.md", "Which API?")
	return resultJSON(in, "needs_owner", map[string]any{"question_file": "q.md"})
}

// implementStarts are the implement runs' starts, in order. Each must be
// the stage's first attempt.
func (r *recorder) implementStarts(t *testing.T, item ports.ItemRef) []time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []time.Time
	for _, s := range r.starts {
		if s.Stage == contract.StageImplement && s.Item == string(item) {
			out = append(out, s.Started)
			if s.Attempt != 1 {
				t.Errorf("item %s: an implement run has attempt %d", item, s.Attempt)
			}
		}
	}
	return out
}

// waitReasons are the wait reasons the board got for item in waiting_limit.
func (r *recorder) waitReasons(item ports.ItemRef) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []string
	for _, d := range r.decisions {
		if d.Item.Item == string(item) && d.Item.State == core.StateWaitingLimit && !slices.Contains(out, d.Item.WaitReason) {
			out = append(out, d.Item.WaitReason)
		}
	}
	return out
}

func count(xs []string, x string) int {
	n := 0
	for _, s := range xs {
		if s == x {
			n++
		}
	}
	return n
}

// beforeBypassAtStage makes the item an item run on code before #637, which
// signals an owner's bypass to the project.
func (w *wfHarness) beforeBypassAtStage() {
	w.env.OnGetVersion(bypassAtStageVersion, workflow.DefaultVersion, 1).Return(workflow.DefaultVersion)
	w.env.OnGetVersion(mock.Anything, workflow.DefaultVersion, 1).Return(workflow.Version(1))
}

// closeAt closes items as the owner at d, so their workflows end.
func (w *wfHarness) closeAt(d time.Duration, check func(), items ...*ports.ItemRef) {
	w.env.RegisterDelayedCallback(func() {
		if check != nil {
			check()
		}
		for _, it := range items {
			if *it != "" {
				_ = w.f.CloseItem(fake.Owner, *it, ports.CloseCompleted)
			}
		}
	}, d)
}

// queryProject reads the project's state at d.
func (w *wfHarness) queryProject(d time.Duration, st *ProjectState) {
	w.env.RegisterDelayedCallback(func() {
		v, err := w.env.QueryWorkflow(QueryState)
		var pv ProjectView
		if err == nil {
			err = v.Get(&pv)
		}
		if err != nil {
			w.t.Error(err)
		}
		*st = pv.State
	}, d)
}

// FR-16 AC1, FR-11 AC1, FR-10 AC1, v0.2 plan D13, TECHNICAL-SPEC §6.2: a
// failed result with retry_at uses no attempt; the item waits in
// waiting_limit with reason provider_limit, shown on the board with its
// scope and end, with no label and one notification; it then runs the stage
// again with the same attempt and goes on to merge. The wait survives the
// item's continue-as-new (an event limit of 1).
func TestFR16AC1_ProviderLimitWaitThenSameAttempt(t *testing.T) {
	for _, limit := range []int{0, 1} {
		w := newWF(t)
		w.cfg.SupervisorInterval = 6 * time.Hour
		w.cfg.Item.EventLimit = limit
		item := w.item()
		start := w.env.Now()
		w.handle(contract.StageImplement, limitedThen(1, 3*time.Hour, "claude:me", passing("agent/"+string(item))))
		w.handle(contract.StageReview, approving())
		w.env.RegisterDelayedCallback(func() {
			it := w.itemState(item)
			if hasMarker(it, ports.MarkerNeedsOwner) || hasMarker(it, ports.MarkerBlocked) {
				t.Errorf("a provider wait set a label: %v", it.Markers)
			}
		}, time.Hour)
		w.runProject()

		want := []core.State{core.StateImplementing, core.StateWaitingLimit, core.StateImplementing, core.StateChecking, core.StateInReview, core.StateMerging, core.StateMerged}
		if got := w.rec.states(); !slices.Equal(got, want) {
			t.Fatalf("event limit %d: states %v, want %v", limit, got, want)
		}
		ts := w.rec.implementStarts(t, item)
		if len(ts) != 2 || ts[1].Before(start.Add(3*time.Hour)) {
			t.Fatalf("implement starts %v; want the second after retry_at", ts)
		}
		rs := w.rec.waitReasons(item)
		if len(rs) != 1 || !strings.HasPrefix(rs[0], "provider limit (claude:me) until ") {
			t.Fatalf("board waits %q", rs)
		}
		if n := count(w.notes.reasons(), core.ReasonProviderLimit); n != 1 {
			t.Fatalf("provider_limit notified %d times: %v %+v", n, w.notes.reasons(), w.notes.got)
		}
	}
}

// FR-10 AC1, D13, work plan #178 D11: two items limited in the same scope
// give one notification, and the project picks nothing while it holds the
// limit: an item made ready during the wait starts only after it.
func TestD13_HoldStopsPickingAndNotifiesOnce(t *testing.T) {
	w := newWF(t)
	w.cfg.SupervisorInterval = 4 * time.Hour
	w.cfg.PollInterval = 10 * time.Minute
	w.cfg.Pick.WIP = 3
	a, b := w.item(), w.item()
	impl := func(h *harness, in contract.Input, out string) string {
		return passing("agent/"+in.Item.Ref)(h, in, out)
	}
	w.handle(contract.StageImplement, together(2, limitedThen(2, 2*time.Hour, "claude:me", impl)))
	w.handle(contract.StageReview, asking)
	start := w.env.Now()
	var c ports.ItemRef
	w.env.RegisterDelayedCallback(func() { c = w.item() }, 30*time.Minute)
	var mid ProjectState
	w.queryProject(time.Hour, &mid)
	w.closeAt(3*time.Hour, nil, &a, &b, &c)
	w.runProject()

	if until, ok := mid.ProviderHolds["claude:me"]; !ok || until.Before(start.Add(2*time.Hour)) {
		t.Fatalf("hold %v", mid.ProviderHolds)
	}
	if mid.StageScopes[contract.StageImplement] != "claude:me" {
		t.Fatalf("stage scopes %v", mid.StageScopes)
	}
	if n := count(w.notes.reasons(), core.ReasonProviderLimit); n != 1 {
		t.Fatalf("provider_limit notified %d times: %v %+v", n, w.notes.reasons(), w.notes.got)
	}
	for _, it := range []ports.ItemRef{a, b} {
		ts := w.rec.implementStarts(t, it)
		if len(ts) != 2 || !ts[0].Equal(start) || ts[1].Before(start.Add(2*time.Hour)) {
			t.Fatalf("item %s implement starts %v; want the first at %v, before the hold, and the second after it", it, ts, start)
		}
	}
	ts := w.rec.implementStarts(t, c)
	if len(ts) != 1 || ts[0].Before(start.Add(2*time.Hour)) {
		t.Fatalf("item %s picked during the hold: starts %v", c, ts)
	}
	for _, v := range mid.LastPick {
		if v.Key == string(c) && v.Reason != core.ExcludeProviderLimit {
			t.Fatalf("item %s verdict during the hold %+v", c, v)
		}
	}
}

// FR-16 AC5, work plan #178 D11: a hold that starts after an earlier hold of
// the same scope ended notifies again: one notice per hold, each keyed by
// its own end. The item is limited, waits, runs again, is limited again
// after the first hold ended, and then passes.
func TestFR16AC5_SecondHoldAfterFirstEndsNotifiesAgain(t *testing.T) {
	w := newWF(t)
	w.cfg.SupervisorInterval = 8 * time.Hour
	item := w.item()
	w.handle(contract.StageImplement, limitedThen(2, 2*time.Hour, "claude:me", passing("agent/"+string(item))))
	w.handle(contract.StageReview, approving())
	w.runProject()

	ts := w.rec.implementStarts(t, item)
	if len(ts) != 3 {
		t.Fatalf("implement starts %v; want 3", ts)
	}
	end1, end2 := ts[0].Add(2*time.Hour), ts[1].Add(2*time.Hour)
	if ts[1].Before(end1) || ts[2].Before(end2) {
		t.Fatalf("implement starts %v; each run must follow the end of the hold before it", ts)
	}
	var keys, msgs []string
	for _, n := range w.notes.got {
		if n.Reason == core.ReasonProviderLimit {
			keys = append(keys, string(n.Key))
			msgs = append(msgs, n.Message)
		}
	}
	if len(keys) != 2 {
		t.Fatalf("provider_limit notices %v; want one per hold", keys)
	}
	for i, end := range []time.Time{end1, end2} {
		suffix := ":claude:me:" + end.UTC().Format(time.RFC3339)
		if !strings.HasSuffix(keys[i], suffix) || !strings.Contains(msgs[i], end.UTC().Format(time.RFC3339)) {
			t.Fatalf("notice %d key %q message %q; want the hold ending %v", i, keys[i], msgs[i], end)
		}
	}
}

// D13, FR-15 AC2: the hold is per project. It lives in the project's own
// state and holds nothing in another project, which goes on.
func TestD13_HoldIsPerProject(t *testing.T) {
	a := newWF(t)
	a.cfg.SupervisorInterval = 6 * time.Hour
	ia := a.item()
	a.handle(contract.StageImplement, limitedThen(1, 3*time.Hour, "claude:me", passing("agent/"+string(ia))))
	a.handle(contract.StageReview, approving())
	var midA ProjectState
	a.queryProject(time.Hour, &midA)
	a.runProject()
	if _, ok := midA.ProviderHolds["claude:me"]; !ok {
		t.Fatalf("project A holds %v", midA.ProviderHolds)
	}

	b := newWF(t)
	b.cfg.SupervisorInterval = 6 * time.Hour
	ib := b.item()
	b.handle(contract.StageImplement, passing("agent/"+string(ib)))
	b.handle(contract.StageReview, approving())
	var midB ProjectState
	b.queryProject(time.Hour, &midB)
	b.runProject()
	if len(midB.ProviderHolds) != 0 || !slices.Contains(b.rec.states(), core.StateMerged) {
		t.Fatalf("project B: holds %v, states %v", midB.ProviderHolds, b.rec.states())
	}
	if ts := b.rec.implementStarts(t, ib); len(ts) != 1 || ts[0].After(b.env.Now()) {
		t.Fatalf("project B implement starts %v", ts)
	}
}

// failedTwice runs an item whose implement handler gives res, and checks
// it ran twice and escalated with no wait (FR-16 AC1, FR-18 AC3).
func failedTwice(t *testing.T, res map[string]any) {
	t.Helper()
	w := newWF(t)
	item := w.item()
	w.handle(contract.StageImplement, func(h *harness, in contract.Input, out string) string {
		return resultJSON(in, "failed", res)
	})
	escalated := false
	w.closeAt(time.Hour, func() { escalated = hasMarker(w.itemState(item), ports.MarkerNeedsOwner) }, &item)
	w.runProject()
	if got := w.runs(contract.StageImplement); got != 2 || slices.Contains(w.rec.states(), core.StateWaitingLimit) {
		t.Fatalf("implement ran %d times, states %v", got, w.rec.states())
	}
	if !escalated {
		t.Fatal("not escalated")
	}
}

// FR-16 AC1: a failed result without retry_at uses an attempt and then
// escalates, as before.
func TestFR16AC1_FailedWithoutRetryAtEscalates(t *testing.T) {
	failedTwice(t, map[string]any{"reason": "broken"})
}

// FR-18 AC3: a malformed retry_at makes the result invalid: a plain failed
// that uses an attempt, with no wait.
func TestFR18AC3_MalformedRetryAtIsPlainFailed(t *testing.T) {
	failedTwice(t, map[string]any{"reason": "limit", "retry_at": "in an hour"})
}

// FR-16, work plan #178 D4: provider waits that add up past
// limits.provider_wait escalate the item with reason provider_limit.
func TestFR16_ProviderWaitBoundEscalates(t *testing.T) {
	w := newWF(t)
	w.cfg.SupervisorInterval = 6 * time.Hour
	w.cfg.Item.Policy.ProviderWait = 2 * time.Hour
	item := w.item()
	w.handle(contract.StageImplement, limitedThen(100, 90*time.Minute, "s", nil))
	escalated := false
	w.closeAt(4*time.Hour, func() { escalated = hasMarker(w.itemState(item), ports.MarkerNeedsOwner) }, &item)
	w.runProject()
	// The first run waits 90m, the second the 30m left; the project's
	// hold (until the second retry_at, 180m) then refuses a third start,
	// and nothing is left of the budget.
	if got := w.runs(contract.StageImplement); got != 2 {
		t.Fatalf("implement ran %d times, want 2 (90m, then 30m left)", got)
	}
	if !escalated {
		t.Fatal("not escalated")
	}
	w.rec.mu.Lock()
	defer w.rec.mu.Unlock()
	found := false
	for _, d := range w.rec.decisions {
		if d.Item.State == core.StateEscalated && strings.Contains(d.Record.Rule, "provider_wait") {
			found = true
		}
	}
	if !found {
		t.Fatal("no provider_limit escalation decision")
	}
}

// FR-10 AC2, work plan #178 D7: an owner resume during the wait ends it at
// once, and the stage starts despite the project's hold.
func TestFR10AC2_OwnerResumeEndsProviderWait(t *testing.T) {
	for _, old := range []bool{false, true} { // on code before #637 too
		w := newWF(t)
		if old {
			w.beforeBypassAtStage()
		}
		w.cfg.SupervisorInterval = 6 * time.Hour
		item := w.item()
		start := w.env.Now()
		w.handle(contract.StageImplement, limitedThen(1, 3*time.Hour, "claude:me", passing("agent/"+string(item))))
		w.handle(contract.StageReview, approving())
		w.env.RegisterDelayedCallback(func() {
			if err := w.env.SignalWorkflowByID("item/p/"+string(item), SignalEvent,
				MustSignal(core.OwnerCommand{At: core.At{Time: w.env.Now()}, Command: core.CommandResume})); err != nil {
				t.Error(err)
			}
		}, 30*time.Minute)
		w.runProject()
		ts := w.rec.implementStarts(t, item)
		if len(ts) != 2 || ts[1].After(start.Add(time.Hour)) {
			t.Fatalf("implement starts %v; want the second right after the resume", ts)
		}
		if !slices.Contains(w.rec.states(), core.StateMerged) {
			t.Fatalf("states %v", w.rec.states())
		}
	}
}

// TestFR16AC5_AnOwnerResumeLetsTheReviewStart: the gate check before a review
// is no agent stage, so it doesn't use up the resume's bypass (issue #637). An
// item workflow that already took a resume on older code keeps the old order.
func TestFR16AC5_AnOwnerResumeLetsTheReviewStart(t *testing.T) {
	for _, old := range []bool{false, true} {
		t.Run(fmt.Sprintf("old=%t", old), func(t *testing.T) {
			w := newWF(t)
			w.cfg.SupervisorInterval = 6 * time.Hour
			item := w.item()
			if old {
				w.beforeBypassAtStage()
			}
			w.handle(contract.StageImplement, passing("agent/"+string(item)))
			w.handle(contract.StageReview, limitedThen(1, 3*time.Hour, "claude:me", approving()))
			w.ownerAt(30*time.Minute, item, core.CommandResume)
			var early []contract.Stage
			w.env.RegisterDelayedCallback(func() { early, _ = w.rec.stages() }, time.Hour)
			w.runProject()
			want := []contract.Stage{contract.StageImplement, contract.StageReview, contract.StageReview}
			if old {
				want = want[:2]
			}
			if !slices.Equal(early, want) {
				t.Errorf("runs an hour in: %v, want %v", early, want)
			}
			if !slices.Contains(w.rec.states(), core.StateMerged) {
				t.Errorf("states %v", w.rec.states())
			}
		})
	}
}

// TestFR16AC5_AFailedImageBuildKeepsTheBypass: no handler started in the
// resumed review, so its second attempt starts despite the hold too.
func TestFR16AC5_AFailedImageBuildKeepsTheBypass(t *testing.T) {
	w := newWF(t)
	w.cfg.SupervisorInterval = 6 * time.Hour
	item := w.item()
	s := w.a.Stages[contract.StageReview]
	s.Runner = "docker"
	w.a.Stages[contract.StageReview] = s
	w.a.Environment = &contract.Environment{Dockerfile: "agent/Dockerfile", Context: "agent"}
	builds := 0
	w.a.Environments = &fakeBuilder{h: w.harness, next: func(context.Context, ports.EnvironmentBuild) (string, error) {
		if builds++; builds == 2 {
			return "", &ports.EnvironmentError{Reason: "the registry is down"}
		}
		return "agent-loop-env/p:0123", nil
	}}
	w.handle(contract.StageImplement, passing("agent/"+string(item)))
	w.handle(contract.StageReview, limitedThen(1, 3*time.Hour, "claude:me", approving()))
	w.ownerAt(30*time.Minute, item, core.CommandResume)
	var early int
	w.at(time.Hour, func() { early = w.runs(contract.StageReview) })
	w.runProject()
	if builds != 3 || early != 2 {
		t.Errorf("%d builds, %d reviews an hour in; want 3 and 2", builds, early)
	}
}

// TestFR16AC5_AnUntrustedRunLeavesNoBypass: the trust check refuses the
// resumed address run, so the item escalates. The resume of that escalation is
// not one of the provider wait, so the hold refuses the next run.
func TestFR16AC5_AnUntrustedRunLeavesNoBypass(t *testing.T) {
	w := newWF(t)
	w.cfg.SupervisorInterval = 6 * time.Hour
	item := w.item()
	w.handle(contract.StageImplement, passing("agent/"+string(item)))
	w.handle(contract.StageReview, reviewer(nil, []newF{{score: 4}}))
	w.handle(contract.StageAddress, limitedThen(1, 3*time.Hour, "claude:me", asking))
	w.at(20*time.Minute, func() {
		if err := w.f.SetRuleset(fake.RulesetLoopBranches, fake.RulesetChange); err != nil {
			t.Error(err)
		}
	})
	w.ownerAt(30*time.Minute, item, core.CommandResume)
	var refused, early []core.State
	w.at(40*time.Minute, func() { refused = w.rec.states() })
	w.ownerAt(time.Hour, item, core.CommandResume)
	w.closeAt(70*time.Minute, func() { early = w.rec.states() }, &item)
	w.runProject()
	if len(refused) == 0 || refused[len(refused)-1] != core.StateEscalated {
		t.Fatalf("states %v, want the trust check to escalate", refused)
	}
	if n := w.runs(contract.StageAddress); n != 1 || early[len(early)-1] != core.StateWaitingLimit {
		t.Errorf("%d address runs, states %v; want the hold to refuse the second", n, early)
	}
}

// FR-10 AC3: an owner pause holds the item past retry_at; it goes on when
// the owner unpauses it.
func TestFR10AC3_PauseHoldsPastRetryAt(t *testing.T) {
	w := newWF(t)
	w.cfg.SupervisorInterval = 8 * time.Hour
	item := w.item()
	start := w.env.Now()
	w.handle(contract.StageImplement, limitedThen(1, 2*time.Hour, "", passing("agent/"+string(item))))
	w.handle(contract.StageReview, approving())
	w.env.RegisterDelayedCallback(func() {
		if err := w.f.SetMarker(fake.Owner, item, ports.MarkerPaused, true); err != nil {
			t.Error(err)
		}
	}, 30*time.Minute)
	w.env.RegisterDelayedCallback(func() {
		if err := w.f.SetMarker(fake.Owner, item, ports.MarkerPaused, false); err != nil {
			t.Error(err)
		}
	}, 4*time.Hour)
	w.runProject()
	ts := w.rec.implementStarts(t, item)
	if len(ts) != 2 || ts[1].Before(start.Add(4*time.Hour)) {
		t.Fatalf("implement starts %v; want the second after the unpause", ts)
	}
}

// TECHNICAL-SPEC §6.2, D13: the hold survives the project's full
// reconcile and continue-as-new: it is in the carried state.
func TestD13_ProviderHoldSurvivesContinueAsNew(t *testing.T) {
	w := newWF(t)
	w.cfg.SupervisorInterval = time.Hour
	item := w.item()
	w.handle(contract.StageImplement, limitedThen(1, 3*time.Hour, "claude:me", nil))
	w.closeAt(50*time.Minute, nil, &item)
	st := w.runProject()
	until, ok := st.ProviderHolds["claude:me"]
	if !ok || !until.After(w.env.Now()) || st.StageScopes[contract.StageImplement] != "claude:me" {
		t.Fatalf("carried hold %v, scopes %v", st.ProviderHolds, st.StageScopes)
	}
	p := &projectWF{st: st}
	if _, _, held := p.heldUntil(contract.StageReview, w.env.Now()); !held {
		t.Fatal("the carried hold doesn't cover a stage with no reported scope")
	}
	if _, _, held := p.heldUntil(contract.StageImplement, until); held {
		t.Fatal("the hold outlived its end")
	}
}

// Work plan #178 D8: a hold covers a stage of its scope, any stage with no
// reported scope, and every stage when it has no scope itself; not a stage
// of another scope.
func TestD13_HoldCoversStagesByScope(t *testing.T) {
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	p := &projectWF{st: ProjectState{
		ProviderHolds: map[string]time.Time{"claude:a": now.Add(time.Hour)},
		StageScopes:   map[contract.Stage]string{contract.StageImplement: "claude:a", contract.StageReview: "codex:b"},
	}}
	for st, want := range map[contract.Stage]bool{contract.StageImplement: true, contract.StageReview: false, contract.StageAddress: true} {
		if _, _, held := p.heldUntil(st, now); held != want {
			t.Errorf("%s held = %v, want %v", st, held, want)
		}
	}
	p.st.ProviderHolds[""] = now.Add(2 * time.Hour)
	if scope, until, held := p.heldUntil(contract.StageReview, now); !held || scope != "" || !until.Equal(now.Add(2*time.Hour)) {
		t.Errorf("an unscoped hold: %q %v %v", scope, until, held)
	}
}

// Work plan #178 D12: a mint run limited by its provider waits in the mint
// workflow, without using an attempt, then runs the same attempt again;
// past limits.provider_wait the mint escalates with reason provider_limit.
func TestFR16_MintProviderLimitWaitsThenEscalates(t *testing.T) {
	w := newMintWF(t)
	w.cfg.SupervisorInterval = 6 * time.Hour
	w.cfg.Item.Policy.ProviderWait = 2 * time.Hour
	w.handle(contract.StageMint, limitedThen(100, 90*time.Minute, "claude:me", nil))
	r := w.mintAt(time.Minute)
	st := w.runProject()
	r.want(t, "")
	runs := w.mintRuns()
	if len(runs) != 2 {
		t.Fatalf("mint runs %+v, want 2 (90m, then 30m left; the hold refuses a third)", runs)
	}
	for _, run := range runs {
		if run.Attempt != 1 {
			t.Fatalf("a limited mint used an attempt: %+v", runs)
		}
	}
	if st.LastMint == nil || st.LastMint.State != core.StateMintEscalated || st.LastMint.Escalation.Reason != core.ReasonProviderLimit {
		t.Fatalf("last mint = %+v", st.LastMint)
	}
}
