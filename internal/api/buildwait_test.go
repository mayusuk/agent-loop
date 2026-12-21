package api

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/mayusuk/agent-loop/contract"
	apiv1 "github.com/mayusuk/agent-loop/internal/api/v1"
	"github.com/mayusuk/agent-loop/internal/core"
	"github.com/mayusuk/agent-loop/internal/projection"
	"github.com/mayusuk/agent-loop/internal/workflows"
)

// buildWaitService is hostsService (items 42 and 7 in in_review, review
// needs agent,x) on server build 0.5.0, whose Temporal reports item 42
// pinned to 0.4.0 and item 7 pinned to 0.5.0.
func buildWaitService(t *testing.T) (*Service, *projection.DB, *stubWorkflows) {
	t.Helper()
	s, db := hostsService(t)
	wf := &stubWorkflows{pinned: []PinnedWorkflow{
		{WorkflowID: "item/p/42", Type: "ItemWorkflow", BuildID: "0.4.0"},
		{WorkflowID: "item/p/7", Type: "ItemWorkflow", BuildID: "0.5.0"},
	}}
	s.Workflows, s.BuildID = wf, "0.5.0"
	return s, db, wf
}

// TestFR11AC4_BoardShowsBuildWait: with item 42 pinned to 0.4.0 and only
// 0.5.0 hosts healthy, item 42's row waits for build 0.4.0, with its next
// action unchanged. Item 7, pinned to the server's build, shows no such
// wait. Once a healthy host runs 0.4.0, item 42 shows none either
// (TECHNICAL-SPEC §6.4 "Build wait", work plan #529 D1).
func TestFR11AC4_BoardShowsBuildWait(t *testing.T) {
	s, db, _ := buildWaitService(t)
	upsertHost(t, db, projection.Host{Name: "mac", Capabilities: []string{"agent", "x"}, BuildID: "0.5.0", LastSeen: hostsNow})
	upsertHost(t, db, projection.Host{Name: "old", Capabilities: []string{"agent", "x"}, BuildID: "0.4.0", LastSeen: hostsNow.Add(-2 * time.Minute)})
	r := boardRow(t, s, "42")
	if r.GetWaitReason() != "build 0.4.0" || r.GetNextAction() != "run_stage" {
		t.Fatalf("item 42: wait %q next %q, want build 0.4.0 and run_stage", r.GetWaitReason(), r.GetNextAction())
	}
	if r := boardRow(t, s, "7"); r.GetWaitReason() != "" {
		t.Fatalf("item 7 is pinned to the server's build: wait %q, want none", r.GetWaitReason())
	}
	upsertHost(t, db, projection.Host{Name: "old", Capabilities: []string{"agent"}, BuildID: "0.4.0", LastSeen: hostsNow})
	if r := boardRow(t, s, "42"); r.GetWaitReason() != "" {
		t.Fatalf("a healthy host runs 0.4.0: wait %q, want none", r.GetWaitReason())
	}
}

// TestFR11AC4_BuildWaitReplacesTheCapableHostWait: a stage that waits for
// a capable host on an item pinned to a build no healthy host runs shows
// the build wait instead, and the other item keeps its capable-host wait
// (TECHNICAL-SPEC §6.4).
func TestFR11AC4_BuildWaitReplacesTheCapableHostWait(t *testing.T) {
	s, db, _ := buildWaitService(t)
	ctx := context.Background()
	upsertHost(t, db, projection.Host{Name: "mac", Capabilities: []string{"agent"}, BuildID: "0.5.0", LastSeen: hostsNow})
	for _, it := range []string{"42", "7"} {
		if err := db.StartRun(ctx, projection.StageRun{RunID: "r" + it, Project: "p", Item: it, Stage: contract.StageReview, Attempt: 1, Started: hostsNow.Add(-time.Minute)}); err != nil {
			t.Fatal(err)
		}
	}
	if r := boardRow(t, s, "42"); r.GetWaitReason() != "build 0.4.0" {
		t.Fatalf("item 42: wait %q, want build 0.4.0", r.GetWaitReason())
	}
	if r := boardRow(t, s, "7"); r.GetWaitReason() != "capable_host agent,x" {
		t.Fatalf("item 7: wait %q, want capable_host agent,x", r.GetWaitReason())
	}
}

// buildView is a running project with a mint, a plan materialising, and
// items 42 and 7 both waiting for an agent-run slot.
type buildView struct {
	*stubWorkflows
	view workflows.ProjectView
}

func (b buildView) QueryProject(context.Context, string) (workflows.ProjectView, error) {
	return b.view, nil
}

// TestFR11AC4_BuildWaitOnMintPlanAndSlotWaits: the build wait replaces the
// slot wait on an item row, and shows on the minting row for mint/<project>
// and on the plan row for plan/<project>/<key> (work plan #529 D6).
func TestFR11AC4_BuildWaitOnMintPlanAndSlotWaits(t *testing.T) {
	s, db, wf := buildWaitService(t)
	upsertHost(t, db, projection.Host{Name: "mac", Capabilities: []string{"agent", "x"}, BuildID: "0.5.0", LastSeen: hostsNow})
	wf.pinned = append(wf.pinned,
		PinnedWorkflow{WorkflowID: "mint/p", Type: "MintWorkflow", BuildID: "0.4.0"},
		PinnedWorkflow{WorkflowID: "plan/p/003-auth", Type: "MaterialiseWorkflow", BuildID: "0.4.0"},
		PinnedWorkflow{WorkflowID: "plan/p/004-ok", Type: "MaterialiseWorkflow", BuildID: "0.5.0"},
	)
	waiting := func(item string) workflows.SlotWaiter {
		return workflows.SlotWaiter{AdmitRequest: workflows.AdmitRequest{Item: item}}
	}
	s.Workflows = buildView{stubWorkflows: wf, view: workflows.ProjectView{State: workflows.ProjectState{
		Minting: &workflows.RunningMint{},
		Plans: []core.PlanState{
			{PlanKey: "003-auth", State: core.StateMaterialising},
			{PlanKey: "004-ok", State: core.StateMaterialising},
		},
		Slots: workflows.SlotState{Waiting: []workflows.SlotWaiter{waiting("42"), waiting("7")}},
	}}}
	if r := boardRow(t, s, "42"); r.GetWaitReason() != "build 0.4.0" {
		t.Fatalf("item 42: wait %q, want build 0.4.0", r.GetWaitReason())
	}
	if r := boardRow(t, s, "7"); r.GetWaitReason() != workflows.SlotWait {
		t.Fatalf("item 7: wait %q, want %s", r.GetWaitReason(), workflows.SlotWait)
	}
	b, err := s.Board(context.Background(), &apiv1.BoardRequest{})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, pl := range b.GetProjects()[0].GetPlans() {
		got[pl.GetState()+" "+pl.GetPlanKey()] = pl.GetReason()
	}
	want := map[string]string{"minting ": "build 0.4.0", "materialising 003-auth": "build 0.4.0", "materialising 004-ok": ""}
	for k, w := range want {
		if got[k] != w {
			t.Errorf("plan row %q: reason %q, want %q (all %v)", k, got[k], w, got)
		}
	}
}

// TestFR11AC4_BoardWithoutTemporalShowsNoBuildWait: when the pinned
// workflows can't be listed, the board still answers, with no build waits
// (work plan #529 D5).
func TestFR11AC4_BoardWithoutTemporalShowsNoBuildWait(t *testing.T) {
	s, _, wf := buildWaitService(t)
	wf.pinnedErr = errors.New("unavailable")
	if r := boardRow(t, s, "42"); r.GetWaitReason() != "" {
		t.Fatalf("wait %q, want none", r.GetWaitReason())
	}
}

// TestFR11AC4_NoBuildWaitWhileAnOldWorkerSharesTheName: review R1. A
// 0.5.0 worker and a worker that records no build (0.4.0) heartbeat under
// one name, the 0.5.0 one last. Item 42, pinned to 0.4.0, shows no build
// wait, since the old worker may run it (work plan #529 D2, D9).
func TestFR11AC4_NoBuildWaitWhileAnOldWorkerSharesTheName(t *testing.T) {
	s, db, _ := buildWaitService(t)
	ctx := context.Background()
	claim := func(build string, at time.Time) {
		t.Helper()
		if ok, _, err := db.ClaimHost(ctx, projection.Host{Name: "mac", Capabilities: []string{"agent", "x"}, BuildID: build, LastSeen: at}, at); !ok || err != nil {
			t.Fatalf("claim %q: ok=%v err=%v", build, ok, err)
		}
	}
	claim("0.5.0", hostsNow.Add(-20*time.Second))
	claim("", hostsNow.Add(-10*time.Second))
	claim("0.5.0", hostsNow.Add(-5*time.Second))
	if r := boardRow(t, s, "42"); r.GetWaitReason() != "" {
		t.Fatalf("item 42: wait %q, want none while the old worker heartbeats", r.GetWaitReason())
	}
	s.Now = func() time.Time { return hostsNow.Add(55 * time.Second) }
	claim("0.5.0", hostsNow.Add(50*time.Second))
	if r := boardRow(t, s, "42"); r.GetWaitReason() != "build 0.4.0" {
		t.Fatalf("item 42 after the old worker stopped: wait %q, want build 0.4.0", r.GetWaitReason())
	}
}
