package core

import (
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
	"time"

	"github.com/mayusuk/agent-loop/contract"
)

// The ends of a gate fix's run, and the refusals around it (TECHNICAL-SPEC
// §8.4, work plan #668 "The gate-fix count").

// goesOn is an item whose gate fix 1 goes on after a hold refused it on h1.
func goesOn(t *testing.T, p Policy) *harness {
	t.Helper()
	h := newHarness(t, p).manual().start(nil).implemented("h1")
	h.gates("h1", fail("test"))
	h.gateFix(1, "test")
	h.holdRefuses(FixPosted).waitOver()
	h.gates("h1", fail("test")).addressMode(contract.ModeGateFailed)
	if rs := h.runStage(); rs.Status != nil || h.s.GateFixes != 1 {
		t.Fatalf("the fix that goes on: status %+v, %d fixes", rs.Status, h.s.GateFixes)
	}
	return h
}

func (h *harness) holdRefuses(fix FixRecord) *harness {
	h.t.Helper()
	at := h.at()
	return h.do(ProviderLimitReached{At: at, RunID: h.runID(), Until: at.Time.Add(time.Hour), Fix: fix})
}

func (h *harness) reportsLimit() *harness {
	h.t.Helper()
	at := h.at()
	return h.do(StageResult{At: at, RunID: h.runID(), Stage: contract.StageAddress, Outcome: contract.OutcomeFailed,
		RetryAt: at.Time.Add(time.Hour), Scope: "claude:me"})
}

// waitOver ends the item's limit wait, if it waits.
func (h *harness) waitOver() *harness {
	h.t.Helper()
	if w := h.s.LimitWait; h.s.State == StateWaitingLimit && w.Reason == WaitProviderLimit {
		h.n += int(w.Until.Sub(t0)/time.Minute) + 1 - h.n
		return h.do(ProviderLimitEnded{h.at()})
	}
	return h.do(DayBoundary{At: h.at()})
}

func (h *harness) blockedOn(s DependencyState) *harness {
	h.t.Helper()
	b := &BlockedOutcome{Dependency: "9", State: s}
	if s == "" {
		b = nil
	}
	return h.do(StageResult{At: h.at(), RunID: h.runID(), Stage: h.s.Run.Stage, Outcome: contract.OutcomeBlocked, Blocked: b})
}

// TestFR6AC11_EveryEndOfAGateFixThatGoesOn: each way the run can end. A fix
// that had its turn is over: the next failed read, on any head, is a new fix,
// or an escalation when none is left (review of PR #687, R9).
func TestFR6AC11_EveryEndOfAGateFixThatGoesOn(t *testing.T) {
	moved := func(head string) func(h *harness) {
		return func(h *harness) { h.do(RunMoved{At: h.at(), RunID: h.runID(), Head: head}) }
	}
	for name, end := range map[string]func(h *harness){
		"done with a new head": func(h *harness) { h.pushed("h2") },
		"done, and the branch goes back to the old head": func(h *harness) {
			h.pushed("h2")
			h.do(HeadMoved{At: h.at(), Commit: "h1"})
		},
		"the head had moved":                   moved("h2"),
		"blocked on a dependency that is done": func(h *harness) { h.blockedOn(DependencyDone) },
		"blocked on an open dependency that then ends": func(h *harness) {
			h.blockedOn(DependencyOpen).do(DependencyClosed{At: h.at(), Dependency: "9", Done: true})
		},
		"the head had moved, and goes back": func(h *harness) {
			moved("h2")(h)
			h.do(HeadMoved{At: h.at(), Commit: "h1"})
		},
		"a retry is blocked": func(h *harness) {
			h.result(contract.OutcomeFailed)
			h.blockedOn(DependencyDone)
		},
		"a crash rerun is blocked": func(h *harness) {
			h.do(StageCrashed{At: h.at(), RunID: h.runID()})
			h.blockedOn(DependencyDone)
		},
		"a daily limit, then blocked": func(h *harness) {
			h.do(DailyLimitReached{At: h.at(), RunID: h.runID()})
			h.waitOver().gates("h1", fail("test"))
			h.blockedOn(DependencyDone)
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := goesOn(t, Policy{MaxGateFixes: 1})
			end(h)
			h.state(StateChecking).gates(h.s.Change.Head, fail("test"))
			h.escalation(ReasonGateFailed)

			h = goesOn(t, Policy{MaxGateFixes: 2})
			end(h)
			h.gates(h.s.Change.Head, fail("test"))
			h.gateFix(2, "test")
		})
	}
	for name, c := range map[string]struct {
		end    func(h *harness)
		reason string
	}{
		"needs the owner":                {func(h *harness) { h.result(contract.OutcomeNeedsOwner) }, ReasonNeedsOwner},
		"blocked on nothing":             {func(h *harness) { h.blockedOn("") }, ReasonBlockedNoDependency},
		"blocked on a dropped item":      {func(h *harness) { h.blockedOn(DependencyNotDone) }, ReasonDependencyNotDone},
		"timed out":                      {func(h *harness) { h.do(StageTimedOut{At: h.at(), RunID: h.runID()}) }, ReasonTimeLimit},
		"an untrusted change":            {func(h *harness) { h.refuse(untrusted("x1")) }, ReasonUntrustedCommit},
		"failed until no attempt's left": {func(h *harness) { h.repeat(func() { h.result(contract.OutcomeFailed) }) }, ReasonRetriesExhausted},
		"done without a new head":        {func(h *harness) { h.repeat(func() { h.pushed("h1") }) }, ReasonRetriesExhausted},
		"a result that isn't allowed": {func(h *harness) {
			h.repeat(func() {
				h.do(StageResult{At: h.at(), RunID: h.runID(), Stage: contract.StageReview, Outcome: contract.OutcomeDone})
			})
		}, ReasonRetriesExhausted},
		"crashed four times": {func(h *harness) { h.repeat(func() { h.do(StageCrashed{At: h.at(), RunID: h.runID()}) }) }, ReasonWorkerLost},
		"provider limits use up the wait": {func(h *harness) {
			h.repeat(func() {
				if h.reportsLimit(); h.s.State == StateWaitingLimit {
					h.waitOver().gates("h1", fail("test"))
				}
			})
		}, ReasonProviderLimit},
	} {
		t.Run(name, func(t *testing.T) {
			h := goesOn(t, Policy{MaxGateFixes: 1})
			c.end(h)
			h.escalation(c.reason)
			if h.s.GateFixes != 1 {
				t.Errorf("%d fixes, want 1", h.s.GateFixes)
			}
			// The owner's resume starts the count again.
			h.owner(MarkerNeedsOwner, false)
			if h.s.GateFixes != 0 || h.s.GateFixKept != nil {
				t.Errorf("after the resume %d fixes, kept %+v", h.s.GateFixes, h.s.GateFixKept)
			}
		})
	}
	t.Run("the environment check comes before the new head's gates", func(t *testing.T) {
		p := envPolicy()
		p.MaxGateFixes = 1
		h := newHarness(t, p).manual().start(nil).held("h1").env(EnvironmentPassed).posted()
		h.gates("h1", fail("test"))
		h.gateFix(1, "test")
		h.holdRefuses(FixPosted).waitOver().gates("h1", fail("test"))
		h.held("h2").env(EnvironmentPassed).posted()
		h.do(HeadMoved{At: h.at(), Commit: "h1"})
		h.gates("h1", fail("test"))
		if h.s.State == StateAddressing {
			t.Errorf("another gate fix, %d counted; want none left", h.s.GateFixes)
		}
	})
}

// repeat does step while the item's gate fix runs, at most 1000 times.
func (h *harness) repeat(step func()) {
	h.t.Helper()
	for range 1000 {
		if h.s.State != StateAddressing {
			return
		}
		step()
	}
	h.t.Fatalf("still %s after 1000 times", h.s.State)
}

// fixModel is what the gate-fix count must be, told from the events alone.
type fixModel struct {
	fixes   int  // gate_fix records posted since the last resume
	pending bool // the run's record isn't posted yet
	before  bool // the fix started before the last resume, which took its count back
	kept    bool // a limit stopped the fix, which goes on
	head    string
	attempt int
	crashes int
	turns   int // fixes started since the last resume that had their turn
}

func (m *fixModel) admitted() {
	if m.pending && !m.before {
		m.fixes++
	}
	m.pending = false
}

// ended is an end that isn't a limit's, a retry's or a crash rerun's.
func (m *fixModel) ended() {
	m.admitted()
	m.kept = false
	if !m.before {
		m.turns++
	}
}

// limited is a limit that stops the run once its record is posted.
func (m *fixModel) limited() { m.admitted(); m.kept = true }

// refused is a refusal of the run's first request for a slot: a fix with no
// record isn't one yet, and any other goes on.
func (m *fixModel) refused() {
	if m.pending {
		m.pending = false
	} else {
		m.limited()
	}
}

// resumed is a pause and its end while the fix's run is in progress. The core
// doesn't count a record that is posted after it (#719).
func (m *fixModel) resumed() { m.fixes, m.turns, m.before = 0, 0, true }

type fixStep struct {
	name string
	do   func(h *harness, m *fixModel)
}

// fixSteps are the events that can come next.
func fixSteps(h *harness) []fixStep {
	moved := func(to string) fixStep {
		return fixStep{"head to " + to, func(h *harness, m *fixModel) { h.do(HeadMoved{At: h.at(), Commit: to}) }}
	}
	fresh := fmt.Sprintf("n%d", h.n)
	pause := fixStep{"pause and resume", func(h *harness, m *fixModel) {
		h.cmd(CommandPause).cmd(CommandResume)
		*m = fixModel{}
	}}
	switch h.s.State {
	case StateChecking:
		steps := []fixStep{{"gates fail", func(h *harness, m *fixModel) {
			h.gates(h.s.Change.Head, fail("test"))
			m.gatesFailed(h)
		}}, moved(fresh), pause}
		if h.s.Change.Head != "h1" {
			steps = append(steps, moved("h1"))
		}
		return steps
	case StateWaitingLimit:
		steps := []fixStep{{"wait over", func(h *harness, m *fixModel) { h.waitOver() }}, moved(fresh), pause}
		if h.s.LimitWait.Reason == WaitProviderLimit {
			steps = append(steps, fixStep{"owner ends the wait", func(h *harness, m *fixModel) {
				h.cmd(CommandResume)
				m.attempt, m.crashes = 1, 0
			}})
		}
		return steps
	case StateBlocked:
		return []fixStep{{"dependency done", func(h *harness, m *fixModel) {
			h.do(DependencyClosed{At: h.at(), Dependency: "9", Done: true})
		}}}
	case StateEscalated:
		return []fixStep{{"owner resumes", func(h *harness, m *fixModel) {
			h.owner(MarkerNeedsOwner, false)
			*m = fixModel{}
		}}}
	case StateAddressing:
	default:
		return nil
	}
	again := func(m *fixModel, attempt, crashes int) { m.admitted(); m.attempt, m.crashes = attempt, crashes }
	steps := []fixStep{
		{"done", func(h *harness, m *fixModel) { h.pushed(fresh); m.ended() }},
		{"run moved", func(h *harness, m *fixModel) {
			h.do(RunMoved{At: h.at(), RunID: h.runID(), Head: fresh})
			m.ended()
		}},
		{"blocked, done", func(h *harness, m *fixModel) { h.blockedOn(DependencyDone); m.ended() }},
		{"blocked, open", func(h *harness, m *fixModel) { h.blockedOn(DependencyOpen); m.ended() }},
		{"needs owner", func(h *harness, m *fixModel) { h.result(contract.OutcomeNeedsOwner); m.ended() }},
		{"failed", func(h *harness, m *fixModel) { h.result(contract.OutcomeFailed); again(m, m.attempt+1, 0) }},
		{"crashed", func(h *harness, m *fixModel) {
			h.do(StageCrashed{At: h.at(), RunID: h.runID()})
			again(m, m.attempt, m.crashes+1)
		}},
		{"crashed after a push", func(h *harness, m *fixModel) {
			h.do(StageCrashed{At: h.at(), RunID: h.runID(), Pushed: fresh})
			again(m, m.attempt, m.crashes+1)
		}},
		{"hold after the record", func(h *harness, m *fixModel) { h.holdRefuses(FixPosted); m.limited() }},
		{"hold on the first request", func(h *harness, m *fixModel) { h.holdRefuses(""); m.refused() }},
		{"daily limit", func(h *harness, m *fixModel) {
			h.do(DailyLimitReached{At: h.at(), RunID: h.runID()})
			m.refused()
		}},
		{"provider's limit", func(h *harness, m *fixModel) { h.reportsLimit(); m.limited() }},
		{"pause and resume", func(h *harness, m *fixModel) {
			h.cmd(CommandPause).cmd(CommandResume)
			m.resumed()
		}},
		{"daily limit during a pause", func(h *harness, m *fixModel) {
			run := h.runID()
			h.cmd(CommandPause).do(DailyLimitReached{At: h.at(), RunID: run}).cmd(CommandResume)
			*m = fixModel{}
		}},
	}
	if h.s.Run.GateFix > 0 {
		steps = append(steps, fixStep{"hold before the record", func(h *harness, m *fixModel) { h.holdRefuses(FixNotPosted); m.pending = false }})
	}
	return steps
}

// gatesFailed says what the read of failed gates that h just decided must start.
func (m *fixModel) gatesFailed(h *harness) {
	h.t.Helper()
	head := h.s.Change.Head
	switch goesOn := m.kept && m.head == head; {
	case goesOn:
		h.addressMode(contract.ModeGateFailed)
		if rs := h.runStage(); rs.Status != nil || rs.Attempt != m.attempt || h.s.Run.Crashes != m.crashes {
			h.t.Fatalf("status %+v, attempt %d, crashes %d; want the same fix, attempt %d, crashes %d", rs.Status, rs.Attempt, h.s.Run.Crashes, m.attempt, m.crashes)
		}
	case m.fixes >= h.p.maxGateFixes():
		h.escalation(ReasonGateFailed)
	default:
		h.gateFix(m.fixes+1, "test")
		m.pending, m.before, m.head, m.attempt, m.crashes = true, false, head, 1, 0
	}
	m.kept = false
}

// check compares the item with the model after a step.
func (m *fixModel) check(h *harness) {
	h.t.Helper()
	want := m.fixes
	if m.pending && !m.before {
		want++
	}
	if h.s.State != StateEscalated && h.s.GateFixes != want || h.s.GateFixes < 0 || h.s.GateFixes > h.p.maxGateFixes() {
		h.t.Fatalf("GateFixes = %d in %s, want %d", h.s.GateFixes, h.s.State, want)
	}
	if m.turns > h.p.maxGateFixes() {
		h.t.Fatalf("%d gate fixes had their turn since the last resume, and the limit is %d", m.turns, h.p.maxGateFixes())
	}
}

// step runs one step on copies of the item and the model.
func (st fixStep) step(h *harness, m fixModel) (*harness, fixModel) {
	h.t.Helper()
	c := *h
	c.s = h.s.Clone()
	st.do(&c, &m)
	m.check(&c)
	return &c, m
}

// TestFR6AC11_TheGateFixCountInEveryOrder tries every order of the events
// around a gate fix up to a depth, and long random ones: each fix has one
// record and one count, whatever stops its runs, and max_gate_fixes always
// ends them.
func TestFR6AC11_TheGateFixCountInEveryOrder(t *testing.T) {
	for _, max := range []int{1, 2} {
		first := func() (*harness, fixModel) {
			h := newHarness(t, Policy{MaxGateFixes: max}).manual().start(nil).implemented("h1")
			h.gates("h1", fail("test"))
			m := fixModel{}
			m.gatesFailed(h)
			return h, m
		}
		var path []string
		t.Cleanup(func() {
			if t.Failed() {
				t.Logf("max_gate_fixes %d, after the first gate fix starts: %s", max, strings.Join(path, ", "))
			}
		})
		n := 0
		var every func(h *harness, m fixModel, depth int)
		every = func(h *harness, m fixModel, depth int) {
			if depth == 0 {
				return
			}
			for _, st := range fixSteps(h) {
				path = append(path, st.name)
				n++
				next, nm := st.step(h, m)
				every(next, nm, depth-1)
				path = path[:len(path)-1]
			}
		}
		h, m := first()
		every(h, m, 6)

		rnd := rand.New(rand.NewPCG(668, uint64(max)))
		for range 500 {
			path = path[:0]
			h, m := first()
			for range 80 {
				ss := fixSteps(h)
				st := ss[rnd.IntN(len(ss))]
				path = append(path, st.name)
				h, m = st.step(h, m)
			}
		}
		t.Logf("max_gate_fixes %d: %d steps in every order", max, n)
	}
}
