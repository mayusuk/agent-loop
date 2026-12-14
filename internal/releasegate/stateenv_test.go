package releasegate

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

// Issue #354: nothing the gate starts may touch the owner's ~/.local/state.
func TestIssue354_EveryRunsServerAndTestsStateIsInsideTheRunDirectory(t *testing.T) {
	f := passing(t)
	r := f.runner()
	if res := r.Execute(context.Background(), []int{3}, "c", nil); res.Tiers[len(res.Tiers)-1].Status != Pass {
		t.Fatalf("%+v", res)
	}
	if len(f.specs) == 0 {
		t.Fatal("no server started")
	}
	for _, s := range f.specs {
		want := filepath.Join(filepath.Dir(s.Config), "state")
		if got := envValue(s.Env, "XDG_STATE_HOME"); got != want {
			t.Errorf("server %s: XDG_STATE_HOME = %q, want %q", s.Config, got, want)
		}
		if !strings.HasPrefix(want, r.Dir) {
			t.Errorf("%q is outside the run directory %q", want, r.Dir)
		}
	}
	// The scenario test starts its worker from the go test environment.
	for _, name := range []string{"11.1 steps 1-8", "11.1 step 9", "11.2"} {
		got := envValue(f.envs[name], "XDG_STATE_HOME")
		if got == "" || !strings.HasPrefix(got, r.Dir) {
			t.Errorf("%s: XDG_STATE_HOME = %q, want inside %q", name, got, r.Dir)
		}
	}
}

func TestIssue354_TierZerosServerCheckAlsoGetsItsOwnState(t *testing.T) {
	f := passing(t)
	r := f.runner()
	r.Execute(context.Background(), nil, "c", nil)
	found := false
	for _, s := range f.specs {
		if strings.Contains(s.Config, "tier0") {
			found = true
			if envValue(s.Env, "XDG_STATE_HOME") != filepath.Join(filepath.Dir(s.Config), "state") {
				t.Errorf("tier 0 env %v", s.Env)
			}
		}
	}
	if !found {
		t.Skip("tier 0's server check did not run in this fixture")
	}
}
