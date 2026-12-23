package workflows

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	commonpb "go.temporal.io/api/common/v1"
	"go.temporal.io/api/enums/v1"
	"go.temporal.io/api/history/v1"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/worker"
	"go.temporal.io/sdk/workflow"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/internal/adapters/fake"
	"github.com/mayusuk/agent-loop/internal/core"
	"github.com/mayusuk/agent-loop/internal/ports"
)

// The recorded histories (TECHNICAL-SPEC §14): an item from claim to the
// loop's merge, and the project run that claimed it, up to its first
// continue-as-new; and the agent-run slot runs (work plan #161,
// TestT8_RecordSlotHistories): a project run that is granted one slot,
// queues for a second and continues as new with both, the next run, which
// grants the carried waiter when the first slot is released, and the
// deployment run that grants and queues them up to its event-limit
// continue-as-new.
var histories = []string{
	"item_claim_to_merge.json", "project_first_run.json",
	"project_slots_run.json", "project_slots_next_run.json", "deployment_slots_run.json",
	planHistories[0], planHistories[1], planHistories[2], planHistories[3], planHistories[4],
	providerHistories[0], providerHistories[1], resumedReviewHistories[0], resumedReviewHistories[1],
	itemRunStartHistory, mintRunIDHistory, itemResumeHeadHistory, itemResumePreHeadHistory,
	cutShortHistories[0], cutShortHistories[1],
	scopedItemHistory, configHistories[0], configHistories[1], limitRaiseHistories[0], limitRaiseHistories[1],
}

// itemResumeHeadHistory is an item that is paused, pushed to by the owner
// and resumed by command, recorded after the resume began to read the head
// (work plan #376 D47): it covers the GetVersion("resume-reads-head") path.
const itemResumeHeadHistory = "item_resume_reads_head.json"

// itemResumePreHeadHistory is the same run recorded by the code from before
// that change, with no head read on the resume: it must still replay (the
// guard's old branch). It was recorded once and stays as it was.
const itemResumePreHeadHistory = "item_resume_pre_head_read.json"

// TestFR10AC2_RecordResumeHeadHistory writes itemResumeHeadHistory from a
// run on a local Temporal dev server. It runs only with AGENT_LOOP_LIVE=1
// and AGENT_LOOP_RECORD=1.
func TestFR10AC2_RecordResumeHeadHistory(t *testing.T) {
	if os.Getenv("AGENT_LOOP_LIVE") != "1" || os.Getenv("AGENT_LOOP_RECORD") != "1" {
		t.Skip("set AGENT_LOOP_LIVE=1 AGENT_LOOP_RECORD=1 to record histories on a dev server")
	}
	ctx := context.Background()
	srv, err := testsuite.StartDevServer(ctx, testsuite.DevServerOptions{ClientOptions: &client.Options{Identity: historyIdentity}})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Stop()
	c := srv.Client()

	w := newWF(t)
	w.a.Now = time.Now
	item := w.item()
	branch := "agent/" + string(item)
	// The implement run leaves the gate pending, so the item waits.
	w.handle(contract.StageImplement, implementer(branch))
	w.handle(contract.StageReview, approving())
	for _, q := range []string{CoreQueue, CapabilityQueue(nil)} {
		wk := worker.New(c, q, worker.Options{Identity: historyIdentity})
		if q == CoreQueue {
			RegisterWorkflows(wk)
		}
		RegisterActivities(wk, w.a)
		if err := wk.Start(); err != nil {
			t.Fatal(err)
		}
		defer wk.Stop()
	}
	cfg := w.cfg
	cfg.PollInterval = time.Second
	cfg.Item.PollInterval = time.Second
	cfg.SupervisorInterval = time.Hour
	if _, err := c.ExecuteWorkflow(ctx, client.StartWorkflowOptions{ID: ProjectID("p"), TaskQueue: CoreQueue}, ProjectWorkflow, ProjectInput{Config: cfg}); err != nil {
		t.Fatal(err)
	}
	itemID := core.ClaimFor("p", string(item), 0).WorkflowID
	until := func(what string, ok func() bool) {
		t.Helper()
		for end := time.Now().Add(time.Minute); !ok(); time.Sleep(200 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("%s: not within a minute", what)
			}
		}
	}
	until("the change opens", func() bool {
		ch, err := w.f.Host().ChangeForItem(ctx, item)
		return err == nil && ch != nil
	})
	command := func(cmd core.Command) {
		t.Helper()
		if err := c.SignalWorkflow(ctx, itemID, "", SignalEvent, MustSignal(core.OwnerCommand{At: core.At{Time: time.Now()}, Command: cmd})); err != nil {
			t.Fatal(err)
		}
	}
	command(core.CommandPause)
	time.Sleep(3 * time.Second)
	pushed, err := w.f.Push(fake.Owner, branch)
	if err != nil {
		t.Fatal(err)
	}
	command(core.CommandResume)
	if err := w.f.SetGate(pushed, "ci", ports.GatePass); err != nil {
		t.Fatal(err)
	}
	until("the item merges", func() bool {
		it, err := w.f.Tracker().Item(ctx, item)
		return err == nil && it.CloseReason == ports.CloseCompleted
	})
	if err := c.GetWorkflow(ctx, itemID, "").Get(ctx, nil); err != nil {
		t.Fatal(err)
	}
	saveHistory(t, c, itemID, "", w.a.RunsDir, itemResumeHeadHistory)
	c.TerminateWorkflow(ctx, ProjectID("p"), "", "recorded")
}

// mintRunIDHistory is a mint run from the owner's mint to the proposal,
// recorded after the mint stage's run ID named the mint's execution (work
// plan #262 D2): it covers the GetVersion("mint-run-id-per-execution") path.
// Before this change no recorded history covered a MintWorkflow.
const mintRunIDHistory = "mint_run_id_per_execution.json"

// itemRunStartHistory is an item from claim to merge recorded after a stage
// run's start came with the decision that scheduled it (work plan #255): it
// covers the GetVersion("run-start-with-decision") path. item_claim_to_merge
// stays as it was, the history of a workflow from before that change.
const itemRunStartHistory = "item_claim_to_merge_run_start.json"

// A plan's workflow (work plan #159 D1, TestT16_RecordPlanHistories): a
// proposal a non-owner merged, a direct push that escalates again and
// continue-as-new while it waits; then the next run, where the owner's fix
// materialises the plan. The second was recorded before the plan workflow
// watched its task items (work plan #160 D3), and stays as it was: a
// workflow of that version must still replay. The third is the plan's last
// run since: it watches the task items, then closes the tracking item and
// ends. The fourth is a plan a non-owner merged and the owner then abandons
// with the abandon Update (work plan #160 D1, D2). The fifth is a run that
// labels one task, escalates on the next, then the owner unlabels the first
// and merges a fix: the rerun carries the labelled items (work plan #216 D1).
var planHistories = []string{"plan_wait_to_continue_as_new.json", "plan_fix_to_materialised.json", "plan_fix_to_done.json", "plan_abandon.json",
	"plan_unlabel_fix_rerun.json"}

// TestT16_ReplayRecordedHistories replays each recorded history against
// the current workflow code. A workflow change that would break a running
// workflow fails here; such a change needs a new worker version.
func TestT16_ReplayRecordedHistories(t *testing.T) {
	for _, name := range histories {
		t.Run(name, func(t *testing.T) {
			// Replayed as the server runs them, with the project scope
			// (work plan #477).
			r, err := worker.NewWorkflowReplayerWithOptions(worker.WorkflowReplayerOptions{Interceptors: ScopeInterceptors()})
			if err != nil {
				t.Fatal(err)
			}
			RegisterWorkflows(r)
			f, err := os.Open(filepath.Join("testdata", "histories", name))
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			h, err := client.HistoryFromJSON(f, client.HistoryJSONOptions{})
			if err != nil {
				t.Fatal(err)
			}
			opts := worker.ReplayWorkflowHistoryOptions{}
			if id, ok := replayIDs[name]; ok {
				opts.OriginalExecution = workflow.Execution{ID: id}
			}
			if err := r.ReplayWorkflowHistoryWithOptions(nil, h, opts); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// replayIDs are the workflow IDs the slot histories ran under: their slot
// tokens name the project's workflow ID, so the replay runs under it.
var replayIDs = map[string]string{
	"project_slots_run.json":      ProjectID("p"),
	"project_slots_next_run.json": ProjectID("p"),
	"deployment_slots_run.json":   DeploymentID,
}

// historyIdentity is the client and worker identity in the recorded histories, in
// place of the default <pid>@<hostname>@ (review R2).
const historyIdentity = "recorder"

// runsRoot stands in for the recording run's temp RunsDir in the
// histories' payloads.
const runsRoot = "/runs"

// scrub removes the recording machine's details from a history: every
// identity becomes historyIdentity, the hostname in any other string (the
// sticky task queue's name) becomes it too, and runsDir in any payload
// becomes runsRoot. Replay reads none of them: identities and queue names
// are metadata, and the paths are only passed on to activities.
func scrub(m protoreflect.Message, runsDir, host string) {
	if p, ok := m.Interface().(*commonpb.Payload); ok {
		p.Data = bytes.ReplaceAll(p.Data, []byte(runsDir), []byte(runsRoot))
		return
	}
	m.Range(func(fd protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		switch {
		case fd.Kind() == protoreflect.StringKind && !fd.IsList() && !fd.IsMap() && fd.Name() == "identity":
			m.Set(fd, protoreflect.ValueOfString(historyIdentity))
		case fd.Kind() == protoreflect.StringKind && !fd.IsList() && !fd.IsMap():
			if host != "" && strings.Contains(v.String(), host) {
				m.Set(fd, protoreflect.ValueOfString(strings.ReplaceAll(v.String(), host, historyIdentity)))
			}
		case fd.Kind() != protoreflect.MessageKind && fd.Kind() != protoreflect.GroupKind:
		case fd.IsList():
			l := v.List()
			for i := 0; i < l.Len(); i++ {
				scrub(l.Get(i).Message(), runsDir, host)
			}
		case fd.IsMap():
			if fd.MapValue().Kind() == protoreflect.MessageKind {
				v.Map().Range(func(_ protoreflect.MapKey, mv protoreflect.Value) bool {
					scrub(mv.Message(), runsDir, host)
					return true
				})
			}
		default:
			scrub(v.Message(), runsDir, host)
		}
		return true
	})
}

// TestT16_HistoriesCarryNoMachineDetails: the committed histories, and
// every corpus's (work plan #531), name no worker but historyIdentity and
// no local path (review R2).
func TestT16_HistoriesCarryNoMachineDetails(t *testing.T) {
	host, _ := os.Hostname()
	names := slices.Clone(histories)
	corpora, err := filepath.Glob(filepath.Join("testdata", "histories", "*", "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range corpora {
		if filepath.Base(p) != "corpus.json" {
			names = append(names, filepath.Join(filepath.Base(filepath.Dir(p)), filepath.Base(p)))
		}
	}
	if len(names) == len(histories) {
		t.Fatal("no corpus history found")
	}
	for _, name := range names {
		b, err := os.ReadFile(filepath.Join("testdata", "histories", name))
		if err != nil {
			t.Fatal(err)
		}
		var h history.History
		if err := protojson.Unmarshal(b, &h); err != nil {
			t.Fatal(err)
		}
		var texts []string
		var walk func(m protoreflect.Message)
		walk = func(m protoreflect.Message) {
			if p, ok := m.Interface().(*commonpb.Payload); ok {
				texts = append(texts, string(p.Data))
				return
			}
			m.Range(func(fd protoreflect.FieldDescriptor, v protoreflect.Value) bool {
				switch {
				case fd.Name() == "identity" && fd.Kind() == protoreflect.StringKind:
					if id := v.String(); id != historyIdentity && id != "history-service" {
						t.Errorf("%s: identity %q", name, id)
					}
				case fd.Kind() != protoreflect.MessageKind:
				case fd.IsList():
					for i := 0; i < v.List().Len(); i++ {
						walk(v.List().Get(i).Message())
					}
				case fd.IsMap():
					v.Map().Range(func(_ protoreflect.MapKey, mv protoreflect.Value) bool {
						walk(mv.Message())
						return true
					})
				default:
					walk(v.Message())
				}
				return true
			})
		}
		walk(h.ProtoReflect())
		texts = append(texts, string(b))
		for _, s := range texts {
			for _, bad := range []string{"/var/folders/", "/private/", "/Users/", "/home/", "/tmp/", os.TempDir()} {
				if strings.Contains(s, bad) {
					t.Errorf("%s: carries the local path %q", name, bad)
				}
			}
			if host != "" && strings.Contains(s, host) {
				t.Errorf("%s: carries the hostname %q", name, host)
			}
		}
	}
}

// TestT16_ScrubReplacesIdentityAndRunsDir checks scrub on a small history.
func TestT16_ScrubReplacesIdentityAndRunsDir(t *testing.T) {
	h := &history.History{Events: []*history.HistoryEvent{{
		Attributes: &history.HistoryEvent_ActivityTaskCompletedEventAttributes{ActivityTaskCompletedEventAttributes: &history.ActivityTaskCompletedEventAttributes{
			Identity:      "123@laptop.local@",
			WorkerVersion: &commonpb.WorkerVersionStamp{BuildId: "laptop.local:abc"},
			Result:        &commonpb.Payloads{Payloads: []*commonpb.Payload{{Data: []byte(`{"log":"/var/folders/x/T/Rec1/001/item/run.log"}`)}}},
		}},
	}}}
	scrub(h.ProtoReflect(), "/var/folders/x/T/Rec1/001", "laptop.local")
	a := h.Events[0].GetActivityTaskCompletedEventAttributes()
	if a.Identity != historyIdentity {
		t.Errorf("identity %q", a.Identity)
	}
	if got := a.WorkerVersion.BuildId; got != historyIdentity+":abc" {
		t.Errorf("hostname left in %q", got)
	}
	if got := string(a.Result.Payloads[0].Data); got != `{"log":"/runs/item/run.log"}` {
		t.Errorf("payload %s", got)
	}
}

// TestT16_RecordHistories writes the histories above from a run on a local
// Temporal dev server. It runs only with AGENT_LOOP_LIVE=1 and
// AGENT_LOOP_RECORD=1, after a change that needs new histories.
func TestT16_RecordHistories(t *testing.T) {
	if os.Getenv("AGENT_LOOP_LIVE") != "1" || os.Getenv("AGENT_LOOP_RECORD") != "1" {
		t.Skip("set AGENT_LOOP_LIVE=1 AGENT_LOOP_RECORD=1 to record histories on a dev server")
	}
	ctx := context.Background()
	srv, err := testsuite.StartDevServer(ctx, testsuite.DevServerOptions{ClientOptions: &client.Options{Identity: historyIdentity}})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Stop()
	c := srv.Client()

	w := newWF(t)
	w.a.Now = time.Now
	item := w.item()
	w.handle(contract.StageImplement, passing("agent/"+string(item)))
	w.handle(contract.StageReview, approving())
	for _, q := range []string{CoreQueue, CapabilityQueue(nil)} {
		wk := worker.New(c, q, worker.Options{Identity: historyIdentity})
		if q == CoreQueue {
			RegisterWorkflows(wk)
		}
		RegisterActivities(wk, w.a)
		if err := wk.Start(); err != nil {
			t.Fatal(err)
		}
		defer wk.Stop()
	}
	cfg := w.cfg
	cfg.PollInterval = time.Second
	cfg.Item.PollInterval = time.Second
	cfg.SupervisorInterval = 20 * time.Second
	run, err := c.ExecuteWorkflow(ctx, client.StartWorkflowOptions{ID: ProjectID("p"), TaskQueue: CoreQueue}, ProjectWorkflow, ProjectInput{Config: cfg})
	if err != nil {
		t.Fatal(err)
	}
	itemID := core.ClaimFor("p", string(item), 0).WorkflowID
	deadline := time.Now().Add(time.Minute)
	for {
		it, err := w.f.Tracker().Item(ctx, item)
		if err != nil {
			t.Fatal(err)
		}
		if it.CloseReason == ports.CloseCompleted {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the item did not merge within a minute")
		}
		time.Sleep(200 * time.Millisecond)
	}
	if err := c.GetWorkflow(ctx, itemID, "").Get(ctx, nil); err != nil {
		t.Fatal(err)
	}
	// The project's first run ends with continue-as-new at its first
	// reconcile.
	time.Sleep(25 * time.Second)
	saveHistory(t, c, itemID, "", w.a.RunsDir, itemRunStartHistory)
	saveHistory(t, c, ProjectID("p"), run.GetRunID(), w.a.RunsDir, histories[1])
	c.TerminateWorkflow(ctx, ProjectID("p"), "", "recorded")
}

// saveHistory writes the history of a workflow run to testdata/histories,
// with the recording machine's details scrubbed.
func saveHistory(t *testing.T, c client.Client, id, runID, runsDir, name string) {
	t.Helper()
	ctx := context.Background()
	var events []*history.HistoryEvent
	it := c.GetWorkflowHistory(ctx, id, runID, false, enums.HISTORY_EVENT_FILTER_TYPE_ALL_EVENT)
	for it.HasNext() {
		e, err := it.Next()
		if err != nil {
			t.Fatal(err)
		}
		events = append(events, e)
	}
	h := &history.History{Events: events}
	host, _ := os.Hostname()
	scrub(h.ProtoReflect(), runsDir, host)
	b, err := protojson.MarshalOptions{Indent: "  "}.Marshal(h)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join("testdata", "histories")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), b, 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestT16_RecordPlanHistories writes the plan workflow's histories from a
// run on a local Temporal dev server, like TestT16_RecordHistories.
func TestT16_RecordPlanHistories(t *testing.T) {
	if os.Getenv("AGENT_LOOP_LIVE") != "1" || os.Getenv("AGENT_LOOP_RECORD") != "1" {
		t.Skip("set AGENT_LOOP_LIVE=1 AGENT_LOOP_RECORD=1 to record histories on a dev server")
	}
	ctx := context.Background()
	srv, err := testsuite.StartDevServer(ctx, testsuite.DevServerOptions{ClientOptions: &client.Options{Identity: historyIdentity}})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Stop()
	c := srv.Client()

	w := newMintWF(t)
	w.a.Now = time.Now
	wk := worker.New(c, CoreQueue, worker.Options{Identity: historyIdentity})
	RegisterWorkflows(wk)
	RegisterActivities(wk, w.a)
	if err := wk.Start(); err != nil {
		t.Fatal(err)
	}
	defer wk.Stop()
	other := ports.Actor{ID: "777", Login: "someone", Kind: ports.ActorHuman}
	if err := w.f.AddAdmin(other); err != nil {
		t.Fatal(err)
	}
	if _, err := w.f.PushFiles(fake.Owner, "plan-003-auth", twoTaskPlan("plans/003-auth", "003-auth")); err != nil {
		t.Fatal(err)
	}
	prop, err := w.f.OpenChange(fake.Owner, "", "plan-003-auth")
	if err != nil {
		t.Fatal(err)
	}
	cfg := w.cfg
	cfg.Pick.Types = []string{"bug"}
	cfg.PollInterval = time.Second
	cfg.Item.PollInterval = time.Second
	cfg.Item.EventLimit = 2
	cfg.Item.SupervisorInterval = 2 * time.Second
	cfg.SupervisorInterval = time.Hour
	st := &ProjectState{Plans: []core.PlanState{{State: core.StatePlanProposed, WorkflowID: "mint/p", MintID: "mint-1", PlanKey: "003-auth", Proposal: string(prop)}}}
	if _, err := c.ExecuteWorkflow(ctx, client.StartWorkflowOptions{ID: ProjectID("p"), TaskQueue: CoreQueue}, ProjectWorkflow, ProjectInput{Config: cfg, State: st}); err != nil {
		t.Fatal(err)
	}
	planID := PlanWorkflowID("p", "003-auth")
	waitFor := func(what string, ok func() bool) {
		t.Helper()
		deadline := time.Now().Add(time.Minute)
		for !ok() {
			if time.Now().After(deadline) {
				d, err := c.DescribeWorkflowExecution(ctx, planID, "")
				t.Logf("plan workflow: %+v %v", d.GetWorkflowExecutionInfo().GetStatus(), err)
				t.Fatalf("%s: not within a minute", what)
			}
			time.Sleep(200 * time.Millisecond)
		}
	}
	runOf := func() string {
		d, err := c.DescribeWorkflowExecution(ctx, planID, "")
		if err != nil {
			return ""
		}
		return d.WorkflowExecutionInfo.Execution.RunId
	}
	view := func() PlanView {
		var v PlanView
		if q, err := c.QueryWorkflow(ctx, planID, "", QueryState); err == nil {
			_ = q.Get(&v)
		}
		return v
	}
	// The project's first poll sets its cursors; the merge comes after.
	time.Sleep(3 * time.Second)
	if err := w.f.MergeChange(other, prop); err != nil {
		t.Fatal(err)
	}
	waitFor("the plan workflow waits on the proposal's version", func() bool { return view().Seen.Commit != "" })
	first := runOf()
	pushed, err := w.f.PushFiles(fake.Owner, "main", map[string]string{"plans/003-auth/plan.md": "# Pushed\n"})
	if err != nil {
		t.Fatal(err)
	}
	waitFor("continue-as-new after the direct push", func() bool { r := runOf(); return r != "" && r != first })
	second := runOf()
	if got := view().Seen.Commit; got != string(pushed) {
		t.Fatalf("seen after continue-as-new = %s, want %s", got, pushed)
	}
	if _, err := w.f.PushFiles(fake.Owner, "fix-1", map[string]string{"plans/003-auth/plan.md": "# Owner\n"}); err != nil {
		t.Fatal(err)
	}
	fix, err := w.f.OpenChange(fake.Owner, "", "fix-1")
	if err != nil {
		t.Fatal(err)
	}
	if err := w.f.MergeChange(fake.Owner, fix); err != nil {
		t.Fatal(err)
	}
	waitFor("the plan is materialised", func() bool { return view().State.State == core.StateMaterialised })
	tracking := view().State.Tracking
	for _, it := range view().State.Items {
		if err := w.f.CloseItem(fake.Owner, ports.ItemRef(it), ports.CloseCompleted); err != nil {
			t.Fatal(err)
		}
	}
	if err := c.GetWorkflow(ctx, planID, second).Get(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if it, err := w.f.Tracker().Item(ctx, ports.ItemRef(tracking)); err != nil || it.CloseReason != ports.CloseCompleted {
		t.Fatalf("tracking item %s = %+v, %v: want it closed", tracking, it, err)
	}
	save := func(runID, name string) {
		var events []*history.HistoryEvent
		it := c.GetWorkflowHistory(ctx, planID, runID, false, enums.HISTORY_EVENT_FILTER_TYPE_ALL_EVENT)
		for it.HasNext() {
			e, err := it.Next()
			if err != nil {
				t.Fatal(err)
			}
			events = append(events, e)
		}
		h := &history.History{Events: events}
		host, _ := os.Hostname()
		scrub(h.ProtoReflect(), w.a.RunsDir, host)
		b, err := protojson.MarshalOptions{Indent: "  "}.Marshal(h)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join("testdata", "histories", name), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	save(first, planHistories[0])
	save(runOf(), planHistories[2]) // the run that ended
	c.TerminateWorkflow(ctx, ProjectID("p"), "", "recorded")
}

// TestT16_RecordPlanAbandonHistory writes the plan workflow's history of an
// abandon: a plan a non-owner merged waits in materialise_escalated, and
// the owner's abandon Update ends it with a comment on its proposal.
func TestT16_RecordPlanAbandonHistory(t *testing.T) {
	if os.Getenv("AGENT_LOOP_LIVE") != "1" || os.Getenv("AGENT_LOOP_RECORD") != "1" {
		t.Skip("set AGENT_LOOP_LIVE=1 AGENT_LOOP_RECORD=1 to record histories on a dev server")
	}
	ctx := context.Background()
	srv, err := testsuite.StartDevServer(ctx, testsuite.DevServerOptions{ClientOptions: &client.Options{Identity: historyIdentity}})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Stop()
	c := srv.Client()

	w := newMintWF(t)
	w.a.Now = time.Now
	wk := worker.New(c, CoreQueue, worker.Options{Identity: historyIdentity})
	RegisterWorkflows(wk)
	RegisterActivities(wk, w.a)
	if err := wk.Start(); err != nil {
		t.Fatal(err)
	}
	defer wk.Stop()
	other := ports.Actor{ID: "777", Login: "someone", Kind: ports.ActorHuman}
	if err := w.f.AddAdmin(other); err != nil {
		t.Fatal(err)
	}
	if _, err := w.f.PushFiles(fake.Owner, "plan-003-auth", twoTaskPlan("plans/003-auth", "003-auth")); err != nil {
		t.Fatal(err)
	}
	prop, err := w.f.OpenChange(fake.Owner, "", "plan-003-auth")
	if err != nil {
		t.Fatal(err)
	}
	cfg := w.cfg
	cfg.Pick.Types = []string{"bug"}
	cfg.PollInterval = time.Second
	cfg.Item.PollInterval = time.Second
	cfg.SupervisorInterval = time.Hour
	st := &ProjectState{Plans: []core.PlanState{{State: core.StatePlanProposed, WorkflowID: "mint/p", MintID: "mint-1", PlanKey: "003-auth", Proposal: string(prop)}}}
	if _, err := c.ExecuteWorkflow(ctx, client.StartWorkflowOptions{ID: ProjectID("p"), TaskQueue: CoreQueue}, ProjectWorkflow, ProjectInput{Config: cfg, State: st}); err != nil {
		t.Fatal(err)
	}
	planID := PlanWorkflowID("p", "003-auth")
	time.Sleep(3 * time.Second) // the project's first poll sets its cursors; the merge comes after
	if err := w.f.MergeChange(other, prop); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(time.Minute)
	for {
		var v PlanView
		if q, err := c.QueryWorkflow(ctx, planID, "", QueryState); err == nil {
			_ = q.Get(&v)
		}
		if v.State.State == core.StateMaterialiseEscalated {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the plan is not in materialise_escalated within a minute")
		}
		time.Sleep(200 * time.Millisecond)
	}
	h, err := c.UpdateWorkflow(ctx, client.UpdateWorkflowOptions{WorkflowID: planID, UpdateName: UpdatePlanAbandon, WaitForStage: client.WorkflowUpdateStageCompleted})
	if err != nil {
		t.Fatal(err)
	}
	var reply PlanAbandonReply
	if err := h.Get(ctx, &reply); err != nil || !reply.Abandoned {
		t.Fatalf("abandon = %+v, %v", reply, err)
	}
	if err := c.GetWorkflow(ctx, planID, "").Get(ctx, nil); err != nil {
		t.Fatal(err)
	}
	var events []*history.HistoryEvent
	it := c.GetWorkflowHistory(ctx, planID, "", false, enums.HISTORY_EVENT_FILTER_TYPE_ALL_EVENT)
	for it.HasNext() {
		e, err := it.Next()
		if err != nil {
			t.Fatal(err)
		}
		events = append(events, e)
	}
	hist := &history.History{Events: events}
	host, _ := os.Hostname()
	scrub(hist.ProtoReflect(), w.a.RunsDir, host)
	b, err := protojson.MarshalOptions{Indent: "  "}.Marshal(hist)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join("testdata", "histories", planHistories[3]), b, 0o644); err != nil {
		t.Fatal(err)
	}
	c.TerminateWorkflow(ctx, ProjectID("p"), "", "recorded")
}

// TestT16_RecordPlanUnlabelFixHistory writes the plan workflow's history of
// escalate, owner unlabels, fix, rerun: a run labels task A and stops on
// task B until retries are used up; the owner removes ready from A and
// merges a fix; the rerun leaves A as it is and the plan is materialised.
func TestT16_RecordPlanUnlabelFixHistory(t *testing.T) {
	if os.Getenv("AGENT_LOOP_LIVE") != "1" || os.Getenv("AGENT_LOOP_RECORD") != "1" {
		t.Skip("set AGENT_LOOP_LIVE=1 AGENT_LOOP_RECORD=1 to record histories on a dev server")
	}
	ctx := context.Background()
	srv, err := testsuite.StartDevServer(ctx, testsuite.DevServerOptions{ClientOptions: &client.Options{Identity: historyIdentity}})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Stop()
	c := srv.Client()

	w := newMintWF(t)
	w.a.Now = time.Now
	down := true
	w.a.Tracker = failTask{WorkTracker: w.a.Tracker, key: "login-ui", on: &down}
	wk := worker.New(c, CoreQueue, worker.Options{Identity: historyIdentity})
	RegisterWorkflows(wk)
	RegisterActivities(wk, w.a)
	if err := wk.Start(); err != nil {
		t.Fatal(err)
	}
	defer wk.Stop()
	if _, err := w.f.PushFiles(fake.Owner, "plan-003-auth", twoTaskPlan("plans/003-auth", "003-auth")); err != nil {
		t.Fatal(err)
	}
	prop, err := w.f.OpenChange(fake.Owner, "", "plan-003-auth")
	if err != nil {
		t.Fatal(err)
	}
	cfg := w.cfg
	cfg.Pick.Types = []string{"bug"}
	cfg.PollInterval = time.Second
	cfg.Item.PollInterval = time.Second
	cfg.Item.SupervisorInterval = 2 * time.Second
	cfg.SupervisorInterval = time.Hour
	st := &ProjectState{Plans: []core.PlanState{{State: core.StatePlanProposed, WorkflowID: "mint/p", MintID: "mint-1", PlanKey: "003-auth", Proposal: string(prop)}}}
	if _, err := c.ExecuteWorkflow(ctx, client.StartWorkflowOptions{ID: ProjectID("p"), TaskQueue: CoreQueue}, ProjectWorkflow, ProjectInput{Config: cfg, State: st}); err != nil {
		t.Fatal(err)
	}
	planID := PlanWorkflowID("p", "003-auth")
	waitFor := func(what string, ok func() bool) {
		t.Helper()
		deadline := time.Now().Add(time.Minute)
		for !ok() {
			if time.Now().After(deadline) {
				t.Fatalf("%s: not within a minute", what)
			}
			time.Sleep(200 * time.Millisecond)
		}
	}
	view := func() PlanView {
		var v PlanView
		if q, err := c.QueryWorkflow(ctx, planID, "", QueryState); err == nil {
			_ = q.Get(&v)
		}
		return v
	}
	time.Sleep(3 * time.Second) // the project's first poll sets its cursors; the merge comes after
	if err := w.f.MergeChange(fake.Owner, prop); err != nil {
		t.Fatal(err)
	}
	waitFor("the plan escalates", func() bool { return view().State.State == core.StateMaterialiseEscalated })
	if got := view().State.Labelled; len(got) != 1 {
		t.Fatalf("labelled after the stopped runs = %v, want task A", got)
	}
	held := ports.ItemRef(view().State.Labelled[0])
	if err := w.f.SetMarker(fake.Owner, held, ports.MarkerReady, false); err != nil {
		t.Fatal(err)
	}
	down = false
	if _, err := w.f.PushFiles(fake.Owner, "fix-1", map[string]string{"plans/003-auth/plan.md": "# Owner\n"}); err != nil {
		t.Fatal(err)
	}
	fix, err := w.f.OpenChange(fake.Owner, "", "fix-1")
	if err != nil {
		t.Fatal(err)
	}
	if err := w.f.MergeChange(fake.Owner, fix); err != nil {
		t.Fatal(err)
	}
	waitFor("the plan is materialised", func() bool { return view().State.State == core.StateMaterialised })
	if it, err := w.f.Tracker().Item(ctx, held); err != nil || slices.Contains(it.Markers, ports.MarkerReady) {
		t.Fatalf("held item %s = %+v, %v: want no ready", held, it, err)
	}
	for _, it := range view().State.Items {
		if err := w.f.CloseItem(fake.Owner, ports.ItemRef(it), ports.CloseCompleted); err != nil {
			t.Fatal(err)
		}
	}
	if err := c.GetWorkflow(ctx, planID, "").Get(ctx, nil); err != nil {
		t.Fatal(err)
	}
	var events []*history.HistoryEvent
	it := c.GetWorkflowHistory(ctx, planID, "", false, enums.HISTORY_EVENT_FILTER_TYPE_ALL_EVENT)
	for it.HasNext() {
		e, err := it.Next()
		if err != nil {
			t.Fatal(err)
		}
		events = append(events, e)
	}
	hist := &history.History{Events: events}
	host, _ := os.Hostname()
	scrub(hist.ProtoReflect(), w.a.RunsDir, host)
	b, err := protojson.MarshalOptions{Indent: "  "}.Marshal(hist)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join("testdata", "histories", planHistories[4]), b, 0o644); err != nil {
		t.Fatal(err)
	}
	c.TerminateWorkflow(ctx, ProjectID("p"), "", "recorded")
}

// TestT16_RecordMintHistory writes the mint workflow's history of one mint
// run from a run on a local Temporal dev server, like TestT16_RecordHistories.
func TestT16_RecordMintHistory(t *testing.T) {
	if os.Getenv("AGENT_LOOP_LIVE") != "1" || os.Getenv("AGENT_LOOP_RECORD") != "1" {
		t.Skip("set AGENT_LOOP_LIVE=1 AGENT_LOOP_RECORD=1 to record histories on a dev server")
	}
	ctx := context.Background()
	srv, err := testsuite.StartDevServer(ctx, testsuite.DevServerOptions{ClientOptions: &client.Options{Identity: historyIdentity}})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Stop()
	c := srv.Client()

	w := newMintWF(t)
	w.a.Now = time.Now
	w.handle(contract.StageMint, minter("003-auth", validPlan("plans/003-auth", "003-auth")))
	for _, q := range []string{CoreQueue, CapabilityQueue(nil)} {
		wk := worker.New(c, q, worker.Options{Identity: historyIdentity})
		if q == CoreQueue {
			RegisterWorkflows(wk)
		}
		RegisterActivities(wk, w.a)
		if err := wk.Start(); err != nil {
			t.Fatal(err)
		}
		defer wk.Stop()
	}
	cfg := w.cfg
	cfg.PollInterval = time.Second
	cfg.SupervisorInterval = time.Hour
	if _, err := c.ExecuteWorkflow(ctx, client.StartWorkflowOptions{ID: ProjectID("p"), TaskQueue: CoreQueue}, ProjectWorkflow, ProjectInput{Config: cfg}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(3 * time.Second)
	h, err := c.UpdateWorkflow(ctx, client.UpdateWorkflowOptions{WorkflowID: ProjectID("p"), UpdateName: UpdateMint, WaitForStage: client.WorkflowUpdateStageCompleted})
	if err != nil {
		t.Fatal(err)
	}
	var reply MintReply
	if err := h.Get(ctx, &reply); err != nil || reply.Refused != "" {
		t.Fatalf("mint = %+v, %v", reply, err)
	}
	if err := c.GetWorkflow(ctx, MintWorkflowID("p"), "").Get(ctx, nil); err != nil {
		t.Fatal(err)
	}
	saveHistory(t, c, MintWorkflowID("p"), "", w.a.RunsDir, mintRunIDHistory)
	c.TerminateWorkflow(ctx, ProjectID("p"), "", "recorded")
}
