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

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/internal/adapters/fake"
	"github.com/mayusuk/agent-loop/internal/core"
	"github.com/mayusuk/agent-loop/internal/ports"
)

// twoTaskPlan is a valid plan with login-ui depending on login-api.
func twoTaskPlan(dir, key string) map[string]string {
	return map[string]string{
		dir + "/plan.md": "# Plan\n",
		dir + "/tasks.yaml": "version: 1\nplan: " + key + "\ntasks:\n" +
			"  - key: login-api\n    type: feature\n    title: Add login\n    body: tasks/login-api.md\n" +
			"  - key: login-ui\n    type: feature\n    title: Login screen\n    body: tasks/login-ui.md\n    depends_on: [login-api]\n",
		dir + "/tasks/login-api.md": "The endpoint.\n",
		dir + "/tasks/login-ui.md":  "The screen.\n",
	}
}

// newMaterialiseWF is the mint harness with the supervisor picking only
// bugs, so the created feature items are left for the test to check. The
// run ends with the project's: a plan workflow waiting for the owner
// lives on (work plan #159 D1), and the test doesn't wait for it.
func newMaterialiseWF(t *testing.T) *wfHarness {
	w := newMintWF(t)
	w.cfg.Pick.Types = []string{"bug"}
	w.env.SetDetachedChildWait(false)
	return w
}

// at runs f in the workflow environment at d.
func (w *wfHarness) at(d time.Duration, f func()) { w.env.RegisterDelayedCallback(f, d) }

// proposal returns the one proposal the mint opened.
func (w *wfHarness) proposal() ports.ChangeRef {
	w.t.Helper()
	ps := w.proposals()
	if len(ps) != 1 {
		w.t.Errorf("proposals = %+v, want one", ps)
		return ""
	}
	return ps[0].Ref
}

func (w *wfHarness) merge(by ports.Actor, ref ports.ChangeRef) {
	if err := w.f.MergeChange(by, ref); err != nil {
		w.t.Errorf("merge %s: %v", ref, err)
	}
}

// fix merges a change to files, opened by the owner and merged by by.
func (w *wfHarness) fix(by ports.Actor, branch string, files map[string]string) ports.ChangeRef {
	if _, err := w.f.PushFiles(fake.Owner, branch, files); err != nil {
		w.t.Errorf("push %s: %v", branch, err)
		return ""
	}
	ref, err := w.f.OpenChange(fake.Owner, "", branch)
	if err != nil {
		w.t.Errorf("open %s: %v", branch, err)
		return ""
	}
	w.merge(by, ref)
	return ref
}

func (w *wfHarness) planStates() []core.State {
	w.rec.mu.Lock()
	defer w.rec.mu.Unlock()
	var out []core.State
	for _, d := range w.rec.plans {
		if n := len(out); n == 0 || out[n-1] != d.Plan.State {
			out = append(out, d.Plan.State)
		}
	}
	return out
}

// attempts records the attempt of each Materialise run, in order.
type attempts struct {
	mu  sync.Mutex
	got []int
}

func (a *attempts) list() []int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.got)
}

// recordMaterialise records each Materialise run's attempt. With fail
// set, every run returns it instead of running.
func (w *wfHarness) recordMaterialise(fail *MaterialiseReport) *attempts {
	at := &attempts{}
	w.env.OnActivity("Materialise", mock.Anything, mock.Anything).Return(func(ctx context.Context, req MaterialiseRequest) (MaterialiseReport, error) {
		at.mu.Lock()
		at.got = append(at.got, req.Action.Attempt)
		at.mu.Unlock()
		if fail != nil {
			return *fail, nil
		}
		return w.a.Materialise(ctx, req)
	})
	return at
}

func (w *wfHarness) loopItems() []fake.CreatedItem {
	var out []fake.CreatedItem
	for _, it := range w.f.CreatedItems() {
		if it.Author.ID == fake.Loop.ID {
			out = append(out, it)
		}
	}
	return out
}

// FR-17 AC1, AC2, AC5: the owner's merge of the proposal starts
// materialise, which creates one ready item per task and the tracking
// item, all as the loop identity and with no handler run; the plan then
// leaves the planning state, so mint is allowed again. Before the merge,
// the open proposal creates nothing (AC4).
func TestFR17AC1_OwnerMergeMaterialises(t *testing.T) {
	w := newMaterialiseWF(t)
	w.handle(contract.StageMint, minter("003-auth", twoTaskPlan("plans/003-auth", "003-auth")))
	w.mintAt(time.Minute)
	var before int
	w.at(20*time.Minute, func() {
		before = len(w.loopItems())
		w.merge(fake.Owner, w.proposal())
	})
	again := w.mintAt(time.Hour)
	st := w.runProject()

	if before != 0 {
		t.Fatalf("the open proposal created %d items", before)
	}
	items := w.loopItems()
	if len(items) != 3 {
		t.Fatalf("loop items = %+v, want two tasks and the tracking item", items)
	}
	for _, it := range items[:2] {
		if !slices.Contains(it.Markers, ports.MarkerReady) || !slices.Contains(it.Markers, ports.MarkerTypeFeature) {
			t.Fatalf("task item %s markers %v", it.Ref, it.Markers)
		}
	}
	if !slices.Equal(items[1].Deps, []ports.ItemRef{items[0].Ref}) || !slices.Equal(items[2].Markers, []ports.Marker{ports.MarkerPlan}) {
		t.Fatalf("items = %+v", items)
	}
	if w.runs(contract.StageMint) != 2 || len(w.ran) != 1 {
		t.Fatalf("handler runs = %v, want only the two mints", w.ran)
	}
	if got := w.planStates(); !slices.Contains(got, core.StateMaterialised) {
		t.Fatalf("plan states = %v", got)
	}
	again.want(t, "")
	if len(st.Plans) != 1 || st.Plans[0].PlanKey != "003-auth" || st.Plans[0].State != core.StatePlanProposed || st.Plans[0].MintID != "mint-2" {
		t.Fatalf("plans = %+v, want only the second mint's proposal", st.Plans)
	}
}

// FR-17 AC8, FR-12 AC4, #155 D6: a proposal the loop merges, and then a
// fix another account merges, each escalate (marker on the proposal,
// notification naming the merge) and create nothing; mint stays refused.
// The owner's fix then restarts materialise with a new attempt count,
// which creates the items.
func TestFR17AC8_NonOwnerMergesEscalateOwnerFixRestarts(t *testing.T) {
	w := newMaterialiseWF(t)
	w.handle(contract.StageMint, minter("003-auth", twoTaskPlan("plans/003-auth", "003-auth")))
	runs := w.recordMaterialise(nil)
	other := ports.Actor{ID: "777", Login: "someone", Kind: ports.ActorHuman}
	if err := w.f.AddAdmin(other); err != nil {
		t.Fatal(err)
	}
	w.mintAt(time.Minute)
	var prop ports.ChangeRef
	var afterLoop, afterOther int
	var marked bool
	w.at(20*time.Minute, func() { prop = w.proposal(); w.merge(fake.Loop, prop) })
	w.at(30*time.Minute, func() {
		afterLoop = len(w.loopItems())
		w.fix(other, "fix-1", map[string]string{"plans/003-auth/plan.md": "# Other\n"})
	})
	refused := w.mintAt(35 * time.Minute)
	w.at(40*time.Minute, func() {
		afterOther = len(w.loopItems())
		ch, err := w.f.Host().Change(context.Background(), prop)
		marked = err == nil && slices.Contains(ch.Markers, ports.MarkerNeedsOwner)
		w.fix(fake.Owner, "fix-2", map[string]string{"plans/003-auth/plan.md": "# Owner\n"})
	})
	st := w.runProject()

	if afterLoop != 0 || afterOther != 0 || !marked {
		t.Fatalf("items after the loop's merge %d, after the other's %d; proposal marked %v", afterLoop, afterOther, marked)
	}
	refused.want(t, core.ReasonMaterialiseUnfinished)
	if n := len(w.loopItems()); n != 3 {
		t.Fatalf("loop items = %d, want 3 after the owner's fix", n)
	}
	var escalations []string
	for _, n := range w.notes.got {
		if n.Reason == core.ReasonMergedByNonOwner {
			escalations = append(escalations, n.Message)
		}
	}
	if len(escalations) != 2 || !strings.Contains(escalations[0], "Plan 003-auth needs you") || !strings.Contains(escalations[0], string(prop)) {
		t.Fatalf("escalation notices = %q", escalations)
	}
	if got := runs.list(); !slices.Equal(got, []int{1}) {
		t.Fatalf("materialise starts = %v, want one at attempt 1", got)
	}
	ch, _ := w.f.Host().Change(context.Background(), prop)
	if slices.Contains(ch.Markers, ports.MarkerNeedsOwner) {
		t.Fatal("needs-owner left on the proposal after the owner's fix")
	}
	if len(st.Plans) != 0 {
		t.Fatalf("plans = %+v, want none", st.Plans)
	}
}

// FR-17 AC6, AC8, work plan #159 D3: the owner merges the proposal and,
// within one poll, a fix that breaks the list. Materialise reads the
// latest plan, creates nothing and escalates naming the problem. A later
// owner fix restarts it with attempt 1, and it creates the items.
func TestFR17AC6_InvalidListEscalatesUntilFixed(t *testing.T) {
	w := newMaterialiseWF(t)
	w.handle(contract.StageMint, minter("003-auth", twoTaskPlan("plans/003-auth", "003-auth")))
	runs := w.recordMaterialise(nil)
	w.mintAt(time.Minute)
	broken := "version: 1\nplan: 003-auth\ntasks:\n  - key: login-api\n    type: chore\n    title: Add login\n    body: tasks/login-api.md\n"
	var escalated int
	w.at(20*time.Minute, func() {
		w.merge(fake.Owner, w.proposal())
		w.fix(fake.Owner, "fix-1", map[string]string{"plans/003-auth/tasks.yaml": broken})
	})
	w.at(40*time.Minute, func() {
		escalated = len(w.loopItems())
		w.fix(fake.Owner, "fix-2", twoTaskPlan("plans/003-auth", "003-auth"))
	})
	st := w.runProject()

	if escalated != 0 {
		t.Fatalf("the invalid list created %d items", escalated)
	}
	var msg string
	for _, n := range w.notes.got {
		if n.Reason == core.ReasonInvalidTaskList {
			msg = n.Message
		}
	}
	if !strings.Contains(msg, "chore") || !strings.Contains(msg, "tasks.yaml is invalid") {
		t.Fatalf("invalid list notice = %q", msg)
	}
	if got := w.planStates(); !slices.Contains(got, core.StateMaterialiseEscalated) || got[len(got)-1] != core.StateMaterialised {
		t.Fatalf("plan states = %v", got)
	}
	if got := runs.list(); !slices.Equal(got, []int{1, 1}) {
		t.Fatalf("materialise starts = %v, want two runs at attempt 1", got)
	}
	if n := len(w.loopItems()); n != 3 || len(st.Plans) != 0 {
		t.Fatalf("loop items %d, plans %+v", n, st.Plans)
	}
}

// FR-17 AC3, FR-12 AC2, NFR-1: the worker is killed after materialise
// created the items, before its result reached the workflow. The rerun
// (same attempt) finds every item, so each exists once.
func TestFR17AC3_WorkerKilledMidMaterialise(t *testing.T) {
	w := newMaterialiseWF(t)
	w.handle(contract.StageMint, minter("003-auth", twoTaskPlan("plans/003-auth", "003-auth")))
	var mu sync.Mutex
	kills := 0
	w.env.OnActivity("Materialise", mock.Anything, mock.Anything).Return(func(ctx context.Context, req MaterialiseRequest) (MaterialiseReport, error) {
		rep, err := w.a.Materialise(ctx, req)
		mu.Lock()
		defer mu.Unlock()
		if err == nil && kills == 0 {
			kills++
			return MaterialiseReport{}, errKilled
		}
		return rep, err
	})
	w.mintAt(time.Minute)
	w.at(20*time.Minute, func() { w.merge(fake.Owner, w.proposal()) })
	w.runProject()

	if kills != 1 {
		t.Fatalf("kills = %d", kills)
	}
	if n := len(w.loopItems()); n != 3 {
		t.Fatalf("loop items = %d, want each once", n)
	}
	w.rec.mu.Lock()
	var rules []string
	for _, d := range w.rec.plans {
		rules = append(rules, d.Record.Rule)
	}
	w.rec.mu.Unlock()
	if !slices.ContainsFunc(rules, func(r string) bool { return strings.Contains(r, "crash rerun") }) {
		t.Fatalf("rules = %q, want a crash rerun", rules)
	}
	if got := w.planStates(); got[len(got)-1] != core.StateMaterialised {
		t.Fatalf("plan states = %v", got)
	}
}

// FR-17 AC7, FR-16 AC1: a failed run is retried while attempts remain,
// then the plan escalates with retries_exhausted.
func TestFR17AC7_FailedRetriesThenEscalates(t *testing.T) {
	w := newMaterialiseWF(t)
	w.handle(contract.StageMint, minter("003-auth", twoTaskPlan("plans/003-auth", "003-auth")))
	runs := w.recordMaterialise(&MaterialiseReport{Outcome: contract.OutcomeFailed, Reason: "down"})
	w.mintAt(time.Minute)
	w.at(20*time.Minute, func() { w.merge(fake.Owner, w.proposal()) })
	st := w.runProject()

	if got := runs.list(); !slices.Equal(got, []int{1, 2}) {
		t.Fatalf("materialise starts = %v, want attempts 1 and 2", got)
	}
	if len(st.Plans) != 1 || st.Plans[0].State != core.StateMaterialiseEscalated || st.Plans[0].Escalation.Reason != core.ReasonRetriesExhausted {
		t.Fatalf("plans = %+v", st.Plans)
	}
	if !slices.Contains(w.notes.reasons(), core.ReasonRetriesExhausted) {
		t.Fatalf("notices = %v", w.notes.reasons())
	}
}

// FR-10 AC3, work plan #159 D10: a pause holds a materialise run, which
// takes no daily-limit unit.
func TestFR10AC3_PauseHoldsMaterialise(t *testing.T) {
	w := newMaterialiseWF(t)
	w.handle(contract.StageMint, minter("003-auth", twoTaskPlan("plans/003-auth", "003-auth")))
	w.mintAt(time.Minute)
	var held int
	w.at(15*time.Minute, func() { w.env.SignalWorkflow(SignalPause, PauseSignal{Paused: true}) })
	w.at(20*time.Minute, func() { w.merge(fake.Owner, w.proposal()) })
	w.at(50*time.Minute, func() {
		held = len(w.loopItems())
		w.env.SignalWorkflow(SignalPause, PauseSignal{Paused: false})
	})
	st := w.runProject()
	if held != 0 || len(w.loopItems()) != 3 {
		t.Fatalf("items while paused %d, after %d", held, len(w.loopItems()))
	}
	if st.Daily.Runs != 1 {
		t.Fatalf("daily runs = %d, want only the mint's", st.Daily.Runs)
	}
}

// work plan #159 D5: a plan notification names the plan, the reason, the
// merge or the problems, and what the owner can do.
func TestFR10AC1_PlanNotificationNamesThePlan(t *testing.T) {
	h := newHarness(t)
	n := &notices{}
	h.a.Notifier = n
	err := h.a.Notify(context.Background(), NotifyRequest{Item: "003-auth", Plan: true, Merge: "57",
		Action: core.Notify{Key: "k", Event: contract.EventEscalate, Reason: core.ReasonMergedByNonOwner}})
	if err != nil {
		t.Fatal(err)
	}
	got := n.got[0]
	want := "Plan 003-auth needs you: the plan or a change to it was merged by an account that is not an owner, so materialise didn't run (57). Merge a fix to the plan, or run agent-loop plan abandon 003-auth."
	if got.Item != "" || got.Reason != core.ReasonMergedByNonOwner || got.Message != want {
		t.Fatalf("notification = %+v", got)
	}
}

// FR-17 AC4: a proposal closed without merging creates nothing and starts
// no materialise.
func TestFR17AC4_ClosedProposalCreatesNothing(t *testing.T) {
	w := newMaterialiseWF(t)
	w.handle(contract.StageMint, minter("003-auth", twoTaskPlan("plans/003-auth", "003-auth")))
	runs := w.recordMaterialise(nil)
	w.mintAt(time.Minute)
	w.at(20*time.Minute, func() {
		if err := w.f.CloseChange(fake.Owner, w.proposal()); err != nil {
			t.Errorf("close: %v", err)
		}
	})
	st := w.runProject()
	if n := len(w.loopItems()); n != 0 || len(runs.list()) != 0 || len(st.Plans) != 0 {
		t.Fatalf("loop items %d, materialise runs %v, plans %+v", n, runs.list(), st.Plans)
	}
}

// FR-17 AC8, work plan #159 D2: each poll reads the version of every plan
// in materialise_escalated and sends it to the plan's workflow only when
// it differs from the version last sent, so a plan that doesn't change
// isn't signalled every poll.
func TestFR17AC8_PollSendsEachNewPlanVersionOnce(t *testing.T) {
	w := newMaterialiseWF(t)
	c1, err := w.f.PushFiles(fake.Owner, "main", validPlan("plans/003-auth", "003-auth"))
	if err != nil {
		t.Fatal(err)
	}
	var c2 ports.Commit
	w.at(30*time.Minute, func() {
		c2, err = w.f.PushFiles(fake.Owner, "main", map[string]string{"plans/003-auth/plan.md": "# Pushed\n"})
	})
	var mu sync.Mutex
	var sent []string
	w.env.OnSignalExternalWorkflow(mock.Anything, PlanWorkflowID("p", "003-auth"), "", SignalPlanVersion, mock.Anything).Return(
		func(_, _, _, _ string, arg interface{}) error {
			mu.Lock()
			defer mu.Unlock()
			sent = append(sent, arg.(PlanVersionReport).Commit)
			return nil
		})
	st := &ProjectState{Plans: []core.PlanState{{State: core.StateMaterialiseEscalated, PlanKey: "003-auth", Proposal: "9"}}}
	w.runProjectFrom(st)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(sent, []string{string(c1), string(c2)}) {
		t.Fatalf("versions sent = %v, want %s then %s once each", sent, c1, c2)
	}
}

// failTask is a tracker that cannot create the item for the task key it
// names, while on is set: a run that stops after the earlier tasks.
type failTask struct {
	ports.WorkTracker
	key string
	on  *bool
}

func (f failTask) CreateItem(ctx context.Context, n ports.NewItem, key ports.IdemKey) (ports.ItemRef, error) {
	if *f.on && strings.HasSuffix(string(n.Record.Key), ":task:"+f.key) {
		return "", fmt.Errorf("tracker down for %s", f.key)
	}
	return f.WorkTracker.CreateItem(ctx, n, key)
}

// FR-17 AC5, AC7, AC8, work plan #216 D1 (review R3 of #238): a run
// creates and labels task A, then stops on task B until retries are used
// up, and the plan escalates. The owner removes ready from A to hold it
// back, then merges a fix that adds task C. The rerun, through the plan
// workflow, leaves A unlabelled and labels B and C.
func TestFR17AC8_FixAfterEscalationKeepsAnOwnersHold(t *testing.T) {
	w := newMaterialiseWF(t)
	w.handle(contract.StageMint, minter("003-auth", twoTaskPlan("plans/003-auth", "003-auth")))
	down := true
	w.a.Tracker = failTask{WorkTracker: w.a.Tracker, key: "login-ui", on: &down}
	w.mintAt(time.Minute)
	w.at(20*time.Minute, func() { w.merge(fake.Owner, w.proposal()) })
	var held ports.ItemRef
	w.at(40*time.Minute, func() {
		its := w.loopItems()
		if len(its) != 1 || !slices.Contains(its[0].Markers, ports.MarkerReady) {
			t.Errorf("after the stopped run: loop items %+v, want task A labelled", its)
			return
		}
		held = its[0].Ref
		if err := w.f.SetMarker(fake.Owner, held, ports.MarkerReady, false); err != nil {
			t.Error(err)
		}
		down = false
		files := twoTaskPlan("plans/003-auth", "003-auth")
		files["plans/003-auth/tasks.yaml"] += "  - key: login-docs\n    type: feature\n    title: Document login\n    body: tasks/login-docs.md\n"
		files["plans/003-auth/tasks/login-docs.md"] = "The docs.\n"
		w.fix(fake.Owner, "fix-1", files)
	})
	w.runProject()

	if got := w.planStates(); !slices.Contains(got, core.StateMaterialiseEscalated) || got[len(got)-1] != core.StateMaterialised {
		t.Fatalf("plan states = %v, want escalated, then materialised", got)
	}
	ready := map[string]bool{}
	for _, it := range w.loopItems() {
		ready[string(it.Ref)] = slices.Contains(it.Markers, ports.MarkerReady)
	}
	if len(ready) != 4 || ready[string(held)] {
		t.Fatalf("ready by item = %v: want A (%s) held back", ready, held)
	}
	n := 0
	for _, r := range ready {
		if r {
			n++
		}
	}
	if n != 2 {
		t.Fatalf("labelled items = %d, want B and C", n)
	}
}

// FR-17 AC7, FR-16 AC1, work plan #159 D9, #216 D1 (review R5 of #238): a
// port error after the first task item is a crash, as before: the plan
// reruns with the same attempt and escalates retries_exhausted, the same
// as when the first task fails.
func TestFR17AC7_PortErrorAfterFirstTaskIsACrash(t *testing.T) {
	run := func(key string) ([]int, []string, core.PlanState) {
		w := newMaterialiseWF(t)
		w.handle(contract.StageMint, minter("003-auth", twoTaskPlan("plans/003-auth", "003-auth")))
		down := true
		w.a.Tracker = failTask{WorkTracker: w.a.Tracker, key: key, on: &down}
		runs := w.recordMaterialise(nil)
		w.mintAt(time.Minute)
		w.at(20*time.Minute, func() { w.merge(fake.Owner, w.proposal()) })
		st := w.runProject()
		w.rec.mu.Lock()
		var rules []string
		for _, d := range w.rec.plans {
			rules = append(rules, d.Record.Rule)
		}
		w.rec.mu.Unlock()
		if len(st.Plans) != 1 {
			t.Fatalf("plans = %+v", st.Plans)
		}
		return runs.list(), rules, st.Plans[0]
	}
	// login-api is the first task, login-ui the second (after it).
	firstRuns, firstRules, first := run("login-api")
	laterRuns, laterRules, later := run("login-ui")
	if !slices.Equal(firstRuns, laterRuns) || !slices.Equal(firstRules, laterRules) {
		t.Fatalf("attempts %v vs %v, rules %q vs %q: want the same", firstRuns, laterRuns, firstRules, laterRules)
	}
	if later.State != core.StateMaterialiseEscalated || later.Escalation.Reason != core.ReasonWorkerLost || first.State != later.State || first.Escalation.Reason != later.Escalation.Reason || first.Starts != later.Starts {
		t.Fatalf("plan = %+v, want escalated worker_lost like %+v", later, first)
	}
}
