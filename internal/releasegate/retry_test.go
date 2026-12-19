package releasegate

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
)

// Issue #392: a failed tier 3 run is reset and run once more. It passes if
// the retry passes, and the report keeps both attempts and the first failure.

// failFirst makes the run with pattern fail on its first call only.
func failFirst(r *Runner, pattern string, first [][2]string) {
	inner := r.GoTest
	calls := 0
	r.GoTest = func(ctx context.Context, run Run, env []string) ([]byte, error) {
		if run.Pattern == pattern {
			calls++
			if calls == 1 {
				inner(ctx, run, env) // records the run
				return jsonLines(run.Pkg, first...), nil
			}
		}
		return inner(ctx, run, env)
	}
}

func TestIssue392_AFailedTier3RunThatPassesOnRetryPassesTheTier(t *testing.T) {
	f := passing(t)
	r := f.runner()
	resets := 0
	r.Reset = func(context.Context) ([]string, error) {
		resets++
		return []string{"o/agent-loop-sandbox: closed 2"}, nil
	}
	failFirst(r, "^TestScenario11_1_Live_Step9$", [][2]string{{"TestScenario11_1_Live_Step9", "fail"}})
	res := r.Execute(context.Background(), []int{3}, "c", nil)
	tier := res.Tiers[0]
	if tier.Status != Pass || res.FirstFailure != "" {
		t.Fatalf("tier %+v, first failure %q", tier, res.FirstFailure)
	}
	if want := []string{"11.1 steps 1-8", "11.1 step 9", "11.1 step 9", "11.2", "gate fix"}; !slices.Equal(f.ran, want) {
		t.Fatalf("ran %v, want %v", f.ran, want)
	}
	// One reset before the run (Execute), one before the retry.
	if resets != 2 {
		t.Fatalf("resets %d, want 2", resets)
	}
	if len(tier.Retried) != 1 {
		t.Fatalf("retried %+v", tier.Retried)
	}
	a := tier.Retried[0]
	if a.Run != "11.1 step 9" || !strings.Contains(a.Failure, "TestScenario11_1_Live_Step9: fail") ||
		len(a.Tests) != 1 || a.Tests[0].Status != Fail || len(a.Resets) != 1 {
		t.Fatalf("first attempt %+v", a)
	}
	// The second attempt's tests are the tier's, and it ran in its own directory.
	var step9 []TestResult
	for _, tt := range tier.Tests {
		if tt.Name == "TestScenario11_1_Live_Step9" {
			step9 = append(step9, tt)
		}
	}
	if len(step9) != 1 || step9[0].Status != Pass {
		t.Fatalf("tier tests %+v", tier.Tests)
	}
	if len(f.started) != 5 || f.started[1] == f.started[2] || !strings.Contains(f.started[2], "tier3-1-retry") {
		t.Fatalf("server configs %v: the retry needs its own run directory", f.started)
	}
	rep := Report(res)
	for _, want := range []string{"### Retried: 11.1 step 9", "Attempt 1 failed: TestScenario11_1_Live_Step9: fail", "| TestScenario11_1_Live_Step9 | fail |", "| TestScenario11_1_Live_Step9 | pass |", "reset: o/agent-loop-sandbox: closed 2"} {
		if !strings.Contains(rep, want) {
			t.Errorf("report lacks %q:\n%s", want, rep)
		}
	}
	js, _ := json.Marshal(res)
	if !strings.Contains(string(js), `"retried":[{"run":"11.1 step 9"`) {
		t.Errorf("result JSON lacks the first attempt: %s", js)
	}
}

func TestIssue392_ATier3RunThatFailsTwiceFailsTheTier(t *testing.T) {
	f := passing(t)
	f.results["^TestScenario11_1_Live$"] = [][2]string{{"TestScenario11_1_Live", "fail"}}
	res := f.runner().Execute(context.Background(), []int{3}, "c", nil)
	tier := res.Tiers[0]
	if tier.Status != Fail || !strings.Contains(res.FirstFailure, "TestScenario11_1_Live: fail") {
		t.Fatalf("tier %+v, first failure %q", tier, res.FirstFailure)
	}
	if !slices.Equal(f.ran, []string{"11.1 steps 1-8", "11.1 steps 1-8"}) {
		t.Fatalf("ran %v: one retry, then the tier stops", f.ran)
	}
	if len(tier.Retried) != 1 || tier.Retried[0].Run != "11.1 steps 1-8" {
		t.Fatalf("retried %+v", tier.Retried)
	}
}

func TestIssue392_ASkippedTier3TestIsNotRetried(t *testing.T) {
	f := passing(t)
	f.results["^TestScenario11_1_Live$"] = [][2]string{{"TestScenario11_1_Live", "skip"}}
	res := f.runner().Execute(context.Background(), []int{3}, "c", nil)
	tier := res.Tiers[0]
	if tier.Status != Fail || len(tier.Retried) != 0 {
		t.Fatalf("tier %+v", tier)
	}
	if !slices.Equal(f.ran, []string{"11.1 steps 1-8"}) {
		t.Fatalf("ran %v: a skip is not retried", f.ran)
	}
}

// Real-mint plan D8: the gate accepts no skip, step 10's included. A run
// with a skipped subtest fails its tier and is not retried.
func TestIssue430_TheGateAcceptsNoSkip(t *testing.T) {
	f := passing(t)
	f.results["^TestScenario11_2_Live$"] = [][2]string{{"TestScenario11_2_Live", "pass"},
		{"TestScenario11_2_Live/Step10_MintAndMaterialise", "skip"}, {"TestScenario11_2_Live/Step11_CapabilityHosts", "pass"}}
	res := f.runner().Execute(context.Background(), []int{3}, "c", nil)
	tier := res.Tiers[0]
	if tier.Status != Fail || len(tier.Retried) != 0 || !strings.Contains(tier.Failure, "Step10_MintAndMaterialise: skip") {
		t.Fatalf("tier %+v", tier)
	}
	f = passing(t)
	f.results["^TestScenario11_2_Live_Step10$"] = [][2]string{{"TestScenario11_2_Live_Step10", "skip"}}
	res = f.runner().Execute(context.Background(), []int{4}, "c", nil)
	if res.Tiers[0].Status != Fail || !strings.Contains(res.Tiers[0].Failure, "TestScenario11_2_Live_Step10") {
		t.Fatalf("tier 4 with a skipped step 10: %+v", res.Tiers[0])
	}
}

func TestIssue392_OnlyTier3IsRetried(t *testing.T) {
	f := passing(t)
	f.results["^TestLiveConformance$"] = [][2]string{{"TestLiveConformance", "fail"}}
	res := f.runner().Execute(context.Background(), []int{2}, "c", nil)
	if res.Tiers[0].Status != Fail || len(res.Tiers[0].Retried) != 0 || len(f.ran) != 1 {
		t.Fatalf("tier %+v, ran %v", res.Tiers[0], f.ran)
	}
}

func TestIssue392_AFailedResetBeforeTheRetryFailsTheTier(t *testing.T) {
	f := passing(t)
	f.results["^TestScenario11_1_Live$"] = [][2]string{{"TestScenario11_1_Live", "fail"}}
	r := f.runner()
	n := 0
	r.Reset = func(context.Context) ([]string, error) {
		n++
		if n == 2 {
			return nil, errors.New("boom")
		}
		return nil, nil
	}
	res := r.Execute(context.Background(), []int{3}, "c", nil)
	if res.Tiers[0].Status != Fail || !strings.Contains(res.FirstFailure, "reset before the retry: boom") || len(f.ran) != 1 {
		t.Fatalf("result %+v, ran %v", res, f.ran)
	}
}

// D1: a run error, such as a server that won't start, is a failure like a
// failed test, and is retried too.
func TestIssue392_ARunErrorIsRetried(t *testing.T) {
	f := passing(t)
	r := f.runner()
	inner := r.StartServer
	calls := 0
	r.StartServer = func(ctx context.Context, s ServerSpec) (func() error, error) {
		if strings.Contains(s.Config, "tier3-1") {
			calls++
			if calls == 1 {
				return nil, errors.New("connecting to Temporal: refused")
			}
		}
		return inner(ctx, s)
	}
	res := r.Execute(context.Background(), []int{3}, "c", nil)
	tier := res.Tiers[0]
	if tier.Status != Pass || res.FirstFailure != "" {
		t.Fatalf("tier %+v, first failure %q", tier, res.FirstFailure)
	}
	if len(tier.Retried) != 1 {
		t.Fatalf("retried %+v", tier.Retried)
	}
	a := tier.Retried[0]
	if a.Run != "11.1 step 9" || !strings.Contains(a.Failure, "11.1 step 9: starting the server: connecting to Temporal: refused") || len(a.Tests) != 0 {
		t.Fatalf("first attempt %+v", a)
	}
	// The failed start never ran the test; the retry did, in its own directory.
	if want := []string{"11.1 steps 1-8", "11.1 step 9", "11.2", "gate fix"}; !slices.Equal(f.ran, want) {
		t.Fatalf("ran %v, want %v", f.ran, want)
	}
	if len(f.started) != 4 || !strings.Contains(f.started[1], "tier3-1-retry") {
		t.Fatalf("server configs %v", f.started)
	}
}

// R4 of #397: a run that fails because the gate was cancelled (Ctrl-C, or
// the Actions job's time limit) is not retried, and its failure names the
// run and the cancellation, not a reset.
func TestIssue392_ACancelledTier3RunIsNotRetried(t *testing.T) {
	f := passing(t)
	r := f.runner()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	inner := r.GoTest
	r.GoTest = func(c context.Context, run Run, env []string) ([]byte, error) {
		if run.Pattern == "^TestScenario11_1_Live$" {
			inner(c, run, env)
			cancel()
			return jsonLines(run.Pkg, [2]string{"TestScenario11_1_Live", "fail"}), errors.New("signal: killed")
		}
		return inner(c, run, env)
	}
	resets := 0
	r.Reset = func(c context.Context) ([]string, error) {
		resets++
		return nil, c.Err()
	}
	res := r.Execute(ctx, []int{3}, "c", nil)
	tier := res.Tiers[0]
	if tier.Status != Fail || len(tier.Retried) != 0 {
		t.Fatalf("tier %+v", tier)
	}
	if !slices.Equal(f.ran, []string{"11.1 steps 1-8"}) || resets != 1 {
		t.Fatalf("ran %v, resets %d: a cancelled run is not reset or run again", f.ran, resets)
	}
	if strings.Contains(res.FirstFailure, "reset") || !strings.Contains(res.FirstFailure, "TestScenario11_1_Live: fail") ||
		!strings.Contains(res.FirstFailure, "cancelled") {
		t.Fatalf("first failure %q", res.FirstFailure)
	}
}
