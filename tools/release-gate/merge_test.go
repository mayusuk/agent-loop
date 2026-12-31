package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mayusuk/agent-loop/internal/releasegate"
)

func partFile(t *testing.T, root, name string, subs []string, tiers ...int) {
	t.Helper()
	r := releasegate.Result{Commit: "abc", Subs: subs}
	for _, n := range tiers {
		r.Tiers = append(r.Tiers, releasegate.TierResult{N: n, Status: releasegate.Pass})
	}
	dir := filepath.Join(root, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(r)
	if err := os.WriteFile(filepath.Join(dir, "release-gate-result.json"), b, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestT7_MergeCommandWritesAPostableResult(t *testing.T) {
	root := t.TempDir()
	for i := 0; i < 4; i++ {
		partFile(t, root, "gate-t"+string(rune(0x30+i)), nil, i)
	}
	partFile(t, root, "gate-l", []string{"local"}, 4)
	partFile(t, root, "gate-d", []string{"docker"}, 4)
	partFile(t, root, "gate-m", []string{"mint"}, 4)
	partFile(t, root, "gate-p", []string{"projects"}, 4)
	out := t.TempDir()
	var so, se bytes.Buffer
	if code := run([]string{"merge", "--out", out, root}, &so, &se); code != 0 {
		t.Fatalf("exit %d: %s", code, se.String())
	}
	res, rep, err := releasegate.ReadResult(filepath.Join(out, "release-gate-result.json"), filepath.Join(out, "release-gate-report.md"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := releasegate.PostableDescription(res, "abc", rep); err != nil {
		t.Errorf("not postable: %v", err)
	}
}

func TestT7_MergeCommandFailsOnAMissingTier(t *testing.T) {
	root := t.TempDir()
	partFile(t, root, "gate-0", nil, 0)
	out := t.TempDir()
	var so, se bytes.Buffer
	if code := run([]string{"merge", "--out", out, root}, &so, &se); code != 1 {
		t.Fatalf("exit %d: %s", code, se.String())
	}
	if _, err := os.Stat(filepath.Join(out, "release-gate-result.json")); err == nil {
		t.Error("a failed merge must write nothing")
	}
	if code := run([]string{"merge", "--out", out}, &so, &se); code != 2 {
		t.Errorf("no inputs: exit %d", code)
	}
	if code := run([]string{"merge", "--out", out, t.TempDir()}, &so, &se); code != 1 {
		t.Errorf("empty dir: exit %d", code)
	}
}

func TestT7D8_MergeCommandWritesAFailedTierThenExits1(t *testing.T) {
	root := t.TempDir()
	for i := 0; i < 4; i++ {
		partFile(t, root, "gate-t"+string(rune(0x30+i)), nil, i)
	}
	partFile(t, root, "gate-l", []string{"local"}, 4)
	partFile(t, root, "gate-d", []string{"docker"}, 4)
	partFile(t, root, "gate-m", []string{"mint"}, 4)
	partFile(t, root, "gate-p", []string{"projects"}, 4)
	// Fail tier 2 in its file.
	f := filepath.Join(root, "gate-t2", "release-gate-result.json")
	b, _ := os.ReadFile(f)
	var r releasegate.Result
	if err := json.Unmarshal(b, &r); err != nil {
		t.Fatal(err)
	}
	r.Tiers[0].Status = releasegate.Fail
	r.Tiers[0].Failure = "boom"
	b, _ = json.Marshal(r)
	if err := os.WriteFile(f, b, 0o644); err != nil {
		t.Fatal(err)
	}
	out := t.TempDir()
	var so, se bytes.Buffer
	if code := run([]string{"merge", "--out", out, root}, &so, &se); code != 1 {
		t.Fatalf("exit %d: %s", code, se.String())
	}
	if !strings.Contains(se.String(), "boom") {
		t.Errorf("stderr lacks the failure: %s", se.String())
	}
	res, _, err := releasegate.ReadResult(filepath.Join(out, "release-gate-result.json"), filepath.Join(out, "release-gate-report.md"))
	if err != nil {
		t.Fatalf("the failed merge must still be written: %v", err)
	}
	if res.Passed || !strings.Contains(res.FirstFailure, "tier 2") {
		t.Errorf("merged = %+v", res)
	}
}

func TestT7D1_MergeCommandAcceptsOneTier4FileWithEveryRun(t *testing.T) {
	root := t.TempDir()
	for i := 0; i < 4; i++ {
		partFile(t, root, "gate-t"+string(rune(0x30+i)), nil, i)
	}
	partFile(t, root, "gate-4", []string{"local", "docker", "mint", "projects"}, 4)
	out := t.TempDir()
	var so, se bytes.Buffer
	if code := run([]string{"merge", "--out", out, root}, &so, &se); code != 0 {
		t.Fatalf("exit %d: %s", code, se.String())
	}
	// And the same file with only one run is a missing run.
	root2 := t.TempDir()
	for i := 0; i < 4; i++ {
		partFile(t, root2, "gate-t"+string(rune(0x30+i)), nil, i)
	}
	partFile(t, root2, "gate-4", []string{"local"}, 4)
	if code := run([]string{"merge", "--out", t.TempDir(), root2}, &so, &se); code != 1 {
		t.Errorf("one runner: exit %d", code)
	}
}

// Issue #392: a minor release's merge needs no tier 3; a major one does.
func TestIssue392_MergeCommandTakesTheReleaseKind(t *testing.T) {
	root := t.TempDir()
	for _, i := range []int{0, 1, 2} {
		partFile(t, root, "gate-t"+string(rune(0x30+i)), nil, i)
	}
	partFile(t, root, "gate-l", []string{"local"}, 4)
	partFile(t, root, "gate-d", []string{"docker"}, 4)
	partFile(t, root, "gate-m", []string{"mint"}, 4)
	partFile(t, root, "gate-p", []string{"projects"}, 4)
	var so, se bytes.Buffer
	if code := run([]string{"merge", "--release", "minor", "--out", t.TempDir(), root}, &so, &se); code != 0 {
		t.Fatalf("minor: exit %d: %s", code, se.String())
	}
	se.Reset()
	if code := run([]string{"merge", "--release", "major", "--out", t.TempDir(), root}, &so, &se); code != 1 || !strings.Contains(se.String(), "tier 3") {
		t.Fatalf("major: exit %d: %s", code, se.String())
	}
}
