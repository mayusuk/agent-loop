package gitx

import (
	"bytes"
	"context"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func run(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// clone makes a bare remote with one commit on main and a clone of it on
// branch agent/1, and returns the clone and the remote.
func clone(t *testing.T) (ws, remote string) {
	t.Helper()
	root := t.TempDir()
	remote = filepath.Join(root, "remote.git")
	ws = filepath.Join(root, "ws")
	run(t, root, "init", "-q", "--bare", "-b", "main", remote)
	run(t, root, "clone", "-q", remote, ws)
	run(t, ws, "config", "user.name", "t")
	run(t, ws, "config", "user.email", "t@example.com")
	run(t, ws, "commit", "-q", "--allow-empty", "-m", "base")
	run(t, ws, "push", "-q", "origin", "HEAD:main")
	run(t, ws, "checkout", "-q", "-b", "agent/1")
	return ws, remote
}

func commit(t *testing.T, ws, name string) string {
	t.Helper()
	if err := os.WriteFile(filepath.Join(ws, name), []byte(name), 0o644); err != nil {
		t.Fatal(err)
	}
	run(t, ws, "add", name)
	run(t, ws, "commit", "-q", "-m", name)
	return run(t, ws, "rev-parse", "HEAD")
}

func TestHeadBranchDirty(t *testing.T) {
	ctx := context.Background()
	ws, _ := clone(t)
	head, err := Head(ctx, ws)
	if err != nil || head != run(t, ws, "rev-parse", "HEAD") {
		t.Fatalf("Head = %q, %v", head, err)
	}
	if b, err := Branch(ctx, ws); err != nil || b != "agent/1" {
		t.Fatalf("Branch = %q, %v", b, err)
	}
	if d, err := Dirty(ctx, ws); err != nil || d {
		t.Fatalf("Dirty = %v, %v; want clean", d, err)
	}
	os.WriteFile(filepath.Join(ws, "new"), []byte("x"), 0o644)
	if d, err := Dirty(ctx, ws); err != nil || !d {
		t.Fatalf("Dirty = %v, %v; want dirty", d, err)
	}
	run(t, ws, "checkout", "-q", "--detach")
	if b, err := Branch(ctx, ws); err != nil || b != "" {
		t.Fatalf("detached Branch = %q, %v", b, err)
	}
	if _, err := Branch(ctx, t.TempDir()); err == nil {
		t.Fatal("Branch outside a repository: no error")
	}
}

func TestIsAncestor(t *testing.T) {
	ctx := context.Background()
	ws, _ := clone(t)
	base := run(t, ws, "rev-parse", "HEAD")
	next := commit(t, ws, "a")
	if ok, err := IsAncestor(ctx, ws, base, next); err != nil || !ok {
		t.Errorf("base ancestor of next = %v, %v", ok, err)
	}
	if ok, err := IsAncestor(ctx, ws, next, base); err != nil || ok {
		t.Errorf("next ancestor of base = %v, %v", ok, err)
	}
	if _, err := IsAncestor(ctx, ws, "0000000000000000000000000000000000000000", next); err == nil {
		t.Error("unknown commit: no error")
	}
}

func TestD4_PushIsPlainAndFastForwardOnly(t *testing.T) {
	ctx := context.Background()
	ws, remote := clone(t)
	first := commit(t, ws, "a")
	var log bytes.Buffer
	if err := Push(ctx, ws, first, "agent/1", &log); err != nil {
		t.Fatalf("Push: %v\n%s", err, log.String())
	}
	if got := run(t, remote, "rev-parse", "refs/heads/agent/1"); got != first {
		t.Fatalf("remote head = %s, want %s", got, first)
	}

	// Another commit lands on the remote; a push of a sibling is refused
	// and the remote keeps its head.
	other := filepath.Join(t.TempDir(), "other")
	run(t, "", "clone", "-q", "-b", "agent/1", remote, other)
	run(t, other, "config", "user.name", "t")
	run(t, other, "config", "user.email", "t@example.com")
	theirs := commit(t, other, "theirs")
	run(t, other, "push", "-q", "origin", "agent/1")

	mine := commit(t, ws, "mine")
	err := Push(ctx, ws, mine, "agent/1", &log)
	if err == nil {
		t.Fatal("non-fast-forward push: no error")
	}
	if !strings.Contains(err.Error(), "[rejected]") {
		t.Errorf("error = %q, want the rejection reason", err)
	}
	if got := run(t, remote, "rev-parse", "refs/heads/agent/1"); got != theirs {
		t.Fatalf("remote head = %s, want %s (unchanged)", got, theirs)
	}
}

func TestPushRejectsBadArguments(t *testing.T) {
	for _, c := range [][2]string{{"", "agent/1"}, {"abc", ""}, {"abc", "--force"}} {
		if err := Push(context.Background(), t.TempDir(), c[0], c[1], nil); err == nil {
			t.Errorf("Push(%q, %q): no error", c[0], c[1])
		}
	}
}

func TestFileLines(t *testing.T) {
	ctx := context.Background()
	ws, _ := clone(t)
	os.WriteFile(filepath.Join(ws, "n.txt"), []byte("1\n2\n3"), 0o644)
	os.WriteFile(filepath.Join(ws, "e.txt"), nil, 0o644)
	os.MkdirAll(filepath.Join(ws, "dir"), 0o755)
	os.WriteFile(filepath.Join(ws, "dir", "x"), []byte("x\n"), 0o644)
	run(t, ws, "add", ".")
	run(t, ws, "commit", "-q", "-m", "files")
	head := run(t, ws, "rev-parse", "HEAD")
	for _, c := range []struct {
		path string
		n    int
		ok   bool
	}{
		{"n.txt", 3, true},
		{"dir/x", 1, true},
		{"e.txt", 0, true},
		{"missing.txt", 0, false},
		{"dir", 0, false},
		{"dir/", 0, false},
		{"d*/x", 0, false},
		{"", 0, false},
	} {
		n, ok, err := FileLines(ctx, ws, head, c.path)
		if err != nil || n != c.n || ok != c.ok {
			t.Errorf("FileLines(%s) = %d, %v, %v; want %d, %v", c.path, n, ok, err, c.n, c.ok)
		}
	}
	// A file added after the commit is not in it.
	os.WriteFile(filepath.Join(ws, "later.txt"), []byte("l\n"), 0o644)
	run(t, ws, "add", "later.txt")
	run(t, ws, "commit", "-q", "-m", "later")
	if _, ok, err := FileLines(ctx, ws, head, "later.txt"); ok || err != nil {
		t.Errorf("FileLines(later.txt at the earlier commit) = %v, %v; want not a file", ok, err)
	}
}

// A path with pathspec magic is read literally: it is a file only when a
// file of exactly that name is at the commit, and never a git error that
// would fail the review (work plan #7 D4, #29 review R1).
func TestD4_FileLinesPathspecMagicIsLiteral(t *testing.T) {
	ctx := context.Background()
	ws, _ := clone(t)
	os.WriteFile(filepath.Join(ws, "src.go"), []byte("a\nb\n"), 0o644)
	os.WriteFile(filepath.Join(ws, ":(glob)lit.go"), []byte("x\n"), 0o644)
	run(t, ws, "add", "--", "src.go", ":(literal):(glob)lit.go")
	run(t, ws, "commit", "-q", "-m", "files")
	head := run(t, ws, "rev-parse", "HEAD")
	for _, c := range []struct {
		path string
		n    int
		ok   bool
	}{
		{":(bad)src.go", 0, false},
		{":!src.go", 0, false},
		{":(exclude)src.go", 0, false},
		{":(glob)src.go", 0, false},
		{":(icase)SRC.go", 0, false},
		{":/src.go", 0, false},
		{":src.go", 0, false},
		{":(glob)lit.go", 1, true},
		{"src.go", 2, true},
	} {
		n, ok, err := FileLines(ctx, ws, head, c.path)
		if err != nil || n != c.n || ok != c.ok {
			t.Errorf("FileLines(%s) = %d, %v, %v; want %d, %v", c.path, n, ok, err, c.n, c.ok)
		}
	}
}

// A symlink is a file with the lines of its link text, and a submodule is
// not a file (#29 D3).
func TestD3_FileLinesSymlinkIsAFileSubmoduleIsNot(t *testing.T) {
	ctx := context.Background()
	ws, _ := clone(t)
	base := commit(t, ws, "a.txt")
	if err := os.Symlink("a.txt", filepath.Join(ws, "l")); err != nil {
		t.Fatal(err)
	}
	run(t, ws, "add", "l")
	run(t, ws, "update-index", "--add", "--cacheinfo", "160000,"+base+",sub")
	run(t, ws, "commit", "-q", "-m", "links")
	head := run(t, ws, "rev-parse", "HEAD")
	if mode := strings.Fields(run(t, ws, "ls-tree", head, "--", "l"))[0]; mode != "120000" {
		t.Fatalf("l has mode %s, want a symlink (120000)", mode)
	}
	if n, ok, err := FileLines(ctx, ws, head, "l"); n != 1 || !ok || err != nil {
		t.Errorf("FileLines(symlink) = %d, %v, %v; want 1, true", n, ok, err)
	}
	if n, ok, err := FileLines(ctx, ws, head, "sub"); n != 0 || ok || err != nil {
		t.Errorf("FileLines(submodule) = %d, %v, %v; want 0, false", n, ok, err)
	}
}

// A git failure is an error, never "not a file" (work plan #7 D5, #29).
func TestD5_FileLinesGitFailureIsAnError(t *testing.T) {
	ws, _ := clone(t)
	head := commit(t, ws, "a.txt")
	if _, ok, err := FileLines(context.Background(), ws, strings.Repeat("0", 40), "a.txt"); err == nil || ok {
		t.Errorf("FileLines(unknown commit) = %v, %v; want an error", ok, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, ok, err := FileLines(ctx, ws, head, "a.txt"); err == nil || ok {
		t.Errorf("FileLines(done ctx) = %v, %v; want an error", ok, err)
	}
	if _, ok, err := FileLines(context.Background(), t.TempDir(), head, "a.txt"); err == nil || ok {
		t.Errorf("FileLines(not a repository) = %v, %v; want an error", ok, err)
	}
	// The commit resolves but its tree is gone.
	tree := run(t, ws, "rev-parse", head+"^{tree}")
	if err := os.Remove(filepath.Join(ws, ".git", "objects", tree[:2], tree[2:])); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := FileLines(context.Background(), ws, head, "a.txt"); err == nil || ok {
		t.Errorf("FileLines(missing tree) = %v, %v; want an error", ok, err)
	}
}

func TestParents(t *testing.T) {
	ctx := context.Background()
	ws, _ := clone(t)
	base := run(t, ws, "rev-parse", "HEAD")
	if p, err := Parents(ctx, ws, base); err != nil || len(p) != 0 {
		t.Fatalf("root Parents = %v, %v", p, err)
	}
	a := commit(t, ws, "a")
	run(t, ws, "checkout", "-q", "-b", "side", base)
	b := commit(t, ws, "b")
	run(t, ws, "checkout", "-q", "agent/1")
	run(t, ws, "merge", "-q", "--no-edit", "side")
	m := run(t, ws, "rev-parse", "HEAD")
	if p, err := Parents(ctx, ws, a); err != nil || len(p) != 1 || p[0] != base {
		t.Errorf("Parents(a) = %v, %v, want [%s]", p, err, base)
	}
	if p, err := Parents(ctx, ws, m); err != nil || len(p) != 2 || p[0] != a || p[1] != b {
		t.Errorf("Parents(merge) = %v, %v, want [%s %s]", p, err, a, b)
	}
	if _, err := Parents(ctx, ws, "0123456789012345678901234567890123456789"); err == nil {
		t.Errorf("Parents of a missing commit gave no error")
	}
}

// TestPlan428D1_TreeFilesReadsTheCommittedTree: TreeFiles lists the files
// under a directory as committed, with symlinks and submodules marked,
// untracked files left out and large blobs not read (work plan #428 D1).
func TestPlan428D1_TreeFilesReadsTheCommittedTree(t *testing.T) {
	ctx := context.Background()
	ws, _ := clone(t)
	base := commit(t, ws, "a.txt")
	os.MkdirAll(filepath.Join(ws, "plans", "k", "tasks"), 0o755)
	os.WriteFile(filepath.Join(ws, "plans", "k", "plan.md"), []byte("plan\n"), 0o644)
	os.WriteFile(filepath.Join(ws, "plans", "k", "tasks", "big.md"), bytes.Repeat([]byte("x"), 100), 0o644)
	os.WriteFile(filepath.Join(ws, "plans", "kk.md"), []byte("sibling\n"), 0o644)
	os.Symlink("plan.md", filepath.Join(ws, "plans", "k", "l"))
	run(t, ws, "add", "plans")
	run(t, ws, "update-index", "--add", "--cacheinfo", "160000,"+base+",plans/k/sub")
	run(t, ws, "commit", "-q", "-m", "plan")
	head := run(t, ws, "rev-parse", "HEAD")
	os.WriteFile(filepath.Join(ws, "plans", "k", "untracked.md"), []byte("u"), 0o644)

	files, err := TreeFiles(ctx, ws, head, "plans/k/", 10)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]TreeFile{}
	for _, f := range files {
		got[f.Path] = f
	}
	if len(got) != 4 {
		t.Fatalf("files = %+v, want plan.md, tasks/big.md, l and sub", files)
	}
	if f := got["plan.md"]; f.Mode != 0 || string(f.Data) != "plan\n" {
		t.Errorf("plan.md = %+v", f)
	}
	if f := got["tasks/big.md"]; len(f.Data) != 11 {
		t.Errorf("big.md has %d bytes, want limit+1", len(f.Data))
	}
	if f := got["l"]; f.Mode != fs.ModeSymlink || string(f.Data) != "plan.md" {
		t.Errorf("l = %+v", f)
	}
	if f := got["sub"]; f.Mode != fs.ModeIrregular {
		t.Errorf("sub = %+v", f)
	}
	if files, err := TreeFiles(ctx, ws, base, "plans/k", 10); err != nil || len(files) != 0 {
		t.Errorf("TreeFiles at the base = %+v, %v; want none", files, err)
	}
	if _, err := TreeFiles(ctx, ws, strings.Repeat("0", 40), "plans/k", 10); err == nil {
		t.Error("an unknown commit is not an error")
	}
	if _, err := TreeFiles(ctx, ws, head, "/", 10); err == nil {
		t.Error("an empty directory is not an error")
	}
}

// TestI5_2_GitIgnoresReplaceRefs: gitx's git reads the real objects, not
// the ones a refs/replace/ ref the agent wrote points to, as the worker's
// git does (INTEGRATION-SPEC §5.2 mint, GIT_NO_REPLACE_OBJECTS=1).
func TestI5_2_GitIgnoresReplaceRefs(t *testing.T) {
	ctx := context.Background()
	ws, _ := clone(t)
	os.MkdirAll(filepath.Join(ws, "plans", "k"), 0o755)
	os.WriteFile(filepath.Join(ws, "plans", "k", "tasks.yaml"), []byte("bad\n"), 0o644)
	run(t, ws, "add", "plans")
	run(t, ws, "commit", "-q", "-m", "plan")
	head := run(t, ws, "rev-parse", "HEAD")
	bad := run(t, ws, "rev-parse", "HEAD:plans/k/tasks.yaml")
	good := filepath.Join(t.TempDir(), "good")
	os.WriteFile(good, []byte("a good tasks.yaml\n"), 0o644)
	run(t, ws, "replace", bad, run(t, ws, "hash-object", "-w", good))
	if got := run(t, ws, "cat-file", "blob", bad); got != "a good tasks.yaml" {
		t.Fatalf("plain git does not follow the replace ref: %q", got)
	}

	files, err := TreeFiles(ctx, ws, head, "plans/k", 100)
	if err != nil || len(files) != 1 || string(files[0].Data) != "bad\n" {
		t.Errorf("TreeFiles = %+v, %v; want the committed tasks.yaml", files, err)
	}
	if out, err := Git(ctx, ws, "cat-file", "blob", bad); err != nil || string(out) != "bad\n" {
		t.Errorf("Git cat-file = %q, %v; want the real blob", out, err)
	}
}

// TestPlan428D2_TreeFilesReadsABlobAtTheLimit: a blob of exactly limit
// bytes is read; one byte more is not (work plan #428 D2).
func TestPlan428D2_TreeFilesReadsABlobAtTheLimit(t *testing.T) {
	ctx := context.Background()
	ws, _ := clone(t)
	os.MkdirAll(filepath.Join(ws, "plans", "k"), 0o755)
	os.WriteFile(filepath.Join(ws, "plans", "k", "at.md"), bytes.Repeat([]byte("a"), 10), 0o644)
	os.WriteFile(filepath.Join(ws, "plans", "k", "over.md"), bytes.Repeat([]byte("o"), 11), 0o644)
	run(t, ws, "add", "plans")
	run(t, ws, "commit", "-q", "-m", "plan")
	files, err := TreeFiles(ctx, ws, run(t, ws, "rev-parse", "HEAD"), "plans/k", 10)
	if err != nil || len(files) != 2 {
		t.Fatalf("files = %+v, %v", files, err)
	}
	for _, f := range files {
		switch f.Path {
		case "at.md":
			if string(f.Data) != strings.Repeat("a", 10) {
				t.Errorf("at.md = %q, want its 10 bytes", f.Data)
			}
		case "over.md":
			if !bytes.Equal(f.Data, make([]byte, 11)) {
				t.Errorf("over.md = %q, want 11 zero bytes", f.Data)
			}
		}
	}
}

// TestIssue689_GitIgnoresTheTreesOwnConfig: the handler's git commands use no
// file system monitor and no hook that the tree, or a repository in it, sets.
func TestIssue689_GitIgnoresTheTreesOwnConfig(t *testing.T) {
	ws, _ := clone(t)
	base := run(t, ws, "rev-parse", "HEAD")
	ran := filepath.Join(t.TempDir(), "ran")
	sub := filepath.Join(ws, "sub")
	run(t, ws, "init", "-q", sub)
	run(t, sub, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "--allow-empty", "-m", "sub")
	run(t, ws, "add", "sub")
	run(t, ws, "commit", "-q", "-m", "a repository in the tree")
	run(t, sub, "config", "core.fsmonitor", "touch '"+ran+"'; false")
	if err := os.WriteFile(filepath.Join(sub, "x"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	// A plain git uses it, so the checks below mean something.
	run(t, ws, "status", "--porcelain")
	if err := os.Remove(ran); err != nil {
		t.Fatalf("a plain git status didn't use the config, so this test proves nothing: %v", err)
	}
	// And the tree's own config and hooks.
	run(t, ws, "config", "core.fsmonitor", "touch '"+ran+"'; false")
	if err := os.MkdirAll(filepath.Join(ws, ".git", "hooks"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, ".git", "hooks", "pre-push"), []byte("#!/bin/sh\ntouch '"+ran+"'\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	head, err := Head(ctx, ws)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := IsAncestor(ctx, ws, base, head); !ok || err != nil {
		t.Errorf("IsAncestor = %v, %v", ok, err)
	}
	if dirty, err := Dirty(ctx, ws); dirty || err != nil {
		t.Errorf("Dirty = %v, %v; what is in the inner repository doesn't count", dirty, err)
	}
	if _, err := Git(ctx, ws, "diff", "--no-renames", "--name-only", base+"..."+head); err != nil {
		t.Error(err)
	}
	if err := Push(ctx, ws, head, "agent/1", nil); err != nil {
		t.Error(err)
	}
	if _, err := os.Stat(ran); err == nil {
		t.Error("the handler's git used the tree's own config")
	}
}
