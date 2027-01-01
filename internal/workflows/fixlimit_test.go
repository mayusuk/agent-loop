package workflows

import (
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/mock"
	"go.temporal.io/sdk/workflow"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/internal/adapters/fake"
	"github.com/mayusuk/agent-loop/internal/core"
	"github.com/mayusuk/agent-loop/internal/ports"
)

// inTurn is a handler whose first run is first and whose later ones are next.
func inTurn(first, next handler) handler {
	runs := 0
	return func(h *harness, in contract.Input, out string) string {
		if runs++; runs == 1 {
			return first(h, in, out)
		}
		return next(h, in, out)
	}
}

// fixAttempts are the attempts of a stage's recorded runs.
func (r *recorder) fixAttempts(stage contract.Stage) (out []int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, s := range r.starts {
		if s.Stage == stage {
			out = append(out, s.Attempt)
		}
	}
	return out
}

// FR-6 AC11, TECHNICAL-SPEC §8.4 "The record" (issue #688): a limit stops the
// only gate fix the item may have, before or after its record. The same fix
// goes on, or starts again as number 1, so there is one record, and the item
// merges.
func TestFR6AC11_TheOnlyGateFixOutlastsALimit(t *testing.T) {
	flaky := func(h *harness, in contract.Input, out string) string {
		return resultJSON(in, "failed", map[string]any{"reason": "a flaky try"})
	}
	for _, c := range []struct {
		name     string
		setup    func(w *wfHarness, impl, fix handler)
		attempts []int // of the fix's runs
	}{
		{"its provider's limit", func(w *wfHarness, _, fix handler) {
			w.handle(contract.StageAddress, limitedThen(1, time.Minute, "claude:me", fix))
		}, []int{1, 1}},
		{"its provider's limit on its retry", func(w *wfHarness, _, fix handler) {
			w.handle(contract.StageAddress, inTurn(flaky, limitedThen(1, time.Minute, "claude:me", fix)))
		}, []int{1, 2, 2}},
		{"a hold on its first request", func(w *wfHarness, impl, _ handler) {
			w.handle(contract.StageImplement, func(h *harness, in contract.Input, out string) string {
				w.holdNow(contract.StageAddress)
				return impl(h, in, out)
			})
		}, []int{1}},
		{"a hold on its retry", func(w *wfHarness, _, fix handler) {
			w.handle(contract.StageAddress, inTurn(func(h *harness, in contract.Input, out string) string {
				w.holdNow(contract.StageAddress)
				return flaky(h, in, out)
			}, fix))
		}, []int{1, 2}},
		{"the daily limit on its retry", func(w *wfHarness, _, fix handler) {
			w.cfg.DailyRuns = 2 // the implement run and the fix's first try
			w.cfg.SupervisorInterval = 30 * time.Hour
			w.handle(contract.StageAddress, inTurn(flaky, fix))
		}, []int{1, 2}},
	} {
		t.Run(c.name, func(t *testing.T) {
			w, item := gateFixItem(t)
			w.cfg.Item.Policy.MaxGateFixes = 1
			w.cfg.SupervisorInterval = 5 * time.Hour
			c.setup(w, w.handlers[contract.StageImplement], w.handlers[contract.StageAddress])
			w.closeAt(w.cfg.SupervisorInterval-time.Hour, nil, &item) // an item that escalated
			w.runProject()
			if states := w.rec.states(); !slices.Contains(states, core.StateWaitingLimit) || !slices.Contains(states, core.StateMerged) {
				t.Errorf("states %v, want waiting_limit and merged", states)
			}
			if recs := eventsOf(statusRecords(t, w.harness, item), contract.EventGateFix); len(recs) != 1 || recs[0].Attempt != 1 {
				t.Errorf("gate_fix records %+v, want one for fix 1", recs)
			}
			if got := w.rec.fixAttempts(contract.StageAddress); !slices.Equal(got, c.attempts) {
				t.Errorf("the fix's runs have the attempts %v, want %v", got, c.attempts)
			}
		})
	}
}

// helplessFixes are items that are allowed one fix of each kind, on a check
// that no fix helps. others are the runs of the fix's stage that are no fix.
var helplessFixes = []struct {
	name   string
	setup  func(t *testing.T) (w *wfHarness, item ports.ItemRef, others int)
	stage  contract.Stage
	event  contract.StatusEvent
	reason string
}{
	{"gate fix", func(t *testing.T) (*wfHarness, ports.ItemRef, int) {
		w, item := gateFixItem(t)
		branch := "agent/" + string(item)
		push := failingCI(branch)
		w.handle(contract.StageAddress, func(h *harness, in contract.Input, out string) string {
			push(h, in, out)
			return resultJSON(in, "done", map[string]any{"head": h.head(branch), "replies": []any{}, "manual_replies": []any{}})
		})
		w.cfg.Item.Policy.MaxGateFixes = 1
		return w, item, 0
	}, contract.StageAddress, contract.EventGateFix, core.ReasonGateFailed},
	{"environment fix", func(t *testing.T) (*wfHarness, ports.ItemRef, int) {
		w, item, _ := envWF(t, slices.Repeat([]int{1}, 10)...)
		w.cfg.Item.Policy.MaxEnvironmentFixes = 1
		return w, item, 1
	}, contract.StageImplement, contract.EventEnvironmentFix, core.ReasonEnvironmentCheckFailed},
}

// FR-6 AC11, FR-3 AC6, TECHNICAL-SPEC §8.4, §8.5 (issue #688, review of PR #687,
// R10): no worker takes the record of the item's only fix for 5 minutes. The
// owner pauses the item at 6 minutes and resumes it at 8, a provider hold
// starts at 10, and a host is there after 20. The hold refuses the fix's run,
// whose count the resume has taken back already. One fix runs, with a record,
// and then the item escalates.
func TestFR6AC11_FR3AC6_APauseBeforeARefusalGivesNoExtraFix(t *testing.T) {
	for _, c := range helplessFixes {
		t.Run(c.name, func(t *testing.T) {
			w, item, others := c.setup(t)
			w.cfg.SupervisorInterval = 5 * time.Hour
			noTakerFor(w, map[string]int{"PostStatus": 1}, 20*time.Minute)
			w.ownerAt(6*time.Minute, item, core.CommandPause)
			w.ownerAt(8*time.Minute, item, core.CommandResume)
			holdAt(w, c.stage, 10*time.Minute)
			w.closeAt(4*time.Hour, nil, &item)
			w.runProject()
			if states := w.rec.states(); !slices.Contains(states, core.StatePaused) || !slices.Contains(states, core.StateWaitingLimit) {
				t.Errorf("states %v, want paused and waiting_limit", states)
			}
			recs := statusRecords(t, w.harness, item)
			if fixes := eventsOf(recs, c.event); len(fixes) != 1 || fixes[0].Attempt != 1 {
				t.Errorf("records %+v, want one for fix 1", fixes)
			}
			if esc := eventsOf(recs, contract.EventEscalate); len(esc) != 1 || esc[0].Reason != c.reason || esc[0].Attempt != 1 {
				t.Errorf("escalations %+v, want one %s after 1 fix", esc, c.reason)
			}
			if got := w.runs(c.stage) - others; got != 1 {
				t.Errorf("%d fixes ran, want 1", got)
			}
		})
	}
}

// FR-12 AC5, TECHNICAL-SPEC §8.4 "Older items" (work plan #688 D1): the version
// of the count is read only at a decision that the two counts make differently.
// An earlier read, in the replay of an item that moved from older code, would
// leave that item with the older count for good. An item that has the old
// version decides as older code did.
func TestFR12AC5_TheFixCountVersionIsReadOnlyWhereTheCountsDiffer(t *testing.T) {
	for _, c := range []struct {
		name    string
		daily   int // the daily limit; 1 refuses the fix's first request
		limited int // the fix's runs that reach their provider's limit
		events  int // the event limit, after which the item continues as new
		version workflow.Version
		reads   bool
		want    ports.CloseReason
	}{
		{"no limit", 0, 0, 0, 1, false, ports.CloseCompleted},
		{"a limit that both count alike", 1, 0, 0, 1, false, ports.CloseCompleted},
		{"the same, and the item continues as new", 1, 0, 1, 1, false, ports.CloseCompleted},
		{"a limit that they count differently", 0, 1, 0, 1, true, ports.CloseCompleted},
		{"the same with the old version", 0, 1, 0, workflow.DefaultVersion, true, ports.CloseNotDone},
	} {
		t.Run(c.name, func(t *testing.T) {
			w, item := gateFixItem(t)
			w.cfg.Item.Policy.MaxGateFixes = 1
			w.cfg.DailyRuns = c.daily
			w.cfg.Item.EventLimit = c.events
			w.cfg.SupervisorInterval = 5 * 24 * time.Hour
			if c.daily == 0 {
				w.cfg.SupervisorInterval = 5 * time.Hour
			}
			w.handle(contract.StageAddress, limitedThen(c.limited, time.Minute, "claude:me", w.handlers[contract.StageAddress]))
			reads := 0
			w.env.OnGetVersion(fixCountVersion, workflow.DefaultVersion, workflow.Version(1)).Return(
				func(string, workflow.Version, workflow.Version) workflow.Version { reads++; return c.version })
			w.env.OnGetVersion(mock.Anything, workflow.DefaultVersion, workflow.Version(1)).Return(workflow.Version(1))
			w.env.RegisterDelayedCallback(func() { _ = w.f.CloseItem(fake.Owner, item, ports.CloseNotDone) }, w.cfg.SupervisorInterval-time.Hour)
			w.runProject()
			if (reads > 0) != c.reads {
				t.Errorf("the version was read %d times, want it read: %t", reads, c.reads)
			}
			if got := w.itemState(item).CloseReason; got != c.want {
				t.Errorf("the item closed as %s, want %s; states %v", got, c.want, w.rec.states())
			}
		})
	}
}

// TECHNICAL-SPEC §8.4 "Older items" (work plan #688 D4, review of PR #722, R1):
// the older count ends when the item continues as new, a count below 0
// included. An item that reached -1 with the old version, and then continues
// with the new one, gets the one fix it may have, with its record. A run that
// began at -1 in older code keeps the old version, and with it the extra fix
// that its history holds.
func TestFR6AC11_FR3AC6_ACountBelowZeroEndsAtContinueAsNew(t *testing.T) {
	for _, c := range []struct {
		name string
		old  int // the reads of the version that give the old one
		runs int // of the fixes' handler
	}{
		{"the next run has the new version", 1, 1},
		{"every run has the old version", 1000, 2},
	} {
		for _, k := range helplessFixes {
			t.Run(k.name+": "+c.name, func(t *testing.T) {
				w, item, others := k.setup(t)
				w.cfg.Item.EventLimit = 1
				w.cfg.SupervisorInterval = 5 * time.Hour
				noTakerFor(w, map[string]int{"PostStatus": 1}, 20*time.Minute)
				w.ownerAt(6*time.Minute, item, core.CommandPause)
				w.ownerAt(8*time.Minute, item, core.CommandResume)
				holdAt(w, k.stage, 10*time.Minute)
				w.closeAt(4*time.Hour, nil, &item)
				reads := 0
				w.env.OnGetVersion(fixCountVersion, workflow.DefaultVersion, workflow.Version(1)).Return(
					func(string, workflow.Version, workflow.Version) workflow.Version {
						if reads++; reads <= c.old {
							return workflow.DefaultVersion
						}
						return 1
					})
				w.env.OnGetVersion(mock.Anything, workflow.DefaultVersion, workflow.Version(1)).Return(workflow.Version(1))
				w.runProject()
				recs := statusRecords(t, w.harness, item)
				if fixes := eventsOf(recs, k.event); len(fixes) != 1 || fixes[0].Attempt != 1 {
					t.Errorf("records %+v, want one for fix 1", fixes)
				}
				if esc := eventsOf(recs, contract.EventEscalate); len(esc) != 1 || esc[0].Reason != k.reason {
					t.Errorf("escalations %+v, want one %s", esc, k.reason)
				}
				if got := w.runs(k.stage) - others; got != c.runs {
					t.Errorf("%d fixes ran, want %d", got, c.runs)
				}
			})
		}
	}
}
