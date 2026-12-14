package conformance

import (
	"errors"
	"slices"
	"time"

	"github.com/mayusuk/agent-loop/internal/ports"
)

func (s *suite) trust(ch ports.ChangeRef) ports.TrustReport {
	s.t.Helper()
	var r ports.TrustReport
	// ErrTransient is the documented answer before the host has read its
	// change feed: read the feed, as the poller does, and ask again. The
	// retries are bounded and any other error, or a persistent one, fails.
	err := retryTransient(s.env().Settle, func() error {
		var err error
		r, err = s.env().Host.Trust(s.ctx(), ch)
		return err
	}, func() { s.hostFeed("") })
	s.must(err)
	return r
}

// trustNaming is trust for a case that expects the report to name every
// commit in want: a commit just pushed can be missing from the host's first
// answer while it catches up (issue #348), so on a host that settles the
// call is repeated, settle apart, until the report names them all or the
// tries run out. The caller's assertion is unchanged; this only waits.
func (s *suite) trustNaming(ch ports.ChangeRef, want ...ports.Commit) ports.TrustReport {
	s.t.Helper()
	r := s.trust(ch)
	return settleTrust(s.env().Settle, r, func() ports.TrustReport { return s.trust(ch) }, want)
}

// settleTrust asks again, settle apart, while r doesn't name every commit in
// want, at most settleTries more times, and returns the last report. With
// settle zero it asks once: it returns r.
func settleTrust(settle time.Duration, r ports.TrustReport, again func() ports.TrustReport, want []ports.Commit) ports.TrustReport {
	for i := 0; i < settleTries && settle > 0 && !names(r, want); i++ {
		time.Sleep(settle)
		r = again()
	}
	return r
}

func names(r ports.TrustReport, want []ports.Commit) bool {
	for _, w := range want {
		if !slices.Contains(r.Commits, w) {
			return false
		}
	}
	return true
}

// untrusted checks that the report names cause and the commit c.
// retryTransient calls try and, on a host that settles (settle > 0), while
// it returns ErrTransient, calls between and waits settle and tries again,
// at most settleTries more times. It returns the last error.
func retryTransient(settle time.Duration, try func() error, between func()) error {
	err := try()
	for i := 0; i < settleTries && settle > 0 && errors.Is(err, ports.ErrTransient); i++ {
		between()
		time.Sleep(settle)
		err = try()
	}
	return err
}

func (s *suite) untrusted(r ports.TrustReport, cause ports.TrustCause, c ports.Commit) {
	s.t.Helper()
	found := false
	for _, x := range r.Causes {
		found = found || x == cause
	}
	if !found {
		s.t.Errorf("Trust causes %v, want %s", r.Causes, cause)
	}
	named := false
	for _, x := range r.Commits {
		named = named || x == c
	}
	if !named {
		s.t.Errorf("Trust commits %v don't name %s", r.Commits, c)
	}
}

// c10: Trust reports a fork, a removed or changed ruleset, a new admin who
// isn't an owner, a branch outside the prefix, and refuses a push by an
// account outside the bypass list.
func c10(s *suite) {
	s.fresh("Trusted", func(s *suite) {
		ch, _ := s.loopChange(s.item())
		if r := s.trust(ch); len(r.Causes) != 0 || len(r.Commits) != 0 {
			s.t.Errorf("a coder change on a loop branch is untrusted: %+v", r)
		}
	})
	s.fresh("Fork", func(s *suite) {
		e := s.env()
		branch := e.Human.Login + ":conformance-fork"
		head, err := e.Driver.Push(e.Human, branch)
		s.must(err)
		ch, err := e.Driver.OpenChange(e.Human, s.item(), branch)
		s.must(err)
		if !s.getChange(ch).Fork {
			s.t.Error("a change from a fork has Fork false")
		}
		s.untrusted(s.trust(ch), ports.TrustFork, head)
	})
	for _, c := range []struct {
		name   string
		action RulesetAction
		cause  ports.TrustCause
	}{
		{"RulesetRemoved", RulesetRemove, ports.TrustRulesetMissing},
		{"RulesetDisabled", RulesetDisable, ports.TrustRulesetMissing},
		{"RulesetChanged", RulesetChange, ports.TrustRulesetChanged},
	} {
		s.fresh(c.name, func(s *suite) {
			ch, head := s.loopChange(s.item())
			s.setRuleset(RulesetLoopBranches, c.action)
			s.untrusted(s.trust(ch), c.cause, head)
		})
	}
	s.fresh("RulesetDisabledAndEnabled", func(s *suite) { // I9: strict
		ch, head := s.loopChange(s.item())
		s.setRuleset(RulesetBaseBranch, RulesetDisable)
		s.must(s.env().Driver.SetRuleset(RulesetBaseBranch, RulesetEnable))
		s.untrusted(s.trust(ch), ports.TrustRulesetChanged, head)
	})
	s.fresh("AdminNotOwner", func(s *suite) {
		if s.env().OwnerIsUser {
			// On a personal repository an admin who isn't the owner can't
			// exist, so this trust cause can't occur (issue #331).
			s.t.Log("AdminNotOwner is impossible on a personal account: only the owner can be admin")
			return
		}
		ch, head := s.loopChange(s.item())
		s.addAdmin(s.env().Human)
		s.untrusted(s.trust(ch), ports.TrustAdminNotOwner, head)
	})
	s.fresh("BranchOutsidePrefix", func(s *suite) {
		e := s.env()
		head, err := e.Driver.Push(e.Owner, "conformance-feature")
		s.must(err)
		ch, err := e.Driver.OpenChange(e.Owner, s.item(), "conformance-feature")
		s.must(err)
		s.untrusted(s.trust(ch), ports.TrustBranchOutsidePrefix, head)
	})
	s.fresh("PushOutsideBypassList", func(s *suite) {
		e := s.env()
		ch, head := s.loopChange(s.item())
		_, err := e.Driver.Push(e.Human, s.getChange(ch).Branch)
		s.refused(err, "a push to a loop branch by a human who isn't an owner")
		if got := s.getChange(ch).Head; got != head {
			s.t.Errorf("the refused push moved the head to %s", got)
		}
		if r := s.trust(ch); len(r.Causes) != 0 {
			s.t.Errorf("a refused push made the change untrusted: %+v", r)
		}
	})
}

// c17: an actor added to a required ruleset's bypass list, which §9.8
// step 1 doesn't allow, makes the open change untrusted: its commits from
// before the change, and also one pushed after it, since that actor may
// have pushed it (#101, work plan #101 D1, D5). On GitHub the loop app's
// token can't see bypass lists, so this holds until the owner reads the
// list again.
func c17(s *suite) {
	for _, r := range []Ruleset{RulesetLoopBranches, RulesetBaseBranch, RulesetTags} {
		s.fresh(r, func(s *suite) {
			e := s.env()
			it := s.item()
			ch, first := s.loopChange(it)
			s.setRuleset(r, RulesetAddBypass)
			var second ports.Commit
			s.coderRun(it, func() {
				var err error
				second, err = e.Driver.Push(e.Coder, s.getChange(ch).Branch)
				s.must(err)
			})
			r := s.trustNaming(ch, first, second)
			s.untrusted(r, ports.TrustRulesetChanged, first)
			s.untrusted(r, ports.TrustRulesetChanged, second)
		})
	}
}

// c13: with the coder handler token, a push to the base branch, a merge of a
// change, and creating a tag are all refused (I10).
func c13(s *suite) {
	e := s.env()
	it := s.item()
	ch, _ := s.loopChange(it)
	s.coderRun(it, func() {
		_, err := e.Driver.Push(e.Coder, s.getChange(ch).Branch)
		s.must(err) // the loop branch accepts the coder
		_, err = e.Driver.Push(e.Coder, e.BaseBranch)
		s.refused(err, "coder push to the base branch")
		s.refused(e.Driver.MergeChange(e.Coder, ch), "coder merge of a change")
		s.refused(e.Driver.CreateTag(e.Coder, "conformance-tag"), "coder tag")
	})
	if c := s.getChange(ch); c.State != ports.ChangeStateOpen {
		s.t.Errorf("the change is %s after a refused coder merge", c.State)
	}
}

// c15: HeadMoved.Pusher is Coder for a push during the item's coder run or
// the worker's base merge, Owner for a push with no live coder token, and
// Unknown for a push during another item's coder run (I11).
func c15(s *suite) {
	e := s.env()
	a, b := s.item(), s.item()
	ch, _ := s.loopChange(a)
	branch := s.getChange(ch).Branch
	_, cur := s.hostFeed("")
	pusher := func(want ports.Commit) ports.Pusher {
		s.t.Helper()
		evs, next := s.hostFeed(cur)
		cur = next
		for _, ev := range evs {
			if hm, ok := ev.Detail.(ports.HeadMoved); ok && ev.Change == ch && hm.Commit == want {
				return hm.Pusher
			}
		}
		s.t.Fatalf("no HeadMoved for %s", want)
		return ""
	}

	coder := s.coderPush(a, ch)
	if p := pusher(coder); p != ports.PusherCoder {
		s.t.Errorf("push during the item's coder run: %s, want coder", p)
	}

	_, err := e.Driver.Push(e.Owner, e.BaseBranch)
	s.must(err)
	var merge ports.Commit
	s.coderRun(a, func() {
		merge, err = e.Driver.MergeBaseInto(e.Coder, branch)
		s.must(err)
	})
	if p := pusher(merge); p != ports.PusherCoder {
		s.t.Errorf("the worker's base merge: %s, want coder", p)
	}

	owner, err := e.Driver.Push(e.Owner, branch)
	s.must(err)
	if p := pusher(owner); p != ports.PusherOwner {
		s.t.Errorf("owner push with no live coder token: %s, want owner", p)
	}

	var unknown ports.Commit
	end, err := e.Driver.StartCoderRun(b)
	s.must(err)
	unknown, err = e.Driver.Push(e.Owner, branch)
	s.must(err)
	if p := pusher(unknown); p != ports.PusherUnknown {
		s.t.Errorf("push during another item's coder run: %s, want unknown", p)
	}
	end()
	s.untrusted(s.trust(ch), ports.TrustPusherUnknown, unknown)

	// The run ended before the poll: the window is [previous poll, now],
	// so the push is still Unknown.
	ended := func() ports.Commit {
		s.t.Helper()
		end, err := e.Driver.StartCoderRun(b)
		s.must(err)
		c, err := e.Driver.Push(e.Owner, branch)
		s.must(err)
		end()
		return c
	}
	before := ended()
	if p := pusher(before); p != ports.PusherUnknown {
		s.t.Errorf("push during another item's run that ended before the poll: %s, want unknown", p)
	}
	s.untrusted(s.trust(ch), ports.TrustPusherUnknown, before)

	// The head move is on a later page of the poll than the first.
	head := s.getChange(ch).Head
	for i := 0; i <= e.FeedPage; i++ {
		state := ports.GatePending
		if i%2 == 1 {
			state = ports.GateFail
		}
		s.must(e.Driver.SetGate(head, e.Gates[0], state))
	}
	later := ended()
	if p := pusher(later); p != ports.PusherUnknown {
		s.t.Errorf("head move on a later page of the poll: %s, want unknown", p)
	}
	s.untrusted(s.trust(ch), ports.TrustPusherUnknown, later)

	// The push window starts at the previous poll whether or not it returned
	// events, less ports.PushWindowMargin for the lag in listing a push
	// (#360). These cases need no waiting: a run that ended before the
	// previous poll is always inside the margin here. Another item's run
	// that ended long before the poll is Owner; that case needs a clock the
	// driver doesn't have, and is in the adapters' own tests
	// (TestC15_PushWindowStartsAtThePreviousPollLessTheMargin). So are D3
	// (the margin does not widen the item's own runs) and D2 (a page-limited
	// call is not a poll): after the runs of b above, every owner push here
	// is within the margin of one, so only a clock can tell them apart.
	poll := func() {
		s.t.Helper()
		_, cur = s.hostFeed(cur)
	}
	// Another item's run that ended just before the previous poll: Unknown.
	s.coderRun(b, func() {})
	poll()
	margin, err := e.Driver.Push(e.Owner, branch)
	s.must(err)
	if p := pusher(margin); p != ports.PusherUnknown {
		s.t.Errorf("push after another item's run that ended inside the margin: %s, want unknown", p)
	}
	// This item's run is live at the previous poll and another item's run
	// ended just before it: the item's push during its run is Coder.
	s.coderRun(b, func() {})
	s.coderRun(a, func() {
		poll()
		live, err := e.Driver.Push(e.Coder, branch)
		s.must(err)
		if p := pusher(live); p != ports.PusherCoder {
			s.t.Errorf("push during the item's run live at the poll, after another item's run: %s, want coder", p)
		}
	})
}
