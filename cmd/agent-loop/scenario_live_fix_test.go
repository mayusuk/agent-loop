package main

import (
	"context"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/mayusuk/agent-loop/internal/adapters/github"
	"github.com/mayusuk/agent-loop/internal/adapters/github/githubtest"
	"github.com/mayusuk/agent-loop/internal/ports"
	"github.com/mayusuk/agent-loop/internal/profile"
	"github.com/mayusuk/agent-loop/internal/projection"
)

// Issue #359: the live scenario's cleanup closed no item, because an open
// item's CloseReason is "open", not "". Escalated items kept their slots and
// the next step's items were never claimed.
func TestIssue359_StillOpenIsTrueForAnOpenItem(t *testing.T) {
	for r, want := range map[ports.CloseReason]bool{
		ports.CloseOpen: true, "": true, ports.CloseCompleted: false, ports.CloseNotDone: false,
	} {
		if got := stillOpen(r); got != want {
			t.Errorf("stillOpen(%q) = %v, want %v", r, got, want)
		}
	}
}

// Issue #359: the scenario's server reads a fresh projection (the gate gives
// each run its own state), where nobody has recorded the owner's read of the
// rulesets. The loop app can't see bypass lists, so every commit the coder
// pushes is untrusted (ruleset_changed) until the scenario records them.
func TestIssue359_ScenarioRecordsTheOwnersRulesetReadSoCoderCommitsAreTrusted(t *testing.T) {
	if got := coderPushCauses(t, plainAdapters); !strings.Contains(got, "ruleset_changed") {
		t.Fatalf("with no record of the owner's ruleset read: causes %q, want it to include ruleset_changed (the bug)", got)
	}
	record := func(ctx context.Context, apiBase, ownerToken, name string, prof *profile.Profile, db *projection.DB, setup githubSetup) (*githubAdapters, error) {
		gh, err := newGitHubAdapters(name, prof, db, setup)
		if err != nil {
			return nil, err
		}
		return gh, recordOwnerRulesets(ctx, apiBase, prof.CodeHost.Repo, ownerToken, name, db, setup)
	}
	if got := coderPushCauses(t, record); got != "" {
		t.Fatalf("after recordOwnerRulesets: causes %q, want none", got)
	}
}

// Issue #398: tier 4's real-delivery test built its adapters with
// newGitHubAdapters alone, so it never recorded the owner's read of the
// rulesets in the server's fresh projection, and every item escalated at
// merge with untrusted_commit (ruleset_changed). Both live harnesses now
// build them with liveGitHubAdapters, which records the read.
func TestIssue398_LiveHarnessAdaptersRecordTheOwnersRulesetReadSoCoderCommitsAreTrusted(t *testing.T) {
	if got := coderPushCauses(t, plainAdapters); !strings.Contains(got, "ruleset_changed") {
		t.Fatalf("tier 4's old setup: causes %q, want it to include ruleset_changed (the bug)", got)
	}
	if got := coderPushCauses(t, liveGitHubAdapters); got != "" {
		t.Fatalf("liveGitHubAdapters: causes %q, want none", got)
	}
}

// adaptersFunc builds a live harness's adapters on the server's projection.
type adaptersFunc func(ctx context.Context, apiBase, ownerToken, name string, prof *profile.Profile, db *projection.DB, setup githubSetup) (*githubAdapters, error)

// plainAdapters is how tier 4 built its adapters before #398: without
// recording the owner's ruleset read.
func plainAdapters(_ context.Context, _, _, name string, prof *profile.Profile, db *projection.DB, setup githubSetup) (*githubAdapters, error) {
	return newGitHubAdapters(name, prof, db, setup)
}

// coderPushCauses is the trust causes of a change whose one commit the coder
// pushed during its recorded run, on a fresh projection, read through the
// adapters open builds.
func coderPushCauses(t *testing.T, open adaptersFunc) string {
	t.Helper()
	ctx := context.Background()
	db, err := projection.Open(ctx, filepath.Join(t.TempDir(), "projection.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	srv := githubtest.New("acme", "widgets")
	t.Cleanup(srv.Close)
	const coderApp, reviewerApp, loopApp = 501, 502, 503
	owner := srv.AddUser(1001, "owner", "User")
	coder := srv.AddUser(9001, "widgets-coder[bot]", "Bot")
	reviewer := srv.AddUser(9002, "widgets-reviewer[bot]", "Bot")
	loop := srv.AddUser(9003, "widgets-loop[bot]", "Bot")
	for _, l := range github.DefaultLabels {
		srv.CreateLabel(l)
	}
	srv.SetPermission(owner, "admin")
	srv.SetPermission(reviewer, "read")
	srv.SetAppID(coder, coderApp)
	srv.SetAppID(reviewer, reviewerApp)
	srv.SetAppID(loop, loopApp)
	srv.AddRequiredRulesets("agent/", "main", coderApp, loopApp)
	actor := func(u *githubtest.User) ports.Actor {
		k := ports.ActorHuman
		if u.Type == "Bot" {
			k = ports.ActorBot
		}
		return ports.Actor{ID: strconv.FormatInt(u.ID, 10), Login: u.Login, Kind: k}
	}
	setup := githubSetup{
		BaseURL: srv.URL,
		Tokens: map[ports.Identity]github.TokenSource{
			ports.IdentityLoop: github.StaticToken(loop.Token), ports.IdentityCoder: github.StaticToken(coder.Token),
			ports.IdentityReviewer: github.StaticToken(reviewer.Token),
		},
		Identities: github.Identities{Coder: actor(coder), Reviewer: actor(reviewer), Loop: actor(loop)},
		Apps:       github.AppIDs{Coder: coderApp, Reviewer: reviewerApp, Loop: loopApp},
		Now:        srv.Now,
	}
	dep, err := profile.LoadDeployment(writeDeployment(t, map[string]string{"widgets": testProfile}))
	if err != nil {
		t.Fatal(err)
	}
	name, prof, err := onlyProject(dep)
	if err != nil {
		t.Fatal(err)
	}
	gh, err := open(ctx, srv.URL, owner.Token, name, prof, db, setup)
	if err != nil {
		t.Fatal(err)
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	d := &githubtest.Driver{BaseURL: srv.URL, Repo: "acme/widgets", Owner: actor(owner), Tokens: map[string]string{}}
	for _, u := range []*githubtest.User{owner, coder, reviewer, loop} {
		d.Tokens[actor(u).ID] = u.Token
	}
	// The host reads the feed once before the push, as the server's does.
	_, _, err = gh.Host.Changes(ctx, "")
	must(err)
	it, err := d.NewItem(actor(owner), "title", "body")
	must(err)
	branch := "agent/" + string(it)
	must(gh.Runs.Started(ctx, it, "run-1", srv.Now()))
	head, err := d.Push(actor(coder), branch)
	must(err)
	key := ports.IdemKey("open:" + branch)
	ch, err := gh.Host.OpenChange(ctx, ports.NewChange{Item: it, Branch: branch, Base: "main",
		Record: ports.Record{Type: ports.RecordChange, Key: key, Data: []byte(`{"type":"change","v":1,"key":"` + string(key) + `"}`)}}, ports.IdentityCoder, key)
	must(err)
	must(gh.Runs.Ended(ctx, it, "run-1", srv.Now(), head))
	r, err := gh.Host.Trust(ctx, ch)
	must(err)
	var out []string
	for _, c := range r.Causes {
		out = append(out, string(c))
	}
	return strings.Join(out, ",")
}

// Issue #359 part 3: after a step fails, the later steps fail at once.
func TestIssue359_AFailedStepFailsTheLaterStepsWithoutRunningThem(t *testing.T) {
	ran := map[string]bool{}
	var got []string
	run := func(name string, body func(*testing.T), notRun string) bool {
		if notRun != "" {
			got = append(got, name+": "+notRun)
			return false
		}
		ran[name] = true
		got = append(got, name+": ran")
		return name != "b"
	}
	step := func(n string) liveStep { return liveStep{n, func(*testing.T) {}} }
	runSteps(run, []liveStep{step("a"), step("b"), step("c"), step("d")})
	if ran["c"] || ran["d"] || !ran["a"] || !ran["b"] {
		t.Fatalf("ran %v", ran)
	}
	want := []string{"a: ran", "b: ran", "c: not run: b failed first, and the steps share the project's slots",
		"d: not run: b failed first, and the steps share the project's slots"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("got %q, want %q", got, want)
	}
}
