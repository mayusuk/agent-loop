package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/internal/adapters/github"
	"github.com/mayusuk/agent-loop/internal/ports"
	"github.com/mayusuk/agent-loop/internal/secrets"
)

// waits is an implement handler that says that it runs, and gives its result
// once the test lets it.
const waits = `
echo $$ > "$DIR/$PROJECT.pid"
echo run >> "$DIR/$PROJECT.runs"
while [ ! -e "$DIR/$PROJECT.go" ]; do sleep 0.1; done
` + runIDFromInput

// starts is how many times the project's handler was started.
func (two *twoRepos) starts(name string) int {
	b, _ := os.ReadFile(filepath.Join(two.dir, name+".runs"))
	return strings.Count(string(b), "run\n")
}

// alive reports whether the project's last handler still runs.
func (two *twoRepos) alive(t *testing.T, name string) bool {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(two.dir, name+".pid"))
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		t.Fatal(err)
	}
	return syscall.Kill(pid, 0) == nil
}

// results are the results of the runs of the project's ready item.
func (two *twoRepos) results(t *testing.T, name string) (out []string) {
	t.Helper()
	runs, err := two.db.Runs(context.Background(), name, "2")
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range runs {
		out = append(out, r.Result)
	}
	return out
}

// lookAt is what a failed wait prints.
func (two *twoRepos) lookAt(t *testing.T, serverOut, workerOut *output) func() string {
	return func() string {
		_, board, errs := cli(t, "board", "--config", two.cfg)
		return fmt.Sprintf("server: %s\nworker: %s\nboard: %s%s\nruns: %q %q", serverOut, workerOut, board, errs, two.results(t, "gadgets"), two.results(t, "widgets"))
	}
}

// initGadgets adds the project gadgets, which isn't registered, with init while
// the server runs. init finds the project's profile and keys, and makes the
// labels and rulesets.
func (two *twoRepos) initGadgets(t *testing.T) {
	t.Helper()
	for i, id := range []ports.Identity{ports.IdentityCoder, ports.IdentityReviewer, ports.IdentityLoop} {
		app := int64(10 + i) // as newTwoRepos numbers them, with exactly the permissions they need
		two.stubs["gadgets"].AddApp(app, "gadgets-"+string(id), 9000+app, github.WantPermissions(id))
	}
	bin, repo := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "agent-loop-claude"), []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	prof, err := os.ReadFile(filepath.Join(filepath.Dir(two.cfg), "gadgets.toml"))
	if err != nil {
		t.Fatal(err)
	}
	// The handler's own init is "/bin/sh init".
	for name, text := range map[string]string{".agent-loop.toml": string(prof), "init": ""} {
		if err := os.WriteFile(filepath.Join(repo, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	oldTok, oldRemote, oldClaude, oldSig := ownerToken, gitRemote, claudeCheck, runningSignature
	t.Cleanup(func() { ownerToken, gitRemote, claudeCheck, runningSignature = oldTok, oldRemote, oldClaude, oldSig })
	srv := two.stubs["gadgets"]
	srv.SetToken(srv.AddUser(1001, "owner", "User"), "gadgets-owner-token")
	srv.RequireClassicChecks("test")
	ownerToken = func(context.Context, *initOptions) (string, error) { return "gadgets-owner-token", nil }
	gitRemote = func(string) (string, error) { return "git@github.com:acme/gadgets.git", nil }
	claudeCheck = func(context.Context) []string { return nil }
	runningSignature = func(context.Context) (secrets.CodeSignature, error) { return stableSig, nil }
	code, out, errs := cli(t, "init", "--config", two.cfg, "--repo-dir", repo, "--yes")
	if code != 0 || !strings.Contains(out, "Loaded gadgets and started project/gadgets.") {
		t.Fatalf("init: exit %d\n%s\n%s", code, out, errs)
	}
}

// TestLiveFR15AC6_AddAndRemoveAProjectWhileTheOthersStageRuns: the server and a
// worker run with widgets alone, and a stage of widgets is in progress. init adds
// gadgets, whose item is claimed and whose stage starts with no restart, and
// project remove takes it away again while its stage runs: the handler ends, the
// tokens are revoked and the board drops it. The stage of widgets is one run
// from its start to its result.
func TestLiveFR15AC6_AddAndRemoveAProjectWhileTheOthersStageRuns(t *testing.T) {
	if os.Getenv("AGENT_LOOP_LIVE") != "1" {
		t.Skip("live Temporal tests run only with AGENT_LOOP_LIVE=1")
	}
	two := newTwoRepos(t, waits)
	two.ready(t)
	two.register(t, "gadgets", false)
	serverOut, workerOut := two.start(t)
	state := two.lookAt(t, serverOut, workerOut)
	eventually(t, "widgets' stage runs", 2*time.Minute, func() bool { return two.starts("widgets") == 1 }, state)

	two.initGadgets(t)
	eventually(t, "gadgets' stage runs", 2*time.Minute, func() bool { return two.starts("gadgets") == 1 }, state)
	if two.starts("widgets") != 1 || !two.alive(t, "widgets") {
		t.Fatalf("widgets' stage was interrupted\n%s", state())
	}

	code, out, errs := cli(t, "project", "remove", "--config", two.cfg, "--yes", "gadgets")
	if code != 0 || !strings.Contains(out, "The server dropped gadgets.") {
		t.Fatalf("project remove: exit %d\n%s\n%s", code, out, errs)
	}
	eventually(t, "the worker closes gadgets", time.Minute, func() bool {
		return strings.Contains(workerOut.String(), "closed project gadgets") && !two.alive(t, "gadgets")
	}, state)
	if _, board, _ := cli(t, "board", "--config", two.cfg); strings.Contains(board, "gadgets") || !strings.Contains(board, "Project widgets") {
		t.Errorf("board:\n%s\nwant widgets alone", board)
	}
	if n := two.tokens("gadgets"); n != 0 {
		t.Errorf("%d tokens of gadgets weren't revoked", n)
	}
	if two.starts("widgets") != 1 || !two.alive(t, "widgets") {
		t.Fatalf("widgets' stage was interrupted\n%s", state())
	}
	if err := os.WriteFile(filepath.Join(two.dir, "widgets.go"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	eventually(t, "widgets' first run ends with its handler's result", time.Minute, func() bool {
		r := two.results(t, "widgets")
		return len(r) > 0 && r[0] == "failed"
	}, state)
	if n := two.starts("gadgets"); n != 1 {
		t.Errorf("gadgets' handler was started %d times, want once", n)
	}
}

// TestLiveFR15AC6_AnEntryDeletedByHandEndsItsRun (#665 D18): the worker ends the
// project's stage, which counts as a crash. When the entry is back the worker
// opens the project again, with no restart, and the item goes on.
func TestLiveFR15AC6_AnEntryDeletedByHandEndsItsRun(t *testing.T) {
	if os.Getenv("AGENT_LOOP_LIVE") != "1" {
		t.Skip("live Temporal tests run only with AGENT_LOOP_LIVE=1")
	}
	two := newTwoRepos(t, waits)
	two.ready(t)
	serverOut, workerOut := two.start(t)
	state := two.lookAt(t, serverOut, workerOut)
	eventually(t, "both stages run", 2*time.Minute, func() bool { return two.starts("gadgets") == 1 && two.starts("widgets") == 1 }, state)
	two.register(t, "gadgets", false)
	eventually(t, "the worker ends gadgets' run", time.Minute, func() bool {
		return strings.Contains(workerOut.String(), "closed project gadgets") && !two.alive(t, "gadgets")
	}, state)
	two.register(t, "gadgets", true)
	eventually(t, "gadgets' stage runs again", 3*time.Minute, func() bool { return two.starts("gadgets") == 2 }, state)
	if r := two.results(t, "gadgets"); len(r) == 0 || r[0] != contract.ReasonWorkerLost {
		t.Errorf("gadgets' runs %q, want the first one lost", r)
	}
	if two.starts("widgets") != 1 || !two.alive(t, "widgets") {
		t.Errorf("widgets' stage was interrupted\n%s", state())
	}
}

// TestLiveFR15AC7_ASecondProjectOnARepositoryIsRefusedWhileTheOtherRuns: gadgets
// is added by hand on the repository of widgets, whose stage is in progress. The
// server refuses to load it, the worker logs the clash, and widgets' stage goes
// on. With a repository of its own init adds gadgets, with no restart.
func TestLiveFR15AC7_ASecondProjectOnARepositoryIsRefusedWhileTheOtherRuns(t *testing.T) {
	if os.Getenv("AGENT_LOOP_LIVE") != "1" {
		t.Skip("live Temporal tests run only with AGENT_LOOP_LIVE=1")
	}
	two := newTwoRepos(t, waits)
	two.ready(t)
	var own string
	editProfile(t, two, "gadgets", func(p string) string {
		own = p
		return strings.ReplaceAll(p, "acme/gadgets", "Acme/Widgets")
	})
	two.register(t, "gadgets", false)
	serverOut, workerOut := two.start(t)
	state := two.lookAt(t, serverOut, workerOut)
	eventually(t, "widgets' stage runs", 2*time.Minute, func() bool { return two.starts("widgets") == 1 }, state)

	two.register(t, "gadgets", true)
	code, out, errs := cli(t, "project", "reload", "--config", two.cfg, "gadgets")
	if code != 1 || !strings.Contains(out, bothUse("Acme/Widgets")) {
		t.Fatalf("project reload: exit %d\n%s\n%s", code, out, errs)
	}
	eventually(t, "the worker logs the clash", time.Minute, func() bool {
		return strings.Contains(workerOut.String(), "project gadgets not loaded: "+bothUse("Acme/Widgets"))
	}, state)
	if _, board, _ := cli(t, "board", "--config", two.cfg); strings.Contains(board, "gadgets") || !strings.Contains(board, "Project widgets") {
		t.Errorf("board:\n%s\nwant widgets alone", board)
	}
	if n := two.tokens("gadgets"); n != 0 || two.starts("gadgets") != 0 {
		t.Errorf("gadgets has %d tokens and %d runs, want none", n, two.starts("gadgets"))
	}

	editProfile(t, two, "gadgets", func(string) string { return own })
	two.register(t, "gadgets", false)
	two.initGadgets(t)
	eventually(t, "gadgets' stage runs", 2*time.Minute, func() bool { return two.starts("gadgets") == 1 }, state)
	if two.starts("widgets") != 1 || !two.alive(t, "widgets") {
		t.Errorf("widgets' stage was interrupted\n%s", state())
	}
}
