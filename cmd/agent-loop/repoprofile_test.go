package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/mayusuk/agent-loop/internal/profile"
)

// repoRoot is this repository's root, from cmd/agent-loop.
const repoRoot = "../.."

// TestFR9AC2_RepositoryProfileNamesTheSpecs: this repository's own profile
// lists the specs in PRODUCT → INTEGRATION → TECHNICAL order as
// source_of_truth, mints into plans/, names a handler for every stage, and
// project validate accepts it with the fake adapters (work plan #166 D6,
// D7).
func TestFR9AC2_RepositoryProfileNamesTheSpecs(t *testing.T) {
	path := filepath.Join(repoRoot, ".agent-loop.toml")
	p, err := profile.LoadProfile(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"specs/PRODUCT-SPEC.md", "specs/INTEGRATION-SPEC.md", "specs/TECHNICAL-SPEC.md"}
	if !slices.Equal(p.SourceOfTruth, want) {
		t.Errorf("source_of_truth %q, want %q", p.SourceOfTruth, want)
	}
	for _, f := range p.SourceOfTruth {
		if _, err := os.Stat(filepath.Join(repoRoot, f)); err != nil {
			t.Errorf("source_of_truth names %s: %v", f, err)
		}
	}
	if p.PlansDir != "plans/" {
		t.Errorf("plans_dir %q", p.PlansDir)
	}
	for _, st := range []string{profile.StageImplement, profile.StageReview, profile.StageAddress, profile.StageMint} {
		if got := p.Stages[st].Command; !slices.Equal(got, []string{"agent-loop-claude", st}) {
			t.Errorf("stages.%s.command %q", st, got)
		}
	}

	text, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	tp := newTestProject(t, string(text))
	code, out, errOut := runCLI("project", "validate", "--config", tp.cfg, "widgets")
	if code != 0 || errOut != "" || !strings.Contains(out, "widgets: 0 error(s), 0 warning(s)") {
		t.Errorf("project validate: code %d\nstdout %s\nstderr %s", code, out, errOut)
	}
}

// invalidPlans runs plan validate on every directory under root/plans/, as
// scripts/validate-plans.sh does: a folder without tasks.yaml is checked too
// and fails. It returns how many folders it checked and a message per
// invalid one.
func invalidPlans(t *testing.T, root, profilePath string) (int, []string) {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(root, "plans"))
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	var bad []string
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		n++
		dir := filepath.Join(root, "plans", e.Name())
		code, out, errOut := runCLI("plan", "validate", "--profile", profilePath, dir)
		if code != 0 {
			bad = append(bad, fmt.Sprintf("%s: code %d\nstdout %s\nstderr %s", dir, code, out, errOut))
		}
	}
	return n, bad
}

// TestFR17AC6_RepositoryPlansAreValid: every folder under this repository's
// plans/ passes plan validate with the repository's profile, as the CI
// step checks (work plan #166 D8, D9).
func TestFR17AC6_RepositoryPlansAreValid(t *testing.T) {
	n, bad := invalidPlans(t, repoRoot, filepath.Join(repoRoot, ".agent-loop.toml"))
	if n == 0 {
		t.Fatal("no sample plan under plans/")
	}
	for _, b := range bad {
		t.Error(b)
	}
	for _, f := range []string{"plans/README.md", "CLAUDE.md"} {
		b, err := os.ReadFile(filepath.Join(repoRoot, f))
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{"plans/", "tasks.yaml", "plan validate"} {
			if !strings.Contains(string(b), want) {
				t.Errorf("%s doesn't mention %q", f, want)
			}
		}
	}
}

// TestFR17AC6_PlanFolderWithoutTasksFails: a plans/ folder with no
// tasks.yaml fails the check, as it fails scripts/validate-plans.sh, while
// the repository's valid sample next to it passes (work plan #166 D9).
func TestFR17AC6_PlanFolderWithoutTasksFails(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "plans", "empty"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.CopyFS(filepath.Join(root, "plans", "example"), os.DirFS(filepath.Join(repoRoot, "plans", "example"))); err != nil {
		t.Fatal(err)
	}
	n, bad := invalidPlans(t, root, filepath.Join(repoRoot, ".agent-loop.toml"))
	if n != 2 {
		t.Fatalf("checked %d folders, want 2", n)
	}
	if len(bad) != 1 || !strings.Contains(bad[0], filepath.Join("plans", "empty")) {
		t.Errorf("invalid plans %q, want only plans/empty", bad)
	}
}
