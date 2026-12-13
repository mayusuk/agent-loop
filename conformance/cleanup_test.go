package conformance

import (
	"reflect"
	"testing"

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
