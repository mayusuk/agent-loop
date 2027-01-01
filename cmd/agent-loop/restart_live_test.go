package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/worker"
	"go.temporal.io/sdk/workflow"

	"github.com/mayusuk/agent-loop/internal/adapters/github/githubtest"
	"github.com/mayusuk/agent-loop/internal/core"
	"github.com/mayusuk/agent-loop/internal/ports"
	"github.com/mayusuk/agent-loop/internal/profile"
	"github.com/mayusuk/agent-loop/internal/projection"
	"github.com/mayusuk/agent-loop/internal/workflows"
)

// olderCode registers the item and plan workflows with a timer that this code
// doesn't start, so their histories don't replay on it.
type olderCode struct{ worker.WorkflowRegistry }

func (r olderCode) RegisterWorkflowWithOptions(w any, o workflow.RegisterOptions) {
	switch o.Name {
	case "ItemWorkflow":
		w = func(ctx workflow.Context, in workflows.ItemInput) error {
			_ = workflow.Sleep(ctx, time.Millisecond)
			return workflows.ItemWorkflow(ctx, in)
		}
	case "MaterialiseWorkflow":
		w = func(ctx workflow.Context, in workflows.MaterialiseInput) error {
			_ = workflow.Sleep(ctx, time.Millisecond)
			return workflows.MaterialiseWorkflow(ctx, in)
		}
	}
	r.WorkflowRegistry.RegisterWorkflowWithOptions(w, o)
}

// stuckWork is an implement handler that pushes widgets' change, and never ends
// for gadgets.
const stuckWork = `
echo run >> "$DIR/$PROJECT.runs"
if [ "$PROJECT" = gadgets ]; then while :; do sleep 0.1; done; fi
` + pushedChange

// holdIssue puts an API in front of two's that doesn't answer the creation of an
// issue with the title, while on.
func (two *twoRepos) holdIssue(t *testing.T, title string) (on *atomic.Bool, asked *atomic.Int32) {
	t.Helper()
	on, asked = &atomic.Bool{}, &atomic.Int32{}
	on.Store(true)
	next := two.github(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if on.Load() && r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/issues") {
			b, _ := io.ReadAll(r.Body)
			var issue struct{ Title string }
			if json.Unmarshal(b, &issue) == nil && issue.Title == title {
				asked.Add(1)
				<-r.Context().Done()
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(b))
		}
		next.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	old := githubAPI
	githubAPI = srv.URL
	t.Cleanup(func() { githubAPI = old })
	return on, asked
}

// runOld runs both projects on an older build, as its server start and worker
// did, until stop. The server stops first, so nothing decides what the worker's
// end did to the runs.
func (two *twoRepos) runOld(t *testing.T, c client.Client, dep *profile.Deployment, workerOut *output) (stop func()) {
	t.Helper()
	opts := workflows.WorkerOptions(version)
	opts.LocalActivityWorkerOnly = true
	srv := worker.New(c, workflows.CoreQueue, opts)
	workflows.RegisterWorkflows(olderCode{srv})
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	if err := setCurrentVersion(ctx, c, version); err != nil {
		t.Fatal(err)
	}
	if err := startServerWorkflows(ctx, c, dep, loadServer(t, dep, 0)); err != nil {
		t.Fatal(err)
	}
	done := make(chan int, 1)
	go func() { done <- workProjects(ctx, dep, "mac", []string{"agent"}, workerOut, workerOut) }()
	return func() {
		srv.Stop()
		cancel()
		if code := <-done; code != 0 {
			t.Errorf("the old worker ended with %d: %s", code, workerOut)
		}
	}
}

// TestLiveFR12AC5_RestartOfWorkThatCantMove (#704): on an older build, widgets'
// item is in review on its open pull request, gadgets' item is implemented, and
// gadgets' plan has created one of its two issues. The new build can't replay
// any of them, and its server says what to run for each.
//
// The restarted item is reviewed and merged on the same pull request, and the
// restarted plan creates only what was missing. The abort of gadgets' item had
// stopped after it ended the run, and its plan was stopped by something else:
// running the commands finishes both.
func TestLiveFR12AC5_RestartOfWorkThatCantMove(t *testing.T) {
	if os.Getenv("AGENT_LOOP_LIVE") != "1" {
		t.Skip("live Temporal tests run only with AGENT_LOOP_LIVE=1")
	}
	two := newTwoRepos(t, stuckWork)
	two.mergeable(t, "widgets")
	two.ready(t)
	review := filepath.Join(two.dir, "widgets-review.sh")
	wait := fmt.Sprintf("echo run >> '%[1]s/review.runs'\nwhile [ ! -e '%[1]s/review.go' ]; do sleep 0.1; done\n", two.dir)
	if err := os.WriteFile(review, []byte(wait+cleanReview), 0o600); err != nil {
		t.Fatal(err)
	}
	reviews := func() int {
		b, _ := os.ReadFile(filepath.Join(two.dir, "review.runs"))
		return strings.Count(string(b), "run\n")
	}
	gadgets := two.approvedPlan(t)
	hold, asked := two.holdIssue(t, "Login screen")

	c, addr := liveVersionedServer(t)
	addConfig(t, two.cfg, fmt.Sprintf("[temporal]\naddress = %q\n[api]\nsocket = %q\n", addr, filepath.Join(shortTemp(t), "api.sock")))
	dep, err := profile.LoadDeployment(two.cfg)
	if err != nil {
		t.Fatal(err)
	}
	two.gitOnPath(t)
	was := version
	t.Cleanup(func() { version = was })

	version = "0.6.0-older"
	oldOut := &output{}
	stopOld := two.runOld(t, c, dep, oldOut)
	eventually(t, "the old build is in the middle of all three", 2*time.Minute, func() bool {
		return reviews() == 1 && two.starts("gadgets") >= 1 && asked.Load() > 0
	}, oldOut.String)
	stopOld()
	hold.Store(false)

	// The new build. Cleanups run last first, so version is put back after both
	// commands ended.
	version = "0.7.0-newer"
	ctx, cancel := context.WithCancel(context.Background())
	serverOut, workerOut := &output{}, &output{}
	codes := make(chan string, 2)
	go func() { codes <- fmt.Sprintf("server %d", serveProjects(ctx, dep, 0, serverOut, serverOut)) }()
	go func() {
		codes <- fmt.Sprintf("worker %d", workProjects(ctx, dep, "mac", []string{"agent"}, workerOut, workerOut))
	}()
	t.Cleanup(func() {
		cancel()
		for range 2 {
			if got := <-codes; !strings.HasSuffix(got, " 0") {
				t.Errorf("exit of the %s, want 0\nserver: %s\nworker: %s", got, serverOut, workerOut)
			}
		}
	})
	state := two.lookAt(t, serverOut, workerOut)
	eventually(t, "the new server runs", 2*time.Minute, func() bool { return strings.Contains(serverOut.String(), "API on") }, state)
	stuck := []string{"item/gadgets/2", "item/widgets/2", "plan/gadgets/003-auth"}
	for _, id := range stuck {
		if out := serverOut.String(); !strings.Contains(out, "can't move "+id+" from build 0.6.0-older to 0.7.0-newer: ") || !strings.Contains(out, "run agent-loop restart "+id+".") {
			t.Fatalf("the server doesn't say how to restart %s:\n%s", id, out)
		}
	}
	// listed checks which workflows host check names, each with its command. The
	// listing can lag behind a start.
	listed := func(ids ...string) {
		t.Helper()
		var out string
		eventually(t, fmt.Sprintf("host check lists %v", ids), time.Minute, func() bool {
			_, out, _ = cli(t, "host", "check", "--config", two.cfg)
			return !slices.ContainsFunc(stuck, func(id string) bool {
				return strings.Contains(out, "run agent-loop restart "+id+"\n") != slices.Contains(ids, id)
			})
		}, func() string { return out })
	}
	listed(stuck...)
	if code, out, errs := cli(t, "board", "--config", two.cfg); code != 0 || !strings.Contains(out, "build 0.6.0-older") {
		t.Errorf("board: exit %d\n%s%s\nwant the build wait", code, out, errs)
	}

	command := func(want int, says string, args ...string) {
		t.Helper()
		code, out, errs := cli(t, args...)
		if code != want || !strings.Contains(out+errs, says) {
			t.Fatalf("%v: exit %d, want %d and %q\n%s%s", args, code, want, says, out, errs)
		}
	}
	at := time.Now()
	command(0, "Ended the stuck run of item/widgets/2.", "restart", "--config", two.cfg, "item/widgets/2")
	listed("item/gadgets/2", "plan/gadgets/003-auth") // the other project isn't touched
	// As if the server had stopped after it ended the item's run.
	// The plan is stopped with Temporal's own tools, which give another reason
	// (#717 D2).
	for id, reason := range map[string]string{"plan/gadgets/003-auth": "by hand", "item/gadgets/2": "agent-loop restart"} {
		if err := c.TerminateWorkflow(ctx, id, "", reason); err != nil {
			t.Fatal(err)
		}
		if r, err := workflows.DescribeRun(ctx, c, id); err != nil || r.Running || !r.Terminated || time.Since(r.Closed) > time.Minute {
			t.Errorf("%s reads as %+v, %v", id, r, err)
		}
	}
	command(0, "The run of plan/gadgets/003-auth had already ended.", "restart", "--config", two.cfg, "plan/gadgets/003-auth")
	command(0, "The run of item/gadgets/2 had already ended.", "item", "abort", "--config", two.cfg, "--project", "gadgets", "2")
	eventually(t, "widgets' item has its new run", time.Minute, func() bool {
		d, err := c.DescribeWorkflowExecution(ctx, "item/widgets/2", "")
		return err == nil && d.GetWorkflowExecutionInfo().GetCloseTime() == nil
	}, state)
	command(1, "isn't stuck", "restart", "--config", two.cfg, "item/widgets/2") // a repeat throws nothing away

	eventually(t, "widgets' item is reviewed again", 4*time.Minute, func() bool { return reviews() == 2 }, state)
	if d := time.Since(at); d < 2*time.Minute {
		t.Errorf("the review started %v after the restart, want 2 minutes or more", d)
	}
	if err := os.WriteFile(filepath.Join(two.dir, "review.go"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	calls := func(method, suffix string) (n int) {
		for _, r := range two.stubs["widgets"].Requests() {
			if r.Method == method && strings.HasSuffix(r.Path, suffix) && r.Status < 300 {
				n++
			}
		}
		return n
	}
	eventually(t, "widgets' item merges", 2*time.Minute, func() bool { return calls("PUT", "/merge") == 1 }, state)
	if n := calls("POST", "/pulls"); n != 1 || two.starts("widgets") != 1 {
		t.Errorf("widgets: %d pull requests, %d implement runs, want one of each", n, two.starts("widgets"))
	}

	titles := func() map[string]int {
		var its []struct {
			Title       string
			PullRequest *struct{} `json:"pull_request"`
		}
		if err := gadgets.Call(ports.Actor{ID: "1001"}, "GET", "/issues?state=all&per_page=100", nil, &its); err != nil {
			t.Fatal(err)
		}
		got := map[string]int{}
		for _, it := range its {
			if it.PullRequest == nil {
				got[it.Title]++
			}
		}
		return got
	}
	eventually(t, "gadgets' plan has all its issues", 3*time.Minute, func() bool { return titles()["Login screen"] > 0 && len(titles()) == 5 }, state)
	for title, n := range titles() {
		if n != 1 {
			t.Errorf("gadgets has %d issues %q, want one", n, title)
		}
	}
	eventually(t, "gadgets' item is aborted", 3*time.Minute, func() bool {
		var it struct{ Labels []struct{ Name string } }
		if err := gadgets.Call(ports.Actor{ID: "1001"}, "GET", "/issues/2", nil, &it); err != nil {
			t.Fatal(err)
		}
		return slices.ContainsFunc(it.Labels, func(l struct{ Name string }) bool { return l.Name == "aborted" })
	}, state)
	if runs, err := two.db.Runs(context.Background(), "gadgets", "2"); err != nil || slices.ContainsFunc(runs, func(r projection.StageRun) bool { return strings.Contains(r.RunID, "#2:") }) {
		t.Errorf("gadgets' aborted item ran again: %+v, %v", runs, err)
	}
	listed()
}

// approvedPlan gives gadgets a plan whose proposal the owner merged while no
// workflow ran, so its project materialises it when it starts.
func (two *twoRepos) approvedPlan(t *testing.T) *githubtest.Driver {
	t.Helper()
	srv := two.stubs["gadgets"]
	owner := srv.AddUser(1001, "owner", "User")
	as := ports.Actor{ID: "1001", Login: "owner"}
	d := &githubtest.Driver{BaseURL: srv.URL, Repo: "acme/gadgets", Owner: as, Tokens: map[string]string{"1001": owner.Token}}
	if _, err := d.PushFiles(as, "plan-003-auth", map[string]string{
		"plans/003-auth/plan.md": "# Plan\n",
		"plans/003-auth/tasks.yaml": "version: 1\nplan: 003-auth\ntasks:\n" +
			"  - key: login-api\n    type: feature\n    title: Add login\n    body: tasks/login-api.md\n" +
			"  - key: login-ui\n    type: feature\n    title: Login screen\n    body: tasks/login-ui.md\n    depends_on: [login-api]\n",
		"plans/003-auth/tasks/login-api.md": "The endpoint.\n",
		"plans/003-auth/tasks/login-ui.md":  "The screen.\n",
	}); err != nil {
		t.Fatal(err)
	}
	prop, err := d.OpenChange(as, "", "plan-003-auth")
	if err != nil {
		t.Fatal(err)
	}
	if err := d.MergeChange(as, prop); err != nil {
		t.Fatal(err)
	}
	if err := two.db.RecordPlanDecision(context.Background(), projection.PlanDecision{
		WorkflowID: workflows.MintWorkflowID("gadgets"), MintNumber: 1,
		Record: core.DecisionRecord{Seq: 1, At: time.Now(), Event: "stage_result", To: core.StatePlanProposed},
		Plan:   projection.PlanRow{Project: "gadgets", MintID: "mint-1", PlanKey: "003-auth", State: core.StatePlanProposed, Proposal: string(prop)},
	}); err != nil {
		t.Fatal(err)
	}
	return d
}
