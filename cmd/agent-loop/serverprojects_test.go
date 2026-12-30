package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/internal/api"
	"github.com/mayusuk/agent-loop/internal/profile"
	"github.com/mayusuk/agent-loop/internal/projection"
	"github.com/mayusuk/agent-loop/internal/secrets"
	"github.com/mayusuk/agent-loop/internal/workflows"
)

// These tests call serveProjects, up to the first thing it needs Temporal
// for, and the steps it is made of.

// loadServer loads dep's projects as server start does.
func loadServer(t *testing.T, dep *profile.Deployment, clockOffset time.Duration) []serverProject {
	t.Helper()
	b, err := openBackend(dep.Secrets)
	if err != nil {
		t.Fatal(err)
	}
	projects, err := loadServerProjects(context.Background(), dep, b, clockOffset)
	if err != nil {
		t.Fatal(err)
	}
	return projects
}

// gadgets is a second project's profile: cleanProfile on its own
// repository, with another WIP.
var gadgets = "wip = 4\n" + strings.ReplaceAll(cleanProfile, "acme/widgets", "acme/gadgets")

// twoProjects is a deployment with the projects widgets and gadgets, loaded
// and started as server start does it, over fake workflows.
type twoProjects struct {
	*testProject
	dep      *profile.Deployment
	projects []serverProject
	c        *startClient
	wf       *fakeWorkflows
	db       *projection.DB
}

// newTwoProjects loads and starts both projects. running are the configs of
// the project workflows that already run, by workflow ID.
func newTwoProjects(t *testing.T, widgetsProfile, gadgetsProfile string, running map[string]workflows.ProjectConfig) *twoProjects {
	t.Helper()
	tp := newTestProject(t, widgetsProfile)
	path := filepath.Join(tp.dir, "gadgets.toml")
	if err := os.WriteFile(path, []byte(gadgetsProfile), 0o600); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(tp.cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tp.cfg, append(body, "\n[projects.gadgets]\nprofile = \""+path+"\"\n"...), 0o600); err != nil {
		t.Fatal(err)
	}
	dep, err := profile.LoadDeployment(tp.cfg)
	if err != nil {
		t.Fatal(err)
	}
	two := &twoProjects{testProject: tp, dep: dep, projects: loadServer(t, dep, 0), c: &startClient{running: running},
		wf: &fakeWorkflows{projects: map[string]workflows.ProjectView{}}}
	if err := startServerWorkflows(context.Background(), two.c, dep, two.projects); err != nil {
		t.Fatal(err)
	}
	// A project workflow that runs answers the board's query.
	for id := range two.c.running {
		name, _ := workflows.ProjectOfWorkflow(id)
		two.wf.projects[name] = workflows.ProjectView{}
	}
	if two.db, err = projection.Open(context.Background(), dep.Projection.Path); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { two.db.Close() })
	serveAPI(t, tp, serverService(dep, two.projects, two.wf, two.db, ""))
	return two
}

// projectSignals are the signals server start sent to project workflows.
func (two *twoProjects) projectSignals() []string {
	return slices.DeleteFunc(slices.Clone(two.c.signalled), func(s string) bool { return strings.HasPrefix(s, workflows.DeploymentID+" ") })
}

// serveAPI serves svc on a socket in a short temp directory and points tp's
// deployment config at it.
func serveAPI(t *testing.T, tp *testProject, svc *api.Service) {
	t.Helper()
	dir, err := os.MkdirTemp("", "al")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "api.sock")
	l, err := api.Listen(sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := api.NewServer(svc)
	go srv.Serve(l)
	t.Cleanup(srv.Stop)
	tp.useServer(t, sock)
}

// TestFR15AC1_ServerStartsEveryProjectWithItsOwnConfig: with two valid
// profiles, each project workflow is started with its own config, the
// deployment gets its limits once, and the board lists both projects.
func TestFR15AC1_ServerStartsEveryProjectWithItsOwnConfig(t *testing.T) {
	two := newTwoProjects(t, "wip = 2\n"+cleanProfile, gadgets, nil)
	want := []string{
		"deployment " + workflows.SignalLimits + " DeploymentWorkflow",
		"project/gadgets " + workflows.SignalConfig + " ProjectWorkflow",
		"project/widgets " + workflows.SignalConfig + " ProjectWorkflow",
	}
	if !slices.Equal(two.c.signalled, want) {
		t.Fatalf("signals %q, want %q", two.c.signalled, want)
	}
	for name, wip := range map[string]int{"widgets": 2, "gadgets": 4} {
		if got := two.c.running["project/"+name]; got.Name != name || got.Item.Project != name || got.Pick.WIP != wip {
			t.Errorf("project/%s runs with name %q, item project %q, wip %d; want its own, wip %d", name, got.Name, got.Item.Project, got.Pick.WIP, wip)
		}
	}
	servedByMac(t, two.db, "widgets", "gadgets")
	code, out, errs := cli(t, "board", "--config", two.cfg)
	if code != 0 || !strings.Contains(out, "Project gadgets\n") || !strings.Contains(out, "Project widgets\n") || strings.Contains(out, "not loaded") {
		t.Fatalf("board: exit %d, stderr %q\n%s\nwant both projects, loaded", code, errs, out)
	}
}

// TestFR15AC5_ServerSkipsAProjectItCantLoad: with one invalid profile, the
// other project starts and the server goes on answering; every problem of
// the invalid one is printed, and is on its board line first, before what
// else it waits on.
func TestFR15AC5_ServerSkipsAProjectItCantLoad(t *testing.T) {
	two := newTwoProjects(t, cleanProfile, "wip = 99\nmax_rounds = -1\n"+gadgets[len("wip = 4\n"):], nil)
	if want := []string{"project/widgets " + workflows.SignalConfig + " ProjectWorkflow"}; !slices.Equal(two.projectSignals(), want) {
		t.Fatalf("signals %q, want %q", two.projectSignals(), want)
	}
	if got := loadedNames(two.projects); !slices.Equal(got, []string{"widgets"}) {
		t.Fatalf("loaded %q, want widgets", got)
	}
	var errOut bytes.Buffer
	printSkipped(&errOut, two.projects)
	lines := strings.Split(strings.TrimSpace(errOut.String()), "\n")
	if len(lines) != 2 || !strings.Contains(lines[0], ": max_rounds: ") || !strings.Contains(lines[1], ": wip: ") {
		t.Fatalf("printed %q, want the max_rounds and wip problems, one a line", lines)
	}
	var probs []string
	for _, l := range lines {
		p, ok := strings.CutPrefix(l, "agent-loop server start: project gadgets not loaded: ")
		if !ok {
			t.Errorf("line %q doesn't name the project", l)
		}
		probs = append(probs, p)
	}
	servedByMac(t, two.db, "widgets")
	code, out, errs := cli(t, "board", "--config", two.cfg)
	if want := "Project gadgets: not loaded: " + strings.Join(probs, "; ") + "; no healthy host has loaded the project; state unknown: project gadgets isn't running\n"; code != 0 ||
		!strings.Contains(out, want) || !strings.Contains(out, "Project widgets\n") {
		t.Fatalf("board: exit %d, stderr %q\n%s\nwant widgets, and %q", code, errs, out, want)
	}
	if code, out, errs = cli(t, "project", "reload", "--config", two.cfg, "widgets"); code != 0 {
		t.Fatalf("reload of the loaded project: exit %d\n%s%s", code, out, errs)
	}
}

// TestFR15AC5_ServerLeavesASkippedProjectsWorkflowRunning: a skipped
// project whose workflow already runs is neither signalled nor stopped (the
// fake client panics on any other call): it keeps the config it had, and the
// board still shows its items (plan D5).
func TestFR15AC5_ServerLeavesASkippedProjectsWorkflowRunning(t *testing.T) {
	before := workflows.ProjectConfig{Name: "gadgets"}
	before.Pick.WIP = 3
	two := newTwoProjects(t, cleanProfile, "wip = 99\n"+cleanProfile, map[string]workflows.ProjectConfig{"project/gadgets": before})
	if want := []string{"project/widgets " + workflows.SignalConfig + " ProjectWorkflow"}; !slices.Equal(two.projectSignals(), want) {
		t.Fatalf("signals %q, want only %q", two.projectSignals(), want)
	}
	if want := []string{"project/widgets ProjectWorkflow"}; !slices.Equal(two.c.started, want) {
		t.Fatalf("started %q, want only %q", two.c.started, want)
	}
	if got := two.c.running["project/gadgets"].Pick.WIP; got != 3 {
		t.Fatalf("project/gadgets has wip %d, want the 3 it ran with", got)
	}
	onBoard(t, two.db, "gadgets", "42", time.Now(), projection.ItemRow{State: "in_review", NextAction: "review"})
	code, out, errs := cli(t, "board", "--config", two.cfg, "gadgets")
	if code != 0 || !strings.Contains(out, "Project gadgets: not loaded: ") || strings.Contains(out, "project gadgets isn't running") || !strings.Contains(out, "42") {
		t.Fatalf("board: exit %d, stderr %q\n%s\nwant the error and item 42", code, errs, out)
	}
}

// TestFR15AC5_ServerExitsWhenNoProjectLoads: with no valid profile, the
// server prints every problem of every project and exits 1, before it opens
// anything.
func TestFR15AC5_ServerExitsWhenNoProjectLoads(t *testing.T) {
	cfg := writeDeployment(t, map[string]string{"a": "wip = 99\nmax_rounds = -1\n" + cleanProfile, "b": "wip = \n"})
	dep, err := profile.LoadDeployment(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	if code := serveProjects(context.Background(), dep, 0, &out, &errOut); code != 1 {
		t.Fatalf("exit %d, want 1", code)
	}
	lines := strings.Split(strings.TrimSpace(errOut.String()), "\n")
	const pre = "agent-loop server start: "
	if len(lines) != 4 || !strings.HasPrefix(lines[0], pre+"project a not loaded: ") || !strings.HasPrefix(lines[1], pre+"project a not loaded: ") ||
		!strings.HasPrefix(lines[2], pre+"project b not loaded: ") || lines[3] != pre+"no registered project could be loaded" {
		t.Fatalf("stderr\n%s\nwant a's two problems, b's one, and that none loaded", errOut.String())
	}
	if _, err := os.Stat(dep.Projection.Path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the projection was opened: %v", err)
	}

	// The command itself, with its one project.
	cfg = writeDeployment(t, map[string]string{"a": "wip = 99\n" + cleanProfile})
	code, _, errs := cli(t, "server", "start", "--config", cfg)
	if code != 1 || !strings.Contains(errs, pre+"project a not loaded: ") || !strings.Contains(errs, "no registered project could be loaded") {
		t.Fatalf("server start: exit %d, stderr %q", code, errs)
	}
}

// TestFR15AC1_TwoProjectsAreNotRefused: server start and worker go on past
// loading two registered projects, up to the Temporal server they need.
func TestFR15AC1_TwoProjectsAreNotRefused(t *testing.T) {
	two := newTwoRepos(t, "")
	addConfig(t, two.cfg, "[temporal]\naddress = \"127.0.0.1:1\"\n[api]\nsocket = \""+filepath.Join(shortTemp(t), "api.sock")+"\"\n")
	for _, args := range [][]string{{"server", "start", "--config", two.cfg}, {"worker", "--capabilities", "agent", "--config", two.cfg}} {
		code, _, errs := cli(t, args...)
		if code != 1 || !strings.Contains(errs, "connecting to Temporal at 127.0.0.1:1") || strings.Contains(errs, "not loaded") || strings.Contains(errs, "registered") {
			t.Errorf("%v: exit %d, stderr %q, want only that Temporal isn't there", args, code, errs)
		}
	}
}

// addConfig adds text to a deployment config.
func addConfig(t *testing.T, cfg, text string) {
	t.Helper()
	b, err := os.ReadFile(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfg, append(b, text...), 0o600); err != nil {
		t.Fatal(err)
	}
}

// shortTemp is a temp directory whose path is short enough for a socket.
func shortTemp(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "al")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

// TestFR15AC2_CLIReloadOfOneProjectSendsNothingToTheOther: each project is
// reloaded from its own profile file, and only its own workflow gets a
// signal.
func TestFR15AC2_CLIReloadOfOneProjectSendsNothingToTheOther(t *testing.T) {
	two := newTwoProjects(t, cleanProfile, gadgets, nil)
	if err := os.WriteFile(filepath.Join(two.dir, "gadgets.toml"), []byte(strings.Replace(gadgets, "wip = 4", "wip = 5", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		project, out string
		wip          int
	}{
		{"widgets", "Reloaded project/widgets\nNo server setting changed.\n", two.c.running["project/widgets"].Pick.WIP},
		{"gadgets", "Reloaded project/gadgets\nServer settings applied: wip\n", 5},
	} {
		code, out, errs := cli(t, "project", "reload", "--config", two.cfg, tc.project)
		if code != 0 || out != tc.out {
			t.Fatalf("reload %s: exit %d, stderr %q, stdout %q, want %q", tc.project, code, errs, out, tc.out)
		}
		got := two.wf.take()
		if len(got) != 1 || got[0].ID != "project/"+tc.project || got[0].Name != workflows.SignalConfig {
			t.Fatalf("reload %s: signals %+v, want one config signal to its own workflow", tc.project, got)
		}
		if c := got[0].Arg.(workflows.ConfigSignal).Config; c.Name != tc.project || c.Pick.WIP != tc.wip {
			t.Errorf("reload %s sent the config of %s with wip %d, want its own with wip %d", tc.project, c.Name, c.Pick.WIP, tc.wip)
		}
	}
}

// TestFR15AC5_StaleKeychainItemsSkipOnlyTheirProject: on macOS a project
// whose Keychain items trust another build is skipped with the items and the
// fix, and the other project loads; a locked keychain, which belongs to no
// project, stops the server instead (TECHNICAL-SPEC §7.2 "Unattended
// commands").
func TestFR15AC5_StaleKeychainItemsSkipOnlyTheirProject(t *testing.T) {
	dep, err := profile.LoadDeployment(writeDeployment(t, map[string]string{
		"gadgets": strings.ReplaceAll(gadgets, "github-app/", "github-app/gadgets/"), "widgets": cleanProfile}))
	if err != nil {
		t.Fatal(err)
	}
	s := useTrustStore(t, stableSig, "github-app/gadgets/coder/private_key")
	projects := loadServer(t, dep, 0)
	if got := loadedNames(projects); !slices.Equal(got, []string{"widgets"}) {
		t.Fatalf("loaded %q, want widgets", got)
	}
	why := projects[0].apiProject(dep).NotLoaded
	if projects[0].name != "gadgets" || !strings.Contains(why, "github-app/gadgets/coder/private_key") || !strings.Contains(why, "agent-loop sign") {
		t.Fatalf("%s: %q, want gadgets with its stale item and the fix", projects[0].name, why)
	}
	// A check that fails for another reason skips its project too (work plan
	// #667 D4).
	s.stale, s.checkErr = nil, map[string]error{"github-app/gadgets/loop/app_id": errors.New("security: exit status 50")}
	projects = loadServer(t, dep, 0)
	if got := loadedNames(projects); !slices.Equal(got, []string{"widgets"}) || projects[0].apiProject(dep).NotLoaded != "security: exit status 50" {
		t.Fatalf("a failed check: loaded %q, gadgets %q; want widgets loaded and gadgets with the error", got, projects[0].apiProject(dep).NotLoaded)
	}
	s.locked = true
	if _, err := loadServerProjects(context.Background(), dep, s, 0); !errors.Is(err, errKeychainLocked) {
		t.Fatalf("a locked keychain: %v, want errKeychainLocked", err)
	}
}

// TestFR15AC5_ServerWarnsOnceOfAnAdHocBuild: server start warns once, not
// per project, when its build is signed ad hoc, and goes on to load the
// projects (TECHNICAL-SPEC §7.2 "Unattended commands", work plan #667 D4). A
// build with a stable signature gets no warning.
func TestFR15AC5_ServerWarnsOnceOfAnAdHocBuild(t *testing.T) {
	dep, err := profile.LoadDeployment(writeDeployment(t, map[string]string{"a": "wip = 99\n" + cleanProfile, "b": "wip = 99\n" + gadgets[len("wip = 4\n"):]}))
	if err != nil {
		t.Fatal(err)
	}
	const pre = "agent-loop server start: "
	for _, tc := range []struct {
		name string
		sig  secrets.CodeSignature
		want []string // the start of each line
	}{
		{"ad hoc", adHocSig, []string{pre + "warning: this agent-loop build isn't signed", pre + "project a not loaded: ", pre + "project b not loaded: ", pre + "no registered project"}},
		{"stable", stableSig, []string{pre + "project a not loaded: ", pre + "project b not loaded: ", pre + "no registered project"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			useTrustStore(t, tc.sig)
			var out, errOut bytes.Buffer
			code := serveProjects(context.Background(), dep, 0, &out, &errOut)
			lines := strings.Split(strings.TrimSpace(errOut.String()), "\n")
			if code != 1 || len(lines) != len(tc.want) {
				t.Fatalf("exit %d, stderr\n%s\nwant 1 and lines starting %q", code, errOut.String(), tc.want)
			}
			for i, w := range tc.want {
				if !strings.HasPrefix(lines[i], w) {
					t.Errorf("line %d is %q, want it to start %q", i+1, lines[i], w)
				}
			}
		})
	}
}

// TestFR15AC5_ALockedKeychainStillPrintsTheOtherProblems: a locked keychain
// stops the server, after it printed the problems of every project whose
// profile is invalid, before or after the one that met the lock, so the
// owner can fix all of it at once (TECHNICAL-SPEC §11 "Server start").
func TestFR15AC5_ALockedKeychainStillPrintsTheOtherProblems(t *testing.T) {
	dep, err := profile.LoadDeployment(writeDeployment(t, map[string]string{
		"a": "wip = 99\n" + cleanProfile, "b": cleanProfile, "c": "wip = \n"}))
	if err != nil {
		t.Fatal(err)
	}
	useTrustStore(t, stableSig).locked = true
	var out, errOut bytes.Buffer
	code := serveProjects(context.Background(), dep, 0, &out, &errOut)
	lines := strings.Split(strings.TrimSpace(errOut.String()), "\n")
	const pre = "agent-loop server start: "
	if code != 1 || len(lines) != 3 || !strings.HasPrefix(lines[0], pre+"project a not loaded: ") ||
		!strings.HasPrefix(lines[1], pre+"project c not loaded: ") || !strings.HasPrefix(lines[2], pre+"the keychain is locked") {
		t.Fatalf("exit %d, stderr\n%s\nwant a's and c's problems, then the locked keychain", code, errOut.String())
	}
}

// TestFR15AC5_ASkippedProjectKeepsItsKnownCapabilities: a project skipped
// for its Keychain items has a profile that loads, so the board judges its
// items' capable-host waits by it, as for a loaded project
// (TECHNICAL-SPEC §6.4, §10).
func TestFR15AC5_ASkippedProjectKeepsItsKnownCapabilities(t *testing.T) {
	dep, err := profile.LoadDeployment(writeDeployment(t, map[string]string{"widgets": xProfile}))
	if err != nil {
		t.Fatal(err)
	}
	useTrustStore(t, stableSig, "github-app/coder/app_id")
	p := loadServer(t, dep, 0)[0].apiProject(dep)
	if p.NotLoaded == "" || p.Reloader != nil {
		t.Fatalf("project %+v, want it skipped, with no reloader", p)
	}
	if got := p.Config.Item.StageCaps[contract.StageReview]; !slices.Contains(got, "x") {
		t.Errorf("review capabilities %q, want the profile's", got)
	}
}

// TestFR15AC5_NotLoadedHoldsNoPastedSecret: a secret pasted in place of its
// reference isn't in what the server prints or shows on the board
// (TECHNICAL-SPEC §10 "A project that isn't loaded").
func TestFR15AC5_NotLoadedHoldsNoPastedSecret(t *testing.T) {
	for _, coder := range []string{`"hunter2-value"`, `hunter2`} {
		dep, err := profile.LoadDeployment(writeDeployment(t, map[string]string{
			"a": strings.Replace(cleanProfile, `"secret://github-app/coder"`, coder, 1)}))
		if err != nil {
			t.Fatal(err)
		}
		projects := loadServer(t, dep, 0)
		var printed bytes.Buffer
		printSkipped(&printed, projects)
		for _, got := range []string{printed.String(), projects[0].apiProject(dep).NotLoaded} {
			if strings.Contains(got, "hunter2") || !strings.Contains(got, "identities.coder") {
				t.Errorf("coder = %s: %q, want the key and not the value", coder, got)
			}
		}
	}
}

// TestTECH10_ABadReferenceIsNamedByItsKeyOnly (#683): a secret pasted after
// secret:// passes the profile's schema, and is still not quoted by a worker
// that opens the identities or by a server that reads the gateway's token.
func TestTECH10_ABadReferenceIsNamedByItsKeyOnly(t *testing.T) {
	const pasted = `"secret://hunter2+x"`
	dep, err := profile.LoadDeployment(writeDeployment(t, map[string]string{
		"a": strings.Replace(cleanProfile, `"secret://github-app/coder"`, pasted, 1)}))
	if err != nil {
		t.Fatal(err)
	}
	p := loadServer(t, dep, 0)[0]
	if p.err != nil {
		t.Fatalf("the profile doesn't load: %v", p.err)
	}
	_, err = secrets.NewGitHubApps(nil, p.prof.Identities, nil)
	if err == nil || strings.Contains(err.Error(), "hunter2") || !strings.Contains(err.Error(), "identities.coder") {
		t.Errorf("a worker's reason %v, want the key and not the value", err)
	}

	cfg := writeDeployment(t, map[string]string{"a": cleanProfile})
	body, err := os.ReadFile(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfg, append(body, "[api.gateway]\nenabled = true\ntoken = "+pasted+"\n"...), 0o600); err != nil {
		t.Fatal(err)
	}
	if dep, err = profile.LoadDeployment(cfg); err != nil {
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	if code := serveProjects(context.Background(), dep, 0, &out, &errOut); code != 1 || strings.Contains(errOut.String(), "hunter2") || !strings.Contains(errOut.String(), "api.gateway.token") {
		t.Errorf("server start: exit %d, %q, want 1 with the key and not the value", code, errOut.String())
	}
}

// TestProjectsLabel: server start's start line names the projects that
// loaded, and no other (work plan #667 D3).
func TestProjectsLabel(t *testing.T) {
	a, b, c := serverProject{name: "a"}, serverProject{name: "b"}, serverProject{name: "c", err: errors.New("broken")}
	if got := projectsLabel(loadedNames([]serverProject{a, b, c})); got != "projects a, b" {
		t.Errorf("a and b loaded, c skipped: %q, want %q", got, "projects a, b")
	}
	if got := projectsLabel(loadedNames([]serverProject{a, c})); got != "project a" {
		t.Errorf("a loaded, c skipped: %q, want %q", got, "project a")
	}
}

// TestProblemLines: each problem is one line, whatever its text has (work
// plan #667 D3).
func TestProblemLines(t *testing.T) {
	err := &profile.Error{Problems: []profile.Problem{
		{File: "p.toml", Message: "bad TOML:\n  wip = \n      ^"}, {File: "p.toml", Key: "wip", Message: "out of range"},
	}}
	if got, want := problemLines(err), []string{"p.toml: bad TOML: wip = ^", "p.toml: wip: out of range"}; !slices.Equal(got, want) {
		t.Errorf("problems %q, want %q", got, want)
	}
	if got := problemLines(errors.New("one\n\ntwo")); !slices.Equal(got, []string{"one two"}) {
		t.Errorf("another error: %q", got)
	}
	if got := problemLines(nil); got != nil {
		t.Errorf("no error: %q", got)
	}
}
