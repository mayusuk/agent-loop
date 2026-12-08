package releasegate

import (
	"context"
	"io/fs"
	"os"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/mayusuk/agent-loop/internal/adapters/github/githubtest"
	"github.com/mayusuk/agent-loop/internal/ports"
)

type fakeApps struct{ missing map[ports.Identity]bool }

func (f fakeApps) InstalledPermissions(_ context.Context, id ports.Identity, _ string) (map[string]string, error) {
	if f.missing[id] {
		return nil, ports.ErrNotFound
	}
	// Admin on everything: more than any app needs.
	perms := map[string]string{}
	for _, p := range []string{"contents", "pull_requests", "issues", "checks", "statuses", "metadata", "administration", "actions", "workflows"} {
		perms[p] = "admin"
	}
	return perms, nil
}

type rig struct {
	t            *testing.T
	g            *Gate
	sandbox, e2e *githubtest.Server
	inits        []string
	created      []string
	apps         fakeApps
}

func newRig(t *testing.T, seed fs.FS) *rig {
	t.Helper()
	r := &rig{t: t, apps: fakeApps{missing: map[ports.Identity]bool{}}}
	r.sandbox = githubtest.New("owner", "agent-loop-sandbox")
	r.e2e = githubtest.New("owner", "agent-loop-e2e-project")
	t.Cleanup(r.sandbox.Close)
	t.Cleanup(r.e2e.Close)
	servers := map[string]*githubtest.Server{"owner/agent-loop-sandbox": r.sandbox, "owner/agent-loop-e2e-project": r.e2e}
	for _, s := range servers {
		s.SetPermission(s.AddUser(1, "owner", "User"), "admin")
		s.SetToken(s.AddUser(2, "human", "User"), "tok-human")
		s.AddUser(3, "bot", "Bot")
	}
	r.g = &Gate{
		Cfg: Config{Owner: "owner", Human: "human", Bot: "bot"}.WithDefaults(),
		Open: func(full string) *Repo {
			s, ok := servers[full]
			if !ok {
				t.Fatalf("opened %s, which is not a gate repository", full)
			}
			return &Repo{API: s.URL, Full: full, Token: ownerToken(s)}
		},
		Apps:       &r.apps,
		Create:     func(_ context.Context, full string) error { r.created = append(r.created, full); return nil },
		Init:       func(_ context.Context, full string) error { r.inits = append(r.inits, full); return nil },
		Seed:       seed,
		OwnerLogin: "owner", OwnerID: "1",
	}
	return r
}

func ownerToken(s *githubtest.Server) string {
	// AddUser(1, "owner") gave the stub's token for that account.
	return s.AddUser(1, "owner", "User").Token
}

var testSeed = fstest.MapFS{
	"main.go":          {Data: []byte("package main\n")},
	".agent-loop.toml": {Data: []byte("[tracker]\nrepo    = \"mayusuk/agent-loop-e2e-project\"\n[identities]\nowners   = [{ login = \"mayusuk\", id = 18241114 }]\n")},
	".github/ci.yml":   {Data: []byte("name: ci\n")},
	"nested/dir/f.txt": {Data: []byte("x\n")},
}

func (r *rig) file(s *githubtest.Server, full, path string) string {
	r.t.Helper()
	c, _, err := (&Repo{API: s.URL, Full: full, Token: ownerToken(s)}).File(context.Background(), path)
	if err != nil {
		r.t.Fatalf("%s: %v", path, err)
	}
	return c
}

func TestT3_SetupEmptyThenIdempotent(t *testing.T) {
	r := newRig(t, testSeed)
	ctx := context.Background()
	if err := r.g.Setup(ctx); err != nil {
		t.Fatal(err)
	}
	head := r.e2e.Branch("main")
	if got := r.e2e.Tag(SeedTag); got != head || head == "" {
		t.Fatalf("seed tag %q, main %q", got, head)
	}
	if r.sandbox.Tag(SeedTag) != r.sandbox.Branch("main") {
		t.Fatal("sandbox is not tagged")
	}
	for _, p := range []string{"main.go", ".github/ci.yml", "nested/dir/f.txt"} {
		r.file(r.e2e, "owner/agent-loop-e2e-project", p)
	}
	prof := r.file(r.e2e, "owner/agent-loop-e2e-project", ".agent-loop.toml")
	if !strings.Contains(prof, `repo    = "owner/agent-loop-e2e-project"`) || !strings.Contains(prof, `login = "owner", id = 1`) {
		t.Fatalf("profile not rendered:\n%s", prof)
	}
	for _, s := range []*githubtest.Server{r.sandbox, r.e2e} {
		checks, enforce := s.ClassicChecks()
		if len(checks) != 1 || checks[0] != "ci" || enforce {
			t.Fatalf("protection: checks %v, enforce admins %v", checks, enforce)
		}
	}
	if len(r.inits) != 2 {
		t.Fatalf("init ran on %v", r.inits)
	}

	// A second run changes nothing: no new commit, same tag.
	sandboxHead := r.sandbox.Branch("main")
	if err := r.g.Setup(ctx); err != nil {
		t.Fatal(err)
	}
	if r.e2e.Branch("main") != head || r.sandbox.Branch("main") != sandboxHead || r.e2e.Tag(SeedTag) != head {
		t.Fatal("the second setup changed a repository")
	}
}

func TestT3_SetupExistingRepositoryRepairsDriftAndMovesTag(t *testing.T) {
	r := newRig(t, testSeed)
	ctx := context.Background()
	if err := r.g.Setup(ctx); err != nil {
		t.Fatal(err)
	}
	e := r.g.Open("owner/agent-loop-e2e-project")
	_, sha, _ := e.File(ctx, "main.go")
	if err := e.PutFile(ctx, "main.go", "package drifted\n", sha); err != nil {
		t.Fatal(err)
	}
	if err := r.g.Setup(ctx); err != nil {
		t.Fatal(err)
	}
	if got := r.file(r.e2e, "owner/agent-loop-e2e-project", "main.go"); got != "package main\n" {
		t.Fatalf("main.go = %q", got)
	}
	if r.e2e.Tag(SeedTag) != r.e2e.Branch("main") {
		t.Fatal("the seed tag was not moved to the repaired main")
	}
}

func TestT3_SetupCreatesAMissingRepository(t *testing.T) {
	r := newRig(t, testSeed)
	r.sandbox.Fail("GET", `^/repos/owner/agent-loop-sandbox$`, 404, nil, `{"message":"Not Found"}`, 1)
	if err := r.g.Setup(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(r.created) != 1 || r.created[0] != "owner/agent-loop-sandbox" {
		t.Fatalf("created %v", r.created)
	}
}

func TestT3_SetupMissingAppNamesTheAppAndChangesNothing(t *testing.T) {
	r := newRig(t, testSeed)
	r.apps.missing[ports.IdentityReviewer] = true
	err := r.g.Setup(context.Background())
	if err == nil || !strings.Contains(err.Error(), "reviewer app is not installed on owner/agent-loop-e2e-project") ||
		!strings.Contains(err.Error(), "reviewer app is not installed on owner/agent-loop-sandbox") {
		t.Fatalf("err = %v", err)
	}
	if r.e2e.Tag(SeedTag) != "" || len(r.inits) != 0 {
		t.Fatal("setup changed a repository after a failed check")
	}
}

func TestT3_SetupAccountAccess(t *testing.T) {
	r := newRig(t, testSeed)
	for _, s := range []*githubtest.Server{r.sandbox, r.e2e} {
		s.SetPermission(s.AddUser(2, "human", "User"), "read")
	}
	err := r.g.Setup(context.Background())
	if err == nil || !strings.Contains(err.Error(), "HUMAN account human needs write access to owner/agent-loop-e2e-project") {
		t.Fatalf("err = %v", err)
	}
	r = newRig(t, testSeed)
	r.g.Cfg.Bot = "nobody"
	err = r.g.Setup(context.Background())
	if err == nil || !strings.Contains(err.Error(), "BOT account nobody") {
		t.Fatalf("err = %v", err)
	}
}

func TestT3_ResetLeavesNoOpenItemsNoLoopBranchesAndMainAtSeed(t *testing.T) {
	r := newRig(t, testSeed)
	ctx := context.Background()
	if err := r.g.Setup(ctx); err != nil {
		t.Fatal(err)
	}
	full := "owner/agent-loop-e2e-project"
	e := r.g.Open(full)
	seed := r.e2e.Branch("main")
	// Work the loop leaves behind.
	for _, b := range []string{"agent/1-a", "agent/2-b", "feature/keep"} {
		if err := e.SetRef(ctx, "heads/"+b, seed); err != nil {
			t.Fatal(err)
		}
	}
	human := r.e2e.AddUser(2, "human", "User")
	pr := r.e2e.AddPull(human, "agent/1-a", "body")
	_ = pr
	for _, in := range []map[string]any{{"title": "open", "labels": []string{"ready"}}, {"title": "closed-with-label", "labels": []string{"in-progress", "keep-me"}}} {
		if err := e.call(ctx, "POST", "/issues", in, nil); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.Close(ctx, Item{Number: 2}); err != nil { // the second issue
		t.Fatal(err)
	}
	_, sha, _ := e.File(ctx, "main.go")
	if err := e.PutFile(ctx, "main.go", "package merged\n", sha); err != nil {
		t.Fatal(err)
	}

	res, err := r.g.Reset(ctx, full)
	if err != nil {
		t.Fatal(err)
	}
	if !res.MainReset || res.Branches != 2 {
		t.Fatalf("result %+v", res)
	}
	if open, _ := e.Items(ctx, "open"); len(open) != 0 {
		t.Fatalf("open items: %v", open)
	}
	if bs, _ := e.Branches(ctx, "agent/"); len(bs) != 0 {
		t.Fatalf("agent branches: %v", bs)
	}
	if r.e2e.Branch("feature/keep") == "" {
		t.Fatal("reset deleted a branch that isn't the loop's")
	}
	if r.e2e.Branch("main") != seed || r.e2e.Tag(SeedTag) != seed {
		t.Fatalf("main %s, seed %s", r.e2e.Branch("main"), seed)
	}
	closed, _ := e.Items(ctx, "closed")
	for _, it := range closed {
		for _, l := range it.Labels {
			if l == "ready" || l == "in-progress" {
				t.Fatalf("item %d still has loop label %s", it.Number, l)
			}
		}
	}
	found := false
	for _, it := range closed {
		for _, l := range it.Labels {
			found = found || l == "keep-me"
		}
	}
	if !found {
		t.Fatal("reset removed a label that isn't the loop's")
	}
}

func TestT3_ResetSandboxLeavesMainAlone(t *testing.T) {
	r := newRig(t, testSeed)
	ctx := context.Background()
	if err := r.g.Setup(ctx); err != nil {
		t.Fatal(err)
	}
	e := r.g.Open("owner/agent-loop-sandbox")
	_, sha, _ := e.File(ctx, "README.md")
	_ = e.PutFile(ctx, "README.md", "changed\n", sha)
	head := r.sandbox.Branch("main")
	res, err := r.g.Reset(ctx, "owner/agent-loop-sandbox")
	if err != nil || res.MainReset || r.sandbox.Branch("main") != head {
		t.Fatalf("res %+v err %v", res, err)
	}
}

func TestT3_ResetRefusesARepositoryNotInTheConfig(t *testing.T) {
	r := newRig(t, testSeed)
	for _, full := range []string{"owner/real-project", "other/agent-loop-e2e-project", "owner/agent-loop-e2e-project-2", ""} {
		_, err := r.g.Reset(context.Background(), full)
		if err == nil || !strings.Contains(err.Error(), "refusing to reset") {
			t.Fatalf("%q: err = %v", full, err)
		}
	}
	// Open would have failed the test had Reset touched a repository.
}

func TestT3_ResetWithoutSeedTagFails(t *testing.T) {
	r := newRig(t, testSeed)
	_, err := r.g.Reset(context.Background(), "owner/agent-loop-e2e-project")
	if err == nil || !strings.Contains(err.Error(), "run setup first") {
		t.Fatalf("err = %v", err)
	}
}

func TestT3_ConfigValidate(t *testing.T) {
	if err := (Config{Owner: "o", Human: "h", Bot: "b"}).WithDefaults().Validate(); err != nil {
		t.Fatal(err)
	}
	err := (Config{Sandbox: "x", E2E: "x"}).Validate()
	if err == nil || !strings.Contains(err.Error(), "owner") || !strings.Contains(err.Error(), "different") {
		t.Fatalf("err = %v", err)
	}
}

func TestT3_RealSeedSetsUp(t *testing.T) {
	seed := os.DirFS("../../testdata/e2e-project")
	r := newRig(t, seed)
	if err := r.g.Setup(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(r.file(r.e2e, "owner/agent-loop-e2e-project", ".agent-loop.toml"), `login = "owner", id = 1`) {
		t.Fatal("the real seed's profile was not rendered")
	}
}
