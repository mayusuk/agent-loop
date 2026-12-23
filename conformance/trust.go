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

// trustAt is trust for a case that expects the report to be about head: like
// trustNaming, on a host that settles it only waits for a head just pushed.
func (s *suite) trustAt(ch ports.ChangeRef, head ports.Commit) ports.TrustReport {
	s.t.Helper()
	r := s.trust(ch)
	for i := 0; i < settleTries && s.env().Settle > 0 && r.Head != head; i++ {
		time.Sleep(s.env().Settle)
		r = s.trust(ch)
	}
	return r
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

// settleCount calls count until it returns more than zero, at most
// settleTries more times, settle apart, and returns the last count. With
// settle zero it calls it once.
func settleCount(settle time.Duration, count func() int) int {
	n := count()
	for i := 0; i < settleTries && settle > 0 && n == 0; i++ {
		time.Sleep(settle)
		n = count()
	}
	return n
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

// c10: Trust names the head it checked, and reports a fork, a removed or changed ruleset, a new admin who
// isn't an owner, a branch outside the prefix, and refuses a push by an
// account outside the bypass list.
func c10(s *suite) {
	s.fresh("Trusted", func(s *suite) {
		ch, _ := s.loopChange(s.item())
		if r := s.trust(ch); len(r.Causes) != 0 || len(r.Commits) != 0 {
			s.t.Errorf("a coder change on a loop branch is untrusted: %+v", r)
		}
	})
	s.fresh("NamesTheHeadItChecked", func(s *suite) {
		it := s.item()
		ch, first := s.loopChange(it)
		if r := s.trustAt(ch, first); r.Head != first || len(r.Causes) != 0 {
			s.t.Errorf("Trust = %+v, want a trusted report on %s", r, first)
		}
		second := s.coderPush(it, ch)
		if r := s.trustAt(ch, second); r.Head != second || len(r.Causes) != 0 {
			s.t.Errorf("after a push, Trust = %+v, want a trusted report on %s", r, second)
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
		r := s.trust(ch)
		s.untrusted(r, ports.TrustFork, head)
		if r.Head != head {
			s.t.Errorf("Trust checked %q, want the fork's head %s", r.Head, head)
		}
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
			r := s.trust(ch)
			s.untrusted(r, c.cause, head)
			if r.Head != head {
				s.t.Errorf("Trust checked %q, want the head %s", r.Head, head)
			}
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
	c10Branch(s)
}

// loopBranch claims the item and pushes its branch as the coder, with no
// change. It returns the branch, its head and when the item was claimed.
func (s *suite) loopBranch(item ports.ItemRef) (branch string, head ports.Commit, claimed time.Time) {
	s.t.Helper()
	e := s.env()
	it, err := e.Tracker.Item(s.ctx(), item)
	s.must(err)
	_, err = e.Tracker.Claim(s.ctx(), item, it.Version, s.key("claim"))
	s.must(err)
	recs, err := e.Tracker.FindRecords(s.ctx(), item, ports.RecordStatus)
	s.must(err)
	if len(recs) == 0 || recs[0].At.IsZero() {
		s.t.Fatalf("the claim record has no time: %+v", recs)
	}
	branch = e.BranchPrefix + string(item)
	s.coderRun(item, func() {
		head, err = e.Driver.Push(e.Coder, branch)
		s.must(err)
	})
	return branch, head, recs[0].At
}

func (s *suite) trustBranch(branch string, head ports.Commit, since time.Time) ports.TrustReport {
	s.t.Helper()
	r, err := s.env().Host.TrustBranch(s.ctx(), branch, head, since)
	s.must(err)
	if r.Head != head {
		s.t.Errorf("TrustBranch checked %q, want %s", r.Head, head)
	}
	return r
}

// c10Branch: TrustBranch reports the causes of Trust, except the fork, for a
// branch with no change (INTEGRATION-SPEC §9.8 step 3a).
func c10Branch(s *suite) {
	s.fresh("Branch/Trusted", func(s *suite) {
		branch, head, at := s.loopBranch(s.item())
		if r := s.trustBranch(branch, head, at); len(r.Causes) != 0 || len(r.Commits) != 0 {
			s.t.Errorf("a coder branch is untrusted: %+v", r)
		}
	})
	for _, c := range []struct {
		name   string
		action RulesetAction
		cause  ports.TrustCause
	}{
		{"Branch/RulesetRemoved", RulesetRemove, ports.TrustRulesetMissing},
		{"Branch/RulesetDisabled", RulesetDisable, ports.TrustRulesetMissing},
		{"Branch/RulesetChanged", RulesetChange, ports.TrustRulesetChanged},
	} {
		s.fresh(c.name, func(s *suite) {
			branch, head, at := s.loopBranch(s.item())
			s.setRuleset(RulesetLoopBranches, c.action)
			s.untrusted(s.trustBranch(branch, head, at), c.cause, head)
		})
	}
	s.fresh("Branch/AdminNotOwner", func(s *suite) {
		if s.env().OwnerIsUser {
			s.t.Log("AdminNotOwner is impossible on a personal account: only the owner can be admin")
			return
		}
		branch, head, at := s.loopBranch(s.item())
		s.addAdmin(s.env().Human)
		s.untrusted(s.trustBranch(branch, head, at), ports.TrustAdminNotOwner, head)
	})
	// Nothing of a commit is built before its check, so the check must be about
	// that commit and not the branch's tip (TECHNICAL-SPEC §8.3). The rulesets
	// change in an environment of their own, since a host may keep what it read
	// of them for a poll interval (INTEGRATION-SPEC §9.8 step 3).
	twoCommits := func(s *suite) (branch string, first, second ports.Commit, at time.Time) {
		it := s.item()
		branch, first, at = s.loopBranch(it)
		s.coderRun(it, func() {
			var err error
			second, err = s.env().Driver.Push(s.env().Coder, branch)
			s.must(err)
		})
		return branch, first, second, at
	}
	s.fresh("Branch/ChecksTheCommitItIsGiven", func(s *suite) {
		branch, first, second, at := twoCommits(s)
		for _, head := range []ports.Commit{first, second} {
			if r := s.trustBranch(branch, head, at); len(r.Causes) != 0 {
				s.t.Errorf("%s is untrusted: %+v", head, r)
			}
		}
	})
	s.fresh("Branch/NamesTheCommitsOfTheCommitItIsGiven", func(s *suite) {
		branch, first, second, at := twoCommits(s)
		s.setRuleset(RulesetLoopBranches, RulesetRemove)
		if r := s.trustBranch(branch, first, at); !slices.Equal(r.Commits, []ports.Commit{first}) {
			s.t.Errorf("commits of the first head = %v, want only %s", r.Commits, first)
		}
		r := s.trustBranch(branch, second, at)
		s.untrusted(r, ports.TrustRulesetMissing, first)
		s.untrusted(r, ports.TrustRulesetMissing, second)
		if len(r.Commits) != 2 {
			s.t.Errorf("commits of the second head = %v, want both", r.Commits)
		}
	})
	s.fresh("Branch/OutsidePrefix", func(s *suite) {
		_, _, at := s.loopBranch(s.item())
		head, err := s.env().Driver.Push(s.env().Owner, "conformance-branch")
		s.must(err)
		s.untrusted(s.trustBranch("conformance-branch", head, at), ports.TrustBranchOutsidePrefix, head)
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

// c15: every head move is a HeadMoved naming its commit, whoever pushed it:
// a push during the item's coder run, the worker's base merge and an owner
// push. The event doesn't say who pushed, since the core decides that from
// the item's state (INTEGRATION-SPEC §9.8 step 6, D47).
func c15(s *suite) {
	e := s.env()
	a := s.item()
	ch, _ := s.loopChange(a)
	branch := s.getChange(ch).Branch
	_, cur := s.hostFeed("")
	// read counts the HeadMoved events for want since the last read.
	read := func(want ports.Commit) int {
		s.t.Helper()
		evs, next := s.hostFeed(cur)
		cur = next
		n := 0
		for _, ev := range evs {
			if hm, ok := ev.Detail.(ports.HeadMoved); ok && ev.Change == ch && hm.Commit == want {
				n++
			}
		}
		return n
	}
	// moved is read for a commit just pushed: GitHub's feed can show it
	// late (#572), so on a host that settles it reads on until it shows.
	moved := func(want ports.Commit) int {
		s.t.Helper()
		return settleCount(e.Settle, func() int { return read(want) })
	}

	coder := s.coderPush(a, ch)
	if n := moved(coder); n != 1 {
		s.t.Errorf("push during the item's coder run: %d HeadMoved, want 1", n)
	}

	_, err := e.Driver.Push(e.Owner, e.BaseBranch)
	s.must(err)
	var merge ports.Commit
	s.coderRun(a, func() {
		merge, err = e.Driver.MergeBaseInto(e.Coder, branch)
		s.must(err)
	})
	if n := moved(merge); n != 1 {
		s.t.Errorf("the worker's base merge: %d HeadMoved, want 1", n)
	}

	owner, err := e.Driver.Push(e.Owner, branch)
	s.must(err)
	if n := moved(owner); n != 1 {
		s.t.Errorf("owner push: %d HeadMoved, want 1", n)
	}
	// A repeat read reports none again.
	if n := read(owner); n != 0 {
		s.t.Errorf("owner push read again: %d HeadMoved, want 0", n)
	}
}
