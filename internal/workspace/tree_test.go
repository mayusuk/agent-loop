package workspace

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/mayusuk/agent-loop/internal/ports"
)

// planRepo commits a plan directory on a branch from main: two files, a
// nested body, a link and a large file, plus one path outside it.
func planRepo(t *testing.T) (r *remote, base, head ports.Commit) {
	t.Helper()
	r = newRemote(t)
	run(t, r.work, "checkout", "--quiet", "-b", "agent/plan/mint-1", r.main)
	dir := filepath.Join(r.work, "plans", "p1")
	os.MkdirAll(filepath.Join(dir, "tasks"), 0o755)
	os.WriteFile(filepath.Join(dir, "plan.md"), []byte("# Plan\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "tasks", "a.md"), []byte("A\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "big"), []byte(strings.Repeat("x", ports.MaxPlanFile+10)), 0o644)
	if err := os.Symlink("../../a.txt", filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(r.work, "plans", "p1x"), []byte("not in p1\n"), 0o644)
	run(t, r.work, "add", "plans")
	run(t, r.work, "commit", "--quiet", "-m", "plan")
	os.WriteFile(filepath.Join(r.work, "outside.txt"), []byte("o\n"), 0o644)
	run(t, r.work, "add", "outside.txt")
	run(t, r.work, "commit", "--quiet", "-m", "outside")
	return r, ports.Commit(r.main), ports.Commit(run(t, r.work, "rev-parse", "HEAD"))
}

func TestINT5_2_TreeFilesReadsThePlanDirectory(t *testing.T) {
	r, base, head := planRepo(t)
	g, d, ctx := newGit(t), ports.Dir{Path: r.work}, context.Background()
	files, err := g.TreeFiles(ctx, d, head, "plans/p1/")
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	byPath := map[string]TreeFile{}
	for _, f := range files {
		paths = append(paths, f.Path)
		byPath[f.Path] = f
	}
	if want := []string{"big", "link", "plan.md", "tasks/a.md"}; !slices.Equal(paths, want) {
		t.Fatalf("paths = %q, want %q", paths, want)
	}
	if f := byPath["plan.md"]; f.Mode != 0 || string(f.Data) != "# Plan\n" || f.Size != 7 {
		t.Errorf("plan.md = %+v", f)
	}
	if f := byPath["link"]; f.Mode != fs.ModeSymlink || string(f.Data) != "../../a.txt" {
		t.Errorf("link = %+v", f)
	}
	if f := byPath["big"]; f.Size != ports.MaxPlanFile+10 || len(f.Data) != ports.MaxPlanFile+1 {
		t.Errorf("big: size %d, %d bytes read, want %d and %d", f.Size, len(f.Data), ports.MaxPlanFile+10, ports.MaxPlanFile+1)
	}
	if files, err := g.TreeFiles(ctx, d, base, "plans/p1"); err != nil || len(files) != 0 {
		t.Errorf("TreeFiles at the base = %+v, %v; want none", files, err)
	}
	if _, err := g.TreeFiles(ctx, d, ports.Commit(strings.Repeat("a", 40)), "plans/p1"); !errors.Is(err, ports.ErrNotFound) {
		t.Errorf("TreeFiles of a missing commit: %v, want ErrNotFound", err)
	}
	for _, dir := range []string{"", "/", "plans/../x"} {
		if _, err := g.TreeFiles(ctx, d, head, dir); !errors.Is(err, ports.ErrConflict) {
			t.Errorf("TreeFiles(%q): %v, want ErrConflict", dir, err)
		}
	}
}

func TestINT5_2_ChangedPathsFromTheMergeBase(t *testing.T) {
	r, base, head := planRepo(t)
	g, d, ctx := newGit(t), ports.Dir{Path: r.work}, context.Background()
	// The base moves on after the branch starts: its new file is not a
	// change of the branch.
	run(t, r.work, "checkout", "--quiet", "main")
	newBase := ports.Commit(r.commit(t, "later.txt", "later"))
	got, err := g.ChangedPaths(ctx, d, newBase, head)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"outside.txt", "plans/p1/big", "plans/p1/link", "plans/p1/plan.md", "plans/p1/tasks/a.md", "plans/p1x"}
	if !slices.Equal(got, want) {
		t.Fatalf("ChangedPaths = %q, want %q", got, want)
	}
	if got, err := g.ChangedPaths(ctx, d, base, base); err != nil || len(got) != 0 {
		t.Errorf("ChangedPaths(base, base) = %q, %v", got, err)
	}
	if _, err := g.ChangedPaths(ctx, d, base, ports.Commit(strings.Repeat("b", 40))); !errors.Is(err, ports.ErrNotFound) {
		t.Errorf("ChangedPaths to a missing commit: %v, want ErrNotFound", err)
	}
}

// TestINT5_2_ChangedPathsIgnoresReplaceRefs: a replace ref a handler wrote
// in the run's tree doesn't hide a change from the worker's checks.
func TestINT5_2_ChangedPathsIgnoresReplaceRefs(t *testing.T) {
	r, base, head := planRepo(t)
	g, d, ctx := newGit(t), ports.Dir{Path: r.work}, context.Background()
	// Replace the head with its first parent, which has no outside.txt.
	run(t, r.work, "replace", string(head), run(t, r.work, "rev-parse", "HEAD~1"))
	got, err := g.ChangedPaths(ctx, d, base, head)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(got, "outside.txt") {
		t.Fatalf("ChangedPaths = %q, want outside.txt despite the replace ref", got)
	}
}
