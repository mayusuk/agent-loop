package main

import (
	"bytes"
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/mayusuk/agent-loop/internal/api"
	"github.com/mayusuk/agent-loop/internal/ports"
	"github.com/mayusuk/agent-loop/internal/workflows"
)

// Two projects can't share a repository (PRODUCT-SPEC FR-15 AC7, TECHNICAL-SPEC
// §6.4, §11, INTEGRATION-SPEC §12.2 step 1).

// onRepos is cleanProfile with another tracker and code host.
func onRepos(tracker, host string) string {
	p := strings.Replace(cleanProfile, "[tracker]\nrepo = \"acme/widgets\"", "[tracker]\nrepo = \""+tracker+"\"", 1)
	return strings.Replace(p, "[code_host]\nrepo = \"acme/widgets\"", "[code_host]\nrepo = \""+host+"\"", 1)
}

// clashing are the profiles of a second project, gadgets, that uses the
// repository of widgets, acme/widgets, and the name the clash is reported with.
var clashing = []struct{ name, prof, repo string }{
	{"the same repository", onRepos("acme/widgets", "acme/widgets"), "acme/widgets"},
	{"in another letter case", onRepos("ACME/Widgets", "ACME/Widgets"), "ACME/Widgets"},
	{"as tracker only", onRepos("Acme/widgets", "acme/gadgets"), "Acme/widgets"},
	{"as code host only", onRepos("acme/gadgets", "acme/WIDGETS"), "acme/WIDGETS"},
}

func bothUse(repo string) string {
	return "projects gadgets and widgets both use the repository " + repo + ", and two projects can't share one"
}

// TestFR15AC7_ServerStartAndWorkerRefuseASharedRepository: both exit 1, name both
// projects and what to do, and open nothing: no projection is made, and they
// don't get to Temporal.
func TestFR15AC7_ServerStartAndWorkerRefuseASharedRepository(t *testing.T) {
	for _, c := range clashing {
		t.Run(c.name, func(t *testing.T) {
			cfg := writeDeployment(t, map[string]string{"gadgets": c.prof, "widgets": cleanProfile})
			addConfig(t, cfg, "[temporal]\naddress = \"127.0.0.1:1\"\n[api]\nsocket = \""+filepath.Join(shortTemp(t), "api.sock")+"\"\n")
			// The project that comes second by name finds the clash.
			repo := "acme/widgets"
			for command, args := range map[string][]string{"server start": {"server", "start"}, "worker": {"worker", "--capabilities", "agent"}} {
				code, out, errs := cli(t, append(args, "--config", cfg)...)
				want := "agent-loop " + command + ": " + bothUse(repo) + ": " + sharedRepoFix + "\n"
				if code != 1 || out != "" || errs != want {
					t.Errorf("%s: exit %d, stdout %q\nstderr %q\nwant   %q", command, code, out, errs, want)
				}
			}
			if _, err := os.Stat(loadDep(t, cfg).Projection.Path); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("the projection was opened: %v", err)
			}
		})
	}
}

// TestFR15AC7_EverySharedRepositoryIsNamed: every pair has its line. A project
// whose profile can't be read isn't compared (#665 D10), and one project's own
// tracker and code host are no clash.
func TestFR15AC7_EverySharedRepositoryIsNamed(t *testing.T) {
	dep := loadDep(t, writeDeployment(t, map[string]string{
		"a": onRepos("acme/one", "acme/one"),
		"b": onRepos("acme/two", "acme/One"),
		"c": onRepos("acme/two", "acme/three"),
		"d": "wip = 99\n" + onRepos("acme/one", "acme/three"),
		"e": onRepos("acme/five", "acme/five"),
	}))
	var errOut bytes.Buffer
	if !refuseSharedRepos(dep, "worker", &errOut) {
		t.Error("not refused")
	}
	want := "agent-loop worker: projects a and b both use the repository acme/One, and two projects can't share one: " + sharedRepoFix + "\n" +
		"agent-loop worker: projects b and c both use the repository acme/two, and two projects can't share one: " + sharedRepoFix + "\n"
	if errOut.String() != want {
		t.Errorf("stderr\n%s\nwant\n%s", errOut.String(), want)
	}
	dep = loadDep(t, writeDeployment(t, map[string]string{"a": cleanProfile, "b": gadgets, "c": "wip = 99\n" + cleanProfile}))
	errOut.Reset()
	if refuseSharedRepos(dep, "worker", &errOut) || errOut.Len() != 0 {
		t.Errorf("refused %q, want nothing: c's profile can't be read", errOut.String())
	}
}

// TestFR15AC7_ReloadRefusesASharedRepository: a new project on the repository of
// one that runs is refused before its adapters are opened, a dry run says the
// same, and nothing is started or shown. project validate reports it too.
func TestFR15AC7_ReloadRefusesASharedRepository(t *testing.T) {
	for _, c := range clashing {
		t.Run(c.name, func(t *testing.T) {
			rp := newReloadProject(t, cleanProfile)
			rp.serve(t)
			rp.addGadgets(t, c.prof)
			opened, open := 0, openAdapters
			openAdapters = func(ctx context.Context, lp *localProject) (*projectAdapters, []ports.Problem, error) {
				opened++
				return open(ctx, lp)
			}
			problem := "error   repository_shared: " + bothUse(c.repo) + "\n        fix: " + sharedRepoFix + "\n"
			refused := problem + "gadgets: 1 error(s), 0 warning(s)\n"
			rp.reloadCLI(t, 1, refused, "gadgets's profile has errors; a reload would be refused", "--dry-run", "gadgets")
			rp.reloadCLI(t, 1, refused, "gadgets's profile has errors; the running config is unchanged", "gadgets")
			if b := rp.board(t); opened != 0 || len(rp.c.running) != 0 || strings.Contains(b, "gadgets") {
				t.Errorf("opened %d adapters, started %v; board:\n%s", opened, rp.c.running, b)
			}
			if code, out, errs := cli(t, "project", "validate", "--config", rp.cfg, "gadgets"); code != 1 || !strings.HasPrefix(out, problem) || errs != "" {
				t.Errorf("project validate: exit %d, stderr %q\n%s\nwant %q", code, errs, out, problem)
			}
		})
	}
}

// TestFR15AC7_ReloadRefusesARunningProjectThatMoved: a project that already runs
// and now names another one's repository keeps its config, and gets no signal.
// Once the other has moved away, the reload goes through.
func TestFR15AC7_ReloadRefusesARunningProjectThatMoved(t *testing.T) {
	two := newTwoProjects(t, cleanProfile, gadgets, nil)
	path := filepath.Join(two.dir, "gadgets.toml")
	if err := os.WriteFile(path, []byte("wip = 5\n"+onRepos("acme/gadgets", "ACME/widgets")), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, errs := cli(t, "project", "reload", "--config", two.cfg, "gadgets")
	if code != 1 || !strings.Contains(out, bothUse("ACME/widgets")) || !strings.Contains(errs, "the running config is unchanged") {
		t.Fatalf("exit %d, stderr %q\n%s\nwant a refusal that names both", code, errs, out)
	}
	if got := two.wf.take(); len(got) != 0 {
		t.Fatalf("signals %+v, want none", got)
	}
	if err := os.WriteFile(filepath.Join(two.dir, "repo", ".agent-loop.toml"), []byte(onRepos("acme/other", "acme/other")), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, out, errs := cli(t, "project", "reload", "--config", two.cfg, "gadgets"); code != 0 || !strings.Contains(out, "Server settings applied: wip\n") {
		t.Errorf("exit %d, stdout %q, stderr %q; want it reloaded", code, out, errs)
	}
}

// TestFR15AC7_InitRefusesASharedRepository: init stops in step 1 and names the
// project that has the repository. Nothing is written, here or on GitHub, and no
// app is made. --check says the same.
func TestFR15AC7_InitRefusesASharedRepository(t *testing.T) {
	const free, used = "acme/free", "acme/used"
	for _, c := range []struct {
		name  string
		other string // the registered project's profile
		mine  string // the checkout's own profile, if it has one
		repo  string // the repository named
	}{
		{"its tracker", onRepos("Acme/Widgets", free), "", "acme/widgets"},
		{"its code host", onRepos(free, "acme/WIDGETS"), "", "acme/widgets"},
		{"the profile's code host", onRepos(free, used), onRepos("acme/widgets", "Acme/Used"), "Acme/Used"},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newInitEnv(t)
			path := filepath.Join(e.home, "other.toml")
			files := map[string]string{path: c.other}
			if c.mine != "" {
				files[filepath.Join(e.repo, ".agent-loop.toml")] = c.mine
			}
			for p, text := range files {
				if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			addConfig(t, e.cfg, "[projects.other]\nprofile = \""+path+"\"\n")
			before, from := snapshot(t, e.dir), len(e.srv.Requests())
			for _, mode := range []string{"--check", "--yes"} {
				code, out, errs := e.run(t, "", mode)
				want := "agent-loop init: the repository " + c.repo + " is already used by project other (" + path + "), and two projects can't share one\n"
				if code != 1 || errs != want || strings.Contains(out, "2. Identities") {
					t.Errorf("%s: exit %d, stderr %q\nwant %q\n%s", mode, code, errs, want, out)
				}
			}
			if after := snapshot(t, e.dir); !maps.Equal(before, after) || len(writes(e.srv, from)) != 0 || len(e.browser.created) != 0 {
				t.Errorf("init wrote something: files %v, calls %q, apps %q", slices.Sorted(maps.Keys(after)), writes(e.srv, from), e.browser.created)
			}
		})
	}
}

// TestFR15AC7_InitKnowsItsOwnProject: a second run for the same project isn't a
// clash. The same checkout under another name is, and init names the name to
// use. So is a second checkout of the repository, also under the name that the
// first one has.
func TestFR15AC7_InitKnowsItsOwnProject(t *testing.T) {
	e := newInitEnv(t)
	addConfig(t, e.cfg, "[api]\nsocket = \""+filepath.Join(shortTemp(t), "api.sock")+"\"\n[projection]\npath = \""+filepath.Join(e.home, "projection.db")+"\"\n")
	for range 2 {
		if code, out, errs := e.run(t, "", "--yes"); code != 0 {
			t.Fatalf("exit %d, stderr %q\n%s", code, errs, out)
		}
	}
	prof := loadDep(t, e.cfg).Projects["widgets"].Profile
	want := "agent-loop init: the repository acme/widgets is already used by project widgets (" + prof + "), and two projects can't share one"
	if code, _, errs := e.run(t, "", "--yes", "--name", "again"); code != 1 || errs != want+": to set that project up again, run init with --name widgets\n" {
		t.Errorf("another name: exit %d, stderr %q", code, errs)
	}
	e.repo = t.TempDir()
	for _, name := range []string{"widgets", "again"} {
		if code, _, errs := e.run(t, "", "--yes", "--name", name); code != 1 || errs != want+"\n" {
			t.Errorf("a second checkout as %s: exit %d, stderr %q\nwant %q", name, code, errs, want)
		}
	}
	// The first checkout was moved: its profile can't be read, so it isn't
	// compared, and only the name is taken (#670 D7).
	if err := os.Remove(prof); err != nil {
		t.Fatal(err)
	}
	if code, _, errs := e.run(t, "", "--yes"); code != 1 || !strings.HasPrefix(errs, "agent-loop init: project \"widgets\" is already registered in "+e.cfg+" for "+prof) {
		t.Errorf("a moved checkout: exit %d, stderr %q", code, errs)
	}
	if d := loadDep(t, e.cfg); !slices.Equal(d.ProjectNames(), []string{"widgets"}) {
		t.Errorf("projects %q, want widgets alone", d.ProjectNames())
	}
}

// TestFR15AC7_ARunningWorkerDoesntOpenTheSecondProject: gadgets is registered on
// the repository of widgets, which the worker serves. The worker logs the clash
// once, also while no server has loaded gadgets. When its workflow runs the
// worker skips it, with the reason for the board, and takes no token. widgets
// keeps its queues. Once gadgets has a repository of its own it is opened.
func TestFR15AC7_ARunningWorkerDoesntOpenTheSecondProject(t *testing.T) {
	two := newTwoRepos(t, "")
	var own string
	editProfile(t, two, "gadgets", func(p string) string {
		own = p
		return strings.Replace(p, "[code_host]\nrepo = \"acme/gadgets\"", "[code_host]\nrepo = \"Acme/Widgets\"", 1)
	})
	two.register(t, "gadgets", false)
	l := newLiveTwo(t, two)
	ctx := context.Background()
	two.register(t, "gadgets", true)
	l.step(ctx)
	l.step(ctx)
	l.want(t, "before the server loads it", []string{"widgets"})
	line := "agent-loop worker: project gadgets not loaded: " + bothUse("Acme/Widgets") + ": " + sharedRepoFix +
		". This worker serves widgets on it: if you changed that profile since, restart the worker\n"
	if got := l.errOut.String(); got != line {
		t.Errorf("stderr %q\nwant   %q", got, line)
	}

	l.runs["gadgets"] = true
	l.step(ctx)
	l.step(ctx)
	l.want(t, "once its workflow runs", []string{"widgets"}, "gadgets")
	if r := l.loaded()["gadgets"].reason; !strings.HasPrefix(r, bothUse("Acme/Widgets")) {
		t.Errorf("reason %q, want the clash", r)
	}
	if calls := len(two.stubs["gadgets"].Requests()); two.tokens("gadgets") != 0 || strings.Contains(l.out.String(), "gadgets") {
		t.Errorf("%d calls for gadgets, stdout %q; want it never opened", calls, l.out)
	}

	// It is tried again as soon as its profile changes.
	two.dep = loadDep(t, two.cfg)
	editProfile(t, two, "gadgets", func(string) string { return own })
	l.step(ctx)
	l.want(t, "on its own repository", twoNames)
}

// TestFR15AC7_AClashThatComesBackIsLoggedAgain (review R1 of #697): the worker
// says a clash once for as long as it lasts, whether or not the project's
// workflow has started and Temporal answers. After the entry was removed, or the
// project had a repository of its own, the next clash is a new one.
func TestFR15AC7_AClashThatComesBackIsLoggedAgain(t *testing.T) {
	two := newTwoRepos(t, "")
	path := two.dep.Projects["gadgets"].Profile
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	own := string(b)
	shared := strings.ReplaceAll(own, "acme/gadgets", "acme/widgets")
	profile := func(text string) {
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	profile(shared)
	two.register(t, "gadgets", false)
	l := newLiveTwo(t, two)
	entry := func(on bool) { two.register(t, "gadgets", on) }
	for _, s := range []struct {
		when   string
		change func()
		lines  int
	}{
		{"it clashes", func() { entry(true) }, 1},
		{"Temporal doesn't answer", func() { l.runsErr = errors.New("temporal is down") }, 1},
		{"Temporal answers again", func() { l.runsErr = nil }, 1},
		{"its entry is removed", func() { entry(false) }, 1},
		{"its entry is back", func() { entry(true) }, 2},
		{"its workflow runs", func() { l.runs["gadgets"] = true }, 2},
		{"it is opened on its own repository", func() { profile(own) }, 2},
		{"it is closed", func() { entry(false) }, 2},
		{"it clashes again", func() { profile(shared); entry(true) }, 3},
	} {
		s.change()
		l.step(context.Background())
		l.step(context.Background())
		if n := strings.Count(l.errOut.String(), "project gadgets not loaded: "+bothUse("acme/widgets")); n != s.lines {
			t.Fatalf("%s: the clash was logged %d time(s), want %d\n%s", s.when, n, s.lines, l.errOut)
		}
	}
	l.want(t, "at the end", []string{"widgets"}, "gadgets")
	if strings.Contains(l.errOut.String(), "can't tell whether") {
		t.Errorf("stderr %q, want only the clash while there is one", l.errOut)
	}
}

// TestFR15AC7_AWorkerThatStopsSaysNothingOfANewProject: an answer that the stop
// cut off is no reason to log anything.
func TestFR15AC7_AWorkerThatStopsSaysNothingOfANewProject(t *testing.T) {
	two := newTwoRepos(t, "")
	editProfile(t, two, "gadgets", func(p string) string { return strings.ReplaceAll(p, "acme/gadgets", "acme/widgets") })
	two.register(t, "gadgets", false)
	l := newLiveTwo(t, two)
	two.register(t, "gadgets", true)
	ctx, cancel := context.WithCancel(context.Background())
	l.running = func(context.Context, string) (bool, error) { cancel(); return false, ctx.Err() }
	l.step(ctx)
	if got := l.errOut.String(); got != "" {
		t.Errorf("stderr %q, want nothing", got)
	}
}

// TestFR15AC7_AWorkerComparesWithWhatItServes: widgets' profile has moved to
// another repository, but the worker goes on with the one it opened, so it opens
// no other project there. After widgets is gone it does, in the same step.
func TestFR15AC7_AWorkerComparesWithWhatItServes(t *testing.T) {
	two := newTwoRepos(t, "")
	editProfile(t, two, "gadgets", func(p string) string {
		return strings.Replace(p, "[tracker]\nrepo = \"acme/gadgets\"", "[tracker]\nrepo = \"acme/widgets\"", 1)
	})
	two.register(t, "gadgets", false)
	l := newLiveTwo(t, two)
	editProfile(t, two, "widgets", func(p string) string { return strings.ReplaceAll(p, "acme/widgets", "acme/moved") })
	two.register(t, "gadgets", true)
	l.runs["gadgets"] = true
	l.step(context.Background())
	l.want(t, "while the worker serves widgets on it", []string{"widgets"}, "gadgets")
	two.register(t, "widgets", false)
	l.step(context.Background())
	l.want(t, "once widgets is gone", []string{"gadgets"})
}

// TestFR15AC7_AProfileChangedDuringTheStartOpensOneProject: when the clash comes
// after the worker's first check, the second project is skipped.
func TestFR15AC7_AProfileChangedDuringTheStartOpensOneProject(t *testing.T) {
	two := newTwoRepos(t, "")
	editProfile(t, two, "widgets", func(p string) string { return strings.ReplaceAll(p, "acme/widgets", "acme/gadgets") })
	_, projects := two.openTwo(t)
	if len(projects) != 2 || projects[0].err != nil || projects[1].err == nil || !strings.HasPrefix(projects[1].err.Error(), bothUse("acme/gadgets")) {
		t.Errorf("projects %+v, want gadgets opened and widgets skipped for the clash", projects)
	}
	if n := two.tokens("widgets"); n != 0 {
		t.Errorf("%d tokens of widgets, want none", n)
	}
}

// TestFR15AC6_InitSaysThatTheServerDroppedTheProject (INTEGRATION-SPEC §12.2 step
// 9, #665 D21, R9 of #693): the running server has another deployment config,
// which doesn't register the project, so its reload drops it. init prints the
// error and the reload command, and exits 1.
func TestFR15AC6_InitSaysThatTheServerDroppedTheProject(t *testing.T) {
	e := newInitEnv(t)
	svc, c := serveInit(t, e)
	svc.Reloader = reloaderFor(t, loadDep(t, writeDeployment(t, nil)), c, 0)
	svc.SetProject("widgets", api.Project{Config: workflows.ProjectConfig{Name: "widgets"}})
	code, out, _ := e.run(t, "", "--yes")
	i := strings.Index(out, "Dropped widgets: it isn't in the deployment config any more.\n")
	if want := "   error: the running server didn't load widgets: its deployment config doesn't register the project\n" +
		"   to load it later: agent-loop project reload widgets\n"; code != 1 || i < 0 || !strings.Contains(out[max(i, 0):], want) {
		t.Errorf("exit %d\n%s\nwant %q", code, out, want)
	}
	if strings.Contains(out, "start the server: ") || len(c.running) != 0 {
		t.Errorf("running %v\n%s\nwant nothing started, and no word to start a server", c.running, out)
	}
	if d := loadDep(t, e.cfg); !slices.Equal(d.ProjectNames(), []string{"widgets"}) {
		t.Errorf("projects %q, want widgets registered", d.ProjectNames())
	}
}
