package workflows

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/mock"
	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/converter"
	"go.temporal.io/sdk/workflow"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/internal/adapters/fake"
	"github.com/mayusuk/agent-loop/internal/core"
	"github.com/mayusuk/agent-loop/internal/ports"
)

// runProjectInput runs ProjectWorkflow from st (nil for a fresh start)
// until its first continue-as-new, and returns the whole input it carried
// to the next run: its config as well as its state.
func (w *wfHarness) runProjectInput(st *ProjectState) ProjectInput {
	w.t.Helper()
	w.env.OnSignalExternalWorkflow(mock.Anything, DeploymentID, "", SignalRegister, mock.Anything).Return(nil).Maybe()
	w.deployment()
	w.env.ExecuteWorkflow(ProjectWorkflow, ProjectInput{Config: w.cfg, State: st})
	if !w.env.IsWorkflowCompleted() {
		w.t.Fatal("project workflow did not finish")
	}
	var can *workflow.ContinueAsNewError
	if err := w.env.GetWorkflowError(); !errors.As(err, &can) {
		w.t.Fatalf("project workflow ended with %v, want continue-as-new", err)
	}
	var in ProjectInput
	if err := converter.GetDefaultDataConverter().FromPayloads(can.Input, &in); err != nil {
		w.t.Fatal(err)
	}
	return in
}

// roundsAllowed is the rounds-allowed value of each decision recorded for
// the item, as the board shows it: the item's max_rounds before any resume.
func (r *recorder) roundsAllowed(item ports.ItemRef) []int {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []int
	for _, d := range r.decisions {
		if d.Item.Item == string(item) {
			out = append(out, d.Item.RoundsAllowed)
		}
	}
	return out
}

func allEqual(xs []int, v int) bool {
	for _, x := range xs {
		if x != v {
			return false
		}
	}
	return len(xs) > 0
}

// FR-12 AC5 (profile changes), TECHNICAL-SPEC §6.2, #523 D-a, D-b, #524:
// the project starts with config A (wip 1, max_rounds 2) and claims item 1,
// which escalates and keeps its WIP slot. A config signal brings config B
// (wip 2, max_rounds 5). Item 1 keeps A's policy; item 2 is picked under
// B's WIP and runs with B's policy; continue-as-new carries B.
func TestFR12AC5_ConfigSignalAppliesToNewWorkOnly(t *testing.T) {
	w := newWF(t)
	w.cfg.SupervisorInterval = 30 * time.Minute
	w.cfg.Pick.WIP = 1
	w.cfg.Item.Policy.MaxRounds = 2
	item1 := w.item()
	var item2 ports.ItemRef
	w.handle(contract.StageImplement, func(h *harness, in contract.Input, out string) string {
		if in.Item.Ref == string(item1) {
			write(h.t, out, "q.md", "Which API?")
			return resultJSON(in, "needs_owner", map[string]any{"question_file": "q.md"})
		}
		return passing("agent/"+in.Item.Ref)(h, in, out)
	})
	w.handle(contract.StageReview, approving())
	b := w.cfg
	b.Pick.WIP = 2
	b.Item.Policy.MaxRounds = 5
	w.env.RegisterDelayedCallback(func() {
		if it := w.itemState(item1); !hasMarker(it, ports.MarkerNeedsOwner) {
			t.Errorf("item 1 not escalated before the config signal: %v", it.Markers)
		}
		item2 = w.item()
		w.env.SignalWorkflow(SignalConfig, ConfigSignal{Config: b})
	}, 10*time.Minute)
	// Item 2 is picked while item 1 still holds a WIP slot; then the owner
	// closes item 1, so its workflow ends before the run does.
	w.env.RegisterDelayedCallback(func() {
		if it := w.itemState(item2); !hasMarker(it, ports.MarkerInProgress) && it.CloseReason != ports.CloseCompleted {
			t.Errorf("item 2 not picked while item 1 holds a slot: %+v", it)
		}
		if err := w.f.CloseItem(fake.Owner, item1, ports.CloseNotDone); err != nil {
			t.Error(err)
		}
	}, 20*time.Minute)

	in := w.runProjectInput(nil)

	if it := w.itemState(item2); it.CloseReason != ports.CloseCompleted {
		t.Fatalf("item 2 was not picked and merged under config B's WIP: %+v", it)
	}
	if got := w.rec.roundsAllowed(item1); !allEqual(got, 2) {
		t.Errorf("item 1 rounds allowed %v, want config A's 2 throughout", got)
	}
	if got := w.rec.roundsAllowed(item2); !allEqual(got, 5) {
		t.Errorf("item 2 rounds allowed %v, want config B's 5", got)
	}
	if in.Config.Pick.WIP != 2 || in.Config.Item.Policy.MaxRounds != 5 {
		t.Errorf("continue-as-new carried wip %d, max_rounds %d; want config B's 2 and 5", in.Config.Pick.WIP, in.Config.Item.Policy.MaxRounds)
	}
}

// TECHNICAL-SPEC §6.2, work plan #524 D3: a config signal that shortens
// the supervisor interval re-arms the supervisor timer for a full new
// interval from the signal, so the run reconciles and continues as new
// then, not at the old interval.
func TestFR12AC5_ConfigSignalRearmsTheSupervisorTimer(t *testing.T) {
	w := newWF(t)
	start := w.env.Now()
	b := w.cfg
	b.SupervisorInterval = 30 * time.Minute
	w.signalAt(10*time.Minute, SignalConfig, ConfigSignal{Config: b})
	in := w.runProjectInput(nil)
	if got := w.env.Now().Sub(start); got != 40*time.Minute {
		t.Fatalf("the run continued as new %s after its start, want 40m (the signal at 10m plus the new 30m)", got)
	}
	if in.Config.SupervisorInterval != 30*time.Minute {
		t.Fatalf("continue-as-new carried supervisor interval %s", in.Config.SupervisorInterval)
	}
}

// TECHNICAL-SPEC §6.2, work plan #524 D3: a config signal that lengthens
// the poll interval re-arms the poll timer, so the project polls at the
// new interval from the signal on.
func TestFR12AC5_ConfigSignalRearmsThePollTimer(t *testing.T) {
	w := newWF(t)
	var mu sync.Mutex
	var polls []time.Time
	w.env.SetOnActivityStartedListener(func(info *activity.Info, _ context.Context, _ converter.EncodedValues) {
		if info.ActivityType.Name == "Poll" {
			mu.Lock()
			polls = append(polls, w.env.Now())
			mu.Unlock()
		}
	})
	start := w.env.Now()
	b := w.cfg
	b.PollInterval = 30 * time.Minute
	w.signalAt(10*time.Minute+30*time.Second, SignalConfig, ConfigSignal{Config: b})
	w.runProjectInput(nil)
	mu.Lock()
	defer mu.Unlock()
	var after []time.Duration
	for _, p := range polls {
		if d := p.Sub(start); d > 11*time.Minute {
			after = append(after, d)
		}
	}
	// The supervisor's pass at 2h polls too.
	want := []time.Duration{40*time.Minute + 30*time.Second, 70*time.Minute + 30*time.Second, 100*time.Minute + 30*time.Second, 2 * time.Hour}
	if !slices.Equal(after, want) {
		t.Fatalf("polls after the signal at %v, want %v", after, want)
	}
}

// FR-16 AC4, TECHNICAL-SPEC §6.2, work plan #524 D3, D5: a config signal
// that changes the time zone re-arms the day timer for 00:00 in the new
// zone, so an item waiting at the daily limit runs then, not at the old
// zone's 00:00.
func TestFR16AC4_ConfigSignalMovesTheDailyReset(t *testing.T) {
	w := newWF(t)
	w.cfg.DailyRuns = 1
	w.cfg.SupervisorInterval = 20 * time.Hour
	w.cfg.PollInterval = 30 * time.Minute
	item := w.item()
	w.handle(contract.StageImplement, passing("agent/"+string(item)))
	w.handle(contract.StageReview, approving())
	start := w.env.Now()
	tokyo, err := time.LoadLocation("Asia/Tokyo")
	if err != nil {
		t.Fatal(err)
	}
	at := start.Add(10 * time.Minute)
	if at.In(tokyo).Format(time.DateOnly) != at.UTC().Format(time.DateOnly) {
		t.Fatalf("the test needs a start when Tokyo and UTC are on one date: %v", at)
	}
	b := w.cfg
	b.Timezone = "Asia/Tokyo"
	w.signalAt(10*time.Minute, SignalConfig, ConfigSignal{Config: b})
	w.runProjectInput(nil)
	ts := w.rec.startTimes()
	tokyoMidnight, utcMidnight := core.NextDayBoundary(at, tokyo), core.NextDayBoundary(at, time.UTC)
	if len(ts) != 2 || ts[1].Before(tokyoMidnight) || !ts[1].Before(utcMidnight) {
		t.Fatalf("stage starts %v; want the review at Tokyo's 00:00 %v, before UTC's %v", ts, tokyoMidnight, utcMidnight)
	}
	if rs := w.notes.reasons(); !slices.Contains(rs, "daily_limit") || !slices.Contains(rs, "daily_reset") {
		t.Fatalf("notifications %v", rs)
	}
}

// Work plan #524 D4: a config whose time zone doesn't load is refused
// whole; the project keeps its config and keeps running.
func TestFR12AC5_ConfigWithABadTimeZoneIsRefused(t *testing.T) {
	w := newWF(t)
	b := w.cfg
	b.Timezone = "Nowhere/Atlantis"
	b.Pick.WIP = 7
	w.signalAt(10*time.Minute, SignalConfig, ConfigSignal{Config: b})
	in := w.runProjectInput(nil)
	if in.Config.Timezone != "UTC" || in.Config.Pick.WIP != w.cfg.Pick.WIP {
		t.Fatalf("continue-as-new carried %+v, want the config the run started with", in.Config)
	}
}

// FR-16 AC2, work plan #524 D6: a config signal that raises
// limits.agent_runs gives a stage waiting for a project slot its slot at
// once, without waiting for a slot to free.
func TestFR16AC2_RaisedAgentRunLimitGrantsAWaiter(t *testing.T) {
	w := newWF(t)
	w.cfg.AgentRuns = 1
	var a admissions
	a.watch(w)
	st := &ProjectState{Daily: core.DailyCount{Day: w.f.Now().UTC().Format(time.DateOnly)}}
	w.signalAt(time.Minute, SignalAdmit, agentReq("a", "a1"))
	w.signalAt(2*time.Minute, SignalAdmit, agentReq("b", "b1"))
	b := w.cfg
	b.AgentRuns = 2
	w.signalAt(3*time.Minute, SignalConfig, ConfigSignal{Config: b})
	// b1 ends before a1 frees its slot: it can only have been granted by
	// the raise.
	w.signalAt(4*time.Minute, SignalSlotReleased, SlotReleased{"fake/b", "b1"})
	w.signalAt(5*time.Minute, SignalSlotReleased, SlotReleased{"fake/a", "a1"})
	in := w.runProjectInput(st)
	want := []string{"fake/a a1 granted", "fake/b b1 wait_slot", "fake/b b1 granted"}
	if got := a.list(); !slices.Equal(got, want) {
		t.Fatalf("admissions %v, want %v", got, want)
	}
	if w.dep.requests != 2 {
		t.Fatalf("deployment requests = %d, want 2: the second right after the raise", w.dep.requests)
	}
	noSlotLeak(t, *in.State)
}

// configLeaf is a leaf field of ProjectConfig: a value that isn't a
// struct. Maps and slices are leaves.
type configLeaf struct {
	path  string
	index []int
}

func configLeaves(t reflect.Type, prefix string, index []int) []configLeaf {
	var out []configLeaf
	for i := range t.NumField() {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		idx := append(slices.Clone(index), i)
		if f.Type.Kind() == reflect.Struct && f.Type != reflect.TypeOf(time.Time{}) {
			out = append(out, configLeaves(f.Type, prefix+f.Name+".", idx)...)
			continue
		}
		out = append(out, configLeaf{prefix + f.Name, idx})
	}
	return out
}

// mutateValue changes v to another value of its type: a map or slice gets
// one more element.
func mutateValue(t *testing.T, v reflect.Value) {
	t.Helper()
	switch v.Kind() {
	case reflect.Bool:
		v.SetBool(!v.Bool())
	case reflect.Int, reflect.Int64:
		v.SetInt(v.Int() + 1)
	case reflect.Float64:
		v.SetFloat(v.Float() + 1)
	case reflect.String:
		v.SetString(v.String() + "x")
	case reflect.Slice:
		e := reflect.New(v.Type().Elem()).Elem()
		mutateValue(t, e)
		v.Set(reflect.Append(v, e))
	case reflect.Map:
		if v.IsNil() {
			v.Set(reflect.MakeMap(v.Type()))
		}
		k := reflect.New(v.Type().Key()).Elem()
		mutateValue(t, k)
		e := reflect.New(v.Type().Elem()).Elem()
		mutateValue(t, e)
		v.SetMapIndex(k, e)
	case reflect.Struct:
		mutateValue(t, v.Field(0))
	default:
		t.Fatalf("no mutation for %s", v.Type())
	}
}

func copyConfig(t *testing.T, c ProjectConfig) ProjectConfig {
	t.Helper()
	b, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	var out ProjectConfig
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// TECHNICAL-SPEC §6.2, work plan #524 D1: ConfigChanges names a key for a
// change to every field of ProjectConfig, so a field added later can't
// change unlogged, and names none for an unchanged config.
func TestFR12AC5_ConfigChangesCoversEveryField(t *testing.T) {
	base := ProjectConfig{
		Name: "p", Timezone: "UTC", PollInterval: time.Minute, SupervisorInterval: time.Hour,
		Pick: core.PickPolicy{Types: []string{"feature"}, Priority: []string{"oldest"}, WIP: 2},
		Item: ItemSettings{Project: "p", PollInterval: time.Minute,
			StageCaps: map[contract.Stage][]string{contract.StageImplement: {"agent"}},
			Policy:    core.Policy{MaxRounds: 3, Stages: map[contract.Stage]core.StageLimits{contract.StageReview: {TimeLimit: time.Hour, Attempts: 2}}}},
	}
	if got := ConfigChanges(base, copyConfig(t, base)); len(got) != 0 {
		t.Fatalf("an unchanged config names %v", got)
	}
	for _, l := range configLeaves(reflect.TypeOf(base), "", nil) {
		c := copyConfig(t, base)
		mutateValue(t, reflect.ValueOf(&c).Elem().FieldByIndex(l.index))
		if reflect.DeepEqual(c, base) {
			t.Fatalf("%s: the mutation changed nothing", l.path)
		}
		if got := ConfigChanges(base, c); len(got) == 0 {
			t.Errorf("a change to %s names no key", l.path)
		}
	}
	b := copyConfig(t, base)
	b.Pick.WIP, b.Item.Policy.MaxRounds = 3, 5
	b.Item.Policy.Stages[contract.StageReview] = core.StageLimits{TimeLimit: time.Hour, Attempts: 3}
	if got, want := ConfigChanges(base, b), []string{"max_rounds", "stages.review.attempts", "wip"}; !slices.Equal(got, want) {
		t.Fatalf("changes %v, want %v", got, want)
	}
}
