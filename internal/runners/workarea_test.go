package runners

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mayusuk/agent-loop/internal/ports"
	"github.com/mayusuk/agent-loop/internal/workspace"
)

// projectFiles is what one project has in the work area while it runs.
type projectFiles struct {
	clone string // its cached clone
	tree  ports.Dir
	run   string // the run's own directory, with input.json, out and run.log
}

// addProject makes project name's files in the work area as a worker does:
// a cached clone, a run's tree that borrows its objects, and a run directory.
func addProject(t *testing.T, area, name string) projectFiles {
	t.Helper()
	git, err := workspace.New(area)
	if err != nil {
		t.Fatal(err)
	}
	remote := filepath.Join(t.TempDir(), name)
	for _, args := range [][]string{
		{"init", "--quiet", "-b", "main", remote},
		{"-C", remote, "-c", "user.name=t", "-c", "user.email=t@example.org", "commit", "--quiet", "--allow-empty", "-m", "first of " + name},
	} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	f := projectFiles{run: filepath.Join(git.Root, "results", "item_"+name+"_42_1_implement_1_a")}
	if f.tree, err = git.Prepare(context.Background(), ports.RepoRef{URL: remote, BaseBranch: "main"}, ports.Branch{Name: "agent/42"}); err != nil {
		t.Fatal(err)
	}
	clones, err := borrowedClones(f.tree.Path)
	if err != nil || len(clones) != 1 {
		t.Fatalf("the tree's clones = %q, %v; want one", clones, err)
	}
	f.clone = clones[0]
	if err := os.MkdirAll(filepath.Join(f.run, "out"), 0o700); err != nil {
		t.Fatal(err)
	}
	secret := []byte("private to " + name + "\n")
	for _, p := range []string{filepath.Join(f.clone, "secret"), filepath.Join(f.tree.Path, "secret"), filepath.Join(f.run, "run.log"), filepath.Join(f.run, "input.json"), filepath.Join(f.run, "environment-check.log")} {
		if err := os.WriteFile(p, secret, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

// spec is a run of the project.
func (f projectFiles) spec(command ...string) ports.RunSpec {
	return ports.RunSpec{
		RunID: "r", Command: command, Dir: f.tree, RepoURL: "https://github.com/o/r",
		InputPath:  filepath.Join(f.run, "input.json"),
		InputFiles: []string{filepath.Join(f.run, "environment-check.log")},
		ResultPath: filepath.Join(f.run, "result.json"),
		OutDir:     filepath.Join(f.run, "out"),
		LogPath:    filepath.Join(f.run, "run.log"),
		Egress:     []string{"api.anthropic.com"},
	}
}

// readRules are a settings file's read lists.
type readRules struct{ AllowWrite, DenyRead, AllowRead []string }

// allows applies the rule of Claude Code's sandbox: a denied directory covers
// everything in it, now and later, and an allowed path inside it is open
// again. TestLiveSandboxHidesOtherProjects checks the same with the real one.
func (r readRules) allows(p string) bool {
	longest := func(dirs []string) (n int) {
		for _, d := range dirs {
			if within(d, p) {
				n = max(n, len(d))
			}
		}
		return n
	}
	deny := longest(r.DenyRead)
	return deny == 0 || longest(r.AllowRead) > deny
}

// runRules runs f's project in l with a handler that copies its settings, and
// returns their read lists.
func runRules(t *testing.T, l *Local, f projectFiles) readRules {
	t.Helper()
	script := filepath.Join(t.TempDir(), "agent-loop-claude")
	if err := os.WriteFile(script, []byte("#!/bin/sh\ncp \"$"+ClaudeSettingsEnv+"\" \"$AGENT_LOOP_OUT/settings.json\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	s := f.spec(script, "implement")
	s.TimeLimit = time.Minute
	if _, err := l.Run(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(s.OutDir, "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Sandbox struct{ Filesystem readRules }
	}
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	return got.Sandbox.Filesystem
}

// workAreaRunner is a local runner for a new work area. The area is given
// through a symlink, as /var is one on macOS.
func workAreaRunner(t *testing.T) (*Local, string) {
	t.Helper()
	dir := t.TempDir()
	area, link := filepath.Join(dir, "workspaces"), filepath.Join(dir, "link")
	if err := os.Mkdir(area, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(area, link); err != nil {
		t.Fatal(err)
	}
	l := newLocal()
	l.WorkArea = link
	return l, link
}

// TestIssue689_ARunCantReadAnotherProjectsClone and the two after it: with two
// projects on one worker, a sandboxed run of one can't read the other's part
// of the work area.
func TestIssue689_ARunCantReadAnotherProjectsClone(t *testing.T) {
	l, area := workAreaRunner(t)
	a, b := addProject(t, area, "a"), addProject(t, area, "b")
	r := runRules(t, l, a)
	for _, p := range []string{b.clone, filepath.Join(b.clone, "secret"), filepath.Join(b.clone, "objects"), filepath.Dir(b.clone)} {
		if r.allows(p) {
			t.Errorf("a's run may read %s: %+v", p, r)
		}
	}
}

func TestIssue689_ARunCantReadAnotherProjectsTree(t *testing.T) {
	l, area := workAreaRunner(t)
	a, b := addProject(t, area, "a"), addProject(t, area, "b")
	r := runRules(t, l, a)
	for _, p := range []string{b.tree.Path, filepath.Join(b.tree.Path, "secret"), filepath.Dir(b.tree.Path)} {
		if r.allows(p) {
			t.Errorf("a's run may read %s: %+v", p, r)
		}
	}
}

func TestIssue689_ARunCantReadAnotherProjectsRunLogs(t *testing.T) {
	l, area := workAreaRunner(t)
	a, b := addProject(t, area, "a"), addProject(t, area, "b")
	r := runRules(t, l, a)
	for _, p := range []string{b.run, filepath.Join(b.run, "run.log"), filepath.Join(b.run, "input.json"), filepath.Join(b.run, "out"), filepath.Dir(b.run)} {
		if r.allows(p) {
			t.Errorf("a's run may read %s: %+v", p, r)
		}
	}
}

// TestIssue689_AProjectAddedDuringARunIsHiddenToo: the rule names no other
// project, so it covers one whose directories appear after the run's start.
func TestIssue689_AProjectAddedDuringARunIsHiddenToo(t *testing.T) {
	l, area := workAreaRunner(t)
	a := addProject(t, area, "a")
	r := runRules(t, l, a)
	late := addProject(t, area, "late")
	for _, p := range []string{filepath.Join(late.clone, "secret"), filepath.Join(late.tree.Path, "secret"), filepath.Join(late.run, "run.log")} {
		if r.allows(p) {
			t.Errorf("a's run may read %s, made after it started: %+v", p, r)
		}
	}
}

// TestIssue689_ARunKeepsItsOwnPaths: the run reads and writes its tree, out
// directory, result path and temp directory, and reads its input and the clone
// that its tree borrows objects from. No allowed read is the parent of a path
// it writes, which the Linux sandbox would make read-only.
func TestIssue689_ARunKeepsItsOwnPaths(t *testing.T) {
	l, area := workAreaRunner(t)
	a := addProject(t, area, "a")
	r := runRules(t, l, a)
	if len(r.AllowWrite) != 4 {
		t.Fatalf("allowWrite = %q, want the tree, the out directory, the result and the temp directory", r.AllowWrite)
	}
	real := func(p string) string {
		d, err := filepath.EvalSymlinks(filepath.Dir(p))
		if err != nil {
			t.Fatal(err)
		}
		return filepath.Join(d, filepath.Base(p))
	}
	s := a.spec()
	reads := append(slices.Clone(r.AllowWrite), real(s.InputPath), real(s.InputFiles[0]), filepath.Join(a.tree.Path, ".git", "config"), filepath.Join(a.clone, "objects"), filepath.Join(a.clone, "HEAD"))
	for _, p := range reads {
		if !r.allows(p) {
			t.Errorf("the run can't read its own %s: %+v", p, r)
		}
	}
	for _, w := range []string{a.tree.Path, real(s.OutDir), real(s.ResultPath)} {
		if !slices.Contains(r.AllowWrite, w) {
			t.Errorf("the run can't write %s: %q", w, r.AllowWrite)
		}
		for _, d := range r.AllowRead {
			if d != w && within(d, w) {
				t.Errorf("allowRead %s is the parent of the writable %s", d, w)
			}
		}
	}
}

// TestIssue689_ATreeWithItsOwnObjectsOpensNoClone, and one whose clone is gone
// or isn't readable doesn't start.
func TestIssue689_ATreeWithItsOwnObjectsOpensNoClone(t *testing.T) {
	_, area := workAreaRunner(t)
	a := addProject(t, area, "a")
	alt := filepath.Join(a.tree.Path, ".git", "objects", "info", "alternates")
	write := func(text string) {
		t.Helper()
		if err := os.WriteFile(alt, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	rel, err := filepath.Rel(filepath.Join(a.tree.Path, ".git", "objects"), filepath.Join(a.clone, "objects"))
	if err != nil {
		t.Fatal(err)
	}
	write("# a comment\n\n" + rel + "\n")
	if got, err := borrowedClones(a.tree.Path); err != nil || !slices.Equal(got, []string{a.clone}) {
		t.Errorf("a relative path: %q, %v; want %s", got, err, a.clone)
	}
	write(filepath.Join(area, "repos", "gone.git", "objects") + "\n")
	if got, err := borrowedClones(a.tree.Path); err == nil {
		t.Errorf("a clone that is gone: %q, want an error", got)
	}
	if err := os.Remove(alt); err != nil {
		t.Fatal(err)
	}
	if got, err := borrowedClones(a.tree.Path); err != nil || got != nil {
		t.Errorf("a tree with its own objects: %q, %v; want none", got, err)
	}
}

func TestIssue689_NewLocalNeedsTheWorkArea(t *testing.T) {
	for _, area := range []string{"", "workspaces"} {
		if _, err := NewLocal(nil, area, nil); err == nil || !strings.Contains(err.Error(), "work area") {
			t.Errorf("work area %q: %v, want an error", area, err)
		}
	}
}
