//go:build recordhistories

package workflows

// The history corpus recorder (TECHNICAL-SPEC §14 "Upgrade compatibility",
// work plan #531). It drives the fake-adapter loop on a Temporal dev
// server to every state an item, mint, plan, project and deployment
// workflow can stop in, and writes each open workflow's history, scrubbed
// like the other recorded histories, with a corpus.json manifest.
//
// scripts/record-histories.sh runs it in a worktree of a release tag, and
// copies this file in when the tag lacks it, so it uses only harness code
// that release 0.4.0 already has.

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"go.temporal.io/api/enums/v1"
	"go.temporal.io/api/history/v1"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/worker"
	"google.golang.org/protobuf/encoding/protojson"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/internal/adapters/fake"
	"github.com/mayusuk/agent-loop/internal/core"
	"github.com/mayusuk/agent-loop/internal/ports"
)

// corpusEntry is one history of a corpus, as corpus.json lists it (work
// plan #531 D1).
type corpusEntry struct {
	File       string `json:"file"`
	WorkflowID string `json:"workflow_id"`
	State      string `json:"state"`
}

// corpusRec is one recording: where the corpus goes and what it holds.
type corpusRec struct {
	dir     string
	mu      sync.Mutex
	entries []corpusEntry
}

// corpusScene is one scenario's dev server, harness and project.
type corpusScene struct {
	t    *testing.T
	ctx  context.Context
	c    client.Client
	w    *wfHarness
	rec  *corpusRec
	hold chan struct{} // closed when the scenario ends, to free held handlers
}

// TestFR12AC5_RecordHistoryCorpus records the corpus for
// AGENT_LOOP_CORPUS_VERSION into AGENT_LOOP_CORPUS_DIR (default
// testdata/histories/<version>). It needs AGENT_LOOP_LIVE=1, since it runs
// a dev server.
func TestFR12AC5_RecordHistoryCorpus(t *testing.T) {
	version := os.Getenv("AGENT_LOOP_CORPUS_VERSION")
	if os.Getenv("AGENT_LOOP_LIVE") != "1" || version == "" {
		t.Skip("set AGENT_LOOP_LIVE=1 and AGENT_LOOP_CORPUS_VERSION=<version> to record the history corpus")
	}
	dir := os.Getenv("AGENT_LOOP_CORPUS_DIR")
	if dir == "" {
		dir = filepath.Join("testdata", "histories", version)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	rec := &corpusRec{dir: dir}
	scenes := []struct {
		name string
		run  func(*corpusScene)
	}{
		{"implementing", corpusImplementing},
		{"checking", corpusChecking},
		{"in_review", corpusInReview},
		{"addressing", corpusAddressing},
		{"merging", corpusMerging},
		{"escalated_round_limit", corpusRoundLimit},
		{"escalated_gate_failed", corpusGateFailed},
		{"paused", corpusPaused},
		{"waiting_limit", corpusWaitingLimit},
		{"waiting_slot", corpusWaitingSlot},
		{"item_continue_as_new", corpusItemContinueAsNew},
		{"project_continue_as_new", corpusProjectContinueAsNew},
		{"mint_in_progress", corpusMintInProgress},
		{"plan_materialise_escalated", corpusPlanEscalated},
		{"escalated_needs_owner", corpusNeedsOwner},
		{"blocked", corpusBlocked},
		{"aborted", corpusAborted},
		{"mint_escalated", corpusMintEscalated},
		{"plan_proposed", corpusPlanProposed},
	}
	for _, sc := range scenes {
		t.Run(sc.name, func(t *testing.T) {
			s := newCorpusScene(t, rec, strings.HasPrefix(sc.name, "mint_") || strings.HasPrefix(sc.name, "plan_"))
			defer close(s.hold)
			sc.run(s)
		})
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	sort.Slice(rec.entries, func(i, j int) bool { return rec.entries[i].File < rec.entries[j].File })
	b, err := json.MarshalIndent(rec.entries, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "corpus.json"), append(b, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
}

// newCorpusScene starts a dev server and the core and agent queue workers
// for a fresh harness (the mint harness for mints and plans).
func newCorpusScene(t *testing.T, rec *corpusRec, mint bool) *corpusScene {
	t.Helper()
	ctx := context.Background()
	srv, err := testsuite.StartDevServer(ctx, testsuite.DevServerOptions{ClientOptions: &client.Options{Identity: historyIdentity}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { srv.Stop() })
	c := srv.Client()
	var w *wfHarness
	if mint {
		w = newMintWF(t)
	} else {
		w = newWF(t)
	}
	w.a.Now = time.Now
	// From 0.7.0 the activities run on the project's own queues. They are
	// named here, so that this file still compiles in 0.4.0's tree.
	for _, q := range []string{CoreQueue, CapabilityQueue(nil), "project/p/core", "project/p/cap:agent"} {
		wk := worker.New(c, q, worker.Options{Identity: historyIdentity})
		if q == CoreQueue {
			RegisterWorkflows(wk)
		}
		RegisterActivities(wk, w.a)
		if err := wk.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(wk.Stop)
	}
	w.cfg.PollInterval = time.Second
	w.cfg.Item.PollInterval = time.Second
	w.cfg.SupervisorInterval = time.Hour
	return &corpusScene{t: t, ctx: ctx, c: c, w: w, rec: rec, hold: make(chan struct{})}
}

// start starts the project workflow and returns its run ID.
func (s *corpusScene) start(st *ProjectState) string {
	s.t.Helper()
	run, err := s.c.ExecuteWorkflow(s.ctx, client.StartWorkflowOptions{ID: ProjectID("p"), TaskQueue: CoreQueue}, ProjectWorkflow, ProjectInput{Config: s.w.cfg, State: st})
	if err != nil {
		s.t.Fatal(err)
	}
	s.t.Cleanup(func() {
		s.c.TerminateWorkflow(context.Background(), ProjectID("p"), "", "recorded")
	})
	return run.GetRunID()
}

// until waits up to two minutes for ok.
func (s *corpusScene) until(what string, ok func() bool) {
	s.t.Helper()
	for end := time.Now().Add(2 * time.Minute); !ok(); time.Sleep(200 * time.Millisecond) {
		if time.Now().After(end) {
			s.t.Fatalf("%s: not within two minutes", what)
		}
	}
}

// itemView queries an item workflow.
func (s *corpusScene) itemView(id string) ItemView {
	var v ItemView
	if q, err := s.c.QueryWorkflow(s.ctx, id, "", QueryState); err == nil {
		_ = q.Get(&v)
	}
	return v
}

// itemIn waits for the item to be in state and returns its workflow ID.
func (s *corpusScene) itemIn(item ports.ItemRef, state core.State) string {
	s.t.Helper()
	id := core.ClaimFor("p", string(item), 0).WorkflowID
	s.until(fmt.Sprintf("item %s in %s", item, state), func() bool { return s.itemView(id).State.State == state })
	return id
}

// runOf is a workflow's current run ID, or "".
func (s *corpusScene) runOf(id string) string {
	d, err := s.c.DescribeWorkflowExecution(s.ctx, id, "")
	if err != nil {
		return ""
	}
	return d.GetWorkflowExecutionInfo().GetExecution().GetRunId()
}

// save writes a workflow run's history to the corpus as name.json, for
// state.
func (s *corpusScene) save(id, runID, name, state string) {
	s.t.Helper()
	var events []*history.HistoryEvent
	it := s.c.GetWorkflowHistory(s.ctx, id, runID, false, enums.HISTORY_EVENT_FILTER_TYPE_ALL_EVENT)
	for it.HasNext() {
		e, err := it.Next()
		if err != nil {
			s.t.Fatal(err)
		}
		events = append(events, e)
	}
	h := &history.History{Events: events}
	host, _ := os.Hostname()
	scrub(h.ProtoReflect(), s.w.a.RunsDir, host)
	b, err := protojson.MarshalOptions{Indent: "  "}.Marshal(h)
	if err != nil {
		s.t.Fatal(err)
	}
	file := name + ".json"
	if err := os.WriteFile(filepath.Join(s.rec.dir, file), b, 0o644); err != nil {
		s.t.Fatal(err)
	}
	s.rec.mu.Lock()
	s.rec.entries = append(s.rec.entries, corpusEntry{File: file, WorkflowID: id, State: state})
	s.rec.mu.Unlock()
}

// held is a handler that waits until the scenario ends, so its stage stays
// in flight; it then fails the run, which nothing reads any more.
func (s *corpusScene) held() handler {
	return func(h *harness, in contract.Input, out string) string {
		<-s.hold
		return resultJSON(in, "failed", map[string]any{"reason": "recorded"})
	}
}

// command sends the owner's command to an item.
func (s *corpusScene) command(id string, cmd core.Command) {
	s.t.Helper()
	if err := s.c.SignalWorkflow(s.ctx, id, "", SignalEvent, MustSignal(core.OwnerCommand{At: core.At{Time: time.Now()}, Command: cmd})); err != nil {
		s.t.Fatal(err)
	}
}

func corpusImplementing(s *corpusScene) {
	item := s.w.item()
	s.w.handle(contract.StageImplement, s.held())
	s.start(nil)
	s.until("implement runs", func() bool { return s.w.runs(contract.StageImplement) == 1 })
	id := s.itemIn(item, core.StateImplementing)
	s.save(id, "", "item_implementing", string(core.StateImplementing))
}

func corpusChecking(s *corpusScene) {
	item := s.w.item()
	// The implement run leaves the gate pending, so the item waits.
	s.w.handle(contract.StageImplement, implementer("agent/"+string(item)))
	s.start(nil)
	id := s.itemIn(item, core.StateChecking)
	time.Sleep(3 * time.Second) // a gate poll or two
	s.save(id, "", "item_checking", string(core.StateChecking))
}

func corpusInReview(s *corpusScene) {
	item := s.w.item()
	s.w.handle(contract.StageImplement, passing("agent/"+string(item)))
	s.w.handle(contract.StageReview, s.held())
	s.start(nil)
	s.until("review runs", func() bool { return s.w.runs(contract.StageReview) == 1 })
	id := s.itemIn(item, core.StateInReview)
	s.save(id, "", "item_in_review", string(core.StateInReview))
}

func corpusAddressing(s *corpusScene) {
	item := s.w.item()
	s.w.handle(contract.StageImplement, passing("agent/"+string(item)))
	s.w.handle(contract.StageReview, reviewer(nil, []newF{{score: 4}}))
	s.w.handle(contract.StageAddress, s.held())
	s.start(nil)
	s.until("address runs", func() bool { return s.w.runs(contract.StageAddress) == 1 })
	id := s.itemIn(item, core.StateAddressing)
	s.save(id, "", "item_addressing", string(core.StateAddressing))
}

func corpusMerging(s *corpusScene) {
	item := s.w.item()
	branch := "agent/" + string(item)
	s.w.handle(contract.StageImplement, passing(branch))
	// The first review leaves a non-blocking finding (score 2). On 0.4.0's
	// code it approves at once (D11 of work plan #531). From 0.5.0 the coder
	// answers it while rounds remain (#564), and the next review clears it.
	// Either way the gate on the head is then pending again, so the merge
	// check waits for it.
	pending := func(rev handler) handler {
		return func(h *harness, in contract.Input, out string) string {
			res := rev(h, in, out)
			if err := h.f.SetGate(h.head(branch), "ci", ports.GatePending); err != nil {
				h.t.Errorf("gate: %v", err)
			}
			return res
		}
	}
	s.w.handle(contract.StageReview, corpusNth(1, pending(reviewer(nil, []newF{{score: 2}})), pending(corpusClearing())))
	s.w.handle(contract.StageAddress, corpusFixing(branch))
	s.start(nil)
	id := s.itemIn(item, core.StateMerging)
	time.Sleep(3 * time.Second) // a merge check or two
	s.save(id, "", "item_merging", string(core.StateMerging))
}

// corpusNth runs first for the first n calls and rest after. The corpus
// helpers below are the recorder's own, built only from harness code that
// release 0.4.0 has, so this file still builds in a worktree of v0.4.0
// (PR #575 review R1); the live upgrade test's nth, clearing and fixing
// first appear in 0.5.0.
func corpusNth(n int, first, rest handler) handler {
	var mu sync.Mutex
	runs := 0
	return func(h *harness, in contract.Input, out string) string {
		mu.Lock()
		runs++
		k := runs
		mu.Unlock()
		if k <= n {
			return first(h, in, out)
		}
		return rest(h, in, out)
	}
}

// corpusClearing is a review that rules every finding addressed and adds
// none.
func corpusClearing() handler {
	return func(h *harness, in contract.Input, out string) string {
		rulings := map[string]contract.FindingStatus{}
		for _, id := range in.Review.RuleFindings {
			rulings[id] = contract.StatusAddressed
		}
		return reviewer(rulings, nil)(h, in, out)
	}
}

// corpusFixing is an address run that answers every finding fixed with a
// new commit on branch, whose gate passes.
func corpusFixing(branch string) handler {
	address := addresser(contract.ReplyFixed, "", branch)
	return func(h *harness, in contract.Input, out string) string {
		res := address(h, in, out)
		if err := h.f.SetGate(h.head(branch), "ci", ports.GatePass); err != nil {
			h.t.Errorf("gate: %v", err)
		}
		return res
	}
}

func corpusRoundLimit(s *corpusScene) {
	item := s.w.item()
	branch := "agent/" + string(item)
	s.w.cfg.Item.Policy.MaxRounds = 1
	s.w.handle(contract.StageImplement, passing(branch))
	s.w.handle(contract.StageReview, reviewer(nil, []newF{{score: 4}}))
	s.w.handle(contract.StageAddress, passing(branch))
	s.start(nil)
	id := s.itemIn(item, core.StateEscalated)
	if r := s.itemView(id).State.Escalation; r == nil || r.Reason != core.ReasonRoundLimit {
		s.t.Fatalf("escalation %+v, want %s", r, core.ReasonRoundLimit)
	}
	s.save(id, "", "item_escalated_round_limit", string(core.StateEscalated)+" "+core.ReasonRoundLimit)
}

func corpusGateFailed(s *corpusScene) {
	item := s.w.item()
	s.w.cfg.Item.Policy.NoGateFixes = true
	s.w.handle(contract.StageImplement, failingCI("agent/"+string(item)))
	s.start(nil)
	id := s.itemIn(item, core.StateEscalated)
	if r := s.itemView(id).State.Escalation; r == nil || r.Reason != core.ReasonGateFailed {
		s.t.Fatalf("escalation %+v, want %s", r, core.ReasonGateFailed)
	}
	s.save(id, "", "item_escalated_gate_failed", string(core.StateEscalated)+" "+core.ReasonGateFailed)
}

func corpusPaused(s *corpusScene) {
	item := s.w.item()
	s.w.handle(contract.StageImplement, implementer("agent/"+string(item)))
	s.start(nil)
	id := s.itemIn(item, core.StateChecking)
	s.command(id, core.CommandPause)
	s.itemIn(item, core.StatePaused)
	s.save(id, "", "item_paused", string(core.StatePaused))
}

func corpusWaitingLimit(s *corpusScene) {
	item := s.w.item()
	// The implement run hits its provider's limit, so the item waits
	// until the limit's end, hours away.
	s.w.handle(contract.StageImplement, limitedThen(1, 3*time.Hour, "claude:me", passing("agent/"+string(item))))
	s.start(nil)
	id := s.itemIn(item, core.StateWaitingLimit)
	s.save(id, "", "item_waiting_limit", string(core.StateWaitingLimit)+" provider_limit")
}

func corpusWaitingSlot(s *corpusScene) {
	dep, err := s.c.SignalWithStartWorkflow(s.ctx, DeploymentID, SignalLimits, LimitsSignal{AgentRuns: 1},
		client.StartWorkflowOptions{ID: DeploymentID, TaskQueue: CoreQueue}, DeploymentWorkflow, DeploymentState{})
	if err != nil {
		s.t.Fatal(err)
	}
	s.t.Cleanup(func() { s.c.TerminateWorkflow(context.Background(), DeploymentID, "", "recorded") })
	first, second := s.w.item(), s.w.item()
	s.w.handle(contract.StageImplement, s.held())
	s.w.cfg.AgentRuns = 1
	s.w.cfg.Pick.WIP = 2
	s.start(nil)
	s.until("one implement runs", func() bool { return s.w.runs(contract.StageImplement) == 1 })
	_, _ = first, second
	var waiting string
	s.until("the other item waits for a slot", func() bool {
		var v ProjectView
		if q, err := s.c.QueryWorkflow(s.ctx, ProjectID("p"), "", QueryState); err == nil && q.Get(&v) == nil &&
			len(v.State.Slots.Held) == 1 && len(v.State.Slots.Waiting) == 1 && v.State.Slots.Waiting[0].Told {
			waiting = v.State.Slots.Waiting[0].WorkflowID
			return true
		}
		time.Sleep(2 * time.Second)
		return false
	})
	time.Sleep(2 * time.Second)
	s.save(waiting, "", "item_waiting_slot", string(core.StateImplementing)+" waiting for a slot")
	s.save(ProjectID("p"), "", "project_slots", "project with a slot held and a waiter")
	s.save(DeploymentID, dep.GetRunID(), "deployment_slots", "deployment with the slot granted")
}

func corpusItemContinueAsNew(s *corpusScene) {
	item := s.w.item()
	// The owner pauses the item while its gate is pending; with nothing
	// in flight and its decisions over the event limit, it continues as
	// new.
	s.w.cfg.Item.EventLimit = 4
	s.w.handle(contract.StageImplement, implementer("agent/"+string(item)))
	s.start(nil)
	id := s.itemIn(item, core.StateChecking)
	first := s.runOf(id)
	s.command(id, core.CommandPause)
	s.until("the item continues as new", func() bool { r := s.runOf(id); return r != "" && r != first })
	s.save(id, first, "item_continue_as_new", "item run ended by continue-as-new")
}

func corpusProjectContinueAsNew(s *corpusScene) {
	item := s.w.item()
	s.w.cfg.SupervisorInterval = 5 * time.Second
	s.w.handle(contract.StageImplement, implementer("agent/"+string(item)))
	first := s.start(nil)
	s.itemIn(item, core.StateChecking)
	s.until("the project continues as new", func() bool { r := s.runOf(ProjectID("p")); return r != "" && r != first })
	s.save(ProjectID("p"), first, "project_continue_as_new", "project run ended by continue-as-new, with an item open")
}

func corpusMintInProgress(s *corpusScene) {
	s.w.handle(contract.StageMint, s.held())
	s.start(nil)
	time.Sleep(3 * time.Second) // the project's first poll
	h, err := s.c.UpdateWorkflow(s.ctx, client.UpdateWorkflowOptions{WorkflowID: ProjectID("p"), UpdateName: UpdateMint, WaitForStage: client.WorkflowUpdateStageCompleted})
	if err != nil {
		s.t.Fatal(err)
	}
	var reply MintReply
	if err := h.Get(s.ctx, &reply); err != nil || reply.Refused != "" {
		s.t.Fatalf("mint = %+v, %v", reply, err)
	}
	s.until("the mint runs", func() bool { return s.w.runs(contract.StageMint) == 1 })
	s.save(MintWorkflowID("p"), "", "mint_in_progress", string(core.StateMinting))
}

func corpusPlanEscalated(s *corpusScene) {
	other := ports.Actor{ID: "777", Login: "someone", Kind: ports.ActorHuman}
	if err := s.w.f.AddAdmin(other); err != nil {
		s.t.Fatal(err)
	}
	if _, err := s.w.f.PushFiles(fake.Owner, "plan-003-auth", twoTaskPlan("plans/003-auth", "003-auth")); err != nil {
		s.t.Fatal(err)
	}
	prop, err := s.w.f.OpenChange(fake.Owner, "", "plan-003-auth")
	if err != nil {
		s.t.Fatal(err)
	}
	s.w.cfg.Pick.Types = []string{"bug"}
	s.start(&ProjectState{Plans: []core.PlanState{{State: core.StatePlanProposed, WorkflowID: "mint/p", MintID: "mint-1", PlanKey: "003-auth", Proposal: string(prop)}}})
	time.Sleep(3 * time.Second) // the project's first poll sets its cursors; the merge comes after
	if err := s.w.f.MergeChange(other, prop); err != nil {
		s.t.Fatal(err)
	}
	planID := PlanWorkflowID("p", "003-auth")
	s.until("the plan escalates", func() bool {
		var v PlanView
		if q, err := s.c.QueryWorkflow(s.ctx, planID, "", QueryState); err == nil {
			_ = q.Get(&v)
		}
		return v.State.State == core.StateMaterialiseEscalated
	})
	s.save(planID, "", "plan_materialise_escalated", string(core.StateMaterialiseEscalated))
}

func corpusNeedsOwner(s *corpusScene) {
	item := s.w.item()
	s.w.handle(contract.StageImplement, func(h *harness, in contract.Input, out string) string {
		write(h.t, out, "q.md", "Which API?")
		return resultJSON(in, "needs_owner", map[string]any{"question_file": "q.md"})
	})
	s.start(nil)
	id := s.itemIn(item, core.StateEscalated)
	s.save(id, "", "item_escalated_needs_owner", "escalated needs_owner")
}

func corpusBlocked(s *corpusScene) {
	// The dependency is an item nobody marked ready, so it stays open.
	dep, err := s.w.f.NewItem(fake.Owner, "dependency", "body", ports.MarkerTypeFeature)
	if err != nil {
		s.t.Fatal(err)
	}
	item := s.w.item()
	s.w.handle(contract.StageImplement, func(h *harness, in contract.Input, out string) string {
		return resultJSON(in, "blocked", map[string]any{"reason_file": write(h.t, out, "why.md", "needs the other item"), "dependency": string(dep)})
	})
	s.start(nil)
	id := s.itemIn(item, core.StateBlocked)
	time.Sleep(3 * time.Second) // a dependency poll or two
	s.save(id, "", "item_blocked", "blocked")
}

func corpusAborted(s *corpusScene) {
	item := s.w.item()
	s.w.handle(contract.StageImplement, implementer("agent/"+string(item)))
	s.start(nil)
	id := s.itemIn(item, core.StateChecking)
	s.command(id, core.CommandAbort)
	s.itemIn(item, core.StateAborted)
	s.save(id, "", "item_aborted", "aborted")
}

// projectPlan waits for the project's last plan decision to leave its plan
// in state, and saves the project's history.
func (s *corpusScene) projectPlan(state core.State, name string) {
	s.t.Helper()
	s.until("the project's plan in "+string(state), func() bool {
		s.w.rec.mu.Lock()
		defer s.w.rec.mu.Unlock()
		n := len(s.w.rec.plans)
		return n > 0 && s.w.rec.plans[n-1].Plan.State == state
	})
	time.Sleep(2 * time.Second)
	s.save(ProjectID("p"), "", name, "project with a plan in "+string(state))
}

func (s *corpusScene) mint() {
	s.t.Helper()
	h, err := s.c.UpdateWorkflow(s.ctx, client.UpdateWorkflowOptions{WorkflowID: ProjectID("p"), UpdateName: UpdateMint, WaitForStage: client.WorkflowUpdateStageCompleted})
	if err != nil {
		s.t.Fatal(err)
	}
	var reply MintReply
	if err := h.Get(s.ctx, &reply); err != nil || reply.Refused != "" {
		s.t.Fatalf("mint = %+v, %v", reply, err)
	}
}

func corpusMintEscalated(s *corpusScene) {
	s.w.handle(contract.StageMint, needsOwner())
	s.start(nil)
	time.Sleep(3 * time.Second) // the project's first poll
	s.mint()
	s.projectPlan(core.StateMintEscalated, "project_mint_escalated")
}

func corpusPlanProposed(s *corpusScene) {
	s.w.handle(contract.StageMint, minter("004-next", validPlan("plans/004-next", "004-next")))
	s.start(nil)
	time.Sleep(3 * time.Second) // the project's first poll
	s.mint()
	s.projectPlan(core.StatePlanProposed, "project_plan_proposed")
}
