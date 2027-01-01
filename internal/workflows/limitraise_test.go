package workflows

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/internal/core"
)

// events are the recorded decisions' events, in order.
func (r *recorder) events() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []string
	for _, d := range r.decisions {
		out = append(out, d.Record.Event)
	}
	return out
}

// TestFR16AC4_DailyLimitRaisedIsAnItemSignal: the raise reaches an item as
// an item signal and decodes back to the same event (work plan #532 D1).
func TestFR16AC4_DailyLimitRaisedIsAnItemSignal(t *testing.T) {
	e := core.DailyLimitRaised{At: core.At{Time: time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)}}
	b, err := json.Marshal(MustSignal(e))
	if err != nil {
		t.Fatal(err)
	}
	var s ItemSignal
	if err := json.Unmarshal(b, &s); err != nil {
		t.Fatal(err)
	}
	if got, ok := s.Event().(core.DailyLimitRaised); !ok || !got.Time.Equal(e.Time) {
		t.Fatalf("decoded %#v, want %#v", s.Event(), e)
	}
}

// raiseDay runs one item whose review is refused at the daily limit, with
// a config signal at 3h that changes the limits by raise, and returns when
// each stage started and the item's states. The day boundary is 00:00 UTC,
// after the raise.
func raiseDay(t *testing.T, w *wfHarness, impl func(branch string) handler, raise func(*ProjectConfig)) (time.Time, []time.Time, []core.State) {
	t.Helper()
	w.cfg.SupervisorInterval = 20 * time.Hour // past 00:00 from 09:00
	w.cfg.PollInterval = 30 * time.Minute
	item := w.item()
	w.handle(contract.StageImplement, impl("agent/"+string(item)))
	w.handle(contract.StageReview, approving())
	b := w.cfg
	raise(&b)
	start := w.env.Now()
	w.signalAt(3*time.Hour, SignalConfig, ConfigSignal{Config: b})
	w.runProject()
	return start, w.rec.startTimes(), w.rec.states()
}

var limitWaitThenMerge = []core.State{core.StateImplementing, core.StateChecking, core.StateInReview, core.StateWaitingLimit,
	core.StateChecking, core.StateInReview, core.StateMerging, core.StateMerged}

// TestFR16AC4_RaisedDailyRunsWakeAWaitingItem: an item waiting for the
// daily agent-run limit starts its review when a config signal raises
// limits.daily_agent_runs, with no day boundary (TECHNICAL-SPEC §6.5,
// work plan #532).
func TestFR16AC4_RaisedDailyRunsWakeAWaitingItem(t *testing.T) {
	w := newWF(t)
	w.cfg.DailyRuns = 1
	start, ts, states := raiseDay(t, w, passing, func(c *ProjectConfig) { c.DailyRuns = 5 })
	raised, midnight := start.Add(3*time.Hour), core.NextDayBoundary(start, time.UTC)
	if len(ts) != 2 || ts[1].Before(raised) || !ts[1].Before(midnight) {
		t.Fatalf("stage starts %v; want the review at the raise %v, before 00:00 %v", ts, raised, midnight)
	}
	if !slices.Equal(states, limitWaitThenMerge) {
		t.Fatalf("states %v, want %v", states, limitWaitThenMerge)
	}
	if ev := w.rec.events(); !slices.Contains(ev, "daily_limit_raised") || slices.Contains(ev, "day_boundary") {
		t.Fatalf("decision events %v, want daily_limit_raised and no day_boundary", ev)
	}
}

// TestFR16AC4_RaisedDailySpendWakesAWaitingItem: the same for
// limits.daily_spend, raised past the day's spend, and for a spend limit
// taken away (0: none).
func TestFR16AC4_RaisedDailySpendWakesAWaitingItem(t *testing.T) {
	for name, spend := range map[string]float64{"raised": 5, "removed": 0} {
		t.Run(name, func(t *testing.T) {
			w := newWF(t)
			w.cfg.DailySpend = 1.0
			impl := func(b string) handler { return withUsage(passing(b), `{"cost":1.5,"currency":"USD"}`) }
			start, ts, states := raiseDay(t, w, impl, func(c *ProjectConfig) { c.DailySpend = spend })
			if len(ts) != 2 || !ts[1].Before(core.NextDayBoundary(start, time.UTC)) {
				t.Fatalf("stage starts %v; want the review before 00:00", ts)
			}
			if !slices.Equal(states, limitWaitThenMerge) {
				t.Fatalf("states %v, want %v", states, limitWaitThenMerge)
			}
		})
	}
}

// TestFR16AC4_RaiseBelowTheDaysUseWakesNothing: a raise that leaves the
// limit reached (spend 1.5 of a limit raised from 1.0 to 1.2), or a config
// that changes no daily limit, wakes nothing: the review waits for 00:00.
func TestFR16AC4_RaiseBelowTheDaysUseWakesNothing(t *testing.T) {
	for name, raise := range map[string]func(*ProjectConfig){
		"still reached": func(c *ProjectConfig) { c.DailySpend = 1.2 },
		"other key":     func(c *ProjectConfig) { c.Pick.WIP = 3 },
	} {
		t.Run(name, func(t *testing.T) {
			w := newWF(t)
			w.cfg.DailySpend = 1.0
			impl := func(b string) handler { return withUsage(passing(b), `{"cost":1.5,"currency":"USD"}`) }
			start, ts, states := raiseDay(t, w, impl, raise)
			if midnight := core.NextDayBoundary(start, time.UTC); len(ts) != 2 || ts[1].Before(midnight) {
				t.Fatalf("stage starts %v; want the review at 00:00 %v", ts, midnight)
			}
			if !slices.Equal(states, limitWaitThenMerge) || slices.Contains(w.rec.events(), "daily_limit_raised") {
				t.Fatalf("states %v, events %v", states, w.rec.events())
			}
		})
	}
}

// TestFR16AC4_LoweredLimitDoesntStopARunningStage: a config signal that
// lowers limits.daily_agent_runs to what the day has used, sent while the
// implement stage runs, doesn't stop it: its result is taken, and only the
// next agent stage, the review, waits for the limit (FR-16 AC4).
func TestFR16AC4_LoweredLimitDoesntStopARunningStage(t *testing.T) {
	w := newWF(t)
	w.cfg.DailyRuns = 5
	w.cfg.SupervisorInterval = 20 * time.Hour
	w.cfg.PollInterval = 30 * time.Minute
	item := w.item()
	lowered := w.cfg
	lowered.DailyRuns = 1
	impl := passing("agent/" + string(item))
	var mid string
	w.handle(contract.StageImplement, func(h *harness, in contract.Input, out string) string {
		w.env.SignalWorkflow(SignalConfig, ConfigSignal{Config: lowered})
		// The project takes it while the stage runs: the environment runs its
		// callbacks in order, so this one comes after the signal's task.
		taken := make(chan string, 1)
		w.env.RegisterDelayedCallback(func() { taken <- w.projectView(t).State.ConfigHash }, 0)
		mid = <-taken
		return impl(h, in, out)
	})
	w.handle(contract.StageReview, approving())
	start := w.env.Now()
	w.runProject()
	ts := w.rec.startTimes()
	if midnight := core.NextDayBoundary(start, time.UTC); len(ts) != 2 || ts[1].Before(midnight) {
		t.Fatalf("stage starts %v; want the review at 00:00 %v", ts, midnight)
	}
	if states := w.rec.states(); !slices.Equal(states, limitWaitThenMerge) {
		t.Fatalf("states %v, want %v", states, limitWaitThenMerge)
	}
	if mid != ConfigHash(lowered) {
		t.Fatalf("while implement ran the project ran config %q, want the lowered one %q", mid, ConfigHash(lowered))
	}
}

// TestFR16AC4_RaisedDailyLimitLeavesAProviderWait: an item whose implement
// run stopped at its provider's limit (retry_at in 6h) used the day's only
// agent run. A config signal at 3h raises daily_agent_runs: the item isn't
// among the daily-limit waiters, gets no daily_limit_raised, and runs again
// only at retry_at (TECHNICAL-SPEC §6.5, review R1).
func TestFR16AC4_RaisedDailyLimitLeavesAProviderWait(t *testing.T) {
	w := newWF(t)
	w.cfg.DailyRuns = 1
	w.cfg.SupervisorInterval = 20 * time.Hour
	w.cfg.PollInterval = 30 * time.Minute
	item := w.item()
	start := w.env.Now()
	w.handle(contract.StageImplement, limitedThen(1, 6*time.Hour, "claude:me", passing("agent/"+string(item))))
	w.handle(contract.StageReview, approving())
	b := w.cfg
	b.DailyRuns = 5
	w.signalAt(3*time.Hour, SignalConfig, ConfigSignal{Config: b})
	var mid ProjectState
	w.queryProject(4*time.Hour, &mid)
	w.runProject()
	if len(mid.Waiting) != 0 || mid.ConfigHash != ConfigHash(b) {
		t.Fatalf("after the raise: waiting %v, config %q; want no daily-limit waiter and the raised config", mid.Waiting, mid.ConfigHash)
	}
	ts := w.rec.implementStarts(t, item)
	if len(ts) != 2 || ts[1].Before(start.Add(6*time.Hour)) {
		t.Fatalf("implement starts %v; want the second at retry_at, not at the raise", ts)
	}
	if ev := w.rec.events(); slices.Contains(ev, "daily_limit_raised") {
		t.Fatalf("decision events %v: the provider wait got the raise", ev)
	}
	if rs := w.rec.waitReasons(item); len(rs) != 1 || !strings.HasPrefix(rs[0], "provider limit (claude:me) until ") {
		t.Fatalf("board waits %q, want only the provider wait", rs)
	}
}
