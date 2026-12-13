package conformance

import (
	"errors"
	"os"
	"os/exec"
	"reflect"
	"strings"
	"testing"

	"github.com/mayusuk/agent-loop/internal/adapters/fake"
	"github.com/mayusuk/agent-loop/internal/ports"
)

// recDriver records the Driver calls that change repository configuration.
type recDriver struct {
	Driver
	log []string
}

func (d *recDriver) RequireApprovals(n int) error {
	d.log = append(d.log, "approvals "+string(rune('0'+n)))
	return nil
}
func (d *recDriver) SetRuleset(r Ruleset, a RulesetAction) error {
	d.log = append(d.log, "ruleset "+r+" "+a)
	return nil
}
func (d *recDriver) AddAdmin(a ports.Actor) error {
	d.log = append(d.log, "add admin "+a.Login)
	return nil
}
func (d *recDriver) RemoveAdmin(a ports.Actor) error {
	d.log = append(d.log, "remove admin "+a.Login)
	return nil
}

// runAborted runs body as a case that ends the way a failed case does (the
// test stops, its cleanups still run) and returns the driver calls made.
func runAborted(t *testing.T, body func(*suite)) []string {
	t.Helper()
	d := &recDriver{}
	t.Run("case", func(t *testing.T) {
		s := &suite{t: t, f: func(*testing.T) Env { return Env{Driver: d, Gates: []string{"ci"}, FeedPage: 1} }}
		body(s)
		t.SkipNow() // stops like t.Fatal does, and runs the cleanups
	})
	return d.log
}

// Issue #330: C14 left required approvals on main when it failed.
func TestC14_RequiredApprovalsAreTurnedOffWhenTheCaseEnds(t *testing.T) {
	got := runAborted(t, func(s *suite) { s.requireApprovals(1) })
	if want := []string{"approvals 1", "approvals 0"}; !reflect.DeepEqual(got, want) {
		t.Errorf("calls %v, want %v", got, want)
	}
}

// Issue #330: a C10 or C17 subcase left a ruleset removed, disabled or changed.
func TestC10_EveryRulesetChangeIsUndoneWhenTheCaseEnds(t *testing.T) {
	for _, c := range []struct{ do, undo RulesetAction }{
		{RulesetRemove, RulesetRestore},
		{RulesetDisable, RulesetEnable},
		{RulesetChange, RulesetRevert},
		{RulesetAddBypass, RulesetRevert},
	} {
		got := runAborted(t, func(s *suite) { s.setRuleset(RulesetLoopBranches, c.do) })
		want := []string{"ruleset loop_branches " + c.do, "ruleset loop_branches " + c.undo}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: calls %v, want %v", c.do, got, want)
		}
	}
}

func TestC10_AdminAddedByACaseIsRemovedWhenTheCaseEnds(t *testing.T) {
	got := runAborted(t, func(s *suite) { s.addAdmin(otherA) })
	if want := []string{"add admin other", "remove admin other"}; !reflect.DeepEqual(got, want) {
		t.Errorf("calls %v, want %v", got, want)
	}
}

// failDriver fails every ruleset call, as a host that rejects the undo does.
type failDriver struct{ Driver }

func (failDriver) SetRuleset(r Ruleset, a RulesetAction) error {
	if a == RulesetRestore {
		return errors.New("host refused the restore")
	}
	return nil
}

// Issue #330 (review R2): a ruleset undo that fails fails the case; it is not
// only logged. The case runs in a child test process, whose exit status and
// output are the result.
func TestC10_AFailedRulesetUndoFailsTheCase(t *testing.T) {
	if os.Getenv("CONFORMANCE_FAIL_UNDO") == "1" {
		s := &suite{t: t, f: func(*testing.T) Env { return Env{Driver: failDriver{}, Gates: []string{"ci"}, FeedPage: 1} }}
		s.setRuleset(RulesetLoopBranches, RulesetRemove)
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run", "^TestC10_AFailedRulesetUndoFailsTheCase$")
	cmd.Env = append(os.Environ(), "CONFORMANCE_FAIL_UNDO=1")
	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "undoing remove on ruleset loop_branches with restore: host refused the restore") {
		t.Fatalf("the failed undo did not fail the case: err %v\n%s", err, out)
	}
}

// aborted runs body against one fake as a case that ends early, so its
// cleanups run, and returns the fake.
func abortedOnFake(t *testing.T, body func(*suite)) (*fake.Fake, func(*testing.T) Env) {
	t.Helper()
	cfg := fake.DefaultConfig()
	f := fake.New(cfg)
	factory := func(*testing.T) Env {
		return Env{Tracker: f.Tracker(), Host: f.Host(), Driver: f, Owner: fake.Owner, Human: fake.Human, Bot: fake.Bot,
			Coder: cfg.Coder, Reviewer: cfg.Reviewer, Loop: cfg.Loop, BaseBranch: cfg.BaseBranch,
			BranchPrefix: cfg.BranchPrefix, Gates: cfg.Gates, FeedPage: cfg.PageSize}
	}
	t.Run("case", func(t *testing.T) {
		body(&suite{t: t, f: factory})
		t.SkipNow()
	})
	return f, factory
}

// Issue #330 (review R2): after a case that changed a ruleset ends, the fake's
// trust check finds nothing wrong with a new change: the end state, not the
// call log.
func TestC10_RulesetsAreBackToNormalOnTheFakeAfterACaseEnds(t *testing.T) {
	for _, a := range []RulesetAction{RulesetRemove, RulesetDisable, RulesetChange, RulesetAddBypass} {
		t.Run(a, func(t *testing.T) {
			_, factory := abortedOnFake(t, func(s *suite) {
				s.setRuleset(RulesetLoopBranches, a)
				s.setRuleset(RulesetBaseBranch, a)
			})
			t.Run("after", func(t *testing.T) {
				s := &suite{t: t, f: factory}
				ch, _ := s.loopChange(s.item())
				if r := s.trust(ch); len(r.Causes) != 0 || len(r.Commits) != 0 {
					t.Errorf("a new change is untrusted after the case ended: %+v", r)
				}
			})
		})
	}
}

// adminLog passes everything to the fake and notes an AddAdmin.
type adminLog struct {
	Driver
	added bool
}

func (d *adminLog) AddAdmin(a ports.Actor) error {
	d.added = true
	return d.Driver.AddAdmin(a)
}

// Issue #331: on a personal repository only the owner can be admin, so C10
// AdminNotOwner records that and passes without adding an admin or skipping;
// on an organization it adds one and checks the cause.
func TestC10_AdminNotOwnerIsImpossibleOnAPersonalAccount(t *testing.T) {
	for _, user := range []bool{true, false} {
		cfg := fake.DefaultConfig()
		f := fake.New(cfg)
		d := &adminLog{Driver: f}
		factory := func(*testing.T) Env {
			return Env{Tracker: f.Tracker(), Host: f.Host(), Driver: d, Owner: fake.Owner, Human: fake.Human, Bot: fake.Bot,
				Coder: cfg.Coder, Reviewer: cfg.Reviewer, Loop: cfg.Loop, BaseBranch: cfg.BaseBranch,
				BranchPrefix: cfg.BranchPrefix, Gates: cfg.Gates, FeedPage: cfg.PageSize, OwnerIsUser: user}
		}
		var skipped bool
		t.Run("AdminNotOwner", func(t *testing.T) {
			s := &suite{t: t, f: factory}
			c10(s)
			skipped = t.Skipped()
		})
		added := d.added
		if user && added {
			t.Error("a personal account: C10 added an admin")
		}
		if !user && !added {
			t.Error("an organization: C10 did not add an admin")
		}
		if skipped {
			t.Error("C10 skipped")
		}
	}
}
