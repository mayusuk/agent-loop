package workflows

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/internal/adapters/fake"
	"github.com/mayusuk/agent-loop/internal/core"
	"github.com/mayusuk/agent-loop/internal/ports"
)

// mintHarness is the harness with a mint stage and the mint settings.
func mintHarness(t *testing.T) *harness {
	t.Helper()
	h := newHarness(t)
	h.a.Stages[contract.StageMint] = StageConfig{Command: []string{"agent-loop-claude", "mint"}, TimeLimit: time.Hour}
	h.a.PlansDir = "plans/"
	h.a.SourceOfTruth = []string{"specs/001.md", "specs/002.md"}
	h.a.Types = []string{"feature", "bug"}
	return h
}

// mintReq is a mint run for mintID.
func (h *harness) mintReq(mintID string) StageRequest {
	runN++
	return StageRequest{WorkflowID: "mint/p", MintID: mintID,
		Run: core.RunStage{RunID: fmt.Sprintf("mint/p#%s:mint:1:%d", mintID, runN), Stage: contract.StageMint, Attempt: 1}}
}

// pushFiles pushes files to branch as the coder and records the new head.
func (h *harness) pushFiles(as ports.Actor, branch string, files map[string]string) ports.Commit {
	h.t.Helper()
	c, err := h.f.PushFiles(as, branch, files)
	if err != nil {
		h.t.Fatalf("push %s: %v", branch, err)
	}
	h.mu.Lock()
	h.heads[branch] = c
	h.mu.Unlock()
	return c
}

// validPlan is a plan directory for key with one task.
func validPlan(dir, key string) map[string]string {
	return map[string]string{
		dir + "/plan.md":            "# Plan\n",
		dir + "/tasks.yaml":         "version: 1\nplan: " + key + "\ntasks:\n  - key: login-api\n    type: feature\n    title: Add login\n    body: tasks/login-api.md\n    depends_on: []\n",
		dir + "/tasks/login-api.md": "Do it.\n",
	}
}

// minter pushes files on the input's plan branch and returns done for key.
func minter(key string, files map[string]string) handler {
	return func(h *harness, in contract.Input, out string) string {
		head := h.pushFiles(fake.Coder, in.Workspace.Branch, files)
		write(h.t, out, "proposal.md", "The proposal.")
		return resultJSON(in, "done", map[string]any{"plan_key": key, "head": head,
			"proposal": map[string]any{"title": "Plan: " + key, "body_file": "proposal.md"}})
	}
}

func (h *harness) proposals() []ports.Change {
	h.t.Helper()
	ps, err := h.f.Host().Proposals(context.Background())
	if err != nil {
		h.t.Fatal(err)
	}
	return ps
}

// TestFR9AC3_MintOpensOneLabelledProposal: a valid mint opens one
// proposal on the plan branch, labelled plan_proposal, and creates no work
// item. The coder opens it and the loop labels it (FR-13 AC4).
func TestFR9AC3_MintOpensOneLabelledProposal(t *testing.T) {
	h := mintHarness(t)
	rep := h.run(h.mintReq("mint-1"), minter("003-auth", validPlan("plans/003-auth", "003-auth")))
	if rep.Result == nil || rep.Result.Outcome != contract.OutcomeDone || rep.Result.Mint == nil || rep.Result.Mint.PlanKey != "003-auth" {
		t.Fatalf("result = %+v", rep.Result)
	}
	ps := h.proposals()
	if len(ps) != 1 {
		t.Fatalf("proposals = %+v, want one", ps)
	}
	p := ps[0]
	if string(p.Ref) != rep.Result.Mint.Proposal || p.Plan != "003-auth" || p.Branch != "agent/plan/mint-1" || p.Base != "main" ||
		p.Item != "" || p.State != ports.ChangeStateOpen || !slices.Contains(p.Markers, ports.MarkerPlanProposal) {
		t.Fatalf("proposal = %+v", p)
	}
	if p.Author.ID != fake.Coder.ID {
		t.Errorf("proposal author = %+v, want the coder", p.Author)
	}
	if by, ok := h.f.LabelledBy(p.Ref, ports.MarkerPlanProposal); !ok || by.ID != fake.Loop.ID {
		t.Errorf("plan_proposal labelled by %+v (%v), want the loop identity", by, ok)
	}
	if cs, err := h.f.Tracker().Candidates(context.Background()); err != nil || len(cs) != 0 {
		t.Errorf("tracker items after a mint = %+v, %v; want none", cs, err)
	}
}

// TestFR9AC3_MintRerunFindsTheProposal: a rerun of the same mint runs no
// handler and returns the same proposal; a write lost after it landed is
// found by its key, so there is still one proposal.
func TestFR9AC3_MintRerunFindsTheProposal(t *testing.T) {
	h := mintHarness(t)
	h.f.KillAt("OpenChange", fake.AfterWrite)
	h.f.KillAt("SetLabel", fake.AfterWrite)
	first := h.run(h.mintReq("mint-1"), minter("p1", validPlan("plans/p1", "p1")))
	if first.Result.Outcome != contract.OutcomeDone {
		t.Fatalf("first = %+v", first.Result)
	}
	again := h.run(h.mintReq("mint-1"), nil) // a handler run fails the test
	if again.Result.Outcome != contract.OutcomeDone || again.Result.Mint == nil || *again.Result.Mint != *first.Result.Mint {
		t.Fatalf("rerun = %+v, want %+v", again.Result, first.Result.Mint)
	}
	if ps := h.proposals(); len(ps) != 1 || !slices.Contains(ps[0].Markers, ports.MarkerPlanProposal) {
		t.Fatalf("proposals = %+v, want one labelled", ps)
	}
	if len(h.runs) != 1 {
		t.Fatalf("handler runs = %d, want 1", len(h.runs))
	}
}

// TestFR9AC7_MintBranchChecks: a branch that touches a path outside the
// plan, a plan key the base branch already has, an invalid task list, a
// missing plan.md or tasks.yaml, or a done.head that isn't the remote head
// is failed, and nothing is opened (FR-18 AC3).
func TestFR9AC7_MintBranchChecks(t *testing.T) {
	plan := func(edit func(map[string]string)) map[string]string {
		fs := validPlan("plans/p1", "p1")
		edit(fs)
		return fs
	}
	for _, tc := range []struct {
		name  string
		setup func(h *harness)
		files map[string]string
		head  string // overrides done.head
		want  string
	}{
		{name: "outside", files: plan(func(fs map[string]string) { fs["README.md"] = "x\n" }), want: "outside plans/p1/: README.md"},
		{name: "sibling", files: plan(func(fs map[string]string) { fs["plans/p1x/plan.md"] = "x\n" }), want: "outside plans/p1/"},
		{name: "reused key", setup: func(h *harness) {
			h.pushFiles(fake.Owner, "main", map[string]string{"plans/p1/plan.md": "old\n"})
		}, files: validPlan("plans/p1", "p1"), want: `plan key "p1" is taken`},
		{name: "bad type", files: plan(func(fs map[string]string) {
			fs["plans/p1/tasks.yaml"] = strings.Replace(fs["plans/p1/tasks.yaml"], "type: feature", "type: chore", 1)
		}), want: "tasks.yaml is invalid"},
		{name: "plan name", files: plan(func(fs map[string]string) {
			fs["plans/p1/tasks.yaml"] = strings.Replace(fs["plans/p1/tasks.yaml"], "plan: p1", "plan: p2", 1)
		}), want: "tasks.yaml is invalid"},
		{name: "missing body", files: plan(func(fs map[string]string) { delete(fs, "plans/p1/tasks/login-api.md") }), want: "tasks.yaml is invalid"},
		{name: "missing item", files: plan(func(fs map[string]string) {
			fs["plans/p1/tasks.yaml"] = strings.Replace(fs["plans/p1/tasks.yaml"], "depends_on: []", `depends_on: ["#9999"]`, 1)
		}), want: `item "#9999" does not exist`},
		{name: "no plan.md", files: plan(func(fs map[string]string) { delete(fs, "plans/p1/plan.md") }), want: "plan.md is missing"},
		{name: "no tasks.yaml", files: plan(func(fs map[string]string) { delete(fs, "plans/p1/tasks.yaml") }), want: "tasks.yaml is missing"},
		{name: "head", files: validPlan("plans/p1", "p1"), head: strings.Repeat("a", 40), want: "not the remote head"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := mintHarness(t)
			if tc.setup != nil {
				tc.setup(h)
			}
			hd := minter("p1", tc.files)
			if tc.head != "" {
				inner := hd
				hd = func(h *harness, in contract.Input, out string) string {
					var m map[string]any
					json.Unmarshal([]byte(inner(h, in, out)), &m)
					m["done"].(map[string]any)["head"] = tc.head
					b, _ := json.Marshal(m)
					return string(b)
				}
			}
			rep := h.run(h.mintReq("mint-1"), hd)
			if rep.Result.Outcome != contract.OutcomeFailed || !strings.Contains(rep.Result.Reason, tc.want) {
				t.Fatalf("result = %+v, want failed with %q", rep.Result, tc.want)
			}
			if ps := h.proposals(); len(ps) != 0 {
				t.Fatalf("proposals = %+v, want none", ps)
			}
		})
	}
}

// TestFR9AC7_MintTaskListChecksExternalItemsAndPlansDir: an external
// depends_on ref "#<n>" that names an existing item passes, and the plan
// directory follows the profile's plans_dir.
func TestFR9AC7_MintTaskListChecksExternalItemsAndPlansDir(t *testing.T) {
	h := mintHarness(t)
	h.a.PlansDir = "docs/plans"
	item := h.item()
	files := validPlan("docs/plans/p1", "p1")
	files["docs/plans/p1/tasks.yaml"] = strings.Replace(files["docs/plans/p1/tasks.yaml"], "depends_on: []", `depends_on: ["#`+string(item)+`"]`, 1)
	rep := h.run(h.mintReq("mint-1"), minter("p1", files))
	if rep.Result.Outcome != contract.OutcomeDone {
		t.Fatalf("result = %+v", rep.Result)
	}
	if in := h.ins[0]; in.Mint == nil || in.Mint.PlansDir != "docs/plans/" {
		t.Fatalf("mint input = %+v", in.Mint)
	}
}

// TestFR9AC5_CompleteOpensNothing: a complete mint is reported as complete
// and opens no proposal.
func TestFR9AC5_CompleteOpensNothing(t *testing.T) {
	h := mintHarness(t)
	rep := h.run(h.mintReq("mint-1"), func(h *harness, in contract.Input, out string) string {
		return resultJSON(in, "complete", map[string]any{})
	})
	if rep.Result.Outcome != contract.OutcomeComplete || rep.Result.Mint != nil {
		t.Fatalf("result = %+v", rep.Result)
	}
	if ps := h.proposals(); len(ps) != 0 {
		t.Fatalf("proposals = %+v, want none", ps)
	}
}

// TestINT4_MintInputAndCredentials: the mint input matches the schema,
// names the plan branch, the provisional key, source_of_truth and
// plans_dir, and the run gets coder read and push tokens and the coder's
// git identity (INTEGRATION-SPEC §3.4, §4.2, TECHNICAL-SPEC §7.2).
func TestINT4_MintInputAndCredentials(t *testing.T) {
	h := mintHarness(t)
	h.run(h.mintReq("mint-3"), minter("p1", validPlan("plans/p1", "p1")))
	data, err := os.ReadFile(h.runs[0].InputPath)
	if err != nil {
		t.Fatal(err)
	}
	v, err := jsonschema.UnmarshalJSON(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	if err := inputSchema(t).Validate(v); err != nil {
		t.Fatalf("input.json doesn't match the schema: %v\n%s", err, data)
	}
	in := h.ins[0]
	if in.Stage != contract.StageMint || in.Identity != "coder" || in.Workspace.Branch != "agent/plan/mint-3" || in.Change != nil ||
		in.Mint == nil || in.Mint.PlanKey != "mint-3" || in.Mint.PlansDir != "plans/" || !slices.Equal(in.Mint.SourceOfTruth, []string{"specs/001.md", "specs/002.md"}) ||
		in.Item.Ref != "mint-3" || in.Item.Type != "plan" {
		t.Fatalf("input = %+v, mint %+v", in, in.Mint)
	}
	rs := h.runs[0]
	if rs.Push == nil || rs.Read == nil || rs.Author.Name != "coder" {
		t.Fatalf("run spec: push %v read %v author %+v", rs.Push != nil, rs.Read != nil, rs.Author)
	}
	if ids := h.sec.identities(); ids[ports.IdentityCoder] != 2 || len(ids) != 1 {
		t.Fatalf("tokens issued = %v, want two coder tokens only", ids)
	}
	if live := h.sec.live(); len(live) != 0 {
		t.Fatalf("live tokens after the run = %d", len(live))
	}
	if len(h.coder) != 1 || h.coder[0] != h.runs[0].RunID {
		t.Fatalf("coder runs = %q, want the mint run", h.coder)
	}
}

// TestNFR2AC1_MintRunNeedsItsID: a mint run without a mint-<n> ID is
// refused before anything runs.
func TestNFR2AC1_MintRunNeedsItsID(t *testing.T) {
	h := mintHarness(t)
	for _, id := range []string{"", "mint-0", "plan-1", "mint-x"} {
		req := h.mintReq("mint-1")
		req.MintID = id
		if _, err := h.a.RunStage(context.Background(), req); err == nil {
			t.Errorf("MintID %q: no error", id)
		}
	}
	if len(h.runs) != 0 {
		t.Fatalf("a handler ran")
	}
}

// TestPlanD6_NextMintIDCountsEveryProposal: mint-<n> is one more than the
// highest proposal number, open or closed; an item's change doesn't count.
func TestPlanD6_NextMintIDCountsEveryProposal(t *testing.T) {
	h := mintHarness(t)
	ctx := context.Background()
	if id, err := h.a.NextMintID(ctx); err != nil || id != "mint-1" {
		t.Fatalf("NextMintID = %q, %v; want mint-1", id, err)
	}
	rep := h.run(h.mintReq("mint-1"), minter("p1", validPlan("plans/p1", "p1")))
	if err := h.f.CloseChange(fake.Owner, ports.ChangeRef(rep.Result.Mint.Proposal)); err != nil {
		t.Fatal(err)
	}
	// An item's change is not a proposal.
	h.implemented(h.item())
	if id, err := h.a.NextMintID(ctx); err != nil || id != "mint-2" {
		t.Fatalf("NextMintID = %q, %v; want mint-2", id, err)
	}
}

// TestPlanD6_NextMintIDSkipsAFailedMintsBranch: a failed mint-3 leaves its
// branch and no proposal. The next mint is mint-4, past the gap after
// mint-1, and starts from the base tip, not the stale branch, so it passes
// the checks. The stale branch is never deleted (PRODUCT-SPEC §8 item 3,
// owner ruling #157 D3).
func TestPlanD6_NextMintIDSkipsAFailedMintsBranch(t *testing.T) {
	h := mintHarness(t)
	ctx := context.Background()
	h.run(h.mintReq("mint-1"), minter("p1", validPlan("plans/p1", "p1")))
	stale := map[string]string{"README.md": "stale\n"}
	for k, v := range validPlan("plans/p3", "p3") {
		stale[k] = v
	}
	failed := h.run(h.mintReq("mint-3"), minter("p3", stale))
	if failed.Result.Outcome != contract.OutcomeFailed {
		t.Fatalf("mint-3 = %+v, want failed", failed.Result)
	}
	staleHead := h.head("agent/plan/mint-3")
	if id, err := h.a.NextMintID(ctx); err != nil || id != "mint-4" {
		t.Fatalf("NextMintID = %q, %v; want mint-4", id, err)
	}
	base := h.head("main")
	var startedAt string
	plan := minter("p4", validPlan("plans/p4", "p4"))
	rep := h.run(h.mintReq("mint-4"), func(h *harness, in contract.Input, out string) string {
		startedAt = in.Workspace.Head
		return plan(h, in, out)
	})
	if startedAt != string(base) {
		t.Errorf("mint-4 started at %s, want the base tip %s", startedAt, base)
	}
	if rep.Result.Outcome != contract.OutcomeDone || rep.Result.Mint.PlanKey != "p4" {
		t.Fatalf("mint-4 = %+v, want done", rep.Result)
	}
	if got, err := h.f.BranchHead("agent/plan/mint-3"); err != nil || got != staleHead {
		t.Errorf("mint-3 branch = %s, %v; want it kept at %s", got, err, staleHead)
	}
	if id, err := h.a.NextMintID(ctx); err != nil || id != "mint-5" {
		t.Fatalf("NextMintID after mint-4 = %q, %v; want mint-5", id, err)
	}
}

// TestPlanD6_NextMintIDIgnoresOtherPlanBranches: plan branches that aren't
// mint-<n> (another name, a leading zero, a number with a suffix), numbers
// too big to parse or whose next number would overflow (#157 D10), and
// mint-* branches outside the prefix don't move n.
func TestPlanD6_NextMintIDIgnoresOtherPlanBranches(t *testing.T) {
	h := mintHarness(t)
	for _, b := range []string{"agent/plan/003-auth", "agent/plan/mint-07", "agent/plan/mint-9x", "agent/plan/mint-", "other/plan/mint-8", "agent/mint-6",
		"agent/plan/mint-" + strconv.Itoa(math.MaxInt), "agent/plan/mint-99999999999999999999999"} {
		h.pushFiles(fake.Owner, b, map[string]string{"x.txt": "x\n"})
	}
	h.pushFiles(fake.Owner, "agent/plan/mint-2", map[string]string{"x.txt": "x\n"})
	if id, err := h.a.NextMintID(context.Background()); err != nil || id != "mint-3" {
		t.Fatalf("NextMintID = %q, %v; want mint-3", id, err)
	}
}

// TestFR9AC7_MintChecksIgnoreABaseRefTheHandlerMoved: a handler that
// changes README.md, then adds a valid plan and moves origin/main in its
// run's tree to the README.md commit is still failed for the path outside
// the plan, because the base tip is read from the tree before the handler
// runs (INTEGRATION-SPEC §5.2, #157 D5).
func TestFR9AC7_MintChecksIgnoreABaseRefTheHandlerMoved(t *testing.T) {
	h := mintHarness(t)
	hd := func(h *harness, in contract.Input, out string) string {
		readme := h.pushFiles(fake.Coder, in.Workspace.Branch, map[string]string{"README.md": "x\n"})
		head := h.pushFiles(fake.Coder, in.Workspace.Branch, validPlan("plans/p1", "p1"))
		h.mu.Lock()
		h.fetched = map[string]ports.Commit{"main": readme}
		h.mu.Unlock()
		write(h.t, out, "proposal.md", "The proposal.")
		return resultJSON(in, "done", map[string]any{"plan_key": "p1", "head": head,
			"proposal": map[string]any{"title": "Plan: p1", "body_file": "proposal.md"}})
	}
	rep := h.run(h.mintReq("mint-1"), hd)
	if rep.Result.Outcome != contract.OutcomeFailed || !strings.Contains(rep.Result.Reason, "outside plans/p1/: README.md") {
		t.Fatalf("result = %+v, want failed for README.md", rep.Result)
	}
	if ps := h.proposals(); len(ps) != 0 {
		t.Fatalf("proposals = %+v, want none", ps)
	}
}

// TestFR9AC7_MintBaseMovesWhileTheWorkspaceIsPrepared: the owner merges
// docs/x.md into main after the mint starts but before its tree is fetched,
// so the plan branch starts at the newer tip. A branch that only adds its
// plan is still done, because the base tip is the one the tree was prepared
// from, not one read earlier (#157 D5, review R6).
func TestFR9AC7_MintBaseMovesWhileTheWorkspaceIsPrepared(t *testing.T) {
	h := mintHarness(t)
	h.preparing = func() {
		h.preparing = nil
		h.pushFiles(fake.Owner, "main", map[string]string{"docs/x.md": "x\n"})
	}
	rep := h.run(h.mintReq("mint-1"), minter("p1", validPlan("plans/p1", "p1")))
	if rep.Result == nil || rep.Result.Outcome != contract.OutcomeDone {
		t.Fatalf("result = %+v, want done", rep.Result)
	}
	if ps := h.proposals(); len(ps) != 1 {
		t.Fatalf("proposals = %+v, want one", ps)
	}
}

// TestFR9AC7_MintDeletingABaseFileIsOutsideThePlan: a plan branch that
// deletes a base file outside plans/<plan_key>/, or moves it into the plan,
// is failed with the file named, and nothing is opened.
func TestFR9AC7_MintDeletingABaseFileIsOutsideThePlan(t *testing.T) {
	for _, tc := range []struct {
		name  string
		extra map[string]string
	}{
		{name: "delete"},
		{name: "move into the plan", extra: map[string]string{"plans/p1/a.go": "package a\n"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := mintHarness(t)
			h.pushFiles(fake.Owner, "main", map[string]string{"src/a.go": "package a\n"})
			hd := func(h *harness, in contract.Input, out string) string {
				files := validPlan("plans/p1", "p1")
				for p, c := range tc.extra {
					files[p] = c
				}
				h.pushFiles(fake.Coder, in.Workspace.Branch, files)
				head, err := h.f.RemoveFiles(fake.Coder, in.Workspace.Branch, "src/a.go")
				if err != nil {
					h.t.Fatal(err)
				}
				h.mu.Lock()
				h.heads[in.Workspace.Branch] = head
				h.mu.Unlock()
				write(h.t, out, "proposal.md", "The proposal.")
				return resultJSON(in, "done", map[string]any{"plan_key": "p1", "head": head,
					"proposal": map[string]any{"title": "Plan: p1", "body_file": "proposal.md"}})
			}
			rep := h.run(h.mintReq("mint-1"), hd)
			if rep.Result.Outcome != contract.OutcomeFailed || !strings.Contains(rep.Result.Reason, "outside plans/p1/: src/a.go") {
				t.Fatalf("result = %+v, want failed naming src/a.go", rep.Result)
			}
			if ps := h.proposals(); len(ps) != 0 {
				t.Fatalf("proposals = %+v, want none", ps)
			}
		})
	}
}

// TestFR9AC7_MintBranchNotOnTheRemote: done without a push is failed,
// naming the plan branch, and nothing is opened.
func TestFR9AC7_MintBranchNotOnTheRemote(t *testing.T) {
	h := mintHarness(t)
	hd := func(h *harness, in contract.Input, out string) string {
		write(h.t, out, "proposal.md", "The proposal.")
		return resultJSON(in, "done", map[string]any{"plan_key": "p1", "head": strings.Repeat("c", 40),
			"proposal": map[string]any{"title": "Plan: p1", "body_file": "proposal.md"}})
	}
	rep := h.run(h.mintReq("mint-1"), hd)
	if rep.Result.Outcome != contract.OutcomeFailed || !strings.Contains(rep.Result.Reason, "the branch agent/plan/mint-1 is not on the remote") {
		t.Fatalf("result = %+v, want failed for the missing branch", rep.Result)
	}
	if ps := h.proposals(); len(ps) != 0 {
		t.Fatalf("proposals = %+v, want none", ps)
	}
}

// TestFR9AC7_MintWithoutABaseTipRunsNoHandler: a base tip missing from the
// prepared tree makes the run an error before any handler runs.
func TestFR9AC7_MintWithoutABaseTipRunsNoHandler(t *testing.T) {
	h := mintHarness(t)
	h.mu.Lock()
	delete(h.heads, "main")
	h.mu.Unlock()
	h.next = nil
	if _, err := h.a.RunStage(context.Background(), h.mintReq("mint-1")); err == nil || !strings.Contains(err.Error(), "base tip") {
		t.Fatalf("RunStage = %v, want a base tip error", err)
	}
	if len(h.runs) != 0 {
		t.Fatalf("handler runs = %d, want none", len(h.runs))
	}
}
