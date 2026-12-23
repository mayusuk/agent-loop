package core

import (
	"fmt"
	"maps"
	"math/rand"
	"testing"
	"time"

	"github.com/mayusuk/agent-loop/contract"
)

// pushWorld is an item's branch as git has it, with what the item workflow and
// the code host's feed would tell the core about it.
type pushWorld struct {
	r       *rand.Rand
	s       ItemState
	p       Policy
	n       int
	parents map[string][]string
	head    string
	base    string
	// coder are the commits a coder pushed, by D47. passed are those in the
	// history of a head that passed a check.
	coder, passed map[string]bool
	// feed are the head moves the core hasn't heard of yet.
	feed []string
	// ask is the last action that waits for an answer, and started the
	// branch's head when it was given.
	ask     Action
	started string
	// rechecks counts the environment checks in a row that no failure, head
	// move or missing answer explains, and seen what the walk reached.
	rechecks int
	seen     map[string]int
	log      []string
	fail     func(string)
}

func (w *pushWorld) commit(parents ...string) string {
	w.n++
	c := fmt.Sprintf("c%d", w.n)
	w.parents[c] = parents
	return c
}

func (w *pushWorld) history(c string) map[string]bool {
	out := map[string]bool{}
	for todo := []string{c}; len(todo) > 0; todo = todo[1:] {
		if todo[0] != "" && !out[todo[0]] {
			out[todo[0]] = true
			todo = append(todo, w.parents[todo[0]]...)
		}
	}
	return out
}

// push puts n commits on the branch in one push, or in place of its last one.
func (w *pushWorld) push(n int, coder, force bool) {
	on := w.head
	if force && on != "" && len(w.parents[on]) > 0 && w.parents[on][0] != "" {
		on = w.parents[on][0]
	}
	for range n {
		on = w.commit(on)
		w.coder[on] = coder
		if w.s.Change != nil {
			w.feed = append(w.feed, on)
		}
	}
	w.head = on
}

func (w *pushWorld) unchecked(head string) string {
	for c := range w.history(head) {
		if w.coder[c] && !w.passed[c] {
			return c
		}
	}
	return ""
}

func (w *pushWorld) stopped() bool {
	return (w.s.State == StatePaused || w.s.State == StateEscalated) && w.s.Running != StateAddressing && w.s.Running != StateImplementing
}

func (w *pushWorld) do(e Event) {
	was := w.stopped()
	next, acts := Decide(w.s, e, w.p)
	rec := acts[len(acts)-1].(RecordDecision).Record
	w.log = append(w.log, fmt.Sprintf("%s %+v: %s/%s, head %s, change %+v, unchecked %+v: %s", e.Name(), e, next.State, next.Running, w.head, next.Change, next.Unchecked, rec.Rule))
	w.s = next
	if w.stopped() && !was {
		// What the core hasn't heard of by now is the owner's (D47).
		known := map[string]bool{}
		for _, u := range next.Unchecked {
			maps.Copy(known, w.history(u.Head))
		}
		for _, c := range w.feed {
			if !known[c] {
				w.coder[c] = false
			}
		}
	}
	if waits := next.State == StateVerifying || next.Running == StateVerifying; waits != next.Held.inFlight() {
		w.fail("the item waits in verifying for nothing, or nothing waits for a check")
	}
	for _, a := range acts {
		switch a := a.(type) {
		case RunStage:
			w.ask, w.started, w.rechecks = a, w.head, 0
		case CheckEnvironment:
			w.ask = a
			if w.rechecks++; w.rechecks > 3 {
				w.fail("the item checks its environment again and again")
			}
		case CheckGates, CheckMerge, PostHeld, UpdateBase, RerunGate:
			w.ask, w.rechecks = a, 0
		case Merge:
			w.ask = a
			if c := w.unchecked(a.Pinned); c != "" {
				w.fail("merges the unchecked commit " + c)
			}
			w.seen["merge"]++
		}
	}
}

func (w *pushWorld) at() At { return At{t0.Add(time.Duration(len(w.log)) * time.Minute)} }

// checkEnvironment answers as the item workflow does.
func (w *pushWorld) checkEnvironment(a CheckEnvironment) {
	e := EnvironmentChecked{At: w.at(), RunID: a.RunID, Head: w.head}
	if w.s.State == StatePaused || w.s.State == StateEscalated {
		e.Head, e.Answer = "", EnvironmentNotStarted
		w.rechecks = 0
		w.do(e)
		return
	}
	in, needs := w.history(w.head), false
	for _, u := range a.Unchecked {
		known := w.history(a.Passed)
		for _, k := range append([]string{w.base}, u.After...) {
			maps.Copy(known, w.history(k))
		}
		if known[u.Head] {
			e.Settled = append(e.Settled, u.Head)
			continue
		}
		if in[u.Head] {
			e.Contains = append(e.Contains, u.Head)
		}
		for c := range w.history(u.Head) {
			needs = needs || in[c] && !known[c]
		}
	}
	switch {
	case a.OnlyCoders && !needs:
		e.Answer = EnvironmentNotNeeded
		w.seen["not needed"]++
	case w.head == a.Passed:
		e.Answer = EnvironmentPassed
	default:
		if a.OnlyCoders {
			w.seen["check of a push"]++
			if w.unchecked(w.head) == "" {
				w.fail("checks a head with no unchecked commit of a coder")
			}
		}
		e.Answer = []EnvironmentAnswer{EnvironmentPassed, EnvironmentPassed, EnvironmentPassed, EnvironmentFailed, EnvironmentNoAnswer}[w.r.Intn(5)]
		if w.r.Intn(8) == 0 && !w.stopped() {
			w.push(1, true, false)
			e.Moved = w.head
		} else if e.Answer == EnvironmentPassed {
			maps.Copy(w.passed, w.history(w.head))
		}
	}
	if e.Moved != "" || e.Answer == EnvironmentFailed || e.Answer == EnvironmentNoAnswer {
		w.rechecks = 0
	}
	w.do(e)
}

// runStage ends a coder run or a review as its worker and workflow do.
func (w *pushWorld) runStage(a RunStage) {
	at := w.at()
	id := a.RunID
	if a.Stage == contract.StageReview {
		if w.head != a.Review.Commit {
			w.do(RunMoved{At: at, RunID: id, Head: w.head})
			return
		}
		if c := w.unchecked(w.head); c != "" {
			w.fail("reviews the unchecked commit " + c)
		}
		w.seen["review"]++
		o := &ReviewOutcome{Commit: a.Review.Commit, Kind: a.Review.Kind}
		if w.r.Intn(2) == 0 {
			o.Findings = []Finding{open4}
		}
		if w.r.Intn(6) == 0 {
			w.do(StageCrashed{At: at, RunID: id})
			return
		}
		w.do(StageResult{At: at, RunID: id, Stage: a.Stage, Outcome: contract.OutcomeDone, Review: o})
		return
	}
	if a.Change != "" && w.started != a.Head && w.r.Intn(4) == 0 {
		w.seen["refused on another head"]++
		w.do(DailyLimitReached{At: at, RunID: id, Pushed: w.head})
		return
	}
	if a.EnvironmentCheck != nil && w.head != a.EnvironmentCheck.Head ||
		a.Address != nil && a.Address.Mode == contract.ModeGateFailed && w.head != a.Head {
		w.do(RunMoved{At: at, RunID: id, Head: w.head})
		return
	}
	late := w.r.Intn(5) == 0
	n := w.r.Intn(3)
	if !late {
		w.push(n, true, w.r.Intn(6) == 0)
	}
	pushed := ""
	if w.head != w.started || w.head != a.Head {
		pushed = w.head
	}
	if n > 0 && w.r.Intn(3) > 0 && !late {
		res := StageResult{At: at, RunID: id, Stage: a.Stage, Outcome: contract.OutcomeDone, Held: true}
		if a.Address == nil {
			res.Implement = &ImplementOutcome{Head: w.head}
		} else {
			res.Address = &AddressOutcome{Head: w.head}
		}
		w.do(res)
		return
	}
	switch w.r.Intn(4) {
	case 0:
		w.do(StageCrashed{At: at, RunID: id, Pushed: pushed})
	case 1:
		w.do(StageTimedOut{At: at, RunID: id, Pushed: pushed})
	case 2:
		w.do(StageResult{At: at, RunID: id, Stage: a.Stage, Outcome: contract.OutcomeFailed, Pushed: pushed})
	default:
		w.do(StageResult{At: at, RunID: id, Stage: a.Stage, Outcome: contract.OutcomeFailed, RetryAt: at.Time.Add(time.Second), Pushed: pushed})
	}
	if late && !w.stopped() && w.s.Change != nil {
		w.seen["late push"]++
		w.push(1+n, true, false)
	}
}

// answer ends what the item waits for.
func (w *pushWorld) answer() {
	a := w.ask
	w.ask = nil
	at := w.at()
	switch a := a.(type) {
	case RunStage:
		w.runStage(a)
	case CheckEnvironment:
		w.checkEnvironment(a)
	case PostHeld:
		e := HeldPosted{At: at, Key: a.Key, Change: a.Change}
		if w.head != a.Head {
			e.Moved = w.head
		} else if a.Change == "" {
			e.Change = "57"
		}
		w.do(e)
	case CheckGates:
		g := Gate{Name: "test", State: []GateState{GatePass, GatePass, GatePass, GateFail, GateMissing}[w.r.Intn(5)]}
		e := GatesChecked{At: at, Head: a.Head, Gates: []Gate{g}, Conflicts: g.State == GateMissing}
		if g.State == GateFail && w.head != a.Head {
			e = GatesChecked{At: at, Head: a.Head, Moved: w.head}
		}
		w.do(e)
	case UpdateBase:
		switch {
		case w.head != a.Head:
			w.do(BaseUpdateRefused{At: at})
		case w.r.Intn(3) == 0:
			w.do(BaseConflicts{At: at})
		default:
			w.seen["base merge"]++
			w.base = w.commit(w.base)
			w.head = w.commit(w.head, w.base)
			w.feed = append(w.feed, w.head)
			w.do(BaseUpdated{At: at, Head: w.head})
		}
	case CheckMerge:
		w.do(MergeChecked{At: at, Head: w.head, ContainsBase: w.r.Intn(3) > 0, Gates: []Gate{{Name: "test", State: GatePass}}})
	case Merge:
		if w.head != a.Pinned {
			w.do(MergeResult{At: at, Outcome: MergeHeadMoved})
		} else {
			w.do(MergeResult{At: at, Outcome: MergeMerged})
		}
	}
}

// ownerStep pushes as the owner while the item is stopped, or resumes it.
func (w *pushWorld) ownerStep() {
	if w.s.Change != nil && w.r.Intn(2) == 0 {
		force := w.r.Intn(3) == 0
		w.seen[fmt.Sprintf("owner push, force %t", force)]++
		w.push(1+w.r.Intn(2), false, force)
		return
	}
	if w.s.Change != nil && w.r.Intn(8) == 0 {
		w.do(ChangeClosed{At: w.at(), By: RoleOwner, Change: "57"})
		ch := Change{Ref: "57", Head: w.head}
		w.feed = nil
		w.do(ChangeReopened{At: w.at(), Change: ch})
		w.seen["reopened"]++
		return
	}
	// The worker reads the head before the resume.
	if w.s.Change != nil {
		w.do(HeadMoved{At: w.at(), Commit: w.head})
	}
	w.do(OwnerCommand{At: w.at(), Command: CommandResume})
}

func (w *pushWorld) step() {
	switch {
	case len(w.feed) > 0 && w.r.Intn(3) == 0:
		// Commit by commit, as when two polls split one push.
		c := w.feed[0]
		w.feed = w.feed[1:]
		w.rechecks = 0
		w.do(HeadMoved{At: w.at(), Commit: c})
	case w.stopped() && (w.ask == nil || w.r.Intn(2) == 0):
		w.ownerStep()
	case !w.stopped() && w.r.Intn(12) == 0:
		w.do(OwnerCommand{At: w.at(), Command: CommandPause})
	case !w.stopped() && w.s.Change != nil && w.r.Intn(15) == 0:
		w.seen["late push"]++
		w.push(1+w.r.Intn(2), true, false)
	case w.s.State == StateWaitingLimit:
		if w.s.LimitWait.Reason == WaitProviderLimit {
			w.do(ProviderLimitEnded{At{w.s.LimitWait.Until}})
		} else {
			w.do(DayBoundary{At: w.at()})
		}
	case w.ask == nil:
		w.fail("nothing runs and nobody is waited for")
	default:
		w.answer()
	}
}

// TestTECH85_NoRouteAroundTheCheckOfACodersCommit walks items through coder
// pushes, late ones too, owner pushes on top or in their place, base merges,
// limits, crashes, holds and a feed that names every commit late (#640 D3, D7,
// D14, D16). No unchecked commit of a coder is reviewed or merged, nothing else
// is checked, and no item stays in verifying or goes round in it.
func TestTECH85_NoRouteAroundTheCheckOfACodersCommit(t *testing.T) {
	seen := map[string]int{}
	for seed := int64(1); seed <= 4000; seed++ {
		r := rand.New(rand.NewSource(seed))
		p := envPolicy()
		p.MaxRounds, p.MaxEnvironmentFixes, p.MaxBaseUpdates, p.MaxGateFixes = 30, 3, 30, 30
		w := &pushWorld{r: r, p: p, parents: map[string][]string{}, coder: map[string]bool{}, passed: map[string]bool{}, seen: seen, base: "base"}
		w.fail = func(what string) {
			t.Helper()
			for _, l := range w.log[max(0, len(w.log)-14):] {
				t.Log(l)
			}
			t.Fatalf("seed %d, step %d: %s", seed, len(w.log), what)
		}
		start := Started{At: At{t0}, WorkflowID: "item/p/1", Item: "1", Claim: 1}
		if r.Intn(4) == 0 {
			// Claimed again, with commits of a coder that nothing remembers.
			w.push(2, true, false)
			start.Claim, start.Change = 2, &Change{Ref: "57", Head: w.head}
		}
		w.do(start)
		for range 90 {
			if !w.s.Claimed() {
				break
			}
			w.step()
		}
	}
	for _, k := range []string{"review", "merge", "check of a push", "not needed", "late push", "base merge", "reopened",
		"refused on another head", "owner push, force true", "owner push, force false"} {
		if seen[k] == 0 {
			t.Errorf("the walk never reaches %q", k)
		}
	}
	t.Log(seen)
}
