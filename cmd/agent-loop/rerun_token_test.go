package main

import (
	"context"
	"errors"
	"maps"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mayusuk/agent-loop/internal/adapters/github"
	"github.com/mayusuk/agent-loop/internal/adapters/github/githubtest"
	"github.com/mayusuk/agent-loop/internal/ports"
	"github.com/mayusuk/agent-loop/internal/profile"
	"github.com/mayusuk/agent-loop/internal/secrets"
)

// grantStore issues tokens for the permissions an installation has.
type grantStore struct {
	granted map[string]string
	asked   []ports.Scope
}

func (g *grantStore) Token(_ context.Context, id ports.Identity, s ports.Scope) (ports.Token, error) {
	g.asked = append(g.asked, s)
	for k := range s.Permissions {
		if g.granted[k] == "" {
			return ports.Token{}, ports.ErrPermission
		}
	}
	return ports.NewToken("tok", id, s, time.Now().Add(time.Hour)), nil
}

func (g *grantStore) Revoke(context.Context, ports.Token) error { return nil }

// #581, INTEGRATION-SPEC §9.1: the rerun token is asked for only when it is
// used, carries actions: write and nothing else, and starts working once
// the owner grants the permission, with no restart.
func TestFR13AC4_RerunTokenIsLazyAndNarrow(t *testing.T) {
	ctx := context.Background()
	st := &grantStore{granted: map[string]string{}}
	run := secrets.NewRun(st)
	id, scope, err := secrets.ScopeFor(secrets.UseLoopRerun, "o/r")
	if err != nil {
		t.Fatal(err)
	}
	l := &lazyToken{run: run, id: id, scope: scope}
	if len(st.asked) != 0 {
		t.Fatal("asked for a token before its first use")
	}
	for range 2 {
		if _, err := l.Token(ctx); !errors.Is(err, ports.ErrPermission) {
			t.Fatalf("without the permission: %v", err)
		}
	}
	st.granted["actions"] = "write"
	for range 2 {
		if tok, err := l.Token(ctx); err != nil || tok.Identity != ports.IdentityLoop {
			t.Fatalf("after the grant: %+v, %v", tok, err)
		}
	}
	if len(st.asked) != 3 {
		t.Errorf("%d token requests, want 3: two refused, one kept", len(st.asked))
	}
	if !maps.Equal(st.asked[2].Permissions, map[string]string{"actions": "write"}) {
		t.Errorf("scope %+v", st.asked[2])
	}
}

// No other token of the worker, and no handler token, may rerun jobs.
func TestFR13AC4_OnlyTheRerunTokenHasActions(t *testing.T) {
	for _, u := range []secrets.Use{secrets.UseCoderPush, secrets.UseCoderRead, secrets.UseCoderWorker,
		secrets.UseReviewerRead, secrets.UseReviewerWorker, secrets.UseLoop} {
		if _, s, err := secrets.ScopeFor(u, "o/r"); err != nil || s.Permissions["actions"] != "" {
			t.Errorf("%s: %+v, %v", u, s, err)
		}
	}
	for _, stage := range []string{"implement", "address", "mint", "review"} {
		push, read, err := secrets.StageUses(stage)
		if err != nil || push == secrets.UseLoopRerun || read == secrets.UseLoopRerun {
			t.Errorf("%s: %s, %s, %v", stage, push, read, err)
		}
	}
}

// The worker's host reruns jobs with the rerun token, not the loop token.
func TestFR13AC4_WorkerHostRerunsWithTheRerunToken(t *testing.T) {
	ctx := context.Background()
	srv := githubtest.New("acme", "widgets")
	t.Cleanup(srv.Close)
	loop, rerun := srv.AddUser(9003, "widgets-loop[bot]", "Bot"), srv.AddUser(9004, "rerun[bot]", "Bot")
	srv.SetAppID(loop, 503)
	srv.SetInstallPermissions(503, map[string]string{"contents": "write"}) // no actions
	dep, err := profile.LoadDeployment(writeDeployment(t, map[string]string{"widgets": testProfile}))
	if err != nil {
		t.Fatal(err)
	}
	name, prof, err := onlyProject(dep)
	if err != nil {
		t.Fatal(err)
	}
	actor := func(id string) ports.Actor { return ports.Actor{ID: id, Login: "b" + id, Kind: ports.ActorBot} }
	setup := githubSetup{BaseURL: srv.URL, Now: srv.Now,
		Tokens:     map[ports.Identity]github.TokenSource{ports.IdentityLoop: github.StaticToken(loop.Token)},
		Identities: github.Identities{Coder: actor("1"), Reviewer: actor("2"), Loop: actor("3")}}
	author := srv.AddUser(1001, "owner", "User")
	srv.SetPermission(author, "admin")
	d := &githubtest.Driver{BaseURL: srv.URL, Repo: "acme/widgets", Owner: actor("1001"), Tokens: map[string]string{"1001": author.Token}}
	if _, err := d.Push(actor("1001"), "agent/1"); err != nil {
		t.Fatal(err)
	}
	ref, err := d.OpenChange(actor("1001"), "1", "agent/1")
	if err != nil {
		t.Fatal(err)
	}
	sha := srv.Branch("agent/1")
	run := srv.AddNeverStartedJobs(sha, "failure", "ci")
	job := strconv.FormatInt(run+1, 10) // the stub numbers a run's jobs after it
	for _, c := range []struct {
		src  github.TokenSource
		want error
	}{{nil, ports.ErrPermission}, {github.StaticToken(loop.Token), ports.ErrPermission}, {github.StaticToken(rerun.Token), nil}} {
		setup.Rerun = c.src
		gh, err := newGitHubAdapters(name, prof, nil, setup)
		if err != nil {
			t.Fatal(err)
		}
		if err := gh.Host.RerunGate(ctx, ref, job, "k"); !errors.Is(err, c.want) {
			t.Errorf("rerun token %v: %v, want %v", c.src, err, c.want)
		}
	}
	if n := srv.RerunsOf(run); n != 1 {
		t.Errorf("%d reruns, want 1", n)
	}
}

// init creates the loop app with actions: write, and for an app without it
// says what is missing, as a note: no warning, no drift.
func TestFR1AC5_InitNotesTheOptionalRerunPermission(t *testing.T) {
	e := newInitEnv(t)
	if code, out, _ := e.run(t, "", "--yes"); code != 0 {
		t.Fatalf("init: %d\n%s", code, out)
	}
	app := e.srv.AppBySlug("widgets-loop")
	if app.Permissions["actions"] != "write" || e.srv.AppBySlug("widgets-coder").Permissions["actions"] != "" {
		t.Fatalf("created with %v", app.Permissions)
	}
	delete(app.Permissions, "actions")
	code, out, errOut := e.run(t, "", "--check")
	if code != 0 || errOut != "" || !strings.Contains(out, "optional: the loop app has no actions: write") || !strings.Contains(out, "nothing to change") {
		t.Errorf("code %d\n%s\n%s", code, out, errOut)
	}
}
