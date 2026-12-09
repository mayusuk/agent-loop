package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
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
