package workflows

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"go.temporal.io/sdk/activity"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/internal/adapters/fake"
	"github.com/mayusuk/agent-loop/internal/core"
	"github.com/mayusuk/agent-loop/internal/ports"
	"github.com/mayusuk/agent-loop/internal/projection"
)

// PRODUCT-SPEC §11.2, the v0.2 acceptance scenario, on the same harness as
// §11.1: the fake adapter, scripted handlers (the mint handler too, v0.2
// plan D2) and Temporal's test environment.

// payPlan is a second valid plan, with its own task keys.
func payPlan(dir, key string) map[string]string {
	return map[string]string{
		dir + "/plan.md": "# Plan\n",
		dir + "/tasks.yaml": "version: 1\nplan: " + key + "\ntasks:\n" +
			"  - key: pay-api\n    type: feature\n    title: Add payments\n    body: tasks/pay-api.md\n" +
			"  - key: pay-ui\n    type: feature\n    title: Payment screen\n    body: tasks/pay-ui.md\n    depends_on: [pay-api]\n",
		dir + "/tasks/pay-api.md": "The payment endpoint.\n",
		dir + "/tasks/pay-ui.md":  "The payment screen.\n",
	}
}

// mintScenario is the §11.1 harness with the minter on, and the items a
// plan creates running through implement and review with no script each.
func mintScenario(t *testing.T) *scen {
	s := newScenario(t)
	s.a.Stages[contract.StageMint] = StageConfig{Command: []string{"agent-loop-claude", "mint"}, TimeLimit: time.Hour}
	s.a.PlansDir = "plans/"
	s.a.SourceOfTruth = []string{"specs/001.md"}
	s.a.Types = []string{"feature", "bug"}
	s.cfg.MintEnabled = true
	s.handle(contract.StageMint, s.dispatch)
	s.cfg.SupervisorInterval = 24 * time.Hour
	s.env.SetDetachedChildWait(false)
	s.fallback = map[contract.Stage]handler{
		contract.StageImplement: s.impl(),
		contract.StageReview:    s.clean(),
		contract.StageAddress:   s.addr(address{push: true}),
	}
	return s
}

// created lists the loop-created items whose title is in titles.
func (s *scen) created(titles ...string) []ports.ItemRef {
	var out []ports.ItemRef
	for _, it := range s.loopItems() {
		if slices.Contains(titles, it.Title) {
			out = append(out, it.Ref)
		}
	}
	return out
}

// crashTracker kills the worker once: the first time an item is created,
// the call returns errKilled after the item was written, so the activity
// dies with some of the plan's items made and the rest not.
type crashTracker struct {
	ports.WorkTracker
	f              *fake.Fake
	mu             sync.Mutex
	kills, partial int
}

func (c *crashTracker) CreateItem(ctx context.Context, n ports.NewItem, key ports.IdemKey) (ports.ItemRef, error) {
	ref, err := c.WorkTracker.CreateItem(ctx, n, key)
	c.mu.Lock()
	defer c.mu.Unlock()
	if err == nil && c.kills == 0 {
		c.kills++
		for _, it := range c.f.CreatedItems() {
			if it.Author.ID == fake.Loop.ID {
				c.partial++
			}
		}
		return "", errKilled
	}
	return ref, err
}

// lastState is the last state in a decision history, or "" for none.
func lastState(states []core.State) core.State {
	if len(states) == 0 {
		return ""
	}
	return states[len(states)-1]
}

// Step 10: item E is escalated, the owner mints, and nothing is created
// until the owner merges the proposal. The worker is killed during
// materialise and restarted: every item exists once, and the items run to
// merge. A second plan, hand-edited to be invalid, creates nothing and
// escalates; the owner's merged fix restarts materialise on its own and
// the items are created once.
func TestScenario11_2_Step10_MintMaterialiseAndFix(t *testing.T) {
	s := mintScenario(t)
	e := s.newItem("E")
	s.hold(e)
	s.on(e, contract.StageImplement, s.impl())
	s.on(e, contract.StageReview, s.clean())
	s.on("mint-1", contract.StageMint, minter("003-auth", twoTaskPlan("plans/003-auth", "003-auth")))
	s.on("mint-2", contract.StageMint, minter("004-pay", payPlan("plans/004-pay", "004-pay")))

	// The worker is killed once part-way through creating the first
	// plan's items: after the first CreateItem wrote, before the next
	// (FR-17 AC3). The retry must create only what is missing.
	crash := &crashTracker{WorkTracker: s.a.Tracker, f: s.f}
	s.a.Tracker = crash

	// E is escalated by the owner while the gate holds it.
	s.at(30*time.Minute, func() { s.must(s.f.SetMarker(fake.Owner, e, ports.MarkerNeedsOwner, true)) })
	var escalatedAtMint bool
	first := s.mintAt(time.Hour)
	var prop1 ports.ChangeRef
	var beforeMerge, afterMerge int
	s.at(2*time.Hour, func() {
		escalatedAtMint = hasMarker(s.itemState(e), ports.MarkerNeedsOwner) && s.holdsSlot(e) && lastState(s.itemStates(e)) == core.StateEscalated
		prop1 = s.proposal()
		beforeMerge = len(s.loopItems())
	})
	s.at(3*time.Hour, func() { s.merge(fake.Owner, prop1) })

	// The second mint, edited by hand to an invalid task list, then fixed.
	second := s.mintAt(10 * time.Hour)
	var invalidCreated int
	s.at(11*time.Hour, func() {
		var prop2 ports.Change
		for _, p := range s.proposals() {
			if p.Plan == "004-pay" {
				prop2 = p
			}
		}
		if prop2.Ref == "" {
			t.Error("no proposal for 004-pay")
			return
		}
		broken := "version: 1\nplan: 004-pay\ntasks:\n  - key: pay-api\n    type: chore\n    title: Add payments\n    body: tasks/pay-api.md\n"
		_, err := s.f.PushFiles(fake.Owner, prop2.Branch, map[string]string{"plans/004-pay/tasks.yaml": broken})
		s.must(err)
		s.merge(fake.Owner, prop2.Ref)
	})
	s.at(13*time.Hour, func() {
		invalidCreated = len(s.created("Add payments", "Payment screen"))
		afterMerge = len(s.loopItems())
		s.fix(fake.Owner, "fix-pay", payPlan("plans/004-pay", "004-pay"))
	})
	st := s.runProject()
	s.noCredentials()

	first.want(t, "")
	second.want(t, "")
	if !escalatedAtMint {
		t.Error("E was not escalated and holding its slot when the owner minted")
	}
	if beforeMerge != 0 {
		t.Fatalf("%d items exist before the owner merged the proposal", beforeMerge)
	}
	// Some items existed when the worker died, and not all of them.
	if crash.kills != 1 || crash.partial < 1 || crash.partial >= 3 {
		t.Fatalf("kills = %d with %d items existing at the kill; want one kill with some but not all 3 of the first plan's items", crash.kills, crash.partial)
	}
	for _, title := range []string{"Add login", "Login screen", "Add payments", "Payment screen"} {
		if n := len(s.created(title)); n != 1 {
			t.Errorf("item %q created %d times, want once", title, n)
		}
	}
	if n := len(s.loopItems()); n != 6 {
		t.Fatalf("loop items = %d, want 2 plans x (2 tasks + tracking item)", n)
	}
	// The first plan's items run to merge, the dependent one after its
	// dependency.
	for _, ref := range s.created("Add login", "Login screen") {
		if !slices.Contains(s.itemStates(ref), core.StateMerged) {
			t.Errorf("task item %s states %v, want merged", ref, s.itemStates(ref))
		}
	}
	// The invalid list created nothing and escalated; the fix restarted
	// materialise with no second mint or owner command.
	if invalidCreated != 0 || afterMerge != 3 {
		t.Fatalf("after the invalid merge: %d task items of the second plan, %d loop items in all; want 0 and 3", invalidCreated, afterMerge)
	}
	reasons := s.notes.reasons()
	if !slices.Contains(reasons, string(core.ReasonInvalidTaskList)) {
		t.Fatalf("notifications %v, want %s", reasons, core.ReasonInvalidTaskList)
	}
	states := s.planStates()
	want := []core.State{core.StateMinting, core.StatePlanProposed, core.StateMaterialising, core.StateMaterialised, core.StateMinting, core.StatePlanProposed, core.StateMaterialising, core.StateMaterialiseEscalated, core.StateMaterialising, core.StateMaterialised}
	if !slices.Equal(states, want) {
		t.Fatalf("plan states %v, want %v", states, want)
	}
	if len(st.Plans) != 0 {
		t.Fatalf("plans still in the planning state: %+v", st.Plans)
	}
	if !hasMarker(s.itemState(e), ports.MarkerNeedsOwner) || lastState(s.itemStates(e)) != core.StateEscalated {
		t.Errorf("E left escalation on its own: states %v", s.itemStates(e))
	}
}

// Step 11: the profile says review needs capability x. Two hosts, mac
// (agent) and h2 (agent and x), run RunStage from their own queues. Every
// stage but review runs on mac. While h2 is down the review waits: the
// board row shows the queued review with no host, and no healthy host has
// x. When h2 is up, the review runs there, once.
func TestScenario11_2_Step11_CapabilityHosts(t *testing.T) {
	s := newScenario(t)
	s.cfg.Item.StageCaps = map[contract.Stage][]string{contract.StageReview: {"x", "agent"}}
	a := s.newItem("A")
	s.on(a, contract.StageImplement, s.impl())
	s.on(a, contract.StageReview, s.clean())

	// One Activities value plays both hosts, one run at a time (A is the
	// only item): the host name is set per run.
	var runOn sync.Mutex
	onHost := func(name string, ctx context.Context, req StageRequest) (StageReport, error) {
		runOn.Lock()
		defer runOn.Unlock()
		s.a.HostName = name
		return s.a.RunStage(ctx, req)
	}
	ctx := context.Background()
	beat := func(name string, caps ...string) {
		s.must(s.db.UpsertHost(ctx, projection.Host{Name: name, Capabilities: caps, LastSeen: s.env.Now()}))
	}
	beat("mac", "agent")
	h2Up := false
	var mu sync.Mutex
	var queues []string
	var waitSeen string
	s.runHook = func(ctx context.Context, req StageRequest) (StageReport, error) {
		q := activity.GetInfo(ctx).TaskQueue
		mu.Lock()
		queues = append(queues, string(req.Run.Stage)+"@"+q)
		mu.Unlock()
		switch q {
		case ProjectQueue("p", CapabilityQueue(nil)):
			return onHost("mac", ctx, req)
		case ProjectQueue("p", CapabilityQueue([]string{"x", "agent"})):
			if !h2Up {
				// Nobody polls this queue: the stage is queued, not run.
				// The board shows why before h2 comes up.
				rows, err := s.db.Board(ctx, "p", s.env.Now())
				if err != nil {
					t.Errorf("board: %v", err)
				}
				for _, r := range rows {
					if r.Item == string(a) {
						waitSeen = string(r.QueuedStage) + "/" + r.Host
					}
				}
				hosts, _ := s.db.Hosts(ctx)
				for _, h := range hosts {
					if h.Healthy(s.env.Now()) && h.Covers([]string{"x", "agent"}) {
						t.Errorf("host %s is healthy with x while the review waits", h.Name)
					}
				}
				h2Up = true
				beat("h2", "agent", "x")
			}
			return onHost("h2", ctx, req)
		}
		t.Errorf("RunStage on unexpected queue %q", q)
		return StageReport{}, errKilled
	}
	s.runProject()
	s.noCredentials()

	if want := "review/"; waitSeen != want {
		t.Fatalf("board while h2 was down: %q, want %q (the review queued, no host)", waitSeen, want)
	}
	if want := []string{"implement@project/p/cap:agent", "review@project/p/cap:agent+x"}; !slices.Equal(queues, want) {
		t.Fatalf("RunStage queues %v, want %v", queues, want)
	}
	runs, err := s.db.Runs(ctx, "p", string(a))
	s.must(err)
	hosts := map[contract.Stage]string{}
	for _, r := range runs {
		hosts[r.Stage] = r.Host
	}
	if hosts[contract.StageImplement] != "mac" || hosts[contract.StageReview] != "h2" || len(runs) != 2 {
		t.Fatalf("run hosts %v over %d runs, want implement on mac and review on h2", hosts, len(runs))
	}
	if !slices.Contains(s.itemStates(a), core.StateMerged) {
		t.Fatalf("A states %v", s.itemStates(a))
	}
}
