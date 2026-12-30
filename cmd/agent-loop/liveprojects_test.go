package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"go.temporal.io/sdk/worker"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/internal/core"
	"github.com/mayusuk/agent-loop/internal/projection"
	"github.com/mayusuk/agent-loop/internal/workflows"
)

// liveTwo is the live projects of a worker for two repositories, with Temporal
// workers that only count, and a clock of the test's.
type liveTwo struct {
	*twoRepos
	*liveProjects
	out, errOut *output
	clock       time.Time

	mu      sync.Mutex
	workers map[string][]*countedWorker // by queue
	runs    map[string]bool             // the projects whose workflow runs
	runsErr error
	asked   int // how often running was asked
}

// newLiveTwo starts the worker's part with the projects that the deployment
// config registers now. The meantime functions run after they are opened.
func newLiveTwo(t *testing.T, two *twoRepos, meantime ...func()) *liveTwo {
	t.Helper()
	two.dep = loadDep(t, two.cfg)
	shared, projects := two.openTwo(t)
	for _, f := range meantime {
		f()
	}
	l := &liveTwo{twoRepos: two, out: &output{}, errOut: &output{}, clock: testNow, workers: map[string][]*countedWorker{}, runs: map[string]bool{}}
	l.liveProjects = newLiveProjects(shared, projects, l.out, l.errOut)
	for _, p := range l.projects {
		p.tried = testNow
	}
	l.now = func() time.Time { return l.clock }
	l.reread = time.Millisecond
	l.running = func(_ context.Context, project string) (bool, error) {
		l.asked++
		return l.runs[project], l.runsErr
	}
	l.serve = func(p workerProject) (*servedProject, error) {
		return p.serve(two.cfg, []string{"agent"}, workflows.WorkerOptions("dev"), func(q string, _ worker.Options, _ *workflows.Activities) (worker.Worker, error) {
			l.mu.Lock()
			defer l.mu.Unlock()
			w := &countedWorker{}
			l.workers[q] = append(l.workers[q], w)
			return w, nil
		}, two.db, l.out, l.errOut)
	}
	if _, _, err := l.serveAll(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.stopServing(); l.end(context.Background()) })
	return l
}

// polling are the queues with a worker that wasn't stopped.
func (l *liveTwo) polling() []string {
	var out []string
	for q, ws := range l.workers {
		for _, w := range ws {
			if w.stopped() == 0 {
				out = append(out, q)
			}
		}
	}
	slices.Sort(out)
	return out
}

// want checks which projects are polled and what the next heartbeat records.
func (l *liveTwo) want(t *testing.T, when string, polled []string, skipped ...string) {
	t.Helper()
	var queues []string
	for _, p := range polled {
		queues = append(queues, "project/"+p+"/cap:agent", "project/"+p+"/core")
	}
	if got := l.polling(); !slices.Equal(got, queues) {
		t.Errorf("%s: polls %q, want %q", when, got, queues)
	}
	loads := l.loaded()
	for _, p := range polled {
		if load, ok := loads[p]; !ok || load.reason != "" || load.settings == "" {
			t.Errorf("%s: %s recorded as %+v (%v), want it served, with its settings", when, p, load, ok)
		}
	}
	for _, p := range skipped {
		if loads[p].reason == "" {
			t.Errorf("%s: %s recorded as %+v, want it skipped with a reason", when, p, loads[p])
		}
	}
	if len(loads) != len(polled)+len(skipped) {
		t.Errorf("%s: records %+v, want %q and %q", when, loads, polled, skipped)
	}
}

// tokens counts the tokens of the project's apps that aren't revoked.
func (two *twoRepos) tokens(project string) int {
	n := 0
	for _, r := range two.stubs[project].Requests() {
		switch {
		case strings.HasSuffix(r.Path, "/access_tokens") && r.Status < 300:
			n++
		case r.Method == http.MethodDelete && r.Path == "/installation/token" && r.Status < 300:
			n--
		}
	}
	return n
}

// register adds the project's entry to the deployment config, or takes it out.
func (two *twoRepos) register(t *testing.T, name string, on bool) {
	t.Helper()
	err := error(nil)
	if on {
		err = registerProject(two.cfg, true, name, filepath.Join(filepath.Dir(two.cfg), name+".toml"))
	} else {
		err = unregisterProject(two.cfg, name)
	}
	if err != nil {
		t.Fatal(err)
	}
}

// TestFR15AC6_AWorkerOpensANewProjectOnceItsWorkflowRuns (#665 D16): until a
// server has loaded the entry its owner may still be editing the profile, so the
// worker reads nothing of it. The project that ran before keeps its queues.
func TestFR15AC6_AWorkerOpensANewProjectOnceItsWorkflowRuns(t *testing.T) {
	two := newTwoRepos(t, "")
	two.register(t, "gadgets", false)
	l := newLiveTwo(t, two)
	ctx := context.Background()
	l.step(ctx)
	l.want(t, "at the start", []string{"widgets"})
	if l.asked != 0 {
		t.Errorf("asked for a workflow %d time(s) with no new project", l.asked)
	}

	two.register(t, "gadgets", true)
	l.step(ctx)
	l.want(t, "before the server loads it", []string{"widgets"})
	l.runsErr = errors.New("temporal is down")
	l.step(ctx)
	l.step(ctx)
	l.want(t, "with no answer from Temporal", []string{"widgets"})
	if n := two.tokens("gadgets"); n != 0 || strings.Count(l.errOut.String(), "can't tell whether project gadgets has started: temporal is down\n") != 1 {
		t.Errorf("%d tokens of gadgets, stderr %q; want none, and one line", n, l.errOut)
	}

	l.runs["gadgets"], l.runsErr = true, nil
	l.step(ctx)
	l.want(t, "once its workflow runs", twoNames)
	if !strings.Contains(l.out.String(), "agent-loop worker: loaded project gadgets, queues project/gadgets/core, project/gadgets/cap:agent\n") {
		t.Errorf("stdout %q", l.out)
	}
	l.step(ctx)
	for q, ws := range l.workers {
		if len(ws) != 1 {
			t.Errorf("%s was polled %d times, want one worker", q, len(ws))
		}
	}
}

// TestFR15AC6_AWorkerClosesARemovedProjectOnly: while a stage of each project
// runs, gadgets' entry goes. Its run ends and is recorded nowhere as a result,
// its queues are no longer polled and its tokens are revoked. The run of
// widgets goes on to its own result, with its queues and tokens.
func TestFR15AC6_AWorkerClosesARemovedProjectOnly(t *testing.T) {
	two := newTwoRepos(t, `
echo $$ > "$DIR/$PROJECT.runs"
i=0
while [ ! -e "$DIR/$PROJECT.go" ]; do i=$((i+1)); [ $i -lt 600 ] || exit 1; sleep 0.1; done
printf '{"contract_version": "1.0", "run_id": "item/%s/1#1:implement:1:a", "result": "failed", "failed": {"reason": "that is all"}}' "$PROJECT" > "$AGENT_LOOP_RESULT"
`)
	l := newLiveTwo(t, two)
	type ended struct {
		rep workflows.StageReport
		err error
	}
	results, cancels := map[string]chan ended{}, map[string]context.CancelFunc{}
	for _, name := range twoNames {
		// Stopping a Temporal worker cancels its activities.
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		results[name], cancels[name] = make(chan ended, 1), cancel
		acts := l.projects[name].acts
		go func() {
			rep, err := acts.RunStage(ctx, workflows.StageRequest{
				WorkflowID: "item/" + name + "/1", Item: "1", ItemURL: "https://github.com/acme/" + name + "/issues/1", ItemType: "feature", Claim: 1,
				Run: core.RunStage{RunID: "item/" + name + "/1#1:implement:1:a", Stage: contract.StageImplement, Attempt: 1, Branch: 1}})
			results[name] <- ended{rep, err}
		}()
	}
	state := func() string { return fmt.Sprintf("stdout %s\nstderr %s", l.out, l.errOut) }
	eventually(t, "both stages run", time.Minute, func() bool {
		for _, name := range twoNames {
			if _, err := os.Stat(filepath.Join(two.dir, name+".runs")); err != nil {
				return false
			}
		}
		return true
	}, state)
	before := two.tokens("widgets")
	if before == 0 || two.tokens("gadgets") == 0 {
		t.Fatal("the projects have no tokens")
	}
	served := l.projects["gadgets"].served
	served.workers = append(served.workers, endsRun{stop: cancels["gadgets"]})

	two.register(t, "gadgets", false)
	l.step(context.Background())
	l.want(t, "after the removal", []string{"widgets"})
	if r := <-results["gadgets"]; r.err == nil {
		t.Errorf("gadgets' run reported %+v, want an error", r.rep)
	}
	// A run gives its own tokens back when it ends, so none are left.
	if n := two.tokens("gadgets"); n != 0 {
		t.Errorf("%d tokens of gadgets weren't revoked", n)
	}
	if n := two.tokens("widgets"); n != before {
		t.Errorf("widgets has %d tokens, had %d", n, before)
	}
	if want := "agent-loop worker: closed project gadgets: it isn't in the deployment config any more\n"; !strings.Contains(l.out.String(), want) {
		t.Errorf("stdout %q, want %q", l.out, want)
	}
	if err := os.WriteFile(filepath.Join(two.dir, "widgets.go"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if r := <-results["widgets"]; r.err != nil || r.rep.Result == nil || r.rep.Result.Reason != "that is all" {
		t.Errorf("widgets' run: %+v, %v; want its handler's result", r.rep, r.err)
	}
}

// endsRun is a Temporal worker that ends its run when it stops.
type endsRun struct {
	worker.Worker
	stop func()
}

func (w endsRun) Stop() { w.stop() }

// TestFR15AC6_AWorkerServesOnWithNoProjects: the last project goes, and one that
// is added later is opened by the same worker.
func TestFR15AC6_AWorkerServesOnWithNoProjects(t *testing.T) {
	two := newTwoRepos(t, "")
	two.register(t, "gadgets", false)
	l := newLiveTwo(t, two)
	two.register(t, "widgets", false)
	l.step(context.Background())
	l.want(t, "with no project", nil)
	two.register(t, "gadgets", true)
	l.runs["gadgets"] = true
	l.step(context.Background())
	l.want(t, "with a new one", []string{"gadgets"})
}

// TestFR15AC6_AWorkerKeepsItsProjectsWhenTheConfigCantBeRead: a broken or
// missing config changes nothing and is logged once until it can be read again, and one
// that is empty for a moment, as an editor can leave it, closes nothing (#665
// D19).
func TestFR15AC6_AWorkerKeepsItsProjectsWhenTheConfigCantBeRead(t *testing.T) {
	two := newTwoRepos(t, "")
	l := newLiveTwo(t, two)
	ctx := context.Background()
	good, err := os.ReadFile(two.cfg)
	if err != nil {
		t.Fatal(err)
	}
	write := func(b []byte) {
		if err := os.WriteFile(two.cfg, b, 0o600); err != nil {
			t.Error(err)
		}
	}
	const line = "the deployment config can't be read, so no project is added or removed: "
	for i, spoil := range []func(){func() { write([]byte("[projects\n")) }, func() { _ = os.Remove(two.cfg) }} {
		spoil()
		l.step(ctx)
		l.step(ctx)
		write([]byte("projects = 3\n")) // broken in another way
		l.step(ctx)
		l.want(t, "with an unreadable config", twoNames)
		if n := strings.Count(l.errOut.String(), line); n != i+1 {
			t.Errorf("logged %d time(s), want %d:\n%s", n, i+1, l.errOut)
		}
		write(good)
		l.step(ctx)
	}

	l.reread = 2 * time.Second
	write(nil)
	restored := make(chan struct{})
	go func() {
		defer close(restored)
		time.Sleep(50 * time.Millisecond)
		write(good)
	}()
	l.step(ctx)
	<-restored
	l.want(t, "after an editor emptied the config for a moment", twoNames)
	if strings.Contains(l.out.String(), "closed project") {
		t.Errorf("stdout %q", l.out)
	}
}

// TestFR15AC6_AWorkerTriesASkippedProjectAgainOnSchedule (0.7.0 plan D9): when
// its profile or the deployment config changes, and every 5 minutes, not on
// every heartbeat. The same reason is printed once. It needs no server for it.
func TestFR15AC6_AWorkerTriesASkippedProjectAgainOnSchedule(t *testing.T) {
	two := newTwoRepos(t, "")
	two.stubs["gadgets"].Fail("POST", "/access_tokens", http.StatusUnauthorized, nil, `{"message":"Bad credentials"}`, 0)
	l := newLiveTwo(t, two)
	ctx := context.Background()
	l.want(t, "at the start", []string{"widgets"}, "gadgets")
	tries := func() int {
		n := 0
		for _, r := range two.stubs["gadgets"].Requests() {
			if strings.HasSuffix(r.Path, "/access_tokens") {
				n++
			}
		}
		return n
	}
	last := tries()
	for _, step := range []struct {
		when   string
		change func()
		after  time.Duration
		tried  bool
	}{
		{"nothing changed", nil, 15 * time.Second, false},
		{"just under 5 minutes", nil, retrySkipped - 16*time.Second, false},
		{"5 minutes", nil, time.Second, true},
		{"the next heartbeat", nil, 15 * time.Second, false},
		{"its profile changed", func() { editProfile(t, two, "gadgets", func(s string) string { return "# edited\n" + s }) }, 0, true},
		{"the heartbeat after that", nil, 15 * time.Second, false},
		{"the config changed", func() { addConfig(t, two.cfg, "\n# edited\n") }, 0, true},
		{"the other's profile changed", func() { editProfile(t, two, "widgets", func(s string) string { return "# edited\n" + s }) }, 0, false},
	} {
		if step.change != nil {
			step.change()
		}
		l.clock = l.clock.Add(step.after)
		l.step(ctx)
		if n := tries(); (n > last) != step.tried {
			t.Errorf("%s: %d calls, had %d; want tried %v", step.when, n, last, step.tried)
		}
		last = tries()
	}
	if l.errOut.String() != "" {
		t.Errorf("stderr %q, want nothing beyond what the start printed", l.errOut)
	}

	// A new reason is printed, and then a fixed profile is served.
	editProfile(t, two, "gadgets", func(s string) string { return "wip = 99\n" + s })
	l.step(ctx)
	l.step(ctx)
	if n := strings.Count(l.errOut.String(), "project gadgets not loaded: "); n != 1 || !strings.Contains(l.errOut.String(), "wip") {
		t.Errorf("stderr %q, want the new reason once", l.errOut)
	}
	two.stubs["gadgets"].ClearFailures()
	editProfile(t, two, "gadgets", func(s string) string { return strings.Replace(s, "wip = 99\n", "", 1) })
	l.step(ctx)
	l.want(t, "fixed", twoNames)
	if l.asked != 0 {
		t.Errorf("asked for a workflow %d time(s), want none for a skipped project", l.asked)
	}
}

// TestFR15AC6_ALockedKeychainSkipsOnlyTheNewProject: while the worker runs it is
// no reason to end, as it is at the start.
func TestFR15AC6_ALockedKeychainSkipsOnlyTheNewProject(t *testing.T) {
	two := newTwoRepos(t, "")
	s := useTrustStore(t, stableSig)
	two.register(t, "gadgets", false)
	l := newLiveTwo(t, two)
	two.register(t, "gadgets", true)
	l.runs["gadgets"], s.locked = true, true
	l.step(context.Background())
	l.want(t, "locked", []string{"widgets"}, "gadgets")
	if got := l.loaded()["gadgets"].reason; got != errKeychainLocked.Error() {
		t.Errorf("reason %q, want %q", got, errKeychainLocked)
	}
	s.locked = false
	l.clock = l.clock.Add(retrySkipped)
	l.step(context.Background())
	l.want(t, "unlocked", twoNames)
}

// TestFR15AC6_TokensThatCantBeRevokedAreTriedAgain: a removal that failed
// halfway is finished on a later heartbeat, and given up when the tokens have
// expired.
func TestFR15AC6_TokensThatCantBeRevokedAreTriedAgain(t *testing.T) {
	for _, expired := range []bool{false, true} {
		two := newTwoRepos(t, "")
		l := newLiveTwo(t, two)
		two.stubs["gadgets"].Fail("DELETE", "/installation/token", http.StatusBadGateway, nil, `{}`, 0)
		two.register(t, "gadgets", false)
		ctx := context.Background()
		l.step(ctx)
		l.want(t, "removed", []string{"widgets"})
		if !strings.Contains(l.errOut.String(), "revoking project gadgets's tokens: ") || strings.Contains(l.errOut.String(), "ghs_stub_") {
			t.Errorf("stderr %q", l.errOut)
		}
		if expired {
			l.clock = l.clock.Add(revokeFor)
		} else {
			two.stubs["gadgets"].ClearFailures()
		}
		l.step(ctx)
		if n := two.tokens("gadgets"); len(l.revoking) != 0 || (n == 0) == expired {
			t.Errorf("expired %v: %d tokens left, still trying %d", expired, n, len(l.revoking))
		}
	}
}

// hang puts an API in front of two's, which takes the project's calls and, while
// on, never answers them. Projects that are opened from now on use it.
func (two *twoRepos) hang(t *testing.T, project string) (on *atomic.Bool) {
	t.Helper()
	on = &atomic.Bool{}
	next := two.github(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if on.Load() && (gadgetsCall(r.Header.Get("Authorization")) == (project == "gadgets")) {
			_, _ = io.Copy(io.Discard, r.Body) // or the server misses that the caller is gone
			<-r.Context().Done()
			return
		}
		next.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	old := githubAPI
	githubAPI = srv.URL
	t.Cleanup(func() { githubAPI = old })
	return on
}

// TestFR15AC6_AProjectThatDoesntAnswerIsGivenUp (#669 D5): GitHub never answers
// for the new project gadgets. It is skipped with that reason after the limit,
// and widgets, which is new too, is loaded in the same step.
func TestFR15AC6_AProjectThatDoesntAnswerIsGivenUp(t *testing.T) {
	two := newTwoRepos(t, "")
	hang := two.hang(t, "gadgets")
	l := newLiveTwo(t, two)
	for _, name := range twoNames {
		two.register(t, name, false)
	}
	l.step(context.Background())
	l.want(t, "with none", nil)
	if l.openLimit != time.Minute {
		t.Errorf("the limit is %v, want a minute", l.openLimit)
	}
	for _, name := range twoNames {
		two.register(t, name, true)
		l.runs[name] = true
	}
	hang.Store(true)
	l.openLimit = 2 * time.Second
	start := time.Now()
	l.step(context.Background())
	// The HTTP client gives each call up after 30 seconds, with a like reason.
	if d := time.Since(start); d > 20*time.Second {
		t.Errorf("the step took %v, want gadgets given up after 2s", d)
	}
	l.want(t, "with a GitHub that doesn't answer for gadgets", []string{"widgets"}, "gadgets")
	if r := l.loaded()["gadgets"].reason; !strings.Contains(r, "deadline exceeded") {
		t.Errorf("reason %q, want the time limit", r)
	}
}

// TestFR15AC6_AStopDuringAnOpenSkipsNothing: a worker that stops while a new
// project opens ends the open at once, and doesn't record or print that the
// project couldn't be loaded.
func TestFR15AC6_AStopDuringAnOpenSkipsNothing(t *testing.T) {
	two := newTwoRepos(t, "")
	hang := two.hang(t, "gadgets")
	two.register(t, "gadgets", false)
	l := newLiveTwo(t, two)
	two.register(t, "gadgets", true)
	hang.Store(true)
	asked := make(chan struct{}, 1)
	l.running = func(context.Context, string) (bool, error) { asked <- struct{}{}; return true, nil }
	wake := l.follow(context.Background())
	wake()
	<-asked
	time.Sleep(200 * time.Millisecond) // it is opening gadgets
	start := time.Now()
	l.stopServing()
	if d := time.Since(start); d > 20*time.Second {
		t.Errorf("stopping took %v", d)
	}
	if _, ok := l.loaded()["gadgets"]; ok || l.errOut.String() != "" {
		t.Errorf("records %+v, stderr %q; want nothing of gadgets", l.loaded(), l.errOut)
	}
}

// TestFR15AC6_AProjectWhoseQueuesCantBePolledIsSkipped: it opened, so its tokens
// are given back.
func TestFR15AC6_AProjectWhoseQueuesCantBePolledIsSkipped(t *testing.T) {
	two := newTwoRepos(t, "")
	two.register(t, "gadgets", false)
	l := newLiveTwo(t, two)
	two.register(t, "gadgets", true)
	l.runs["gadgets"] = true
	l.serve = func(workerProject) (*servedProject, error) { return nil, errors.New("no namespace") }
	l.step(context.Background())
	l.want(t, "with no queue", []string{"widgets"}, "gadgets")
	if n := two.tokens("gadgets"); n != 0 || !strings.Contains(l.errOut.String(), "project gadgets not loaded: no namespace\n") {
		t.Errorf("%d tokens of gadgets, stderr %q", n, l.errOut)
	}
}

// TestFR15AC6_RevocationsHoldUpNothing (review R3 of #693): GitHub never answers
// while gadgets is removed. A step gives its revocations up after their one
// limit, a stopping worker ends the step at once, and end gives them up after the
// limit too.
func TestFR15AC6_RevocationsHoldUpNothing(t *testing.T) {
	two := newTwoRepos(t, "")
	hang := two.hang(t, "gadgets")
	l := newLiveTwo(t, two)
	if n := two.tokens("gadgets"); n < 2 {
		t.Fatalf("gadgets has %d tokens, want some that each could take the limit", n)
	}
	two.register(t, "gadgets", false)
	hang.Store(true)
	// Without the limit, each token waits for the HTTP client's 30 seconds.
	took := func(what string, limit time.Duration, f func()) {
		t.Helper()
		start := time.Now()
		f()
		if d := time.Since(start); d > limit {
			t.Errorf("%s took %v, want at most %v", what, d, limit)
		}
	}
	l.revokeLimit = 2 * time.Second
	took("a step", 20*time.Second, func() { l.step(context.Background()) })
	l.want(t, "removed", []string{"widgets"})
	if len(l.revoking) != 1 || strings.Count(l.errOut.String(), "revoking project gadgets's tokens: ") != 1 {
		t.Errorf("revoking %d, stderr %q; want gadgets tried again later", len(l.revoking), l.errOut)
	}

	l.revokeLimit = time.Minute
	wake := l.follow(context.Background())
	wake()
	time.Sleep(200 * time.Millisecond) // the step is in its revocations
	took("stopping", 10*time.Second, l.stopServing)
	if len(l.polling()) != 0 || len(l.revoking) != 1 {
		t.Errorf("polls %q, revoking %d; want the runs ended and the tokens left to end", l.polling(), len(l.revoking))
	}
	l.revokeLimit = 2 * time.Second
	took("end", 20*time.Second, func() { l.end(context.Background()) })
	if n := two.tokens("widgets"); n != 0 {
		t.Errorf("%d tokens of widgets weren't revoked", n)
	}
	hang.Store(false)
	l.end(context.Background())
	if n := two.tokens("gadgets"); n != 0 || len(l.revoking) != 0 {
		t.Errorf("%d tokens of gadgets left, still trying %d", n, len(l.revoking))
	}
}

// TestFR15AC6_AProfileFixedDuringTheStartIsTriedAtOnce (review R4 of #693): the
// fix comes after gadgets was tried and before the worker has opened the rest.
func TestFR15AC6_AProfileFixedDuringTheStartIsTriedAtOnce(t *testing.T) {
	two := newTwoRepos(t, "")
	editProfile(t, two, "gadgets", func(s string) string { return "wip = 99\n" + s })
	l := newLiveTwo(t, two, func() {
		editProfile(t, two, "gadgets", func(s string) string { return strings.Replace(s, "wip = 99\n", "", 1) })
	})
	l.want(t, "at the start", []string{"widgets"}, "gadgets")
	l.step(context.Background())
	l.want(t, "on the first heartbeat", twoNames)
}

// TestFR15AC6_AStoppedWorkersSettingsAreGone (TECHNICAL-SPEC §6.4 "Older
// settings", #669 D1): a host isn't named after its worker was restarted as
// told.
func TestFR15AC6_AStoppedWorkersSettingsAreGone(t *testing.T) {
	two := newTwoRepos(t, "")
	l := newLiveTwo(t, two)
	ctx := context.Background()
	if err := claimName(ctx, two.db, "mac", []string{"agent"}, l.loaded(), testNow); err != nil {
		t.Fatal(err)
	}
	mac := func() projection.Host {
		t.Helper()
		hosts, err := two.db.Hosts(ctx)
		if err != nil || len(hosts) != 1 {
			t.Fatalf("hosts %+v, %v", hosts, err)
		}
		return hosts[0]
	}
	if h := mac(); !h.OlderSettings("widgets", "new", testNow) {
		t.Fatalf("host %+v, want its settings recorded", h)
	}
	l.stopServing()
	l.end(ctx)
	if h := mac(); h.OlderSettings("widgets", "new", testNow) || len(h.Projects["widgets"].Workers) != 0 {
		t.Errorf("host %+v, want nothing of the stopped worker's settings", h)
	}
}

// TestFR15AC6_ASlowProjectHoldsUpNoHeartbeat: follow's wake returns at once
// while a step hangs, calls during it add up to one more step, and stopping
// ends the step that runs.
func TestFR15AC6_ASlowProjectHoldsUpNoHeartbeat(t *testing.T) {
	two := newTwoRepos(t, "")
	two.register(t, "gadgets", false)
	l := newLiveTwo(t, two)
	two.register(t, "gadgets", true)
	in, out := make(chan struct{}, 10), make(chan struct{})
	l.running = func(ctx context.Context, _ string) (bool, error) {
		in <- struct{}{}
		select {
		case <-out:
			return false, nil
		case <-ctx.Done():
			return false, ctx.Err()
		}
	}
	wake := l.follow(context.Background())
	wake()
	<-in
	for range 5 {
		wake()
		if len(l.loaded()) != 1 {
			t.Fatal("a heartbeat can't tell what is loaded")
		}
	}
	out <- struct{}{}
	<-in // the one step for all five, which hangs until the worker stops
	l.stopServing()
	if len(in) != 0 || len(l.polling()) != 0 || strings.Contains(l.errOut.String(), "can't tell") {
		t.Errorf("%d more steps, polls %q, stderr %q", len(in), l.polling(), l.errOut)
	}
}

// TestFR15AC6_OnlyTheProjectListIsReadAgain (#665 D8): the entries come from the
// file as it is now, and the worker's other settings stay as at its start.
func TestFR15AC6_OnlyTheProjectListIsReadAgain(t *testing.T) {
	two := newTwoRepos(t, "")
	l := newLiveTwo(t, two)
	b, err := os.ReadFile(two.cfg)
	if err != nil {
		t.Fatal(err)
	}
	moved := strings.Replace(string(b), two.dep.Secrets.Path, "/no/such/secrets.env", 1)
	if err := os.WriteFile(two.cfg, []byte(moved), 0o600); err != nil {
		t.Fatal(err)
	}
	entries, ok := l.entries(context.Background())
	if !ok || len(entries) != 2 || l.shared.dep.Secrets.Path == "/no/such/secrets.env" {
		t.Errorf("entries %+v (%v), secrets %q", entries, ok, l.shared.dep.Secrets.Path)
	}
}
