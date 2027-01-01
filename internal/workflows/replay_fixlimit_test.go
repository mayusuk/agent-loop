package workflows

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	enums "go.temporal.io/api/enums/v1"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/converter"
	"go.temporal.io/sdk/interceptor"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/worker"
	"go.temporal.io/sdk/workflow"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/internal/core"
	"github.com/mayusuk/agent-loop/internal/ports"
)

// fixLimitHistories are items whose gate or environment fix a limit stops, one
// for each way the code before issue #688 counted it wrong. That code recorded
// them, at 952c42b, which has the same workflows as release 0.7.0. They were
// recorded once and stay as they were: each covers the old branch of
// GetVersion("fix-count-at-limit"). The last one is the first scene recorded
// since, and covers the new branch. TestFR6AC11_RecordFixLimitHistories writes
// them.
var fixLimitHistories = func() []string {
	var out []string
	for _, sc := range fixLimitScenes {
		out = append(out, sc.file(true))
	}
	return append(out, fixLimitScenes[0].file(false))
}()

// fixLimitScene is a run of one item that is allowed one fix.
type fixLimitScene struct {
	name string
	env  bool // an environment fix; otherwise a gate fix
	// limit is what stops the fix: "reported" is its provider's limit, "hold"
	// another item's limit of the same provider, "daily" the daily limit.
	limit string
	// retry: the fix's first try fails, and the limit stops its retry.
	retry bool
	// paused: the owner pauses and resumes the item while the fix's first run
	// waits, and then the limit refuses that run. No fix helps.
	paused bool
	// events is the event limit. The refusal reaches it, so the item continues
	// as new there. The history is that of the run which begins with its count.
	events int
	// What the code before #688 does: the fixes' handler runs. It escalates
	// the item each time.
	oldRuns int
}

var fixLimitScenes = []fixLimitScene{
	{name: "reported", limit: "reported", oldRuns: 1},
	{name: "hold_first", limit: "hold", oldRuns: 0},
	{name: "hold_retry", limit: "hold", retry: true, oldRuns: 1},
	{name: "daily_retry", limit: "daily", retry: true, oldRuns: 1},
	{name: "pause_daily", limit: "daily", paused: true, oldRuns: 2},
	{name: "pause_hold", limit: "hold", paused: true, oldRuns: 2},
	{name: "environment_pause_daily", env: true, limit: "daily", paused: true, oldRuns: 2},
	{name: "environment_pause_hold", env: true, limit: "hold", paused: true, oldRuns: 2},
	{name: "pause_daily_continued", limit: "daily", paused: true, events: 7, oldRuns: 2},
}

func (sc fixLimitScene) file(pre bool) string {
	f := "item_fix_limited_" + sc.name
	if pre {
		f += "_pre_change"
	}
	return f + ".json"
}

// TestFR6AC11_RecordFixLimitHistories runs each scene on a local Temporal dev
// server and checks how the fixes are counted there. It runs only with
// AGENT_LOOP_LIVE=1 and AGENT_LOOP_RECORD=1, and writes the last of
// fixLimitHistories. With AGENT_LOOP_RECORD_AS=pre_change it expects the older
// count and writes the others: for that, this file goes into a worktree of
// 952c42b.
func TestFR6AC11_RecordFixLimitHistories(t *testing.T) {
	if os.Getenv("AGENT_LOOP_LIVE") != "1" || os.Getenv("AGENT_LOOP_RECORD") != "1" {
		t.Skip("set AGENT_LOOP_LIVE=1 AGENT_LOOP_RECORD=1 to record histories on a dev server")
	}
	pre := os.Getenv("AGENT_LOOP_RECORD_AS") == "pre_change"
	for i, sc := range fixLimitScenes {
		t.Run(sc.name, func(t *testing.T) { sc.record(t, pre, pre || i == 0) })
	}
}

func (sc fixLimitScene) record(t *testing.T, pre, save bool) {
	const take = 15 * time.Second
	shortTakeLimit(t, take)
	ctx := context.Background()
	srv, err := testsuite.StartDevServer(ctx, testsuite.DevServerOptions{ClientOptions: &client.Options{Identity: historyIdentity}})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Stop()
	c := srv.Client()
	signal := func(id, name string, arg any) {
		if err := c.SignalWorkflow(ctx, id, "", name, arg); err != nil {
			t.Errorf("signal %s: %v", name, err)
		}
	}
	project := func(name string, arg any) { signal(ProjectID("p"), name, arg) }

	var w *wfHarness
	var item ports.ItemRef
	stage, event := contract.StageAddress, contract.EventGateFix
	if sc.env {
		w, item, _ = envWF(t, slices.Repeat([]int{1}, 20)...)
		w.cfg.Item.Policy.MaxEnvironmentFixes = 1
		stage, event = contract.StageImplement, contract.EventEnvironmentFix
	} else {
		w, item = gateFixItem(t)
		w.cfg.Item.Policy.MaxGateFixes = 1
	}
	w.a.Now = time.Now
	branch := "agent/" + string(item)
	hold := func() {
		project(SignalProviderWait, ProviderWaitSignal{WorkflowID: "fake/other", Item: "other", Stage: stage, Scope: "claude:me", Until: time.Now().Add(2 * take)})
	}
	spend := func() {
		project(SignalSpent, SpendReport{Item: "other", RunID: "o1", Cost: 5, At: time.Now()})
	}

	// The item's runs in order: its implement run, then those of its fixes.
	first, fixes := w.handlers[contract.StageImplement], 0
	fix := w.handlers[contract.StageAddress]
	if sc.paused {
		fix = first // a push that helps nothing
		if !sc.env {
			fix = func(h *harness, in contract.Input, out string) string {
				failingCI(branch)(h, in, out)
				return resultJSON(in, "done", map[string]any{"head": h.head(branch), "replies": []any{}, "manual_replies": []any{}})
			}
		}
	}
	started := false
	w.handle(contract.StageImplement, func(h *harness, in contract.Input, out string) string {
		if started {
			fixes++
			return fix(h, in, out)
		}
		started = true
		switch {
		case sc.paused && sc.limit == "daily":
			// Another stage takes the only slot next, so the fix waits.
			project(SignalAdmit, agentReq("other", "o1"))
		case sc.limit == "hold" && !sc.retry && !sc.paused:
			hold()
		}
		return first(h, in, out)
	})
	if !sc.env {
		limited := limitedThen(1, time.Second, "claude:me", fix)
		w.handle(contract.StageAddress, func(h *harness, in contract.Input, out string) string {
			switch fixes++; {
			case sc.limit == "reported":
				return limited(h, in, out)
			case sc.retry && fixes == 1:
				if sc.limit == "hold" {
					hold()
				} else {
					spend()
				}
				return resultJSON(in, "failed", map[string]any{"reason": "a flaky try"})
			}
			return fix(h, in, out)
		})
	}

	defer fixLimitWorkers(t, c, w.a, sc.paused && sc.limit == "hold", event)()
	cfg := w.cfg
	cfg.AgentRuns, cfg.DailySpend = 1, 1
	cfg.PollInterval, cfg.Item.PollInterval = time.Second, time.Second
	cfg.SupervisorInterval = time.Hour
	cfg.Item.EventLimit = sc.events
	if _, err := c.ExecuteWorkflow(ctx, client.StartWorkflowOptions{ID: ProjectID("p"), TaskQueue: CoreQueue}, ProjectWorkflow, ProjectInput{Config: cfg}); err != nil {
		t.Fatal(err)
	}
	itemID := core.ClaimFor("p", string(item), 0).WorkflowID
	state := func() (s core.ItemState) {
		var v ItemView
		if r, err := c.QueryWorkflow(ctx, itemID, "", QueryState); err == nil && r.Get(&v) == nil {
			s = v.State
		}
		return s
	}
	until := func(what string, ok func(core.ItemState) bool) {
		t.Helper()
		eventually(t, 3*time.Minute, what, func() bool { return ok(state()) })
	}
	fixing := func(s core.ItemState) bool {
		return s.Run != nil && s.Run.Stage == stage && (s.Run.GateFix > 0 || s.Run.EnvironmentFix > 0) &&
			(s.State == core.StateAddressing || s.State == core.StateImplementing)
	}
	if sc.paused {
		until("the fix's first run waits", fixing)
		owner := func(cmd core.Command) {
			signal(itemID, SignalEvent, MustSignal(core.OwnerCommand{At: core.At{Time: time.Now()}, Command: cmd}))
		}
		owner(core.CommandPause)
		until("the item is paused", func(s core.ItemState) bool { return s.State == core.StatePaused })
		owner(core.CommandResume)
		until("the item is resumed", fixing)
		if sc.limit == "daily" {
			spend()
			project(SignalSlotReleased, SlotReleased{WorkflowID: "fake/other", RunID: "o1"})
		} else {
			hold()
		}
	}
	runID := "" // the latest run
	if sc.limit == "daily" {
		until("the daily limit refuses the fix", func(s core.ItemState) bool { return s.State == core.StateWaitingLimit })
		if sc.events > 0 {
			count := 0
			if pre {
				count = -1
			}
			eventually(t, time.Minute, "the item continues as new with the refusal's count", func() bool {
				var in ItemInput
				in, runID = firstInput(t, c, itemID)
				return in.State != nil && in.State.State == core.StateWaitingLimit && in.State.GateFixes == count
			})
		}
		next := cfg
		next.DailySpend = 100
		project(SignalConfig, ConfigSignal{Config: next})
	}
	closed := func() bool { return w.itemState(item).CloseReason == ports.CloseCompleted }
	until("the item ends or escalates", func(s core.ItemState) bool { return s.State == core.StateEscalated || closed() })

	runs, merged := 1, !sc.paused
	if sc.limit == "reported" || sc.retry {
		runs = 2
	}
	if pre {
		runs, merged = sc.oldRuns, false
	}
	records := 1
	if pre && sc.oldRuns == 0 {
		records = 0
	}
	if got := len(eventsOf(statusRecords(t, w.harness, item), event)); fixes != runs || got != records || closed() != merged {
		t.Errorf("%d fix runs, %d records, merged %t; want %d, %d and %t", fixes, got, closed(), runs, records, merged)
	}
	time.Sleep(time.Second) // the last activities of the last decision
	if save && !t.Failed() {
		saveHistory(t, c, itemID, runID, w.a.RunsDir, sc.file(pre))
	}
	c.TerminateWorkflow(ctx, itemID, "", "recorded")
	c.TerminateWorkflow(ctx, ProjectID("p"), "", "recorded")
}

// firstInput is what the item's latest run began with, and that run's ID.
func firstInput(t *testing.T, c client.Client, id string) (in ItemInput, runID string) {
	t.Helper()
	e, err := c.GetWorkflowHistory(context.Background(), id, "", false, enums.HISTORY_EVENT_FILTER_TYPE_ALL_EVENT).Next()
	if err != nil {
		t.Fatal(err)
	}
	a := e.GetWorkflowExecutionStartedEventAttributes()
	if err := converter.GetDefaultDataConverter().FromPayloads(a.GetInput(), &in); err != nil {
		t.Fatal(err)
	}
	return in, a.GetOriginalExecutionRunId()
}

// fixLimitWorkers is historyWorkers for project p, with a fake host. With
// untaken, the first record of a fix is queued where no worker polls.
func fixLimitWorkers(t *testing.T, c client.Client, a *Activities, untaken bool, event contract.StatusEvent) func() {
	t.Helper()
	opts := worker.Options{Identity: historyIdentity}
	if untaken {
		opts.Interceptors = []interceptor.WorkerInterceptor{&strayRecord{event: event}}
	}
	wf := worker.New(c, CoreQueue, opts)
	RegisterWorkflows(wf)
	ws := []worker.Worker{wf}
	for _, q := range []string{CoreQueue, CapabilityQueue(nil), CapabilityQueue([]string{"agent", "docker"})} {
		wk := worker.New(c, ProjectQueue("p", q), worker.Options{Identity: historyIdentity})
		RegisterActivities(wk, a)
		ws = append(ws, wk)
	}
	for _, wk := range ws {
		if err := wk.Start(); err != nil {
			t.Fatal(err)
		}
	}
	return func() {
		for _, wk := range ws {
			wk.Stop()
		}
	}
}

// strayRecord queues the first record of event that a workflow run posts where
// no worker polls, so that Temporal ends it untaken.
type strayRecord struct {
	interceptor.WorkerInterceptorBase
	event contract.StatusEvent
}

func (s *strayRecord) InterceptWorkflow(_ workflow.Context, next interceptor.WorkflowInboundInterceptor) interceptor.WorkflowInboundInterceptor {
	i := &strayInbound{event: s.event}
	i.Next = next
	return i
}

type strayInbound struct {
	interceptor.WorkflowInboundInterceptorBase
	event contract.StatusEvent
}

func (i *strayInbound) Init(out interceptor.WorkflowOutboundInterceptor) error {
	o := &strayOutbound{event: i.event}
	o.Next = out
	return i.Next.Init(o)
}

type strayOutbound struct {
	interceptor.WorkflowOutboundInterceptorBase
	event contract.StatusEvent
	done  bool
}

func (o *strayOutbound) ExecuteActivity(ctx workflow.Context, typ string, args ...any) workflow.Future {
	for _, a := range args {
		if r, ok := a.(StatusRequest); ok && r.Action.Event == o.event && !o.done {
			o.done = true
			ctx = workflow.WithTaskQueue(ctx, strings.TrimSuffix(workflow.GetActivityOptions(ctx).TaskQueue, CoreQueue)+"nobody")
		}
	}
	return o.Next.ExecuteActivity(ctx, typ, args...)
}
