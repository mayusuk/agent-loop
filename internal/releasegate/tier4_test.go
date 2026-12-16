package releasegate

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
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

// Issue #404: implement runs failed with "no new commit" and nothing the gate
// kept said so. Every handler run of the project that did not end done keeps
// its result.json and run.log, redacted, beside the run's logs.
func TestIssue404_AFailedHandlerRunsOutputIsKeptRedacted(t *testing.T) {
	f := passing(t)
	r := f.runner()
	r.Subs = []string{DeliveryDocker}
	runs := t.TempDir()
	r.RunsDir = runs
	r.Scrub = []string{"s3cret-value"}
	out := t.TempDir()
	r.LogDir, r.LogRel = filepath.Join(out, "release-gate-logs"), "release-gate-logs"
	write := func(dir, result, log string) {
		d := filepath.Join(runs, dir)
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
		if result != "" {
			os.WriteFile(filepath.Join(d, "result.json"), []byte(result), 0o600)
		}
		os.WriteFile(filepath.Join(d, "run.log"), []byte(log), 0o600)
	}
	// A failed run of an earlier gate run is not this run's.
	write("item_agent-loop-sandbox_1_1_implement_1_1", `{"result":"failed"}`, "old\n")
	old := time.Now().Add(-time.Hour)
	os.Chtimes(filepath.Join(runs, "item_agent-loop-sandbox_1_1_implement_1_1"), old, old)
	inner := r.GoTest
	r.GoTest = func(ctx context.Context, run Run, env []string) ([]byte, error) {
		write("item_agent-loop-sandbox_30_1_implement_1_1", `{"result":"failed","failed":{"reason":"no new commit since d9ae555"}}`,
			"agent-loop-claude implement: token s3cret-value ghp_abcdefghijklmnopqrstuvwxyz0123\nresult: failed: no new commit\n")
		write("item_agent-loop-sandbox_31_1_implement_1_1", "", "killed before a result\n")
		write("item_agent-loop-sandbox_32_1_implement_1_1", `{"result":"done"}`, "fine\n")
		write("item_another-project_9_1_implement_1_1", `{"result":"failed"}`, "not ours\n")
		return inner(ctx, run, env)
	}
	res := r.Execute(context.Background(), []int{4}, "c", nil)
	logs := res.Tiers[0].Logs
	for _, want := range []string{
		"release-gate-logs/tier4-1/runs/item_agent-loop-sandbox_30_1_implement_1_1/result.json",
		"release-gate-logs/tier4-1/runs/item_agent-loop-sandbox_30_1_implement_1_1/run.log",
		"release-gate-logs/tier4-1/runs/item_agent-loop-sandbox_31_1_implement_1_1/run.log",
	} {
		if !slices.Contains(logs, want) {
			t.Errorf("tier logs %v lack %s", logs, want)
		}
	}
	for _, l := range logs {
		for _, not := range []string{"_1_1_implement", "_32_1_", "another-project"} {
			if strings.Contains(l, not) {
				t.Errorf("kept %s", l)
			}
		}
	}
	b, err := os.ReadFile(filepath.Join(out, "release-gate-logs/tier4-1/runs/item_agent-loop-sandbox_30_1_implement_1_1/run.log"))
	if err != nil || strings.Contains(string(b), "s3cret-value") || strings.Contains(string(b), "ghp_") || !strings.Contains(string(b), "no new commit") {
		t.Errorf("run.log = %q, %v: want it kept and redacted", b, err)
	}
	b, err = os.ReadFile(filepath.Join(out, "release-gate-logs/tier4-1/runs/item_agent-loop-sandbox_30_1_implement_1_1/result.json"))
	if err != nil || !strings.Contains(string(b), "no new commit since d9ae555") {
		t.Errorf("result.json = %q, %v", b, err)
	}
	if !strings.Contains(Report(res), "runs/item_agent-loop-sandbox_30_1_implement_1_1/result.json") {
		t.Errorf("the report does not name the kept run:\n%s", Report(res))
	}
}

// Without a runs directory or a log directory nothing is read or kept.
func TestIssue404_NoRunsDirKeepsNoHandlerRuns(t *testing.T) {
	f := passing(t)
	r := f.runner()
	r.Subs = []string{DeliveryDocker}
	out := t.TempDir()
	r.LogDir, r.LogRel = filepath.Join(out, "release-gate-logs"), "release-gate-logs"
	res := r.Execute(context.Background(), []int{4}, "c", nil)
	for _, l := range res.Tiers[0].Logs {
		if strings.Contains(l, "/runs/") {
			t.Errorf("kept %s", l)
		}
	}
}
