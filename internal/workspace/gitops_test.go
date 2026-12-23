package workspace

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/mayusuk/agent-loop/internal/ports"
)

func TestRemoteHead(t *testing.T) {
	r := newRemote(t)
	g := newGit(t)
	ctx := context.Background()
	got, err := g.RemoteHead(ctx, repo(r), "agent/42")
	if err != nil || string(got) != r.branch {
		t.Fatalf("RemoteHead = %s, %v; want %s", got, err, r.branch)
	}
	if _, err := g.RemoteHead(ctx, repo(r), "agent/none"); !errors.Is(err, ports.ErrNotFound) {
		t.Fatalf("missing branch: %v, want ErrNotFound", err)
	}
	if _, err := g.RemoteHead(ctx, repo(r), "-x"); err == nil {
		t.Fatal("a branch starting with - was accepted")
	}
}

// TestPlanD6_RemoteBranchesListsThePrefix: RemoteBranches lists the
// remote's branches under the prefix, sorted, and nothing for a prefix no
// branch has.
func TestPlanD6_RemoteBranchesListsThePrefix(t *testing.T) {
	r := newRemote(t)
	for _, b := range []string{"agent/plan/mint-3", "agent/plan/mint-1", "agent/plan/x"} {
		run(t, r.work, "push", "--quiet", "origin", "main:refs/heads/"+b)
	}
	run(t, r.work, "push", "--quiet", "origin", "main:refs/tags/agent/plan/mint-9")
	g, ctx := newGit(t), context.Background()
	got, err := g.RemoteBranches(ctx, repo(r), "agent/plan/mint-")
	if err != nil || !slices.Equal(got, []string{"agent/plan/mint-1", "agent/plan/mint-3"}) {
		t.Fatalf("RemoteBranches = %q, %v; want mint-1 and mint-3", got, err)
	}
	if got, err := g.RemoteBranches(ctx, repo(r), "none/"); err != nil || len(got) != 0 {
		t.Fatalf("RemoteBranches(none/) = %q, %v; want none", got, err)
	}
}

// TestFR5AC6_CleanBaseMerge merges a moved base into the branch with no
// working tree, makes one merge commit as the coder and pushes it as a
// fast-forward (INTEGRATION-SPEC §5.3).
func TestFR5AC6_CleanBaseMerge(t *testing.T) {
	r := newRemote(t)
	base := r.commit(t, "c.txt", "base moved")
	run(t, r.work, "push", "--quiet", "origin", "main")
	g := newGit(t)
	ctx := context.Background()
	d, err := g.Prepare(ctx, repo(r), ports.Branch{Name: "agent/42"})
	if err != nil {
		t.Fatal(err)
	}
	if fh, _ := g.FetchedHead(ctx, d, "main"); string(fh) != base {
		t.Fatalf("FetchedHead(main) = %s, want %s", fh, base)
	}
	tree, conflicts, err := g.MergeTree(ctx, d, d.Head, ports.Commit(base))
	if err != nil || len(conflicts) != 0 || tree == "" {
		t.Fatalf("MergeTree = %q, %v, %v", tree, conflicts, err)
	}
	sig := Signature{Name: "project-coder[bot]", Email: "9001+project-coder[bot]@users.noreply.github.com"}
	mc, err := g.CommitMerge(ctx, d, tree, []ports.Commit{d.Head, ports.Commit(base)}, "Merge main into agent/42", sig)
	if err != nil {
		t.Fatal(err)
	}
	if got := run(t, d.Path, "log", "-1", "--format=%an <%ae> %cn", string(mc)); got != sig.Name+" <"+sig.Email+"> "+sig.Name {
		t.Errorf("author and committer = %q", got)
	}
	if err := g.Push(ctx, d, repo(r), mc, "agent/42", ports.Token{}); err != nil {
		t.Fatal(err)
	}
	if got := run(t, r.bare, "rev-parse", "refs/heads/agent/42"); got != string(mc) {
		t.Fatalf("remote head = %s, want %s", got, mc)
	}
	ps, err := g.Parents(ctx, d, mc)
	if err != nil || !reflect.DeepEqual(ps, []ports.Commit{d.Head, ports.Commit(base)}) {
		t.Fatalf("Parents = %v, %v", ps, err)
	}
	// A clean merge leaves nothing for the reviewer to check.
	if rp, err := g.ResolvedPaths(ctx, d, mc, d.Head, ports.Commit(base)); err != nil || len(rp) != 0 {
		t.Fatalf("ResolvedPaths = %v, %v", rp, err)
	}
	if ok, err := g.IsAncestor(ctx, d, ports.Commit(base), mc); err != nil || !ok {
		t.Fatalf("IsAncestor(base, merge) = %v, %v", ok, err)
	}
	if ok, err := g.IsAncestor(ctx, d, mc, ports.Commit(base)); err != nil || ok {
		t.Fatalf("IsAncestor(merge, base) = %v, %v", ok, err)
	}
}

// TestPushNeverForces: a push after the branch moved is refused as
// ErrConflict, and the remote keeps its head (INTEGRATION-SPEC §5.3 step 2).
func TestPushNeverForces(t *testing.T) {
	r := newRemote(t)
	r.commit(t, "c.txt", "base moved")
	run(t, r.work, "push", "--quiet", "origin", "main")
	g := newGit(t)
	ctx := context.Background()
	d, err := g.Prepare(ctx, repo(r), ports.Branch{Name: "agent/42"})
	if err != nil {
		t.Fatal(err)
	}
	base, _ := g.FetchedHead(ctx, d, "main")
	tree, _, _ := g.MergeTree(ctx, d, d.Head, base)
	mc, err := g.CommitMerge(ctx, d, tree, []ports.Commit{d.Head, base}, "m", Signature{Name: "c", Email: "c@x"})
	if err != nil {
		t.Fatal(err)
	}
	// Someone pushes to the branch in between.
	run(t, r.work, "checkout", "--quiet", "agent/42")
	moved := r.commit(t, "d.txt", "owner push")
	run(t, r.work, "push", "--quiet", "origin", "agent/42")
	if err := g.Push(ctx, d, repo(r), mc, "agent/42", ports.Token{}); !errors.Is(err, ports.ErrConflict) {
		t.Fatalf("Push = %v, want ErrConflict", err)
	}
	if got := run(t, r.bare, "rev-parse", "refs/heads/agent/42"); got != moved {
		t.Fatalf("remote head = %s, want %s", got, moved)
	}
}

func TestMergeTreeConflictsAndResolvedPaths(t *testing.T) {
	r := newRemote(t)
	// The base and the branch both change a.txt.
	r.commit(t, "a.txt", "base side")
	run(t, r.work, "push", "--quiet", "origin", "main")
	run(t, r.work, "checkout", "--quiet", "agent/42")
	r.commit(t, "a.txt", "branch side")
	run(t, r.work, "push", "--quiet", "origin", "agent/42")
	g := newGit(t)
	ctx := context.Background()
	d, err := g.Prepare(ctx, repo(r), ports.Branch{Name: "agent/42"})
	if err != nil {
		t.Fatal(err)
	}
	base, _ := g.FetchedHead(ctx, d, "main")
	_, conflicts, err := g.MergeTree(ctx, d, d.Head, base)
	if err != nil || !reflect.DeepEqual(conflicts, []string{"a.txt"}) {
		t.Fatalf("conflicts = %v, %v; want [a.txt]", conflicts, err)
	}
	// A handler resolves the conflict, and also edits b.txt in the merge.
	g.gitCode(ctx, d.Path, []string{"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@x", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@x"},
		"merge", "--quiet", "--no-commit", "origin/main") // conflicts, by design
	os.WriteFile(filepath.Join(d.Path, "a.txt"), []byte("resolved\n"), 0o644)
	os.WriteFile(filepath.Join(d.Path, "b.txt"), []byte("sneaky\n"), 0o644)
	run(t, d.Path, "add", "a.txt", "b.txt")
	run(t, d.Path, "commit", "--quiet", "-m", "merge")
	head := ports.Commit(run(t, d.Path, "rev-parse", "HEAD"))
	rp, err := g.ResolvedPaths(ctx, d, head, "", base)
	if err != nil || !reflect.DeepEqual(rp, []string{"a.txt", "b.txt"}) {
		t.Fatalf("ResolvedPaths = %v, %v; want [a.txt b.txt]", rp, err)
	}
	// A commit with one parent has none.
	if rp, err := g.ResolvedPaths(ctx, d, base, "", base); err != nil || rp != nil {
		t.Fatalf("ResolvedPaths(one parent) = %v, %v", rp, err)
	}
}

// TestFR6AC6_ResolvedPathsOfEveryMergeSinceTheReview: a base_update review
// gets the paths of every base merge since the latest reviewed commit, also
// under a later commit such as a gate fix, and none from a merge that was
// already reviewed or from the base's own history (PR #587 review R5).
func TestFR6AC6_ResolvedPathsOfEveryMergeSinceTheReview(t *testing.T) {
	r := newRemote(t)
	at := func(branch string) { run(t, r.work, "checkout", "--quiet", branch) }
	head := func() ports.Commit { return ports.Commit(run(t, r.work, "rev-parse", "HEAD")) }
	g := newGit(t)
	ctx := context.Background()
	d := ports.Dir{Path: r.work}
	id := []string{"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@x", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@x"}
	merge := func(other, file string) ports.Commit {
		g.gitCode(ctx, r.work, id, "merge", "--quiet", "--no-commit", other) // conflicts, by design
		os.WriteFile(filepath.Join(r.work, file), []byte("resolved\n"), 0o644)
		run(t, r.work, "add", "-A")
		run(t, r.work, "commit", "--quiet", "-m", "merge "+other)
		return head()
	}
	conflict := func(file string) (reviewed, merged ports.Commit) {
		at("main")
		r.commit(t, file, "base side of "+file)
		at("agent/42")
		r.commit(t, file, "branch side of "+file)
		reviewed = head()
		return reviewed, merge("main", file)
	}
	// The base has a conflicted merge of its own, which is no concern here.
	at("main")
	run(t, r.work, "checkout", "--quiet", "-b", "other")
	r.commit(t, "o.txt", "other side")
	at("main")
	r.commit(t, "o.txt", "main side")
	merge("other", "o.txt")

	rev0, m1 := conflict("a.txt")
	rev1, _ := conflict("b.txt")
	r.commit(t, "fix.txt", "a gate fix")
	fixed := head()
	base := ports.Commit(run(t, r.work, "rev-parse", "main"))
	for _, tt := range []struct {
		name   string
		commit ports.Commit
		since  ports.Commit
		want   []string
	}{
		{"both merges", fixed, rev0, []string{"a.txt", "b.txt"}},
		{"the first was reviewed", fixed, rev1, []string{"b.txt"}},
		{"the first alone", m1, rev0, []string{"a.txt"}},
		{"nothing since", fixed, fixed, nil},
		{"the reviewed commit is gone", m1, ports.Commit(strings.Repeat("1", 40)), []string{"a.txt"}},
	} {
		got, err := g.ResolvedPaths(ctx, d, tt.commit, tt.since, base)
		if err != nil || !slices.Equal(got, tt.want) {
			t.Errorf("%s: ResolvedPaths = %v, %v; want %v", tt.name, got, err, tt.want)
		}
	}
}

// TestFR6AC6_ResolvedPathsReportsGitErrors: a failed read is an error, never
// an empty list, which would tell the reviewer there is nothing to check.
func TestFR6AC6_ResolvedPathsReportsGitErrors(t *testing.T) {
	r := newRemote(t)
	g := newGit(t)
	d := ports.Dir{Path: r.work}
	head := ports.Commit(run(t, r.work, "rev-parse", "HEAD"))
	unknown := ports.Commit(strings.Repeat("1", 40))
	stopped, cancel := context.WithCancel(context.Background())
	cancel()
	for name, f := range map[string]func() ([]string, error){
		"unknown commit": func() ([]string, error) { return g.ResolvedPaths(context.Background(), d, unknown, "", head) },
		"unknown base":   func() ([]string, error) { return g.ResolvedPaths(context.Background(), d, head, head, unknown) },
		"git not run":    func() ([]string, error) { return g.ResolvedPaths(stopped, d, head, head, head) },
	} {
		if got, err := f(); err == nil {
			t.Errorf("%s: ResolvedPaths = %v, want an error", name, got)
		}
	}
}

func TestFileLines(t *testing.T) {
	r := newRemote(t)
	os.WriteFile(filepath.Join(r.work, "n.txt"), []byte("1\n2\n3"), 0o644)
	os.MkdirAll(filepath.Join(r.work, "dir"), 0o755)
	os.WriteFile(filepath.Join(r.work, "dir", "x"), []byte("x\n"), 0o644)
	run(t, r.work, "add", "n.txt", "dir")
	run(t, r.work, "commit", "--quiet", "-m", "n")
	head := ports.Commit(run(t, r.work, "rev-parse", "HEAD"))
	g := newGit(t)
	d := ports.Dir{Path: r.work}
	ctx := context.Background()
	if n, err := g.FileLines(ctx, d, head, "n.txt"); err != nil || n != 3 {
		t.Fatalf("FileLines(n.txt) = %d, %v; want 3", n, err)
	}
	if n, err := g.FileLines(ctx, d, head, "a.txt"); err != nil || n != 1 {
		t.Fatalf("FileLines(a.txt) = %d, %v; want 1", n, err)
	}
	for _, p := range []string{"missing.txt", "dir"} {
		if _, err := g.FileLines(ctx, d, head, p); !errors.Is(err, ports.ErrNotFound) {
			t.Errorf("FileLines(%s) = %v, want ErrNotFound", p, err)
		}
	}
}

// TestTECH85_MergeBasesAndACommitNoBranchHas (#640 D16): the worker can tell
// which commits of a push a force-push left, also when the push itself is on no
// branch any more.
func TestTECH85_MergeBasesAndACommitNoBranchHas(t *testing.T) {
	r := newRemote(t)
	run(t, r.bare, "config", "uploadpack.allowAnySHA1InWant", "true") // as GitHub does
	run(t, r.work, "checkout", "--quiet", "agent/42")
	first := r.commit(t, "c.txt", "first of the push")
	second := r.commit(t, "c.txt", "second of the push")
	run(t, r.work, "push", "--quiet", "origin", "agent/42")
	run(t, r.work, "reset", "--quiet", "--hard", first)
	mine := r.commit(t, "d.txt", "in place of the second")
	run(t, r.work, "push", "--quiet", "--force", "origin", "agent/42")

	g := newGit(t)
	ctx := t.Context()
	from := repo(r)
	d, err := g.Prepare(ctx, from, ports.Branch{Detach: ports.Commit(mine)})
	if err != nil {
		t.Fatal(err)
	}
	defer g.Release(ctx, d)
	if _, err := g.MergeBases(ctx, d, ports.Commit(mine), ports.Commit(second)); !errors.Is(err, ports.ErrNotFound) {
		t.Fatalf("merge base with a commit the tree doesn't have: %v, want ErrNotFound", err)
	}
	for range 2 { // the second finds it in the tree
		if err := g.FetchCommit(ctx, d, from, ports.Commit(second)); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct{ a, b, want string }{{mine, second, first}, {mine, r.main, r.main}, {second, first, first}} {
		if got, err := g.MergeBases(ctx, d, ports.Commit(c.a), ports.Commit(c.b)); err != nil || !slices.Equal(got, []ports.Commit{ports.Commit(c.want)}) {
			t.Errorf("merge bases of %s and %s: %v, %v; want %s", c.a, c.b, got, err, c.want)
		}
	}
	run(t, r.work, "checkout", "--quiet", "--orphan", "alone")
	alone := r.commit(t, "e.txt", "no history")
	run(t, r.work, "push", "--quiet", "origin", "alone")
	if err := g.FetchCommit(ctx, d, from, ports.Commit(alone)); err != nil {
		t.Fatal(err)
	}
	if got, err := g.MergeBases(ctx, d, ports.Commit(mine), ports.Commit(alone)); err != nil || len(got) != 0 {
		t.Errorf("merge bases with another history: %v, %v; want none", got, err)
	}

	missing := ports.Commit(strings.Repeat("ab", 20))
	if err := g.FetchCommit(ctx, d, from, missing); !errors.Is(err, ports.ErrNotFound) {
		t.Errorf("a commit the remote doesn't have: %v, want ErrNotFound", err)
	}
	if err := g.FetchCommit(ctx, d, from, "--upload-pack=x"); err == nil || errors.Is(err, ports.ErrNotFound) {
		t.Errorf("no SHA: %v", err)
	}
	from.URL = r.bare + "-gone"
	if err := g.FetchCommit(ctx, d, from, missing); err == nil || errors.Is(err, ports.ErrNotFound) {
		t.Errorf("no remote: %v, want an error that is retried", err)
	}
}
