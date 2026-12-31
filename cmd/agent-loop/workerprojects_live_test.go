package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mayusuk/agent-loop/internal/adapters/github"
	"github.com/mayusuk/agent-loop/internal/adapters/github/githubtest"
	"github.com/mayusuk/agent-loop/internal/ports"
	"github.com/mayusuk/agent-loop/internal/profile"
)

// start runs server start and worker for both projects, on a Temporal dev
// server of the test's own, until the test ends. It returns what they print.
func (two *twoRepos) start(t *testing.T) (serverOut, workerOut *output) {
	t.Helper()
	_, addr := liveVersionedServer(t)
	addConfig(t, two.cfg, fmt.Sprintf("[temporal]\naddress = %q\n[api]\nsocket = %q\n", addr, filepath.Join(shortTemp(t), "api.sock")))
	dep, err := profile.LoadDeployment(two.cfg)
	if err != nil {
		t.Fatal(err)
	}
	two.gitOnPath(t)
	ctx, cancel := context.WithCancel(context.Background())
	serverOut, workerOut = &output{}, &output{}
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
	return serverOut, workerOut
}

// gitOnPath puts a git first on PATH, where the worker finds it, that takes both
// repositories from the test's.
func (two *twoRepos) gitOnPath(t *testing.T) {
	t.Helper()
	real, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	text := "#!/bin/sh\nexec '" + real + "'"
	for name, remote := range two.remotes {
		text += fmt.Sprintf(" -c 'url.%s.insteadOf=https://github.com/acme/%s.git'", remote, name)
	}
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(text+" \"$@\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// ready makes a ready item in each project's repository.
func (two *twoRepos) ready(t *testing.T) {
	t.Helper()
	for name, srv := range two.stubs {
		for _, l := range github.DefaultLabels {
			srv.CreateLabel(l)
		}
		owner := srv.AddUser(1001, "owner", "User")
		srv.SetPermission(owner, "admin")
		d := &githubtest.Driver{BaseURL: srv.URL, Repo: "acme/" + name, Owner: ports.Actor{ID: "1001"}, Tokens: map[string]string{"1001": owner.Token}}
		if _, err := d.NewItem(ports.Actor{ID: "1001"}, "Ready", "do it", ports.MarkerReady, ports.MarkerTypeFeature); err != nil {
			t.Fatal(err)
		}
	}
}

func eventually(t *testing.T, what string, within time.Duration, ok func() bool, state func() string) {
	t.Helper()
	for end := time.Now().Add(within); !ok(); time.Sleep(200 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("%s: not within %v\n%s", what, within, state())
		}
	}
}

// TestLiveFR15_OneWorkerRunsTwoProjectsAtOnce: the server and one worker, as
// their commands run them, on a real Temporal server. Each project's item is
// claimed, and the implement stages of both run at the same time (each handler
// waits for the other's), with their own tokens and secrets.
func TestLiveFR15_OneWorkerRunsTwoProjectsAtOnce(t *testing.T) {
	if os.Getenv("AGENT_LOOP_LIVE") != "1" {
		t.Skip("live Temporal tests run only with AGENT_LOOP_LIVE=1")
	}
	two := newTwoRepos(t, bothRun+runIDFromInput)
	two.ready(t)
	serverOut, workerOut := two.start(t)
	state := func() string {
		_, board, errs := cli(t, "board", "--config", two.cfg)
		return fmt.Sprintf("server: %s\nworker: %s\nboard: %s%s", serverOut, workerOut, board, errs)
	}
	eventually(t, "both implement stages run", 2*time.Minute, func() bool {
		for _, name := range twoNames {
			if _, err := os.Stat(filepath.Join(two.dir, name+".done")); err != nil {
				return false
			}
		}
		return true
	}, state)
	if !strings.Contains(workerOut.String(), "agent-loop worker mac: projects gadgets, widgets, capabilities agent, queues project/gadgets/core, project/gadgets/cap:agent, project/widgets/core, project/widgets/cap:agent\n") {
		t.Errorf("the worker printed %s", workerOut)
	}
	for i, name := range twoNames {
		b, err := os.ReadFile(filepath.Join(two.dir, name+".saw"))
		if err != nil {
			t.Fatal(err)
		}
		saw := string(b)
		if !strings.Contains(saw, "GH_TOKEN=ghs_stub_"+name+"-coder_") || !strings.Contains(saw, keyVar(name)+"="+key(name)) || strings.Contains(strings.ToLower(saw), twoNames[1-i]) {
			t.Errorf("%s's run saw:\n%s", name, saw)
		}
	}
	logs, err := filepath.Glob(filepath.Join(os.Getenv("HOME"), "Library", "Caches", "agent-loop", "workspaces", "results", "*", "run.log"))
	if more, _ := filepath.Glob(filepath.Join(os.Getenv("XDG_CACHE_HOME"), "agent-loop", "workspaces", "results", "*", "run.log")); err == nil {
		logs = append(logs, more...)
	}
	if len(logs) < 2 {
		t.Fatalf("logs %q, want one for each project", logs)
	}
	for _, l := range logs {
		b, err := os.ReadFile(l)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), "ghs_stub_") || strings.Contains(string(b), "-agent-secret-value") {
			t.Errorf("%s holds a secret:\n%s", l, b)
		}
	}
	for _, o := range []*output{serverOut, workerOut} {
		if strings.Contains(o.String(), "ghs_stub_") {
			t.Errorf("a token was printed: %s", o)
		}
	}
}

// runIDFromInput ends bothRun with the run ID that input.json gives.
const runIDFromInput = `
id=$(sed -n 's/.*"run_id": *"\([^"]*\)".*/\1/p' "$AGENT_LOOP_INPUT" | head -1)
printf '{"contract_version": "1.0", "run_id": "%s", "result": "failed", "failed": {"reason": "that is all"}}' "$id" > "$AGENT_LOOP_RESULT"
touch "$DIR/$PROJECT.done"
`

// pushedChange is an implement handler that pushes a commit to the item's
// branch and gives the stub its twin, as a push to GitHub would.
const pushedChange = `
set -e
field() { sed -n 's/.*"'"$1"'": *"\([^"]*\)".*/\1/p' "$AGENT_LOOP_INPUT" | head -1; }
echo "a change of $PROJECT" > change.txt
git add change.txt
git -c user.name=t -c user.email=t@example.invalid commit -q -m change
head=$(git rev-parse HEAD)
git push -q origin "HEAD:refs/heads/$(field branch)"
curl -fsS -H "Authorization: token $GH_TOKEN" "$(cat "$DIR/pushes")?project=$PROJECT&branch=$(field branch)&sha=$head"
echo "The change." > "$AGENT_LOOP_OUT/change.md"
printf '{"contract_version": "1.0", "run_id": "%s", "result": "done", "done": {"head": "%s", "change": {"title": "A change", "body_file": "change.md"}}}' "$(field run_id)" "$head" > "$AGENT_LOOP_RESULT"
`

// cleanReview is a review handler that finds nothing.
const cleanReview = `
set -e
echo "Nothing to say." > "$AGENT_LOOP_OUT/summary.md"
field() { sed -n 's/.*"'"$1"'": *"\([^"]*\)".*/\1/p' "$AGENT_LOOP_INPUT" | head -1; }
printf '{"contract_version": "1.0", "run_id": "%s", "result": "done", "done": {"commit": "%s", "kind": "%s", "summary_file": "summary.md", "rulings": [], "manual_rulings": [], "new_findings": []}}' "$(field run_id)" "$(field commit)" "$(field kind)" > "$AGENT_LOOP_RESULT"
`

// mergeable lets the project's item run to its merge: its review finds
// nothing, and its GitHub stub has the commits of its git repository, the
// first now and each later one when pushedChange reports it.
func (two *twoRepos) mergeable(t *testing.T, name string) {
	t.Helper()
	sh := filepath.Join(two.dir, name+"-review.sh")
	if err := os.WriteFile(sh, []byte(cleanReview), 0o600); err != nil {
		t.Fatal(err)
	}
	path := two.dep.Projects[name].Profile
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	const old = `command  = ["agent-loop-claude", "review"]`
	if !strings.Contains(string(b), old) {
		t.Fatal("the profile has no review command to replace")
	}
	text := strings.Replace(string(b), old, fmt.Sprintf("command = [\"/bin/sh\", %q]\nrunner = \"local-unsandboxed\"", sh), 1)
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}

	srv := two.stubs[name]
	push := func(login, token, branch, sha string) error {
		d := &githubtest.Driver{BaseURL: srv.URL, Repo: "acme/" + name, Tokens: map[string]string{"1": token}}
		srv.SetNextSHA(sha)
		_, err := d.PushFiles(ports.Actor{ID: "1", Login: login}, branch, map[string]string{"change.txt": sha})
		return err
	}
	owner := srv.AddUser(1001, "owner", "User")
	main, err := exec.Command("git", "-C", two.remotes[name], "rev-parse", "main").Output()
	if err != nil {
		t.Fatal(err)
	}
	if err := push("owner", owner.Token, "main", strings.TrimSpace(string(main))); err != nil {
		t.Fatal(err)
	}
	app := int64(10 * (slices.Index(twoNames, name) + 1)) // the coder's; newTwoRepos numbers them
	srv.AddRequiredRulesets("agent/", "main", app, app+2)
	srv.SetPermission(owner, "admin")
	bot := func(i int64) ports.Actor {
		return ports.Actor{ID: strconv.FormatInt(9000+app+i, 10), Kind: ports.ActorBot}
	}
	if err := recordOwnerRulesets(context.Background(), srv.URL, "acme/"+name, owner.Token, name, two.db, githubSetup{
		Identities: github.Identities{Coder: bot(0), Reviewer: bot(1), Loop: bot(2)},
		Apps:       github.AppIDs{Coder: app, Reviewer: app + 1, Loop: app + 2}}); err != nil {
		t.Fatal(err)
	}
	pushes := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("project") != name {
			http.Error(w, "not this project", http.StatusForbidden)
			return
		}
		if err := push("coder", strings.TrimPrefix(r.Header.Get("Authorization"), "token "), q.Get("branch"), q.Get("sha")); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
		}
	}))
	t.Cleanup(pushes.Close)
	if err := os.WriteFile(filepath.Join(two.dir, "pushes"), []byte(pushes.URL), 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestLiveFR15AC5_AProjectWithNoKeyLeavesTheOtherRunning: gadgets' coder key is
// missing. The worker serves widgets, whose item runs to its merge, and the
// board names the host and the reason on gadgets' line. Nothing of gadgets
// runs, so none of its attempts is used.
func TestLiveFR15AC5_AProjectWithNoKeyLeavesTheOtherRunning(t *testing.T) {
	if os.Getenv("AGENT_LOOP_LIVE") != "1" {
		t.Skip("live Temporal tests run only with AGENT_LOOP_LIVE=1")
	}
	two := newTwoRepos(t, pushedChange)
	two.mergeable(t, "widgets")
	two.ready(t)
	dropSecret(t, two, "github-app/gadgets/coder/private_key")
	serverOut, workerOut := two.start(t)
	board := func() string {
		_, out, errs := cli(t, "board", "--config", two.cfg)
		return out + errs
	}
	eventually(t, "widgets' item merges", 2*time.Minute, func() bool {
		return slices.ContainsFunc(two.stubs["widgets"].Requests(), func(r githubtest.Request) bool {
			return r.Method == "PUT" && strings.HasSuffix(r.Path, "/merge") && r.Status == http.StatusOK
		})
	}, func() string { return fmt.Sprintf("server: %s\nworker: %s\nboard: %s", serverOut, workerOut, board()) })
	got := board()
	if !strings.Contains(got, "not loaded on host mac: coder token: ") || !strings.Contains(got, "github-app/gadgets/coder/private_key") || !strings.Contains(got, "no healthy host has loaded the project") {
		t.Errorf("board:\n%s\nwant gadgets not loaded on mac, for its coder key", got)
	}
	if !strings.Contains(workerOut.String(), "agent-loop worker: project gadgets not loaded: ") || !strings.Contains(workerOut.String(), "agent-loop worker mac: project widgets, ") {
		t.Errorf("the worker printed %s", workerOut)
	}
	if runs, err := two.db.Runs(context.Background(), "gadgets", "2"); err != nil || len(runs) != 0 {
		t.Errorf("gadgets' runs %+v, %v; want none", runs, err)
	}
	if runs, err := two.db.Runs(context.Background(), "widgets", "2"); err != nil || len(runs) != 2 || runs[0].Result != "done" || runs[1].Result != "done" {
		t.Errorf("widgets' runs %+v, %v; want an implement and a review, both done", runs, err)
	}
	// The worker asked for the loop's token before it found the coder's key
	// missing, and revoked it.
	live := 0
	for _, r := range two.stubs["gadgets"].Requests() {
		switch {
		case r.Login == "owner", strings.HasSuffix(r.Path, "/installation"):
		case strings.HasSuffix(r.Path, "/access_tokens"):
			live++
		case r.Method == "DELETE" && r.Path == "/installation/token":
			live--
		default:
			t.Errorf("gadgets' repository was called: %s %s by %q", r.Method, r.Path, r.Login)
		}
	}
	if live != 0 {
		t.Errorf("%d tokens of the skipped project weren't revoked", live)
	}
}
