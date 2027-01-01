package core

import (
	"testing"

	"github.com/mayusuk/agent-loop/contract"
)

// A gate or environment fix that a limit stops (TECHNICAL-SPEC §8.4 "The
// record", §8.5 "Counting", issue #688), on one head that keeps failing.

// fixKind drives the two kinds of fix through the same steps.
type fixKind struct {
	name   string
	policy Policy // with one fix
	start  func(t *testing.T, p Policy) *harness
	// fails answers the next gate read or environment check with a failure.
	fails  func(h *harness)
	count  func(s ItemState) int
	event  contract.StatusEvent
	reason string // the escalation when no fix is left
}

func fixKinds() []fixKind {
	env := envPolicy()
	env.MaxEnvironmentFixes = 1
	return []fixKind{
		{"gate fix", Policy{MaxGateFixes: 1},
			func(t *testing.T, p Policy) *harness {
				return newHarness(t, p).manual().start(nil).implemented("h1").gates("h1", fail("test"))
			},
			func(h *harness) { h.state(StateChecking).gates("h1", fail("test")) },
			func(s ItemState) int { return s.GateFixes }, contract.EventGateFix, ReasonGateFailed},
		{"environment fix", env,
			func(t *testing.T, p Policy) *harness {
				return newHarness(t, p).start(nil).held("h1").env(EnvironmentFailed)
			},
			func(h *harness) { h.state(StateVerifying).env(EnvironmentFailed) },
			func(s ItemState) int { return s.EnvironmentFixes }, contract.EventEnvironmentFix, ReasonEnvironmentCheckFailed},
	}
}

// failsOnce ends the fix's run as failed, so its retry, attempt 2, starts.
func failsOnce(h *harness) { h.result(contract.OutcomeFailed) }

// crashesOnce starts the crash rerun of the fix's run.
func crashesOnce(h *harness) { h.do(StageCrashed{At: h.at(), RunID: h.runID()}) }

func pauseAndResume(h *harness) { h.cmd(CommandPause).cmd(CommandResume) }

// reportsItsLimit ends the fix's run at its provider's limit.
func reportsItsLimit(h *harness) {
	at := h.at()
	h.do(StageResult{At: at, RunID: h.runID(), Stage: h.s.Run.Stage, Outcome: contract.OutcomeFailed,
		RetryAt: at.Time.Add(2 * MinProviderWait), Scope: "claude:me"})
}

func dailyLimited(h *harness) { h.do(DailyLimitReached{At: h.at(), RunID: h.runID()}) }

func heldBy(fix FixRecord) func(h *harness) { return func(h *harness) { h.holdRefuses(fix) } }

// TestFR6AC11_FR3AC6_AFixThatALimitStopsIsCountedOnce: each way a limit can
// stop a fix's run. After the wait the same check fails again. A fix whose
// record is posted goes on, with its attempt and no new record. One whose
// record isn't posted starts again as number 1. With one fix allowed, neither
// escalates, and the count is never below 0. old is what Policy.OldFixCount
// keeps for a gate fix: the count after that second failure, and whether the
// item escalated.
func TestFR6AC11_FR3AC6_AFixThatALimitStopsIsCountedOnce(t *testing.T) {
	type old struct {
		fixes     int
		escalates bool
	}
	same := old{1, false} // the older code counted this case right
	for _, c := range []struct {
		name     string
		before   func(h *harness) // from the fix's first run to the one stopped
		stop     func(h *harness)
		recorded bool // the record is posted before the stop
		resumed  bool // a resume took the count back before the stop
		attempt  int
		crashes  int
		old      old
	}{
		{"its provider's limit, on the first try", nil, reportsItsLimit, true, false, 1, 0, old{1, true}},
		{"its provider's limit, on a retry", failsOnce, reportsItsLimit, true, false, 2, 0, old{1, true}},
		{"its provider's limit, on a crash rerun", crashesOnce, reportsItsLimit, true, false, 1, 1, old{1, true}},
		{"a hold on its first request", nil, heldBy(""), false, false, 1, 0, old{1, true}},
		{"a hold on the first request of its retry", failsOnce, heldBy(""), true, false, 2, 0, old{1, true}},
		{"a hold on the first request of its crash rerun", crashesOnce, heldBy(""), true, false, 1, 1, old{1, true}},
		{"a hold on its second request, before the record", nil, heldBy(FixNotPosted), false, false, 1, 0, same},
		{"a hold on its second request, after the record", nil, heldBy(FixPosted), true, false, 1, 0, same},
		{"a hold on the second request of its retry", failsOnce, heldBy(FixPosted), true, false, 2, 0, same},
		{"the daily limit", nil, dailyLimited, false, false, 1, 0, same},
		{"the daily limit, on its retry", failsOnce, dailyLimited, true, false, 2, 0, old{1, true}},
		{"the daily limit, on its crash rerun", crashesOnce, dailyLimited, true, false, 1, 1, old{1, true}},

		{"a pause, then the daily limit", pauseAndResume, dailyLimited, false, true, 1, 0, old{0, false}},
		{"a pause, then a hold on its first request", pauseAndResume, heldBy(""), false, true, 1, 0, same},
		{"a pause, then a hold on its second request, before the record", pauseAndResume, heldBy(FixNotPosted), false, true, 1, 0, old{0, false}},
		{"a pause, then a hold on its second request, after the record", pauseAndResume, heldBy(FixPosted), true, true, 1, 0, old{0, false}},
		{"a pause, then its provider's limit", pauseAndResume, reportsItsLimit, true, true, 1, 0, same},
	} {
		for _, k := range fixKinds() {
			t.Run(k.name+": "+c.name, func(t *testing.T) {
				h := k.start(t, k.policy)
				if rs := h.runStage(); rs.Status == nil || rs.Status.Event != k.event || rs.Status.Attempt != 1 || k.count(h.s) != 1 {
					t.Fatalf("the first fix: status %+v, %d fixes", rs.Status, k.count(h.s))
				}
				if c.before != nil {
					c.before(h)
				}
				c.stop(h)
				counted := 0
				if c.recorded && !c.resumed {
					counted = 1
				}
				if got := k.count(h.state(StateWaitingLimit).s); got != counted {
					t.Errorf("%d fixes counted during the wait, want %d", got, counted)
				}
				h.waitOver()
				k.fails(h)
				rs := h.runStage()
				if rs.Attempt != c.attempt || h.s.Run.Crashes != c.crashes {
					t.Errorf("attempt %d, crashes %d after the wait, want %d and %d", rs.Attempt, h.s.Run.Crashes, c.attempt, c.crashes)
				}
				switch {
				case c.recorded && rs.Status != nil:
					t.Errorf("the same fix has a second record %+v", rs.Status)
				case !c.recorded && (rs.Status == nil || rs.Status.Event != k.event || rs.Status.Attempt != 1):
					t.Errorf("the fix that starts again has the record %+v, want number 1", rs.Status)
				}
				if !c.recorded {
					counted = 1
				}
				if got := k.count(h.s); got != counted {
					t.Errorf("%d fixes after the wait, want %d", got, counted)
				}
				if c.resumed && c.recorded {
					return // the new count has its one fix left
				}
				// The fix ends with nothing fixed, and none is left.
				h.blockedOn(DependencyDone)
				k.fails(h)
				h.escalation(k.reason)
			})
		}
		t.Run("older histories, gate fix: "+c.name, func(t *testing.T) {
			k := fixKinds()[0]
			k.policy.OldFixCount = true
			h := k.start(t, k.policy)
			if c.before != nil {
				c.before(h)
			}
			c.stop(h)
			h.waitOver()
			k.fails(h)
			if got := (old{k.count(h.s), h.s.State == StateEscalated}); got != c.old {
				t.Errorf("fixes and escalated = %+v, want %+v as before #688", got, c.old)
			}
		})
	}
}

// TestFR3AC6_AResumeBeforeAnUntrustedHeadKeepsTheCountAtZero: the trust check
// refuses an environment fix as a limit does.
func TestFR3AC6_AResumeBeforeAnUntrustedHeadKeepsTheCountAtZero(t *testing.T) {
	k := fixKinds()[1]
	h := k.start(t, k.policy)
	pauseAndResume(h)
	h.refuse(untrusted("x1"))
	if h.escalation(ReasonUntrustedCommit); h.s.EnvironmentFixes != 0 {
		t.Errorf("%d fixes, want 0", h.s.EnvironmentFixes)
	}
}

// TestFR6AC11_FR3AC6_AResumeBeforeARefusalGivesNoExtraFix is the pause case of
// issue #688 to its end: a pause and a resume while a fix's first run waits,
// then a refusal. One fix is allowed, so one runs, with a record, before the
// item escalates. Older histories run a second one, which has no record.
func TestFR6AC11_FR3AC6_AResumeBeforeARefusalGivesNoExtraFix(t *testing.T) {
	for _, k := range fixKinds() {
		for by, refuse := range map[string]func(*harness){"the daily limit": dailyLimited, "a hold": heldBy(FixNotPosted)} {
			for _, old := range []bool{false, true} {
				p := k.policy
				p.OldFixCount = old
				h := k.start(t, p)
				pauseAndResume(h)
				refuse(h)
				if want := map[bool]int{false: 0, true: -1}[old]; k.count(h.s) != want {
					t.Errorf("%s, %s, old %t: %d fixes after the refusal, want %d", k.name, by, old, k.count(h.s), want)
				}
				h.waitOver()
				runs, records := 0, 0
				for k.fails(h); h.s.State != StateEscalated && runs < 10; k.fails(h) {
					if runs++; h.runStage().Status != nil {
						records++
					}
					h.blockedOn(DependencyDone)
				}
				h.escalation(k.reason)
				if want := map[bool]int{false: 1, true: 2}[old]; runs != want || records != 1 {
					t.Errorf("%s, %s, old %t: %d fixes ran with %d records, want %d with 1", k.name, by, old, runs, records, want)
				}
			}
		}
	}
}
