package workflows

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/internal/adapters/fake"
	"github.com/mayusuk/agent-loop/internal/core"
	"github.com/mayusuk/agent-loop/internal/ports"
	"go.temporal.io/sdk/temporal"
)

// threeTaskPlan is a plan whose tasks are listed out of dependency order:
// login-ui needs login-api, which needs the external item ext.
func threeTaskPlan(dir, key, ext string) map[string]string {
	return map[string]string{
		dir + "/plan.md": "# Plan\n",
		dir + "/tasks.yaml": "version: 1\nplan: " + key + "\ntasks:\n" +
			"  - key: login-ui\n    type: feature\n    title: Login screen\n    body: tasks/login-ui.md\n    depends_on: [login-api]\n" +
			"  - key: login-api\n    type: feature\n    title: Add login\n    body: tasks/login-api.md\n    depends_on: [\"#" + ext + "\"]\n" +
			"  - key: fix-typo\n    type: bug\n    title: Fix a typo\n    body: tasks/fix-typo.md\n",
		dir + "/tasks/login-ui.md":  "The screen.\n",
		dir + "/tasks/login-api.md": "The endpoint.\n",
		dir + "/tasks/fix-typo.md":  "The typo.\n",
	}
}

// propose runs a mint that opens a proposal for files and returns it.
func (h *harness) propose(key string, files map[string]string) ports.ChangeRef {
	h.t.Helper()
	rep := h.run(h.mintReq("mint-1"), minter(key, files))
	if rep.Result == nil || rep.Result.Mint == nil {
		h.t.Fatalf("mint = %+v", rep.Result)
	}
	return ports.ChangeRef(rep.Result.Mint.Proposal)
}

func (h *harness) materialise(key string, proposal ports.ChangeRef) (MaterialiseReport, error) {
	return h.a.Materialise(context.Background(), MaterialiseRequest{WorkflowID: PlanWorkflowID("p", key),
		Action: core.Materialise{Key: "k", RunID: "r", PlanKey: key, Proposal: string(proposal), Attempt: 1}})
}

// loopItems are the items the loop identity created.
func (h *harness) loopItems() []fake.CreatedItem {
	var out []fake.CreatedItem
	for _, it := range h.f.CreatedItems() {
		if it.Author.ID == fake.Loop.ID {
			out = append(out, it)
		}
	}
	return out
}

// FR-17 AC2, AC5, INTEGRATION-SPEC §7: each task becomes one item, created
// in dependency order by the loop identity, with its title, its body file
// as written, its type marker, ready and a task record, and one native
// dependency per depends_on entry ("#17" names item 17). The tracking item
// has plan, no type and no ready, and a plan record listing every task.
func TestFR17AC2_MaterialiseCreatesTasksAndTracking(t *testing.T) {
	h := mintHarness(t)
	ext, err := h.f.NewItem(fake.Owner, "Existing", "")
	if err != nil {
		t.Fatal(err)
	}
	prop := h.propose("003-auth", threeTaskPlan("plans/003-auth", "003-auth", string(ext)))
	if err := h.f.MergeChange(fake.Owner, prop); err != nil {
		t.Fatal(err)
	}
	rep, err := h.materialise("003-auth", prop)
	if err != nil || rep.Outcome != contract.OutcomeDone {
		t.Fatalf("materialise = %+v, %v", rep, err)
	}
	items := h.loopItems()
	if len(items) != 4 {
		t.Fatalf("loop items = %+v, want 3 tasks and the tracking item", items)
	}
	byTask := map[string]fake.CreatedItem{}
	var order []string
	for _, it := range items[:3] {
		var r contract.Record
		if err := json.Unmarshal(it.Record.Data, &r); err != nil || r.Type != contract.RecordTask || r.Plan != "003-auth" {
			t.Fatalf("record of %s = %s, %v", it.Ref, it.Record.Data, err)
		}
		byTask[r.Task] = it
		order = append(order, r.Task)
	}
	if !slices.Equal(order, []string{"login-api", "login-ui", "fix-typo"}) {
		t.Fatalf("creation order = %v, want dependencies first", order)
	}
	api, ui, bug := byTask["login-api"], byTask["login-ui"], byTask["fix-typo"]
	if api.Title != "Add login" || api.Body != "The endpoint.\n" {
		t.Fatalf("login-api title %q body %q", api.Title, api.Body)
	}
	if !slices.Equal(api.Markers, []ports.Marker{ports.MarkerReady, ports.MarkerTypeFeature}) ||
		!slices.Equal(bug.Markers, []ports.Marker{ports.MarkerReady, ports.MarkerTypeBug}) {
		t.Fatalf("markers: api %v, bug %v", api.Markers, bug.Markers)
	}
	if !slices.Equal(api.Deps, []ports.ItemRef{ext}) || !slices.Equal(ui.Deps, []ports.ItemRef{api.Ref}) || len(bug.Deps) != 0 {
		t.Fatalf("deps: api %v, ui %v, bug %v", api.Deps, ui.Deps, bug.Deps)
	}
	tr := items[3]
	if !slices.Equal(tr.Markers, []ports.Marker{ports.MarkerPlan}) || tr.Title != "Plan 003-auth" {
		t.Fatalf("tracking item = %+v", tr)
	}
	var pr contract.Record
	if err := json.Unmarshal(tr.Record.Data, &pr); err != nil || pr.Type != contract.RecordPlan || len(pr.Tasks) != 3 ||
		pr.Tasks[0] != (contract.PlanTaskLink{Task: "login-ui", Item: string(ui.Ref)}) {
		t.Fatalf("plan record = %s, %v", tr.Record.Data, err)
	}
	if rep.Tracking != string(tr.Ref) || !slices.Equal(rep.Items, []string{string(ui.Ref), string(api.Ref), string(bug.Ref)}) {
		t.Fatalf("report = %+v", rep)
	}
	// FR-17 AC2: the supervisor never picks the tracking item.
	cands, err := h.a.Candidates(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	pick := core.Pick("p", cands, core.ProjectView{}, core.PickPolicy{WIP: 10, Types: []string{"feature", "bug"}})
	if slices.Contains(pick.Picks, string(tr.Ref)) || len(pick.Picks) == 0 {
		t.Fatalf("picks = %v", pick.Picks)
	}
}

// FR-17 AC3, NFR-2: a run killed after a write landed, and a later run,
// find the items by their task records: every item exists once.
func TestFR17AC3_MaterialiseRerunCreatesEachItemOnce(t *testing.T) {
	for _, m := range []string{"CreateItem", "AddDependency", "SetMarker"} {
		t.Run(m, func(t *testing.T) {
			h := mintHarness(t)
			ext, _ := h.f.NewItem(fake.Owner, "Existing", "")
			prop := h.propose("003-auth", threeTaskPlan("plans/003-auth", "003-auth", string(ext)))
			if err := h.f.MergeChange(fake.Owner, prop); err != nil {
				t.Fatal(err)
			}
			// One try, so the kill ends the run instead of being retried.
			h.a.Retries = 1
			h.f.KillAt(m, fake.AfterWrite)
			if _, err := h.materialise("003-auth", prop); !errors.Is(err, fake.ErrKilled) {
				t.Fatalf("killed run err = %v", err)
			}
			h.a.Retries = 0
			first, err := h.materialise("003-auth", prop)
			if err != nil || first.Outcome != contract.OutcomeDone {
				t.Fatalf("rerun = %+v, %v", first, err)
			}
			again, err := h.materialise("003-auth", prop)
			if err != nil || !slices.Equal(again.Items, first.Items) || again.Tracking != first.Tracking {
				t.Fatalf("third run = %+v, %v; want %+v", again, err, first)
			}
			if n := len(h.loopItems()); n != 4 {
				t.Fatalf("loop items = %d, want 4", n)
			}
		})
	}
}

// FR-17 AC6: an invalid list creates nothing and names its problems.
func TestFR17AC6_InvalidListCreatesNothing(t *testing.T) {
	h := mintHarness(t)
	prop := h.propose("003-auth", validPlan("plans/003-auth", "003-auth"))
	if err := h.f.MergeChange(fake.Owner, prop); err != nil {
		t.Fatal(err)
	}
	// The owner's later merge breaks the list: an unknown type and a
	// dependency on an item that doesn't exist.
	bad := map[string]string{"plans/003-auth/tasks.yaml": "version: 1\nplan: 003-auth\ntasks:\n  - key: a\n    type: chore\n    title: A\n    body: tasks/login-api.md\n    depends_on: [\"#9999\"]\n"}
	h.mergeFix(fake.Owner, "fix-1", bad)
	rep, err := h.materialise("003-auth", prop)
	if err != nil || !rep.Invalid || rep.Outcome != contract.OutcomeFailed {
		t.Fatalf("report = %+v, %v", rep, err)
	}
	if !strings.Contains(rep.Reason, "2 problem(s)") || !strings.Contains(rep.Reason, "chore") || !strings.Contains(rep.Reason, "9999") {
		t.Fatalf("reason = %q", rep.Reason)
	}
	if n := len(h.loopItems()); n != 0 {
		t.Fatalf("loop items = %d, want none", n)
	}
	// A missing tasks.yaml is invalid too.
	if _, err := h.f.RemoveFiles(fake.Owner, "fix-2", "plans/003-auth/tasks.yaml"); err != nil {
		t.Fatal(err)
	}
	h.mergeFix(fake.Owner, "fix-2", nil)
	rep, err = h.materialise("003-auth", prop)
	if err != nil || !rep.Invalid || !strings.Contains(rep.Reason, "tasks.yaml is missing") {
		t.Fatalf("report = %+v, %v", rep, err)
	}
}

// mergeFix pushes files on branch as the owner, opens a change and merges
// it as by.
func (h *harness) mergeFix(by ports.Actor, branch string, files map[string]string) ports.ChangeRef {
	h.t.Helper()
	if files != nil {
		if _, err := h.f.PushFiles(fake.Owner, branch, files); err != nil {
			h.t.Fatal(err)
		}
	}
	ref, err := h.f.OpenChange(fake.Owner, "", branch)
	if err != nil {
		h.t.Fatal(err)
	}
	if err := h.f.MergeChange(by, ref); err != nil {
		h.t.Fatal(err)
	}
	return ref
}

// FR-17 AC1, AC4, AC8: materialise reads only a plan whose latest change an
// owner merged. A proposal merged by the loop, a fix merged by another
// account, or a direct push is not approved and creates nothing; a plan
// that never reached the base (an open proposal) fails.
func TestFR17AC8_OnlyAnOwnerMergedPlanIsRead(t *testing.T) {
	t.Run("proposal merged by the loop", func(t *testing.T) {
		h := mintHarness(t)
		prop := h.propose("003-auth", validPlan("plans/003-auth", "003-auth"))
		if err := h.f.MergeChange(fake.Loop, prop); err != nil {
			t.Fatal(err)
		}
		rep, err := h.materialise("003-auth", prop)
		if err != nil || rep.NotApproved != string(prop) || rep.Commit == "" {
			t.Fatalf("report = %+v, %v", rep, err)
		}
		if n := len(h.loopItems()); n != 0 {
			t.Fatalf("loop items = %d", n)
		}
	})
	t.Run("fix merged by another account", func(t *testing.T) {
		h := mintHarness(t)
		prop := h.propose("003-auth", validPlan("plans/003-auth", "003-auth"))
		if err := h.f.MergeChange(fake.Owner, prop); err != nil {
			t.Fatal(err)
		}
		other := ports.Actor{ID: "777", Login: "someone", Kind: ports.ActorHuman}
		if err := h.f.AddAdmin(other); err != nil {
			t.Fatal(err)
		}
		fix := h.mergeFix(other, "fix-1", map[string]string{"plans/003-auth/plan.md": "# Changed\n"})
		rep, err := h.materialise("003-auth", prop)
		if err != nil || rep.NotApproved != string(fix) {
			t.Fatalf("report = %+v, %v", rep, err)
		}
	})
	t.Run("direct push", func(t *testing.T) {
		h := mintHarness(t)
		prop := h.propose("003-auth", validPlan("plans/003-auth", "003-auth"))
		if err := h.f.MergeChange(fake.Owner, prop); err != nil {
			t.Fatal(err)
		}
		c, err := h.f.PushFiles(fake.Owner, "main", map[string]string{"plans/003-auth/plan.md": "# Pushed\n"})
		if err != nil {
			t.Fatal(err)
		}
		rep, err := h.materialise("003-auth", prop)
		if err != nil || rep.NotApproved != string(c) {
			t.Fatalf("report = %+v, %v", rep, err)
		}
	})
	t.Run("open proposal", func(t *testing.T) {
		h := mintHarness(t)
		prop := h.propose("003-auth", validPlan("plans/003-auth", "003-auth"))
		rep, err := h.materialise("003-auth", prop)
		if err != nil || rep.Outcome != contract.OutcomeFailed || rep.Invalid || rep.NotApproved != "" {
			t.Fatalf("report = %+v, %v", rep, err)
		}
		if n := len(h.loopItems()); n != 0 {
			t.Fatalf("loop items = %d", n)
		}
	})
}

// FR-17 AC8, AC3: after an owner's fix adds a task, a run creates only the
// new task; items already created keep their keys and aren't duplicated.
func TestFR17AC8_FixCreatesOnlyMissingItems(t *testing.T) {
	h := mintHarness(t)
	prop := h.propose("003-auth", validPlan("plans/003-auth", "003-auth"))
	if err := h.f.MergeChange(fake.Owner, prop); err != nil {
		t.Fatal(err)
	}
	// The first run creates login-api and is lost before the tracking item.
	// One try, so the kill ends the run instead of being retried.
	h.a.Retries = 1
	h.f.KillAt("SetMarker", fake.AfterWrite)
	if _, err := h.materialise("003-auth", prop); !errors.Is(err, fake.ErrKilled) {
		t.Fatalf("killed run err = %v", err)
	}
	h.a.Retries = 0
	if n := len(h.loopItems()); n != 1 {
		t.Fatalf("loop items after the killed run = %d, want 1", n)
	}
	api := h.loopItems()[0].Ref
	h.mergeFix(fake.Owner, "fix-1", map[string]string{
		"plans/003-auth/tasks.yaml":      "version: 1\nplan: 003-auth\ntasks:\n  - key: login-api\n    type: feature\n    title: Add login\n    body: tasks/login-api.md\n  - key: logout\n    type: feature\n    title: Logout\n    body: tasks/logout.md\n",
		"plans/003-auth/tasks/logout.md": "Log out.\n",
	})
	rep, err := h.materialise("003-auth", prop)
	if err != nil || rep.Outcome != contract.OutcomeDone || len(rep.Items) != 2 || rep.Items[0] != string(api) {
		t.Fatalf("report = %+v, %v", rep, err)
	}
	if n := len(h.loopItems()); n != 3 {
		t.Fatalf("loop items = %d, want two tasks and the tracking item", n)
	}
}

func TestDependencyOrderKeepsFileOrder(t *testing.T) {
	tasks := []contract.Task{{Key: "c", DependsOn: []string{"b"}}, {Key: "a"}, {Key: "b", DependsOn: []string{"a", "#4"}}, {Key: "d"}}
	var got []string
	for _, t := range dependencyOrder(tasks) {
		got = append(got, t.Key)
	}
	if !slices.Equal(got, []string{"a", "b", "c", "d"}) {
		t.Fatalf("order = %v", got)
	}
}

// twoTasks is a tasks.yaml with login-api and logout; logout depends on
// deps.
func twoTasks(deps string) map[string]string {
	return map[string]string{
		"plans/003-auth/tasks.yaml": "version: 1\nplan: 003-auth\ntasks:\n" +
			"  - key: logout\n    type: feature\n    title: Logout\n    body: tasks/logout.md\n" +
			"  - key: login-api\n    type: feature\n    title: Add login\n    body: tasks/login-api.md\n    depends_on: [" + deps + "]\n",
		"plans/003-auth/tasks/logout.md": "Log out.\n",
	}
}

// FR-17 AC5, AC8, work plan #159 D13, review R3, R4: an item an earlier
// run finished is left as it is by a later run. The loop claimed it
// (ready removed, in-progress set), then the owner's fix gave its task a
// new dependency: the rerun adds no dependency and doesn't put ready back.
// A closed item is left alone the same way.
func TestFR17AC8_FixLeavesFinishedItemsAlone(t *testing.T) {
	for _, closed := range []bool{false, true} {
		h := mintHarness(t)
		prop := h.propose("003-auth", validPlan("plans/003-auth", "003-auth"))
		if err := h.f.MergeChange(fake.Owner, prop); err != nil {
			t.Fatal(err)
		}
		// The first run finishes login-api (ready set), then is lost before
		// the tracking item.
		h.a.Retries = 1
		h.f.KillAt("SetMarker", fake.AfterWrite)
		if _, err := h.materialise("003-auth", prop); !errors.Is(err, fake.ErrKilled) {
			t.Fatalf("killed run err = %v", err)
		}
		h.a.Retries = 0
		api := h.loopItems()[0].Ref
		if closed {
			if err := h.f.CloseItem(fake.Owner, api, ports.CloseCompleted); err != nil {
				t.Fatal(err)
			}
		} else {
			if err := h.f.SetMarker(fake.Loop, api, ports.MarkerReady, false); err != nil {
				t.Fatal(err)
			}
			if err := h.f.SetMarker(fake.Loop, api, ports.MarkerInProgress, true); err != nil {
				t.Fatal(err)
			}
		}
		before := h.created(api)
		h.mergeFix(fake.Owner, "fix-1", twoTasks("logout"))
		rep, err := h.materialise("003-auth", prop)
		if err != nil || rep.Outcome != contract.OutcomeDone || len(rep.Items) != 2 || rep.Items[1] != string(api) {
			t.Fatalf("closed %v: report = %+v, %v", closed, rep, err)
		}
		it := h.created(api)
		if len(it.Deps) != 0 || !slices.Equal(it.Markers, before.Markers) {
			t.Fatalf("closed %v: the finished item changed: deps %v, markers %v, before %v", closed, it.Deps, it.Markers, before.Markers)
		}
		if !closed && slices.Contains(it.Markers, ports.MarkerReady) {
			t.Fatalf("ready put back on a claimed item: %v", it.Markers)
		}
	}
}

// FR-17 AC3, AC8, work plan #159 D6, D13: an item a lost run created but
// didn't finish (only its type marker) is finished by the next run from
// the list it reads, the owner's fix included: its dependencies, then
// ready.
func TestFR17AC8_FixFinishesAnUnfinishedItem(t *testing.T) {
	h := mintHarness(t)
	prop := h.propose("003-auth", validPlan("plans/003-auth", "003-auth"))
	if err := h.f.MergeChange(fake.Owner, prop); err != nil {
		t.Fatal(err)
	}
	h.a.Retries = 1
	h.f.KillAt("SetMarker", fake.BeforeWrite)
	if _, err := h.materialise("003-auth", prop); !errors.Is(err, fake.ErrKilled) {
		t.Fatalf("killed run err = %v", err)
	}
	h.a.Retries = 0
	api := h.loopItems()[0].Ref
	if it := h.created(api); slices.Contains(it.Markers, ports.MarkerReady) {
		t.Fatalf("killed before ready, markers %v", it.Markers)
	}
	h.mergeFix(fake.Owner, "fix-1", twoTasks("logout"))
	rep, err := h.materialise("003-auth", prop)
	if err != nil || rep.Outcome != contract.OutcomeDone {
		t.Fatalf("report = %+v, %v", rep, err)
	}
	it, logout := h.created(api), h.created(ports.ItemRef(rep.Items[0]))
	if !slices.Equal(it.Deps, []ports.ItemRef{logout.Ref}) || !slices.Contains(it.Markers, ports.MarkerReady) {
		t.Fatalf("unfinished item: deps %v, markers %v", it.Deps, it.Markers)
	}
}

// FR-17 AC5, AC8, work plan #216 D1 (review R7 of #209): the owner removes
// ready from an unclaimed task item to hold it back; a rerun after the
// owner's fix, given the items the first run finished (its Labelled), leaves
// ready off it and sets ready on the task the fix added.
func TestFR17AC8_FixKeepsAnOwnersHoldOnAnUnclaimedItem(t *testing.T) {
	h := mintHarness(t)
	prop := h.propose("003-auth", validPlan("plans/003-auth", "003-auth"))
	if err := h.f.MergeChange(fake.Owner, prop); err != nil {
		t.Fatal(err)
	}
	first, err := h.materialise("003-auth", prop)
	if err != nil || first.Outcome != contract.OutcomeDone {
		t.Fatalf("first = %+v, %v", first, err)
	}
	held := ports.ItemRef(first.Items[0])
	if err := h.f.SetMarker(fake.Owner, held, ports.MarkerReady, false); err != nil {
		t.Fatal(err)
	}
	h.mergeFix(fake.Owner, "fix-1", twoTasks("logout"))
	rep, err := h.a.Materialise(context.Background(), MaterialiseRequest{WorkflowID: PlanWorkflowID("p", "003-auth"),
		Action: core.Materialise{Key: "k", RunID: "r2", PlanKey: "003-auth", Proposal: string(prop), Attempt: 1}, Done: first.Labelled})
	if err != nil || rep.Outcome != contract.OutcomeDone {
		t.Fatalf("rerun = %+v, %v", rep, err)
	}
	if it := h.created(held); slices.Contains(it.Markers, ports.MarkerReady) {
		t.Fatalf("ready put back on a held item: %v", it.Markers)
	}
	if it := h.created(ports.ItemRef(rep.Items[0])); !slices.Contains(it.Markers, ports.MarkerReady) {
		t.Fatalf("new item has no ready: %v", it.Markers)
	}
}

// created is one created item by ref.
func (h *harness) created(ref ports.ItemRef) fake.CreatedItem {
	h.t.Helper()
	for _, it := range h.f.CreatedItems() {
		if it.Ref == ref {
			return it
		}
	}
	h.t.Fatalf("no item %s", ref)
	return fake.CreatedItem{}
}

// FR-17 AC8, work plan #159 D2, D4: PlanVersion reads the plan's latest
// version for the plan workflow: not found before the plan is on the base;
// the merge an owner made, as an owner's fix; and a change pushed straight
// to the base, which has no merger and names its commit.
func TestFR17AC8_PlanVersionNamesTheMerge(t *testing.T) {
	h := mintHarness(t)
	if v, err := h.a.PlanVersion(context.Background(), "003-auth"); err != nil || v.Found || v.Fix != nil {
		t.Fatalf("before the plan: %+v, %v", v, err)
	}
	prop := h.propose("003-auth", validPlan("plans/003-auth", "003-auth"))
	if err := h.f.MergeChange(fake.Owner, prop); err != nil {
		t.Fatal(err)
	}
	v, err := h.a.PlanVersion(context.Background(), "003-auth")
	if err != nil || !v.Found || v.Change != string(prop) || v.Fix == nil || v.Fix.By != core.RoleOwner || v.Fix.Change != string(prop) {
		t.Fatalf("after the owner's merge: %+v, %v", v, err)
	}
	c, err := h.f.PushFiles(fake.Owner, "main", map[string]string{"plans/003-auth/plan.md": "# Pushed\n"})
	if err != nil {
		t.Fatal(err)
	}
	v, err = h.a.PlanVersion(context.Background(), "003-auth")
	if err != nil || v.Commit != string(c) || v.Change != "" || v.Fix.By != core.RoleOther || v.Fix.Change != string(c) {
		t.Fatalf("after a direct push: %+v, %v", v, err)
	}
}

// FR-17 AC7, work plan #216 D1: a run that stops part-way returns its error
// again, with the task items it finished in the details, so the plan can
// leave them as they are on a rerun.
func TestFR17AC7_StoppedRunReportsTheItemsItFinished(t *testing.T) {
	h := mintHarness(t)
	prop := h.propose("003-auth", twoTaskPlan("plans/003-auth", "003-auth"))
	if err := h.f.MergeChange(fake.Owner, prop); err != nil {
		t.Fatal(err)
	}
	down := true
	h.a.Tracker = failTask{WorkTracker: h.a.Tracker, key: "login-ui", on: &down}
	_, err := h.a.Materialise(context.Background(), MaterialiseRequest{WorkflowID: PlanWorkflowID("p", "003-auth"),
		Action: core.Materialise{Key: "k", RunID: "r1", PlanKey: "003-auth", Proposal: string(prop), Attempt: 1}})
	var ae *temporal.ApplicationError
	var done []string
	if !errors.As(err, &ae) || ae.Type() != LabelledErrorType || ae.Details(&done) != nil || len(done) != 1 {
		t.Fatalf("err = %v, want the error again, with one finished item in its details", err)
	}
	if it := h.created(ports.ItemRef(done[0])); !slices.Contains(it.Markers, ports.MarkerReady) {
		t.Fatalf("reported item %v has no ready", it.Markers)
	}
	down = false
	rep, err := h.a.Materialise(context.Background(), MaterialiseRequest{WorkflowID: PlanWorkflowID("p", "003-auth"),
		Action: core.Materialise{Key: "k", RunID: "r2", PlanKey: "003-auth", Proposal: string(prop), Attempt: 2}})
	if err != nil || rep.Outcome != contract.OutcomeDone || len(rep.Labelled) != 2 {
		t.Fatalf("rerun = %+v, %v", rep, err)
	}
}
