package releasegate

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// Issue #404: tier 4's docker run started on the main the local run had just
// changed, so every issue was already done. Each tier-4 run after the first
// starts from a fresh reset.
func TestIssue404_EachTier4RunStartsFromAFreshReset(t *testing.T) {
	f := passing(t)
	r := f.runner()
	var seq []string
	r.Reset = func(context.Context) ([]string, error) {
		seq = append(seq, "reset")
		return []string{"o/e2e: main reset true"}, nil
	}
	inner := r.GoTest
	r.GoTest = func(ctx context.Context, run Run, env []string) ([]byte, error) {
		seq = append(seq, run.Name)
		return inner(ctx, run, env)
	}
	res := r.Execute(context.Background(), []int{4}, "c", nil)
	want := "reset,real delivery, local runner,reset,real delivery, docker runner"
	if got := strings.Join(seq, ","); got != want {
		t.Fatalf("sequence %q, want %q", got, want)
	}
	if res.Tiers[0].Status != Pass || len(res.Resets) != 2 || res.Resets[1] != "before tier 4 (real delivery, docker runner): o/e2e: main reset true" {
		t.Fatalf("resets %q, result %+v", res.Resets, res)
	}
}

// A sub-tier runs one runner: the run's own first reset is enough.
func TestIssue404_ASingleTier4RunIsResetOnce(t *testing.T) {
	f := passing(t)
	r := f.runner()
	r.Subs = []string{DeliveryDocker}
	n := 0
	r.Reset = func(context.Context) ([]string, error) { n++; return nil, nil }
	if res := r.Execute(context.Background(), []int{4}, "c", nil); n != 1 || res.Tiers[0].Status != Pass {
		t.Fatalf("resets %d, %+v", n, res)
	}
}

func TestIssue404_AFailedResetBetweenTier4RunsFailsTheTier(t *testing.T) {
	f := passing(t)
	r := f.runner()
	n := 0
	r.Reset = func(context.Context) ([]string, error) {
		if n++; n == 2 {
			return nil, errors.New("boom")
		}
		return nil, nil
	}
	res := r.Execute(context.Background(), []int{4}, "c", nil)
	if res.Tiers[0].Status != Fail || !strings.Contains(res.FirstFailure, "reset before real delivery, docker runner: boom") || contains(f.ran, "real delivery, docker runner") {
		t.Fatalf("ran %v, %+v", f.ran, res)
	}
}
