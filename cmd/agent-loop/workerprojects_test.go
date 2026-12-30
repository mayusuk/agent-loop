package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/worker"
	"go.temporal.io/sdk/workflow"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/internal/adapters/github/githubtest"
	"github.com/mayusuk/agent-loop/internal/core"
	"github.com/mayusuk/agent-loop/internal/notify"
	"github.com/mayusuk/agent-loop/internal/ports"
	"github.com/mayusuk/agent-loop/internal/profile"
	"github.com/mayusuk/agent-loop/internal/projection"
	"github.com/mayusuk/agent-loop/internal/runners"
	"github.com/mayusuk/agent-loop/internal/secrets"
	"github.com/mayusuk/agent-loop/internal/workflows"
	"github.com/mayusuk/agent-loop/internal/workspace"
)

// twoRepos is a deployment with the projects widgets and gadgets, each on a
// repository of its own with apps, keys and an agent secret of its own.
type twoRepos struct {
	cfg     string
	dep     *profile.Deployment
	db      *projection.DB
	stubs   map[string]*githubtest.Server
	remotes map[string]string // each project's repository, for git
	dir     string
}

var twoNames = []string{"gadgets", "widgets"}

// key is the project's agent secret, and keyVar the variable it is in.
func key(project string) string    { return project + "-agent-secret-value" }
func keyVar(project string) string { return strings.ToUpper(project) + "_KEY" }

// newTwoRepos makes both projects. Their implement stage runs script, which
// can use $PROJECT, $OTHER and $DIR, a directory the two runs share.
func newTwoRepos(t *testing.T, script string) *twoRepos {
	t.Helper()
	two := &twoRepos{stubs: map[string]*githubtest.Server{}, remotes: map[string]string{}, dir: t.TempDir()}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, "cache"))
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	pemKey := string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(k)}))
	perms := map[string]string{"issues": "write", "pull_requests": "write", "contents": "write", "checks": "read",
		"statuses": "read", "administration": "read", "metadata": "read"}
	stored := map[string]string{}
	profiles := map[string]string{}
	for i, name := range twoNames {
		srv := githubtest.New("acme", name)
		t.Cleanup(srv.Close)
		two.stubs[name] = srv
		owner := srv.AddUser(1001, "owner", "User")
		d := &githubtest.Driver{BaseURL: srv.URL, Repo: "acme/" + name, Owner: ports.Actor{ID: "1001"}, Tokens: map[string]string{"1001": owner.Token}}
		if _, err := d.NewItem(ports.Actor{ID: "1001"}, "Item 1", "do it"); err != nil {
			t.Fatal(err)
		}
		for j, id := range []string{"coder", "reviewer", "loop"} {
			app := int64(10*(i+1) + j)
			srv.AddApp(app, name+"-"+id, 9000+app, perms)
			ref := "github-app/" + name + "/" + id
			stored[ref+"/app_id"], stored[ref+"/private_key"] = strconv.FormatInt(app, 10), pemKey
		}
		stored[profile.AgentSecretName(keyVar(name))] = key(name)

		other := twoNames[1-i]
		sh := filepath.Join(two.dir, name+".sh")
		if err := os.WriteFile(sh, []byte("PROJECT="+name+"; OTHER="+other+"; DIR='"+two.dir+"'\n"+script), 0o600); err != nil {
			t.Fatal(err)
		}
		p := strings.ReplaceAll(cleanProfile, "acme/widgets", "acme/"+name)
		p = strings.ReplaceAll(p, "secret://github-app/", "secret://github-app/"+name+"/")
		profiles[name] = strings.Replace(p, `command  = ["agent-loop-claude", "implement"]`,
			fmt.Sprintf("command = [\"/bin/sh\", %q]\nrunner = \"local-unsandboxed\"\nagent_secrets = [%q]", sh, keyVar(name)), 1)

		src := filepath.Join(two.dir, name)
		gitRun(t, ".", "init", "-q", "-b", "main", src)
		if err := os.WriteFile(filepath.Join(src, "README"), []byte("the repository of "+name+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		gitRun(t, src, "add", "README")
		gitRun(t, src, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-q", "-m", "base")
		two.remotes[name] = src
	}
	two.cfg = writeDeployment(t, profiles)
	if two.dep, err = profile.LoadDeployment(two.cfg); err != nil {
		t.Fatal(err)
	}
	b := &secrets.EnvFile{Path: two.dep.Secrets.Path}
	for name, v := range stored {
		if err := b.Set(context.Background(), name, v); err != nil {
			t.Fatal(err)
		}
	}
	if two.db, err = projection.Open(context.Background(), two.dep.Projection.Path); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { two.db.Close() })
	api := httptest.NewServer(two.github(t))
	t.Cleanup(api.Close)
	githubAPI = api.URL
	t.Cleanup(func() { githubAPI = "" })
	return two
}

// github is one API for both repositories, as GitHub is: a call that names a
// repository goes to its stub, whoever makes it, and any other to the stub of
// the app that makes it. So one project's token on the other's repository is
// refused with 401.
func (two *twoRepos) github(t *testing.T) http.Handler {
	proxies := map[string]http.Handler{}
	for name, srv := range two.stubs {
		u, err := url.Parse(srv.URL)
		if err != nil {
			t.Fatal(err)
		}
		proxies[name] = httputil.NewSingleHostReverseProxy(u)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		target := "widgets"
		if strings.HasPrefix(r.URL.Path, "/repos/acme/") {
			target = strings.Split(r.URL.Path, "/")[3]
		} else if gadgetsCall(r.Header.Get("Authorization")) {
			target = "gadgets"
		}
		if p := proxies[target]; p != nil {
			p.ServeHTTP(w, r)
			return
		}
		http.NotFound(w, r)
	})
}

// gadgetsCall reports whether the caller is an app of gadgets, by its token or
// by the app ID in its JWT, which is below 20.
func gadgetsCall(auth string) bool {
	if parts := strings.Split(auth, "."); len(parts) == 3 {
		var c struct {
			Iss json.RawMessage `json:"iss"`
		}
		raw, _ := base64.RawURLEncoding.DecodeString(parts[1])
		_ = json.Unmarshal(raw, &c)
		id, _ := strconv.Atoi(strings.Trim(string(c.Iss), `"`))
		return id < 20
	}
	return strings.Contains(auth, "gadgets")
}

// openTwo opens the projects as the worker does, and points their git at the
// local repositories.
func (two *twoRepos) openTwo(t *testing.T) (*workerShared, []workerProject) {
	t.Helper()
	shared, err := newWorkerShared(two.dep, "mac", []string{"agent"}, two.db, &bytes.Buffer{})
	if err != nil {
		t.Fatal(err)
	}
	projects, err := shared.openAll(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	real, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range opened(projects) {
		t.Cleanup(func() { p.close(context.Background()) })
		// git clones https://github.com/acme/<project>.git from the local
		// repository, with the token it is given for the URL.
		sh := filepath.Join(two.dir, "git-"+p.name)
		text := fmt.Sprintf("#!/bin/sh\nexec '%s' -c 'url.%s.insteadOf=%s' \"$@\"\n", real, two.remotes[p.name], p.acts.Repo.URL)
		if err := os.WriteFile(sh, []byte(text), 0o700); err != nil {
			t.Fatal(err)
		}
		p.acts.Workspace.(*workspace.Git).GitPath = sh
	}
	return shared, projects
}

// bothRun is an implement handler that waits until the other project's runs
// too, and then writes down everything it can see. It also prints its own
// secrets and the other project's to its log.
const bothRun = `
set -e
touch "$DIR/$PROJECT.runs"
i=0
while [ ! -e "$DIR/$OTHER.runs" ]; do
	i=$((i+1)); [ $i -lt 600 ] || exit 1
	sleep 0.1
done
{
	env
	cat "$AGENT_LOOP_INPUT" README
	printf 'protocol=https\nhost=github.com\npath=acme/%s.git\n\n' "$PROJECT" | git credential fill
} > "$DIR/$PROJECT.saw"
cat "$DIR/$PROJECT.saw"
echo "the other's: $OTHER-agent-secret-value"
printf '{"contract_version": "1.0", "run_id": "item/%s/1#1:implement:1:a", "result": "failed", "failed": {"reason": "that is all"}}' "$PROJECT" > "$AGENT_LOOP_RESULT"
`

// TestFR15AC3_TwoProjectsRunAtOnceWithTheirOwnTokensAndSecrets (0.7.0 plan
// D3): one worker process opens two projects, and a stage of each runs at the
// same time. Each run has its own project's repository, tokens and agent
// secret and nothing of the other's, no log holds a token or secret of either,
// and no token of one was used on the other's repository.
func TestFR15AC3_TwoProjectsRunAtOnceWithTheirOwnTokensAndSecrets(t *testing.T) {
	two := newTwoRepos(t, bothRun)
	shared, projects := two.openTwo(t)
	if got := opened(projects); len(got) != 2 {
		t.Fatalf("opened %d projects, want 2: %+v", len(got), projects)
	}
	reports := map[string]workflows.StageReport{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, p := range projects {
		wg.Go(func() {
			rep, err := p.acts.RunStage(context.Background(), workflows.StageRequest{
				WorkflowID: "item/" + p.name + "/1", Item: "1", ItemURL: "https://github.com/acme/" + p.name + "/issues/1", ItemType: "feature", Claim: 1,
				Run: core.RunStage{RunID: "item/" + p.name + "/1#1:implement:1:a", Stage: contract.StageImplement, Attempt: 1, Branch: 1}})
			if err != nil {
				t.Errorf("%s: %v", p.name, err)
			}
			mu.Lock()
			defer mu.Unlock()
			reports[p.name] = rep
		})
	}
	wg.Wait()
	for i, name := range twoNames {
		other := twoNames[1-i]
		if r := reports[name].Result; r == nil || r.Outcome != contract.OutcomeFailed || r.Reason != "that is all" {
			t.Fatalf("%s: report %+v, want the handler's result", name, reports[name])
		}
		b, err := os.ReadFile(filepath.Join(two.dir, name+".saw"))
		if err != nil {
			t.Fatal(err)
		}
		saw := string(b)
		for _, want := range []string{"GH_TOKEN=ghs_stub_" + name + "-coder_", "password=ghs_stub_" + name + "-coder_", keyVar(name) + "=" + key(name),
			"the repository of " + name, "acme/" + name} {
			if !strings.Contains(saw, want) {
				t.Errorf("%s's run doesn't have %q:\n%s", name, want, saw)
			}
		}
		if strings.Contains(strings.ToLower(saw), other) {
			t.Errorf("%s's run has something of %s:\n%s", name, other, saw)
		}
		log, err := os.ReadFile(reports[name].LogPath)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(log), "the other's: ") {
			t.Fatalf("%s's log misses the handler's output:\n%s", name, log)
		}
		for _, bad := range []string{"ghs_stub_", key(name), key(other)} {
			if strings.Contains(string(log), bad) {
				t.Errorf("%s's log holds %q:\n%s", name, bad, log)
			}
		}
		for _, r := range two.stubs[name].Requests() {
			if r.Status == http.StatusUnauthorized {
				t.Errorf("%s's repository refused the token of %s %s", name, r.Method, r.Path)
			}
			if strings.Contains(r.Login, other) {
				t.Errorf("%s called %s's repository: %s %s", r.Login, name, r.Method, r.Path)
			}
		}
		for _, r := range two.stubs[name].TokenRequests() {
			if !slices.Equal(r.Repositories, []string{name}) {
				t.Errorf("a token for %q was asked for with %s's app", r.Repositories, name)
			}
		}
	}

	a, b := projects[0].acts, projects[1].acts
	if a.Secrets == b.Secrets || a.Workspace == b.Workspace || a.Tracker == b.Tracker || a.Host == b.Host || projects[0].tokens == projects[1].tokens {
		t.Error("the projects share a token store, workspace, adapter or token run")
	}
	if a.Redactor != b.Redactor || a.Redactor != shared.red || shared.runner.Docker != shared.docker || shared.docker.Worker != "mac" {
		t.Error("the process doesn't share one redactor and one docker runner")
	}
}

// TestIssue689_TheRunnerHidesTheWholeWorkArea: the local runner denies the
// directory that every project's clones, trees and run directories are in.
func TestIssue689_TheRunnerHidesTheWholeWorkArea(t *testing.T) {
	two := newTwoRepos(t, "")
	shared, projects := two.openTwo(t)
	local, ok := shared.runner.Local.(*runners.Local)
	if !ok {
		t.Fatalf("the local runner is a %T", shared.runner.Local)
	}
	area, err := filepath.EvalSymlinks(local.WorkArea)
	if err != nil {
		t.Fatal(err)
	}
	if len(opened(projects)) != 2 {
		t.Fatalf("opened %+v, want both projects", projects)
	}
	for _, p := range projects {
		if root := p.acts.Workspace.(*workspace.Git).Root; root != area {
			t.Errorf("%s's clones and trees are in %s, the runner hides %s", p.name, root, area)
		}
		if dir := filepath.Dir(p.acts.RunsDir); dir != area {
			t.Errorf("%s's run directories are in %s, the runner hides %s", p.name, dir, area)
		}
	}
}

// TestFR14AC5_EveryProjectKnowsWhetherItsWorkerHasDocker (#650): the activities
// of each project have the worker's name, and hand a docker run back only when
// the worker has no docker.
func TestFR14AC5_EveryProjectKnowsWhetherItsWorkerHasDocker(t *testing.T) {
	two := newTwoRepos(t, "")
	for _, caps := range [][]string{{"agent"}, {"agent", "docker"}} {
		shared, err := newWorkerShared(two.dep, "mac", caps, two.db, &bytes.Buffer{})
		if err != nil {
			t.Fatal(err)
		}
		projects, err := shared.openAll(context.Background())
		if err != nil || len(opened(projects)) != 2 {
			t.Fatalf("opened %+v, %v; want both projects", projects, err)
		}
		for _, p := range projects {
			if p.acts.HostName != "mac" || p.acts.NoDocker != (len(caps) == 1) {
				t.Errorf("%s with %v: host %q, no docker %v", p.name, caps, p.acts.HostName, p.acts.NoDocker)
			}
			p.close(context.Background())
		}
	}
}

// TestFR15AC4_EachProjectsQueuesHaveItsActivitiesOnly: every queue a worker
// polls is one project's, with that project's activities, and a queue that a
// waiting run of one project still uses is polled for that project alone
// (TECHNICAL-SPEC §6.4).
func TestFR15AC4_EachProjectsQueuesHaveItsActivitiesOnly(t *testing.T) {
	ctx := context.Background()
	two := newTwoRepos(t, "")
	_, projects := two.openTwo(t)
	if err := two.db.StartRun(ctx, projection.StageRun{RunID: "r1", Project: "gadgets", Item: "1", Stage: contract.StageReview, Attempt: 1,
		Caps: []string{"agent", "x"}, Started: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if err := two.db.RecordSharedQueues(ctx, "widgets", time.Now()); err != nil {
		t.Fatal(err)
	}
	polled, options := map[string]string{}, map[string]worker.Options{}
	var workers []*countedWorker
	begin := func(q string, o worker.Options, a *workflows.Activities) (worker.Worker, error) {
		if was := polled[q]; was != "" {
			t.Errorf("%s is polled for %s and for %s", q, was, a.Project)
		}
		polled[q], options[q] = a.Project, o
		w := &countedWorker{}
		workers = append(workers, w)
		return w, nil
	}
	var served []*servedProject
	var out, errOut bytes.Buffer
	for _, p := range projects {
		s, err := p.serve(two.cfg, []string{"agent", "x"}, workflows.WorkerOptions("dev"), begin, two.db, &out, &errOut)
		if err != nil {
			t.Fatal(err)
		}
		s.items.poll(ctx)
		served = append(served, s)
	}
	want := map[string]string{
		"project/gadgets/core": "gadgets", "project/gadgets/cap:agent": "gadgets", "project/gadgets/cap:agent+x": "gadgets",
		"project/widgets/core": "widgets", "project/widgets/cap:agent": "widgets", "core": "widgets", "cap:agent": "widgets",
	}
	for q, p := range want {
		if polled[q] != p {
			t.Errorf("%s is polled for %q, want %s", q, polled[q], p)
		}
	}
	if len(polled) != len(want) || errOut.Len() != 0 {
		t.Errorf("polls %v, want %v; stderr %q", polled, want, errOut.String())
	}
	// Each queue's worker refuses the other project's activities, also on the
	// queues of 0.6.0, whose names have no project (FR-15 AC3, §6.1).
	for q, o := range options {
		for _, name := range twoNames {
			if ran, err := runActivityOf(t, name, o); ran != (name == want[q]) || refusedAsForeign(err) == ran {
				t.Errorf("an activity of %s on %s: ran %v, %v", name, q, ran, err)
			}
		}
	}
	stopAll(served)
	for i, w := range workers {
		if w.stopped() != 1 {
			t.Errorf("worker %d was stopped %d times, want once", i, w.stopped())
		}
	}

	// A queue that can't be polled stops what was started for the project.
	started := 0
	workers = nil
	_, err := projects[0].serve(two.cfg, []string{"agent"}, workflows.WorkerOptions("dev"), func(string, worker.Options, *workflows.Activities) (worker.Worker, error) {
		if started++; started == 2 {
			return nil, errors.New("no namespace")
		}
		w := &countedWorker{}
		workers = append(workers, w)
		return w, nil
	}, two.db, &out, &errOut)
	if err == nil || len(workers) != 1 || workers[0].stopped() != 1 {
		t.Errorf("a queue that can't be polled: %v, %d workers", err, len(workers))
	}
}

// runActivityOf runs an activity of an item of the project on a worker with the
// options, and reports whether it ran and the workflow's error.
func runActivityOf(t *testing.T, project string, o worker.Options) (ran bool, err error) {
	t.Helper()
	var s testsuite.WorkflowTestSuite
	s.SetLogger(slog.New(slog.DiscardHandler))
	env := s.NewTestWorkflowEnvironment()
	env.RegisterWorkflowWithOptions(func(ctx workflow.Context) error {
		ctx = workflow.WithActivityOptions(ctx, workflow.ActivityOptions{StartToCloseTimeout: time.Minute})
		return workflow.ExecuteActivity(ctx, "Probe").Get(ctx, nil)
	}, workflow.RegisterOptions{Name: "Item"})
	env.RegisterActivityWithOptions(func(context.Context) error { ran = true; return nil }, activity.RegisterOptions{Name: "Probe"})
	env.SetWorkerOptions(o)
	env.SetStartWorkflowOptions(client.StartWorkflowOptions{ID: "item/" + project + "/1"})
	env.ExecuteWorkflow("Item")
	return ran, env.GetWorkflowError()
}

func refusedAsForeign(err error) bool {
	var app *temporal.ApplicationError
	return errors.As(err, &app) && app.Type() == workflows.ForeignProjectError && app.NonRetryable()
}

type countedWorker struct {
	worker.Worker
	mu sync.Mutex
	n  int
}

func (w *countedWorker) Stop() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.n++
}

func (w *countedWorker) stopped() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.n
}

// TestFR15AC5_WorkerSkipsAProjectItCantOpen: for each part of a project that
// can be wrong, the worker skips that project, prints why and records it, and
// opens the other. The board names the host and the reason, and the other
// project's line has neither (FR-11 AC4).
func TestFR15AC5_WorkerSkipsAProjectItCantOpen(t *testing.T) {
	const pasted = "hunter2+pasted"
	for _, c := range []struct {
		name  string
		spoil func(t *testing.T, two *twoRepos)
		want  string
		lines int
	}{
		{"the coder's key is missing", func(t *testing.T, two *twoRepos) {
			dropSecret(t, two, "github-app/gadgets/coder/private_key")
		}, "github-app/gadgets/coder/private_key", 1},
		{"its profile has two errors", func(t *testing.T, two *twoRepos) {
			editProfile(t, two, "gadgets", func(s string) string { return "wip = 99\nmax_rounds = -1\n" + s })
		}, "wip: ", 2},
		{"its profile is gone", func(t *testing.T, two *twoRepos) {
			if err := os.Remove(two.dep.Projects["gadgets"].Profile); err != nil {
				t.Fatal(err)
			}
		}, "gadgets.toml", 1},
		{"a secret is pasted in place of its reference", func(t *testing.T, two *twoRepos) {
			editProfile(t, two, "gadgets", func(s string) string {
				return strings.Replace(s, "secret://github-app/gadgets/loop", "secret://"+pasted, 1)
			})
		}, "identities.loop", 1},
		{"GitHub refuses its app", func(_ *testing.T, two *twoRepos) {
			two.stubs["gadgets"].Fail("POST", "/access_tokens", http.StatusUnauthorized, nil, `{"message":"Bad credentials"}`, 0)
		}, "token", 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			two := newTwoRepos(t, "")
			c.spoil(t, two)
			shared, projects := two.openTwo(t)
			if got := opened(projects); len(got) != 1 || got[0].name != "widgets" {
				t.Fatalf("opened %+v, want widgets alone", got)
			}
			var errOut bytes.Buffer
			shared.printSkipped(&errOut, projects)
			lines := strings.Split(strings.TrimSpace(errOut.String()), "\n")
			if len(lines) != c.lines || !strings.Contains(errOut.String(), c.want) || strings.Contains(errOut.String(), pasted) {
				t.Errorf("printed %q, want %d lines with %q", lines, c.lines, c.want)
			}
			var reasons []string
			for _, l := range lines {
				r, ok := strings.CutPrefix(l, "agent-loop worker: project gadgets not loaded: ")
				if !ok {
					t.Errorf("line %q doesn't name the project", l)
				}
				reasons = append(reasons, r)
			}

			cfg, wf, db := testServer(t, twoNames...)
			for _, name := range twoNames {
				wf.projects[name] = workflows.ProjectView{}
			}
			if err := claimName(context.Background(), db, "mac", []string{"agent"}, shared.loads(projects), testNow); err != nil {
				t.Fatal(err)
			}
			_, out, _ := cli(t, "board", "--config", cfg)
			want := "Project gadgets: not loaded on host mac: " + strings.Join(reasons, "; ") + "; no healthy host has loaded the project\n"
			if !strings.Contains(out, want) || !strings.Contains(out, "Project widgets\n") {
				t.Errorf("board:\n%s\nwant %q, and nothing on widgets", out, want)
			}
		})
	}
}

// TestFR15AC5_WorkerWithNoProjectItCanOpenEnds: when no project can be opened,
// the worker says why for each of them and ends, and it never becomes a host.
func TestFR15AC5_WorkerWithNoProjectItCanOpenEnds(t *testing.T) {
	two := newTwoRepos(t, "exit 1")
	for _, name := range twoNames {
		dropSecret(t, two, "github-app/"+name+"/coder/private_key")
	}
	stderr := two.workerEnds(t)
	lines := strings.Split(strings.TrimSpace(stderr), "\n")
	if len(lines) != 3 || lines[2] != "agent-loop worker: no registered project could be loaded" {
		t.Fatalf("stderr %q, want a line for each project and then that none could be loaded", lines)
	}
	for i, name := range twoNames {
		if !strings.HasPrefix(lines[i], "agent-loop worker: project "+name+" not loaded: ") || !strings.Contains(lines[i], "github-app/"+name+"/coder/private_key") {
			t.Errorf("line %q, want %s and the key it has none of", lines[i], name)
		}
	}
	two.noHost(t)
}

// TestFR15AC5_ALockedKeychainEndsTheWorker: a locked keychain is no fault of
// one project, so the worker ends with what to do and skips none.
func TestFR15AC5_ALockedKeychainEndsTheWorker(t *testing.T) {
	two := newTwoRepos(t, "exit 1")
	useTrustStore(t, stableSig).locked = true
	stderr := two.workerEnds(t)
	if want := "agent-loop worker: " + errKeychainLocked.Error() + "\n"; stderr != want {
		t.Errorf("stderr %q, want only %q", stderr, want)
	}
	two.noHost(t)
}

// workerEnds runs a worker that can't start, checks that it exits with 1, and
// returns all it printed on stderr. The deployment has no desktop channel, since
// off macOS the worker prints a notice for one.
func (two *twoRepos) workerEnds(t *testing.T) string {
	t.Helper()
	two.dep.Notifiers = []string{notify.ChannelTracker}
	var out, errOut strings.Builder
	if code := workProjects(context.Background(), two.dep, two.cfg, "mac", []string{"agent"}, &out, &errOut); code != 1 {
		t.Errorf("exit code %d, want 1", code)
	}
	return errOut.String()
}

// noHost checks that no worker has claimed a name.
func (two *twoRepos) noHost(t *testing.T) {
	t.Helper()
	if hosts, err := two.db.Hosts(context.Background()); err != nil || len(hosts) != 0 {
		t.Errorf("hosts %+v, %v; want none", hosts, err)
	}
}

func dropSecret(t *testing.T, two *twoRepos, name string) {
	t.Helper()
	b, err := os.ReadFile(two.dep.Secrets.Path)
	if err != nil {
		t.Fatal(err)
	}
	var keep []string
	for _, l := range strings.Split(string(b), "\n") {
		if !strings.HasPrefix(l, secrets.EnvVar(name)+"=") {
			keep = append(keep, l)
		}
	}
	if err := os.WriteFile(two.dep.Secrets.Path, []byte(strings.Join(keep, "\n")), 0o600); err != nil {
		t.Fatal(err)
	}
}

func editProfile(t *testing.T, two *twoRepos, project string, edit func(string) string) {
	t.Helper()
	path := two.dep.Projects[project].Profile
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(edit(string(b))), 0o600); err != nil {
		t.Fatal(err)
	}
}
