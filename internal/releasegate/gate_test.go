package releasegate

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/mayusuk/agent-loop/internal/adapters/github/githubtest"
	"github.com/mayusuk/agent-loop/internal/ports"
)

type fakeApps struct {
	missing map[ports.Identity]bool
	perms   map[ports.Identity]map[string]string // replaces the all-admin default
	err     map[ports.Identity]error
}

func (f fakeApps) InstalledPermissions(_ context.Context, id ports.Identity, _ string) (map[string]string, error) {
	if f.missing[id] {
		return nil, ports.ErrNotFound
	}
	if f.err[id] != nil {
		return nil, f.err[id]
	}
	if p, ok := f.perms[id]; ok {
		return p, nil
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
	// The repositories are ones setup (or a past setup) already marked.
	for full, s := range servers {
		if err := (&Repo{API: s.URL, Full: full, Token: ownerToken(s)}).AddTopic(context.Background(), Topic); err != nil {
			t.Fatal(err)
		}
	}
	return r
}

// untag removes every topic from a repository, as one setup never marked.
func (r *rig) untag(full string, s *githubtest.Server) {
	r.t.Helper()
	if err := (&Repo{API: s.URL, Full: full, Token: ownerToken(s)}).call(context.Background(), "PUT", "/topics", map[string]any{"names": []string{}}, nil); err != nil {
		r.t.Fatal(err)
	}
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
		if !s.UpToDate() {
			t.Fatal("setup left strict (require branches up to date) off")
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
	// Main is moved forward to the seed's files, never forced back (#404),
	// and the tag follows it.
	if r.e2e.Branch("main") == seed || r.e2e.Tag(SeedTag) != r.e2e.Branch("main") || r.file(r.e2e, full, "main.go") != "package main\n" {
		t.Fatalf("main %s, tag %s, old seed %s", r.e2e.Branch("main"), r.e2e.Tag(SeedTag), seed)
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

func TestT3_ResetWithoutSeedTagFailsBeforeChangingAnything(t *testing.T) {
	r := newRig(t, testSeed)
	ctx := context.Background()
	full := "owner/agent-loop-e2e-project"
	e := r.g.Open(full)
	if err := e.AddTopic(ctx, Topic); err != nil {
		t.Fatal(err)
	}
	if err := e.SetRef(ctx, "heads/agent/1-a", r.e2e.Branch("main")); err != nil {
		t.Fatal(err)
	}
	if err := e.call(ctx, "POST", "/issues", map[string]any{"title": "open"}, nil); err != nil {
		t.Fatal(err)
	}
	_, err := r.g.Reset(ctx, full)
	if err == nil || !strings.Contains(err.Error(), "run setup first") {
		t.Fatalf("err = %v", err)
	}
	if open, _ := e.Items(ctx, "open"); len(open) != 1 || r.e2e.Branch("agent/1-a") == "" {
		t.Fatal("reset changed the repository before it found the seed tag missing")
	}
}

// setupAndOpenWork sets up, then leaves an open issue and an agent branch,
// the work a refused reset must not touch.
func (r *rig) leaveWork(full string, s *githubtest.Server) *Repo {
	r.t.Helper()
	ctx := context.Background()
	e := r.g.Open(full)
	if err := e.SetRef(ctx, "heads/agent/1-a", s.Branch("main")); err != nil {
		r.t.Fatal(err)
	}
	if err := e.call(ctx, "POST", "/issues", map[string]any{"title": "open"}, nil); err != nil {
		r.t.Fatal(err)
	}
	return e
}

func TestT3_ResetRefusesARepositoryWithoutTheTopicAndWritesNothing(t *testing.T) {
	r := newRig(t, testSeed)
	ctx := context.Background()
	if err := r.g.Setup(ctx); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		full string
		s    *githubtest.Server
	}{{"owner/agent-loop-e2e-project", r.e2e}, {"owner/agent-loop-sandbox", r.sandbox}} {
		e := r.leaveWork(c.full, c.s)
		// An owner removes the marker, as a repository setup never marked lacks it.
		if err := e.call(ctx, "PUT", "/topics", map[string]any{"names": []string{"other"}}, nil); err != nil {
			t.Fatal(err)
		}
		main := c.s.Branch("main")
		_, sha, _ := e.File(ctx, "README.md")
		if c.full == "owner/agent-loop-e2e-project" {
			_, sha, _ = e.File(ctx, "main.go")
			_ = e.PutFile(ctx, "main.go", "package merged\n", sha)
			main = c.s.Branch("main")
		}
		_ = sha
		_, err := r.g.Reset(ctx, c.full)
		if err == nil || !strings.Contains(err.Error(), "does not carry the topic "+Topic) {
			t.Fatalf("%s: err = %v", c.full, err)
		}
		if open, _ := e.Items(ctx, "open"); len(open) != 1 || c.s.Branch("agent/1-a") == "" || c.s.Branch("main") != main {
			t.Fatalf("%s: a refused reset wrote to the repository", c.full)
		}
	}
}

func TestT3_SetupMarksARepositoryItCreatesWithTheTopic(t *testing.T) {
	r := newRig(t, testSeed)
	r.untag("owner/agent-loop-sandbox", r.sandbox)
	r.untag("owner/agent-loop-e2e-project", r.e2e)
	r.sandbox.Fail("GET", `^/repos/owner/agent-loop-sandbox$`, 404, nil, `{"message":"Not Found"}`, 1)
	r.e2e.Fail("GET", `^/repos/owner/agent-loop-e2e-project$`, 404, nil, `{"message":"Not Found"}`, 1)
	if err := r.g.Setup(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(r.created) != 2 {
		t.Fatalf("created %v", r.created)
	}
	for _, s := range []*githubtest.Server{r.sandbox, r.e2e} {
		if got := s.Topics(); len(got) != 1 || got[0] != Topic {
			t.Fatalf("topics %v", got)
		}
	}
}

func TestR9_SetupRefusesAnExistingUntaggedRepositoryAndWritesNothing(t *testing.T) {
	r := newRig(t, testSeed)
	r.untag("owner/agent-loop-e2e-project", r.e2e)
	err := r.g.Setup(context.Background())
	if err == nil || !strings.Contains(err.Error(), "refusing to set up owner/agent-loop-e2e-project") || !strings.Contains(err.Error(), "--adopt") {
		t.Fatalf("err = %v", err)
	}
	if got := r.e2e.Topics(); len(got) != 0 {
		t.Fatalf("setup tagged the repository: %v", got)
	}
	if r.e2e.Tag(SeedTag) != "" || r.sandbox.Tag(SeedTag) != "" || len(r.inits) != 0 || len(r.created) != 0 {
		t.Fatal("a refused setup wrote to a repository")
	}
}

func TestR9_AdoptTagsExactlyTheNamedRepository(t *testing.T) {
	r := newRig(t, testSeed)
	r.untag("owner/agent-loop-e2e-project", r.e2e)
	r.g.Cfg.Adopt = "owner/agent-loop-e2e-project"
	if err := r.g.Setup(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := r.e2e.Topics(); len(got) != 1 || got[0] != Topic {
		t.Fatalf("topics %v", got)
	}
}

func TestR9_AdoptNamingAnotherRepositoryIsRefused(t *testing.T) {
	r := newRig(t, testSeed)
	r.untag("owner/agent-loop-e2e-project", r.e2e)
	// Adopting the sandbox (already tagged) does not cover the e2e project.
	r.g.Cfg.Adopt = "owner/agent-loop-sandbox"
	err := r.g.Setup(context.Background())
	if err == nil || !strings.Contains(err.Error(), "refusing to set up owner/agent-loop-e2e-project") || len(r.e2e.Topics()) != 0 {
		t.Fatalf("err = %v, topics %v", err, r.e2e.Topics())
	}
	// A name that is no gate repository is a config error.
	r.g.Cfg.Adopt = "owner/agent-loop"
	if err := r.g.Cfg.Validate(); err == nil || !strings.Contains(err.Error(), "--adopt") {
		t.Fatalf("Validate = %v", err)
	}
	if err := r.g.Setup(context.Background()); err == nil || len(r.e2e.Topics()) != 0 {
		t.Fatalf("err = %v", err)
	}
}

func TestR11_ConfigRefusesANonHTTPSAPIUnlessLoopback(t *testing.T) {
	for api, ok := range map[string]bool{
		"https://api.github.com": true, "http://127.0.0.1:8080": true, "http://localhost:9": true, "http://[::1]:9": true,
		"http://api.github.com": false, "http://10.0.0.1": false, "http://127.0.0.1.evil.com": false, "ftp://127.0.0.1": false, "api.github.com": false,
	} {
		c := Config{API: api, Owner: "o", Human: "h", Bot: "b"}.WithDefaults()
		if err := c.Validate(); (err == nil) != ok {
			t.Errorf("%s: Validate = %v, want ok=%v", api, err, ok)
		}
	}
}

func TestT3_ConfigRejectsBadAndRealRepositoryNames(t *testing.T) {
	base := Config{Owner: "o", Human: "h", Bot: "b"}
	for _, c := range []struct{ name, sandbox, e2e, owner string }{
		{"slash", "agent-loop-x/../../other/real", "", ""},
		{"dots", "agent-loop-..", "", ""},
		{"dot only", ".", "", ""},
		{"space", "agent-loop-a b", "", ""},
		{"query", "", "agent-loop-e2e?x=1", ""},
		{"owner slash", "", "", "o/x"},
		{"agent-loop itself", "agent-loop", "", ""},
		{"a real project", "", "my-real-project", ""},
	} {
		cfg := base
		cfg.Sandbox, cfg.E2E = c.sandbox, c.e2e
		if c.owner != "" {
			cfg.Owner = c.owner
		}
		if err := cfg.WithDefaults().Validate(); err == nil {
			t.Fatalf("%s: validated", c.name)
		}
	}
}

func TestT3_ResetRefusesAgentLoopItselfAndBadNamesWithoutCallingGitHub(t *testing.T) {
	r := newRig(t, testSeed) // Open fails the test if it is called for any repository outside the two
	for _, cfg := range []Config{
		{Owner: "owner", Sandbox: "agent-loop", Human: "h", Bot: "b"},
		{Owner: "owner", E2E: "agent-loop-e2e/../../x", Human: "h", Bot: "b"},
		{Owner: "../x", Human: "h", Bot: "b"},
	} {
		g := *r.g
		g.Cfg = cfg.WithDefaults()
		g.Open = func(full string) *Repo { t.Fatalf("opened %s", full); return nil }
		for _, full := range g.Cfg.Repos() {
			if _, err := g.Reset(context.Background(), full); err == nil || !strings.Contains(err.Error(), "refusing to reset") {
				t.Fatalf("%+v %s: err = %v", cfg, full, err)
			}
		}
		if _, err := g.Reset(context.Background(), "owner/agent-loop"); err == nil {
			t.Fatal("reset accepted owner/agent-loop")
		}
	}
}

func TestT3_ResetReseedsWhenTheSeedChanged(t *testing.T) {
	r := newRig(t, testSeed)
	ctx := context.Background()
	if err := r.g.Setup(ctx); err != nil {
		t.Fatal(err)
	}
	full := "owner/agent-loop-e2e-project"
	oldSeed := r.e2e.Tag(SeedTag)
	// The seed in this repository changes: a new file and an edited one.
	newSeed := fstest.MapFS{}
	for k, v := range testSeed {
		newSeed[k] = v
	}
	newSeed["main.go"] = &fstest.MapFile{Data: []byte("package main // v2\n")}
	newSeed["issue4.txt"] = &fstest.MapFile{Data: []byte("new\n")}
	r.g.Seed = newSeed
	res, err := r.g.Reset(ctx, full)
	if err != nil {
		t.Fatal(err)
	}
	if res.Reseeded != 2 {
		t.Fatalf("reseeded %d files", res.Reseeded)
	}
	if got := r.file(r.e2e, full, "main.go"); got != "package main // v2\n" {
		t.Fatalf("main.go = %q", got)
	}
	r.file(r.e2e, full, "issue4.txt")
	if r.e2e.Tag(SeedTag) == oldSeed || r.e2e.Tag(SeedTag) != r.e2e.Branch("main") {
		t.Fatal("the seed tag did not move to the re-pushed seed")
	}
	// A second reset finds the seed current and pushes nothing.
	tag := r.e2e.Tag(SeedTag)
	if res, err = r.g.Reset(ctx, full); err != nil || res.Reseeded != 0 || r.e2e.Tag(SeedTag) != tag {
		t.Fatalf("res %+v err %v", res, err)
	}
}

func TestT3_SetupRestoresMainToTheSeedBeforeRetagging(t *testing.T) {
	r := newRig(t, testSeed)
	ctx := context.Background()
	if err := r.g.Setup(ctx); err != nil {
		t.Fatal(err)
	}
	full := "owner/agent-loop-e2e-project"
	e := r.g.Open(full)
	seed := r.e2e.Tag(SeedTag)
	// A tier-4 run merged work: an edit and a file the seed doesn't have.
	_, sha, _ := e.File(ctx, "main.go")
	_ = e.PutFile(ctx, "main.go", "package merged\n", sha)
	_ = e.PutFile(ctx, "stats.go", "package main\n", "")
	if err := r.g.Setup(ctx); err != nil {
		t.Fatal(err)
	}
	if r.e2e.Tag(SeedTag) != r.e2e.Branch("main") || r.file(r.e2e, full, "main.go") != "package main\n" {
		t.Fatalf("seed %s, tag %s, main %s: setup moved the seed over merged work", seed, r.e2e.Tag(SeedTag), r.e2e.Branch("main"))
	}
	if _, _, err := e.File(ctx, "stats.go"); err == nil {
		t.Fatal("merged work survived setup")
	}
}

// Issue #404: GitHub refuses a force move of the protected main even to the
// owner, an admin with enforce_admins off, so reset never forces main: it
// commits the seed's files on top of it, which the owner may push under the
// base-branch ruleset (admin bypass) and classic protection (admins exempt).
func TestIssue404_ResetMovesMainAheadOfTheSeedForwardWithoutForce(t *testing.T) {
	r := newRig(t, testSeed)
	ctx := context.Background()
	if err := r.g.Setup(ctx); err != nil {
		t.Fatal(err)
	}
	r.e2e.AddRequiredRulesets("agent/", "main", 101, 102)
	full := "owner/agent-loop-e2e-project"
	e := r.g.Open(full)
	seed := r.e2e.Tag(SeedTag)
	// A tier-4 run merged work: main is ahead of the seed.
	_, sha, _ := e.File(ctx, "main.go")
	if err := e.PutFile(ctx, "main.go", "package merged\n", sha); err != nil {
		t.Fatal(err)
	}
	if err := e.PutFile(ctx, "stats.go", "package main\n", ""); err != nil {
		t.Fatal(err)
	}
	merged := r.e2e.Branch("main")
	human := &Repo{API: r.e2e.URL, Full: full, Token: "tok-human"}
	for who, repo := range map[string]*Repo{"the admin": e, "a non-admin": human} {
		if err := repo.SetRef(ctx, "heads/main", seed); err == nil {
			t.Fatalf("%s forced main", who)
		}
	}
	res, err := r.g.Reset(ctx, full)
	if err != nil || !res.MainReset {
		t.Fatalf("res %+v, err %v", res, err)
	}
	head := r.e2e.Branch("main")
	if head == merged || head == seed || r.e2e.Tag(SeedTag) != head {
		t.Fatalf("main %s (merged %s, seed %s), tag %s", head, merged, seed, r.e2e.Tag(SeedTag))
	}
	if r.file(r.e2e, full, "main.go") != "package main\n" {
		t.Fatal("main.go is not the seed's")
	}
	if _, _, err := e.File(ctx, "stats.go"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("merged work survived reset: %v", err)
	}
	// Main is at the seed now: a second reset changes nothing.
	if res, err := r.g.Reset(ctx, full); err != nil || res.MainReset || r.e2e.Branch("main") != head {
		t.Fatalf("second reset %+v, %v", res, err)
	}
}

// Issue #404 R2: when main is a different commit with the seed's files (a
// change undone by a later commit), reset makes no commit: only the tag moves
// to main, and main is not reported reset.
func TestIssue404_ResetWithTheSeedsFilesOnAnotherCommitMovesOnlyTheTag(t *testing.T) {
	r := newRig(t, testSeed)
	ctx := context.Background()
	if err := r.g.Setup(ctx); err != nil {
		t.Fatal(err)
	}
	full := "owner/agent-loop-e2e-project"
	e := r.g.Open(full)
	seed := r.e2e.Tag(SeedTag)
	orig, sha, _ := e.File(ctx, "main.go")
	if err := e.PutFile(ctx, "main.go", "package changed\n", sha); err != nil {
		t.Fatal(err)
	}
	_, sha, _ = e.File(ctx, "main.go")
	if err := e.PutFile(ctx, "main.go", orig, sha); err != nil {
		t.Fatal(err)
	}
	undone := r.e2e.Branch("main")
	if undone == seed {
		t.Fatal("main did not move")
	}
	res, err := r.g.Reset(ctx, full)
	if err != nil || res.MainReset {
		t.Fatalf("res %+v, err %v: want no main reset", res, err)
	}
	if got := r.e2e.Branch("main"); got != undone {
		t.Fatalf("main %s, want it left at %s (no new commit)", got, undone)
	}
	if got := r.e2e.Tag(SeedTag); got != undone {
		t.Fatalf("tag %s, want it moved to main %s (seed was %s)", got, undone, seed)
	}
}

// Only the owner, an admin, may move main past the base-branch ruleset.
func TestIssue404_ANonAdminCannotRestoreMain(t *testing.T) {
	r := newRig(t, testSeed)
	ctx := context.Background()
	if err := r.g.Setup(ctx); err != nil {
		t.Fatal(err)
	}
	r.e2e.AddRequiredRulesets("agent/", "main", 101, 102)
	full := "owner/agent-loop-e2e-project"
	e := r.g.Open(full)
	_, sha, _ := e.File(ctx, "main.go")
	_ = e.PutFile(ctx, "main.go", "package merged\n", sha)
	human := &Repo{API: r.e2e.URL, Full: full, Token: "tok-human"}
	if _, err := r.g.restoreMain(ctx, human); err == nil || !strings.Contains(err.Error(), "moving main") {
		t.Fatalf("a non-admin restored main: %v", err)
	}
}

func TestT3_SetupAppLacksAPermission(t *testing.T) {
	r := newRig(t, testSeed)
	r.apps.perms = map[ports.Identity]map[string]string{ports.IdentityCoder: {"contents": "read", "metadata": "read"}}
	err := r.g.Setup(context.Background())
	if err == nil || !strings.Contains(err.Error(), "the coder app on owner/agent-loop-sandbox lacks permissions") ||
		!strings.Contains(err.Error(), "contents:write") {
		t.Fatalf("err = %v", err)
	}
	if r.e2e.Tag(SeedTag) != "" || r.sandbox.Tag(SeedTag) != "" || len(r.inits) != 0 {
		t.Fatal("setup changed a repository after a failed permission check")
	}
	if !covers("write", "read") || covers("read", "write") || !covers("admin", "admin") || covers("", "read") {
		t.Fatal("covers ranks permission levels wrongly")
	}
}

func TestT3_SetupAppCheckErrorNamesTheAppAndRepository(t *testing.T) {
	r := newRig(t, testSeed)
	r.apps.err = map[ports.Identity]error{ports.IdentityLoop: errors.New("boom")}
	err := r.g.Setup(context.Background())
	if err == nil || !strings.Contains(err.Error(), "the loop app on owner/agent-loop-e2e-project: boom") {
		t.Fatalf("err = %v", err)
	}
	if r.e2e.Tag(SeedTag) != "" || len(r.inits) != 0 {
		t.Fatal("setup changed a repository after a failed check")
	}
}

func TestR12_SetupRerunAfterAppCheckAcceptsTheReposItCreated(t *testing.T) {
	r := newRig(t, testSeed)
	r.untag("owner/agent-loop-sandbox", r.sandbox)
	r.untag("owner/agent-loop-e2e-project", r.e2e)
	r.sandbox.Fail("GET", `^/repos/owner/agent-loop-sandbox$`, 404, nil, `{"message":"Not Found"}`, 1)
	r.e2e.Fail("GET", `^/repos/owner/agent-loop-e2e-project$`, 404, nil, `{"message":"Not Found"}`, 1)
	r.apps.missing[ports.IdentityReviewer] = true
	if err := r.g.Setup(context.Background()); err == nil {
		t.Fatal("first setup passed without the app")
	}
	if len(r.created) != 2 || len(r.inits) != 0 {
		t.Fatalf("created %v, inits %v", r.created, r.inits)
	}
	r.apps.missing[ports.IdentityReviewer] = false
	if err := r.g.Setup(context.Background()); err != nil {
		t.Fatalf("rerun after installing the apps: %v", err)
	}
	if len(r.created) != 2 || len(r.inits) != 2 {
		t.Fatalf("created %v, inits %v", r.created, r.inits)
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

// Issue #330: a failed conformance case leaves protection and rulesets
// changed, and its helper branches behind. Reset puts them back.
func TestT3_ResetRestoresProtectionRepairsRulesetsAndDeletesConformanceBranches(t *testing.T) {
	for _, full := range []string{"owner/agent-loop-sandbox", "owner/agent-loop-e2e-project"} {
		t.Run(full, func(t *testing.T) {
			r := newRig(t, testSeed)
			ctx := context.Background()
			if err := r.g.Setup(ctx); err != nil {
				t.Fatal(err)
			}
			r.inits = nil
			s, e := r.sandbox, r.g.Open(full)
			if strings.HasSuffix(full, "e2e-project") {
				s = r.e2e
			}
			// What a failed run leaves: classic protection that applies to
			// admins and no checks, and the conformance helper branches.
			if err := e.call(ctx, "PUT", "/branches/main/protection", map[string]any{
				"required_status_checks": nil, "enforce_admins": true,
				"required_pull_request_reviews": map[string]any{"required_approving_review_count": 1}, "restrictions": nil,
			}, nil); err != nil {
				t.Fatal(err)
			}
			// C14's leftover, set the way C14 sets it.
			if err := e.call(ctx, "PATCH", "/branches/main/protection/required_pull_request_reviews",
				map[string]any{"required_approving_review_count": 1}, nil); err != nil {
				t.Fatal(err)
			}
			if s.RequiredApprovals() != 1 {
				t.Fatal("the leftover approvals were not set")
			}
			for _, b := range ConformanceBranches {
				if err := e.SetRef(ctx, "heads/"+b, s.Branch("main")); err != nil {
					t.Fatal(err)
				}
			}
			res, err := r.g.Reset(ctx, full)
			if err != nil {
				t.Fatal(err)
			}
			if checks, enforce := s.ClassicChecks(); len(checks) != 1 || checks[0] != CIStatus || enforce {
				t.Fatalf("protection after reset: checks %v, enforce admins %v", checks, enforce)
			}
			if !s.UpToDate() {
				t.Fatal("reset left strict (require branches up to date) off (issue #371)")
			}
			if n := s.RequiredApprovals(); n != 0 {
				t.Fatalf("required approvals after reset: %d, want 0", n)
			}
			if !res.Protected || !res.Repaired || !slices.Equal(r.inits, []string{full}) {
				t.Fatalf("result %+v, init runs %v: the rulesets were not repaired", res, r.inits)
			}
			for _, b := range ConformanceBranches {
				if s.Branch(b) != "" {
					t.Fatalf("branch %s is still there", b)
				}
			}
			if res.Branches != 2 {
				t.Fatalf("deleted %d branches, want the 2 helper ones", res.Branches)
			}
		})
	}
}

func TestT3_ResetAllResetsEveryRepositoryAndReportsEach(t *testing.T) {
	r := newRig(t, testSeed)
	ctx := context.Background()
	if err := r.g.Setup(ctx); err != nil {
		t.Fatal(err)
	}
	r.inits = nil
	// A leaked open PR from a fork-style branch and an owner branch.
	human := r.sandbox.AddUser(2, "human", "User")
	r.sandbox.AddPull(human, "conformance-feature", "body")
	lines, err := r.g.ResetAll(ctx)
	if err != nil || len(lines) != 2 || !strings.HasPrefix(lines[0], "owner/agent-loop-sandbox: closed 1") {
		t.Fatalf("lines %q, err %v", lines, err)
	}
	if len(r.inits) != 2 {
		t.Fatalf("init ran %v", r.inits)
	}
	if open, _ := r.g.Open("owner/agent-loop-sandbox").Items(ctx, "open"); len(open) != 0 {
		t.Fatalf("open items: %v", open)
	}
}

// Issue #330 (review R3): ResetAll stops at the first failure and leaves the
// repositories after it alone.
func TestT3_ResetAllStopsAtTheFirstRepositoryThatFailsToRepair(t *testing.T) {
	r := newRig(t, testSeed)
	ctx := context.Background()
	if err := r.g.Setup(ctx); err != nil {
		t.Fatal(err)
	}
	human := r.e2e.AddUser(2, "human", "User")
	r.e2e.AddPull(human, "conformance-feature", "body")
	r.g.Init = func(_ context.Context, full string) error { return errors.New("init broke on " + full) }
	lines, err := r.g.ResetAll(ctx)
	if err == nil || !strings.Contains(err.Error(), "repairing the rulesets on owner/agent-loop-sandbox") {
		t.Fatalf("err %v", err)
	}
	if len(lines) != 0 {
		t.Fatalf("lines %q, want none", lines)
	}
	if open, _ := r.g.Open("owner/agent-loop-e2e-project").Items(ctx, "open"); len(open) != 1 {
		t.Fatalf("the second repository was reset: open items %v", open)
	}
}

// Issue #330 (review R3): a refused protection PUT fails the reset before it
// closes anything.
func TestT3_ResetFailsWhenProtectionCannotBeRestored(t *testing.T) {
	r := newRig(t, testSeed)
	ctx := context.Background()
	if err := r.g.Setup(ctx); err != nil {
		t.Fatal(err)
	}
	human := r.sandbox.AddUser(2, "human", "User")
	r.sandbox.AddPull(human, "conformance-feature", "body")
	r.sandbox.SetPermission(human, "read")
	open := r.g.Open
	r.g.Open = func(full string) *Repo { rp := open(full); rp.Token = "tok-human"; return rp }
	r.inits = nil
	_, err := r.g.Reset(ctx, "owner/agent-loop-sandbox")
	if err == nil || !strings.Contains(err.Error(), "restoring the protection of main on owner/agent-loop-sandbox") {
		t.Fatalf("err %v", err)
	}
	if len(r.inits) != 0 {
		t.Fatalf("init ran after the protection failed: %v", r.inits)
	}
	if items, _ := open("owner/agent-loop-sandbox").Items(ctx, "open"); len(items) != 1 {
		t.Fatalf("items were closed: %v", items)
	}
}
