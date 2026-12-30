package api

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/mayusuk/agent-loop/contract"
	apiv1 "github.com/mayusuk/agent-loop/internal/api/v1"
	"github.com/mayusuk/agent-loop/internal/core"
	"github.com/mayusuk/agent-loop/internal/projection"
	"github.com/mayusuk/agent-loop/internal/workflows"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

var hostsNow = time.Date(2026, 11, 26, 10, 0, 0, 0, time.UTC)

func hostsService(t *testing.T) (*Service, *projection.DB) {
	t.Helper()
	ctx := context.Background()
	db, err := projection.Open(ctx, filepath.Join(shortDir(t), "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	for _, it := range []string{"42", "7"} {
		err := db.RecordDecision(ctx, projection.Decision{
			WorkflowID: "item/p/" + it, Claim: 1,
			Record: core.DecisionRecord{Seq: 1, At: hostsNow.Add(-time.Hour), Event: "started", To: core.StateInReview},
			Item:   projection.ItemRow{Project: "p", Item: it, State: core.StateInReview, RoundsAllowed: 3, NextAction: "run_stage"},
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	s := &Service{Workflows: &stubWorkflows{}, Projection: db, Now: func() time.Time { return hostsNow }}
	setCaps(s, "p", contract.StageReview, []string{"x", "agent"})
	return s, db
}

// upsertHost records h, serving p unless it says which projects it serves.
func upsertHost(t *testing.T, db *projection.DB, h projection.Host) {
	t.Helper()
	if h.Projects == nil {
		h.Projects = map[string]projection.HostProject{"p": {Served: h.LastSeen}}
	}
	if err := db.UpsertHost(context.Background(), h); err != nil {
		t.Fatal(err)
	}
}

func boardRow(t *testing.T, s *Service, item string) *apiv1.BoardItem {
	t.Helper()
	b, err := s.Board(context.Background(), &apiv1.BoardRequest{})
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range b.GetProjects()[0].GetItems() {
		if it.GetItem() == item {
			return it
		}
	}
	t.Fatalf("item %s isn't on the board", item)
	return nil
}

// TestFR11AC4_BoardListsHostsWithHealth: the board lists every host by
// name with its capabilities, its health and the time since its last
// heartbeat. A host that hasn't been seen for over a minute is unhealthy
// (work plan #162 D2, D5).
func TestFR11AC4_BoardListsHostsWithHealth(t *testing.T) {
	s, db := hostsService(t)
	upsertHost(t, db, projection.Host{Name: "mac", Capabilities: []string{"agent"}, LastSeen: hostsNow.Add(-10 * time.Second)})
	upsertHost(t, db, projection.Host{Name: "h2", Capabilities: []string{"agent", "x"}, LastSeen: hostsNow.Add(-61 * time.Second)})
	upsertHost(t, db, projection.Host{Name: "new"})
	b, err := s.Board(context.Background(), &apiv1.BoardRequest{Project: "p"})
	if err != nil {
		t.Fatal(err)
	}
	type row struct {
		name    string
		caps    []string
		healthy bool
		ago     int64
	}
	var got []row
	for _, h := range b.GetHosts() {
		got = append(got, row{h.GetName(), h.GetCapabilities(), h.GetHealthy(), h.GetLastSeenSecondsAgo()})
	}
	want := []row{
		{"h2", []string{"agent", "x"}, false, 61},
		{"mac", []string{"agent"}, true, 10},
		{"new", nil, false, -1},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("hosts:\n got %+v\nwant %+v", got, want)
	}
}

// TestFR14AC2_BoardNamesTheCapabilityAStageWaitsFor: a stage that no
// worker has started waits for a capable host while no healthy host has
// every capability it needs, and the board names the set. It stops
// waiting once such a host is healthy, and a stage that runs, or needs
// only capabilities a healthy host has, never shows the wait (work plan
// #162 D3, D4).
func TestFR14AC2_BoardNamesTheCapabilityAStageWaitsFor(t *testing.T) {
	s, db := hostsService(t)
	ctx := context.Background()
	upsertHost(t, db, projection.Host{Name: "mac", Capabilities: []string{"agent"}, LastSeen: hostsNow})
	start := func(id, item string, st contract.Stage) {
		t.Helper()
		if err := db.StartRun(ctx, projection.StageRun{RunID: id, Project: "p", Item: item, Stage: st, Attempt: 1, Started: hostsNow.Add(-time.Minute)}); err != nil {
			t.Fatal(err)
		}
	}
	start("r42", "42", contract.StageReview)
	start("r7", "7", contract.StageImplement) // needs agent, which mac has

	if got := boardRow(t, s, "42").GetWaitReason(); got != "capable_host agent,x" {
		t.Errorf("review needs agent,x and only mac (agent) is healthy: wait %q", got)
	}
	if got := boardRow(t, s, "42").GetState(); got != string(core.StateInReview) {
		t.Errorf("waiting stage's state %q, want it kept", got)
	}
	if got := boardRow(t, s, "7").GetWaitReason(); got != "" {
		t.Errorf("implement needs agent, mac is healthy: wait %q", got)
	}

	// h2 has x but is down: still waiting.
	upsertHost(t, db, projection.Host{Name: "h2", Capabilities: []string{"agent", "x"}, LastSeen: hostsNow.Add(-2 * time.Minute)})
	if got := boardRow(t, s, "42").GetWaitReason(); got != "capable_host agent,x" {
		t.Errorf("h2 is unhealthy: wait %q", got)
	}
	// h2 comes back: the stage is about to start.
	upsertHost(t, db, projection.Host{Name: "h2", Capabilities: []string{"agent", "x"}, LastSeen: hostsNow})
	if got := boardRow(t, s, "42").GetWaitReason(); got != "" {
		t.Errorf("h2 is healthy: wait %q", got)
	}
	// Once h2 starts it, the run has a host, so it no longer waits even if
	// h2's heartbeat is late.
	if err := db.SetRunHost(ctx, "r42", "h2"); err != nil {
		t.Fatal(err)
	}
	upsertHost(t, db, projection.Host{Name: "h2", Capabilities: []string{"agent", "x"}, LastSeen: hostsNow.Add(-2 * time.Minute)})
	if r := boardRow(t, s, "42"); r.GetWaitReason() != "" || r.GetHost() != "h2" {
		t.Errorf("running on h2: wait %q, host %q", r.GetWaitReason(), r.GetHost())
	}
}

// TestFR14AC2_ACapableHostServesTheProject: a healthy host with the
// capabilities that hasn't loaded the project isn't one the stage or the mint
// can run on, so the wait shows (TECHNICAL-SPEC §6.4, 0.7.0 plan D4). It goes
// once a host with them serves the project.
func TestFR14AC2_ACapableHostServesTheProject(t *testing.T) {
	s, db := hostsService(t)
	startReview(t, db, "r42", "42", []string{"agent", "x"})
	for _, c := range []struct {
		name     string
		projects map[string]projection.HostProject
		want     string
	}{
		{"it serves only another project", map[string]projection.HostProject{"q": {Served: hostsNow}}, "capable_host agent,x"},
		{"it couldn't load the project", map[string]projection.HostProject{"q": {Served: hostsNow}, "p": {Failed: hostsNow, Reason: "no key"}}, "capable_host agent,x"},
		{"it records no projects, like a 0.6.0 worker", map[string]projection.HostProject{}, "capable_host agent,x"},
		{"it served the project two minutes ago", map[string]projection.HostProject{"p": {Served: hostsNow.Add(-2 * time.Minute)}}, "capable_host agent,x"},
		{"it serves the project", map[string]projection.HostProject{"p": {Served: hostsNow}}, ""},
	} {
		upsertHost(t, db, projection.Host{Name: "mac", Capabilities: []string{"agent", "x"}, LastSeen: hostsNow, Projects: c.projects})
		if got := boardRow(t, s, "42").GetWaitReason(); got != c.want {
			t.Errorf("%s: wait %q, want %q", c.name, got, c.want)
		}
	}
}

// TestFR11AC4_BoardNamesTheHostsThatCouldntLoadAProject: each healthy host
// whose worker couldn't load the project is named with its reason, and the
// board says when no healthy host serves it (FR-15 AC5, TECHNICAL-SPEC §10).
func TestFR11AC4_BoardNamesTheHostsThatCouldntLoadAProject(t *testing.T) {
	s, db := hostsService(t)
	setCaps(s, "q", contract.StageReview, nil)
	check := func(when, project string, noHost bool, want ...string) {
		t.Helper()
		b, err := s.Board(context.Background(), &apiv1.BoardRequest{Project: project})
		if err != nil {
			t.Fatal(err)
		}
		pb := b.GetProjects()[0]
		var got []string
		for _, h := range pb.GetHostsNotLoaded() {
			got = append(got, h.GetHost()+": "+h.GetReason())
		}
		if pb.GetNoHost() != noHost || !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %s has no host %v and not loaded %q, want %v and %q", when, project, pb.GetNoHost(), got, noHost, want)
		}
	}
	check("no worker runs", "p", true)
	failed := func(reason string, at time.Time) projection.HostProject {
		return projection.HostProject{Failed: at, Reason: reason}
	}
	upsertHost(t, db, projection.Host{Name: "mac", LastSeen: hostsNow, Projects: map[string]projection.HostProject{"p": failed("no key", hostsNow), "q": {Served: hostsNow}}})
	upsertHost(t, db, projection.Host{Name: "box", LastSeen: hostsNow, Projects: map[string]projection.HostProject{"p": failed("bad profile", hostsNow)}})
	upsertHost(t, db, projection.Host{Name: "gone", LastSeen: hostsNow.Add(-2 * time.Minute), Projects: map[string]projection.HostProject{"p": failed("old", hostsNow)}})
	upsertHost(t, db, projection.Host{Name: "fixed", LastSeen: hostsNow, Projects: map[string]projection.HostProject{"p": failed("old", hostsNow.Add(-2*time.Minute))}})
	check("two hosts can't load p", "p", true, "box: bad profile", "mac: no key")
	check("mac serves q", "q", false)
	upsertHost(t, db, projection.Host{Name: "fixed", LastSeen: hostsNow, Projects: map[string]projection.HostProject{"p": {Served: hostsNow}}})
	check("one host serves p", "p", false, "box: bad profile", "mac: no key")
}

// TestFR14AC2_CapableHostWaitText: the wait names the sorted capability
// set, agent when the stage names none (work plan #162 D4).
func TestFR14AC2_CapableHostWaitText(t *testing.T) {
	for _, c := range []struct {
		caps []string
		want string
	}{
		{nil, "capable_host agent"},
		{[]string{"x", "agent"}, "capable_host agent,x"},
		{[]string{"docker", "agent", "docker"}, "capable_host agent,docker"},
	} {
		if got := CapableHostWait(c.caps); got != c.want {
			t.Errorf("CapableHostWait(%v) = %q, want %q", c.caps, got, c.want)
		}
	}
}

// TestFR14AC2_BoardShowsTheMintsCapableHostWait: the planning row of a
// running mint whose run no worker has started names the capabilities the
// mint stage waits for, as an item row does, and drops the reason once a
// capable host is healthy or the run has a host (FR-11 AC4, issue #254).
func TestFR14AC2_BoardShowsTheMintsCapableHostWait(t *testing.T) {
	s, db := hostsService(t)
	ctx := context.Background()
	setCaps(s, "p", contract.StageMint, []string{"agent", "x"})
	s.Workflows = &viewWorkflows{view: workflows.ProjectView{State: workflows.ProjectState{
		Minting: &workflows.RunningMint{WorkflowID: "mint/p", RunID: "r", MintID: "mint-1", StageRunID: "m1"},
	}}}
	upsertHost(t, db, projection.Host{Name: "mac", Capabilities: []string{"agent"}, LastSeen: hostsNow})
	reason := func() string {
		t.Helper()
		b, err := s.Board(ctx, &apiv1.BoardRequest{})
		if err != nil {
			t.Fatal(err)
		}
		plans := b.GetProjects()[0].GetPlans()
		if len(plans) != 1 || plans[0].GetState() != string(core.StateMinting) {
			t.Fatalf("plans %v", plans)
		}
		return plans[0].GetReason()
	}
	if got := reason(); got != "" {
		t.Errorf("no mint run yet: reason %q", got)
	}
	if err := db.StartRun(ctx, projection.StageRun{RunID: "m1", Project: "p", Item: "mint-1", Stage: contract.StageMint, Attempt: 1, Started: hostsNow.Add(-time.Minute)}); err != nil {
		t.Fatal(err)
	}
	if got := reason(); got != "capable_host agent,x" {
		t.Errorf("only mac (agent) is healthy: reason %q", got)
	}
	upsertHost(t, db, projection.Host{Name: "h2", Capabilities: []string{"agent", "x"}, LastSeen: hostsNow})
	if got := reason(); got != "" {
		t.Errorf("h2 is healthy: reason %q", got)
	}
	upsertHost(t, db, projection.Host{Name: "h2", Capabilities: []string{"agent", "x"}, LastSeen: hostsNow.Add(-2 * time.Minute)})
	if err := db.SetRunHost(ctx, "m1", "h2"); err != nil {
		t.Fatal(err)
	}
	if got := reason(); got != "" {
		t.Errorf("a worker started the run: reason %q", got)
	}
}

// mintBoardService is hostsService with a running mint and mint caps.
func mintBoardService(t *testing.T, caps []string, waiters bool) (*Service, *projection.DB, func() string) {
	t.Helper()
	s, db := hostsService(t)
	if caps != nil {
		setCaps(s, "p", contract.StageMint, caps)
	}
	st := workflows.ProjectState{Minting: &workflows.RunningMint{WorkflowID: "mint/p", RunID: "r", MintID: "mint-1", StageRunID: "m1"}}
	if waiters {
		st.Slots.Waiting = []workflows.SlotWaiter{{AdmitRequest: workflows.AdmitRequest{WorkflowID: "mint/p", Item: "mint-1", RunID: "m", Agent: true, Mint: true, Slots: true}}}
	}
	s.Workflows = &viewWorkflows{view: workflows.ProjectView{State: st}}
	reason := func() string {
		t.Helper()
		b, err := s.Board(context.Background(), &apiv1.BoardRequest{})
		if err != nil {
			t.Fatal(err)
		}
		return b.GetProjects()[0].GetPlans()[0].GetReason()
	}
	return s, db, reason
}

func startMintRun(t *testing.T, db *projection.DB, id, project, item string, at time.Duration) {
	t.Helper()
	if err := db.StartRun(context.Background(), projection.StageRun{RunID: id, Project: project, Item: item, Stage: contract.StageMint, Attempt: 1, Started: hostsNow.Add(at)}); err != nil {
		t.Fatal(err)
	}
}

// TestFR14AC2_MintSlotWaitTakesPrecedence: a mint that waits for a slot
// and for a capable host shows the slot wait (work plan #254 D1).
func TestFR14AC2_MintSlotWaitTakesPrecedence(t *testing.T) {
	_, db, reason := mintBoardService(t, []string{"agent", "x"}, true)
	upsertHost(t, db, projection.Host{Name: "mac", Capabilities: []string{"agent"}, LastSeen: hostsNow})
	startMintRun(t, db, "m1", "p", "mint-1", -time.Minute)
	if got := reason(); got != workflows.SlotWait {
		t.Errorf("reason %q, want %q", got, workflows.SlotWait)
	}
}

// TestFR14AC2_MintWaitIgnoresFinishedStaleAndOtherRuns: only the current
// mint's newest unended host-less run makes the planning row wait (work
// plan #254 D2).
func TestFR14AC2_MintWaitIgnoresFinishedStaleAndOtherRuns(t *testing.T) {
	ctx := context.Background()
	s, db, reason := mintBoardService(t, []string{"agent", "x"}, false)
	s.Workflows = &viewWorkflows{view: workflows.ProjectView{State: workflows.ProjectState{
		Minting: &workflows.RunningMint{WorkflowID: "mint/p", RunID: "r", MintID: "mint-2", StageRunID: "new"},
	}}}
	upsertHost(t, db, projection.Host{Name: "mac", Capabilities: []string{"agent"}, LastSeen: hostsNow})

	startMintRun(t, db, "q1", "q", "mint-9", -time.Minute) // another project
	if got := reason(); got != "" {
		t.Errorf("another project's run: reason %q", got)
	}
	startMintRun(t, db, "old", "p", "mint-1", -10*time.Minute) // a terminated mint's run, never ended
	// mint-2 was paused or held before its run started: only mint-1's
	// stale run is queued, and it is not the board's mint.
	if got := reason(); got != "" {
		t.Errorf("mint-2 has no run, mint-1's is stale: reason %q", got)
	}
	startMintRun(t, db, "new", "p", "mint-2", -time.Minute)
	if got := reason(); got != "capable_host agent,x" {
		t.Errorf("mint-2's own run is queued: reason %q", got)
	}
	if err := db.SetRunHost(ctx, "new", "h2"); err != nil {
		t.Fatal(err)
	}
	if got := reason(); got != "" {
		t.Errorf("stale unended run of an earlier mint: reason %q", got)
	}
	if err := db.FinishRun(ctx, "new", hostsNow, "success", ""); err != nil {
		t.Fatal(err)
	}
	if got := reason(); got != "" {
		t.Errorf("finished run: reason %q", got)
	}
}

// TestFR14AC2_MintWaitDefaultCaps: a mint stage with no declared caps
// waits for an agent host (work plan #162 D4).
func TestFR14AC2_MintWaitDefaultCaps(t *testing.T) {
	_, db, reason := mintBoardService(t, nil, false)
	upsertHost(t, db, projection.Host{Name: "h", Capabilities: []string{"x"}, LastSeen: hostsNow})
	startMintRun(t, db, "m1", "p", "mint-1", -time.Minute)
	if got := reason(); got != "capable_host agent" {
		t.Errorf("reason %q", got)
	}
}

type failingQueued struct{ Projection }

func (failingQueued) RunQueued(context.Context, string, string) (projection.RunQueue, error) {
	return projection.RunQueue{}, errors.New("boom")
}

// TestFR14AC2_BoardMintQueuedErrorIsInternal: a projection error reading
// the mint's run fails the board with codes.Internal.
func TestFR14AC2_BoardMintQueuedErrorIsInternal(t *testing.T) {
	s, _, _ := mintBoardService(t, nil, false)
	s.Projection = failingQueued{s.Projection}
	_, err := s.Board(context.Background(), &apiv1.BoardRequest{})
	if status.Code(err) != codes.Internal {
		t.Errorf("err %v, want codes.Internal", err)
	}
}

// TestFR14AC2_HeldMintReusingATerminatedMintsIDShowsNoWait: mint-1 queued
// its run and was terminated before a worker took it. The next mint is
// given mint-1 again and is held, so no run is admitted yet: the stale
// host-less row is not its run (issue #262).
func TestFR14AC2_HeldMintReusingATerminatedMintsIDShowsNoWait(t *testing.T) {
	s, db, reason := mintBoardService(t, []string{"agent", "x"}, false)
	upsertHost(t, db, projection.Host{Name: "mac", Capabilities: []string{"agent"}, LastSeen: hostsNow})
	startMintRun(t, db, "old", "p", "mint-1", -10*time.Minute)
	s.Workflows = &viewWorkflows{view: workflows.ProjectView{State: workflows.ProjectState{
		Paused:  true,
		Minting: &workflows.RunningMint{WorkflowID: "mint/p", RunID: "r2", MintID: "mint-1"},
	}}}
	if got := reason(); got != "" {
		t.Errorf("held mint with no admitted run: reason %q", got)
	}
}

// TestFR14AC2_AnOldSetNeedsDockerOnceAStageUsesIt (#639): a run waits on a
// set that no stage has any more. A worker takes it only with docker when a
// stage of the profile uses it (TECHNICAL-SPEC §6.4), so the board asks for
// docker too.
func TestFR14AC2_AnOldSetNeedsDockerOnceAStageUsesIt(t *testing.T) {
	s, db := hostsService(t)
	setCaps(s, "p", contract.StageReview, []string{"agent", "docker"})
	upsertHost(t, db, projection.Host{Name: "mac", Capabilities: []string{"agent"}, LastSeen: hostsNow})
	if err := db.StartRun(context.Background(), projection.StageRun{RunID: "r42", Project: "p", Item: "42", Stage: contract.StageReview, Attempt: 1, Started: hostsNow, Caps: []string{"agent"}}); err != nil {
		t.Fatal(err)
	}
	if got := boardRow(t, s, "42").GetWaitReason(); got != "capable_host agent,docker" {
		t.Errorf("wait reason %q, want capable_host agent,docker", got)
	}
	upsertHost(t, db, projection.Host{Name: "mac", Capabilities: []string{"agent", "docker"}, LastSeen: hostsNow})
	if got := boardRow(t, s, "42").GetWaitReason(); got != "" {
		t.Errorf("wait reason %q with a docker worker, want none", got)
	}
}

// TestFR14AC5_BoardNamesDockerForARunHandedBack (#650): only implement moved to
// Docker, so review still uses the set the older item's run was queued with. A
// worker without docker took the run and handed it back. From then on the run
// waits for a host with docker, and the board says so, for an item and a mint.
func TestFR14AC5_BoardNamesDockerForARunHandedBack(t *testing.T) {
	const want = "capable_host agent,docker"
	ctx := context.Background()
	check := func(t *testing.T, s *Service, db *projection.DB, run projection.StageRun, reason func() string) {
		t.Helper()
		setCaps(s, "p", run.Stage, []string{"agent", "docker"})
		setCaps(s, "p", contract.StageReview, []string{"agent"})
		upsertHost(t, db, projection.Host{Name: "mac", Capabilities: []string{"agent"}, LastSeen: hostsNow})
		run.Project, run.Attempt, run.Started, run.Caps = "p", 1, hostsNow, []string{"agent"}
		if err := db.StartRun(ctx, run); err != nil {
			t.Fatal(err)
		}
		if got := reason(); got != "" {
			t.Errorf("mac can take the run: wait reason %q", got)
		}
		if err := db.SetRunCaps(ctx, run.RunID, []string{"agent", "docker"}); err != nil {
			t.Fatal(err)
		}
		if got := reason(); got != want {
			t.Errorf("handed back: wait reason %q, want %q", got, want)
		}
		upsertHost(t, db, projection.Host{Name: "linux", Capabilities: []string{"agent", "docker"}, LastSeen: hostsNow})
		if got := reason(); got != "" {
			t.Errorf("linux has docker: wait reason %q", got)
		}
	}
	t.Run("item", func(t *testing.T) {
		s, db := hostsService(t)
		check(t, s, db, projection.StageRun{RunID: "r42", Item: "42", Stage: contract.StageImplement},
			func() string { return boardRow(t, s, "42").GetWaitReason() })
	})
	t.Run("mint", func(t *testing.T) {
		s, db, reason := mintBoardService(t, []string{"agent"}, false)
		s.Workflows = &viewWorkflows{view: workflows.ProjectView{State: workflows.ProjectState{
			Minting: &workflows.RunningMint{WorkflowID: "mint/p", RunID: "r", MintID: "mint-1", StageRunID: "m1"},
		}}}
		check(t, s, db, projection.StageRun{RunID: "m1", Item: "mint-1", Stage: contract.StageMint}, reason)
	})
}
