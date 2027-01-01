package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"go.temporal.io/api/enums/v1"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/internal/adapters/github"
	"github.com/mayusuk/agent-loop/internal/ports"
	"github.com/mayusuk/agent-loop/internal/profile"
	"github.com/mayusuk/agent-loop/internal/secrets"
	"github.com/mayusuk/agent-loop/internal/workflows"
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

// cantSignal is a Temporal client whose signals don't arrive.
type cantSignal struct{ temporalWorkflows }

func (cantSignal) SignalWorkflow(context.Context, string, string, string, any) error {
	return errors.New("temporal stopped answering")
}

// TestLiveFR15AC3_ARepeatedRemoveGivesTheSlotToTheOther (#695): with one slot
// for the deployment, a stage of one project holds it and the other's waits.
// Temporal stops answering once project remove has stopped the first project's
// workflows: the command fails and leaves the entry. Repeated, it finishes, and
// the other project's stage starts. Another repeat takes nothing from it.
func TestLiveFR15AC3_ARepeatedRemoveGivesTheSlotToTheOther(t *testing.T) {
	if os.Getenv("AGENT_LOOP_LIVE") != "1" {
		t.Skip("live Temporal tests run only with AGENT_LOOP_LIVE=1")
	}
	two := newTwoRepos(t, waits)
	two.ready(t)
	addConfig(t, two.cfg, "[limits]\nagent_runs = 1\n")
	serverOut, workerOut := two.start(t)
	c, err := dialTemporal(loadDep(t, two.cfg))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	// slots are the projects that hold a slot, and those that wait for one.
	slots := func() (held, waiting []string) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		v, err := c.QueryWorkflow(ctx, workflows.DeploymentID, "", workflows.QueryState)
		if err != nil {
			return nil, nil // not started yet: the caller asks again
		}
		var st workflows.DeploymentState
		if err := v.Get(&st); err != nil {
			t.Fatal(err)
		}
		for _, s := range st.Slots {
			held = append(held, strings.TrimPrefix(s.Project, "project/"))
		}
		for _, s := range st.Waiting {
			waiting = append(waiting, strings.TrimPrefix(s.Project, "project/"))
		}
		return held, waiting
	}
	look := two.lookAt(t, serverOut, workerOut)
	state := func() string {
		held, waiting := slots()
		return fmt.Sprintf("%s\nslots held by %q, waited for by %q", look(), held, waiting)
	}
	var first, other string
	eventually(t, "one project's stage runs and the other's waits for the slot", 2*time.Minute, func() bool {
		held, waiting := slots()
		if len(held) != 1 || len(waiting) != 1 {
			return false
		}
		first, other = held[0], waiting[0]
		return two.starts(first) == 1
	}, state)
	if first == other || two.starts(other) != 0 {
		t.Fatalf("%s holds the slot and %s waits, but its stage was started %d times", first, other, two.starts(other))
	}

	dial := dialWorkflows
	t.Cleanup(func() { dialWorkflows = dial })
	dialWorkflows = func(dep *profile.Deployment) (temporalWorkflows, func(), error) {
		c, closeC, err := dial(dep)
		return cantSignal{c}, closeC, err
	}
	code, out, errs := cli(t, "project", "remove", "--config", two.cfg, "--yes", first)
	if code != 1 || !strings.Contains(out, "Stopped project/"+first) || !strings.Contains(errs, "wasn't told to free "+first+"'s agent-run slots: temporal stopped answering") {
		t.Fatalf("project remove: exit %d\n%s\n%s", code, out, errs)
	}
	if _, still := loadDep(t, two.cfg).Projects[first]; !still {
		t.Fatalf("%s's entry was removed", first)
	}
	if held, waiting := slots(); !slices.Equal(held, []string{first}) || !slices.Equal(waiting, []string{other}) {
		t.Fatalf("slots after the failed removal\n%s", state())
	}

	dialWorkflows = dial
	code, out, errs = cli(t, "project", "remove", "--config", two.cfg, "--yes", first)
	if code != 0 || !strings.Contains(out, "Removed [projects."+first+"]") || !strings.Contains(out, "The server dropped "+first+".") {
		t.Fatalf("project remove again: exit %d\n%s\n%s", code, out, errs)
	}
	eventually(t, "the other project's stage runs", time.Minute, func() bool { return two.starts(other) == 1 }, state)

	code, _, errs = cli(t, "project", "remove", "--config", two.cfg, "--yes", first)
	if code != 1 || !strings.Contains(errs, "nothing to remove") {
		t.Fatalf("a third project remove: exit %d\n%s", code, errs)
	}
	if held, waiting := slots(); !slices.Equal(held, []string{other}) || len(waiting) != 0 || !two.alive(t, other) {
		t.Fatalf("the third removal changed the slots\n%s", state())
	}

	// Review R1 of #699: no name stalls the deployment workflow. The longest one
	// that Temporal takes is sent, and one more character isn't. The workflow
	// still handles what comes after them.
	longest := strings.Repeat("x", 1000-len("project/"))
	for name, told := range map[string]bool{longest: true, longest + "x": false} {
		code, _, errs = cli(t, "project", "remove", "--config", two.cfg, "--yes", name)
		if code != 1 || strings.Contains(errs, "was told") != told {
			t.Fatalf("project remove of a name of %d characters: exit %d\n%s", len(name), code, errs)
		}
	}
	if code, _, errs := cli(t, "pause", "--config", two.cfg); code != 0 {
		t.Fatalf("pause: exit %d\n%s", code, errs)
	}
	// The pause is the last signal, and the workflow has handled it in a task
	// that Temporal took. A query alone doesn't show that: it is answered from
	// the worker's memory also while each task is refused.
	eventually(t, "the deployment workflow handles the pause", 30*time.Second, func() bool {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		signalled, handled := false, false
		for it := c.GetWorkflowHistory(ctx, workflows.DeploymentID, "", false, enums.HISTORY_EVENT_FILTER_TYPE_ALL_EVENT); it.HasNext(); {
			e, err := it.Next()
			if err != nil {
				return false
			}
			if f := e.GetWorkflowTaskFailedEventAttributes(); f != nil {
				t.Fatalf("the deployment workflow's task failed: %.200s", f.GetFailure().GetMessage())
			}
			if e.GetWorkflowExecutionSignaledEventAttributes().GetSignalName() == workflows.SignalPause {
				signalled = true
			}
			handled = signalled && e.GetEventType() == enums.EVENT_TYPE_WORKFLOW_TASK_COMPLETED || handled
		}
		return handled
	}, state)
}

// TestLiveFR12AC1_ARemovedProjectsItemContinuesOnceItIsBack (#705): gadgets is
// removed while its item's stage runs, and is added again with init. Its item, still
// labelled in-progress, gets a new run with the next claim number, and no
// earlier than the old handler can be gone. Then gadgets' project workflow alone
// is lost: the next one learns of the running item and starts no second run.
func TestLiveFR12AC1_ARemovedProjectsItemContinuesOnceItIsBack(t *testing.T) {
	if os.Getenv("AGENT_LOOP_LIVE") != "1" {
		t.Skip("live Temporal tests run only with AGENT_LOOP_LIVE=1")
	}
	two := newTwoRepos(t, waits)
	two.ready(t)
	serverOut, workerOut := two.start(t)
	state := two.lookAt(t, serverOut, workerOut)
	eventually(t, "both stages run", 2*time.Minute, func() bool {
		return two.starts("gadgets") == 1 && two.starts("widgets") == 1
	}, state)

	code, out, errs := cli(t, "project", "remove", "--config", two.cfg, "--yes", "gadgets")
	if code != 0 || !strings.Contains(out, "The server dropped gadgets.") {
		t.Fatalf("project remove: exit %d\n%s\n%s", code, out, errs)
	}
	eventually(t, "the worker closes gadgets", time.Minute, func() bool {
		return strings.Contains(workerOut.String(), "closed project gadgets") && !two.alive(t, "gadgets")
	}, state)
	back := time.Now()
	two.initGadgets(t)
	eventually(t, "gadgets' item runs again", 4*time.Minute, func() bool { return two.starts("gadgets") == 2 }, state)
	if d := time.Since(back); d < 2*time.Minute {
		t.Errorf("the run started %v after the project was back, want 2 minutes or more", d)
	}
	runs, err := two.db.Runs(context.Background(), "gadgets", "2")
	if err != nil || len(runs) != 2 || !strings.HasPrefix(runs[1].RunID, "item/gadgets/2#2:implement:") {
		t.Errorf("runs of gadgets' item: %+v, %v, want the second one of claim 2", runs, err)
	}

	c, err := dialTemporal(loadDep(t, two.cfg))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if err := c.TerminateWorkflow(ctx, workflows.ProjectID("gadgets"), "", "the test loses it"); err != nil {
		t.Fatal(err)
	}
	lp, err := loadProject(two.cfg, "gadgets")
	if err != nil || lp.prof == nil {
		t.Fatalf("gadgets' profile: %v %v", err, lp.profErr)
	}
	if err := startProject(ctx, c, serverConfig("gadgets", lp.prof, 0)); err != nil { // as server start does
		t.Fatal(err)
	}
	eventually(t, "gadgets learns of its running item", time.Minute, func() bool {
		v, err := c.QueryWorkflow(ctx, workflows.ProjectID("gadgets"), "", workflows.QueryState)
		if err != nil {
			return false // not started yet
		}
		var view workflows.ProjectView
		if err := v.Get(&view); err != nil {
			t.Fatal(err)
		}
		_, ok := view.State.Items["2"]
		return ok
	}, state)
	if two.starts("gadgets") != 2 || !two.alive(t, "gadgets") {
		t.Errorf("gadgets' run was touched\n%s", state())
	}
	if two.starts("widgets") != 1 || !two.alive(t, "widgets") {
		t.Errorf("widgets' run was touched\n%s", state())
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
