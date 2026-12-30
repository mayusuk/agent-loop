package main

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/mayusuk/agent-loop/internal/api"
	apiv1 "github.com/mayusuk/agent-loop/internal/api/v1"
	"github.com/mayusuk/agent-loop/internal/ports"
	"github.com/mayusuk/agent-loop/internal/profile"
	"github.com/mayusuk/agent-loop/internal/projection"
	"github.com/mayusuk/agent-loop/internal/workflows"
)

// Projects are added to and removed from a running server (PRODUCT-SPEC FR-15
// AC6, TECHNICAL-SPEC §11 "Project reload", "Project remove", INTEGRATION-SPEC
// §12.2 step 9).

// addGadgets registers the project gadgets by hand and returns its profile's
// path.
func (rp *reloadProject) addGadgets(t *testing.T, prof string) string {
	t.Helper()
	path := filepath.Join(rp.dir, "gadgets.toml")
	if err := os.WriteFile(path, []byte(prof), 0o600); err != nil {
		t.Fatal(err)
	}
	addConfig(t, rp.cfg, "\n[projects.gadgets]\nprofile = \""+path+"\"\n")
	return path
}

// reloadCLI runs project reload and checks its exit code and output.
func (rp *reloadProject) reloadCLI(t *testing.T, code int, stdout, stderr string, args ...string) {
	t.Helper()
	got, out, errs := cli(t, append([]string{"project", "reload", "--config", rp.cfg}, args...)...)
	if got != code || out != stdout || !strings.Contains(errs, stderr) || (stderr == "") != (errs == "") {
		t.Fatalf("project reload %q: exit %d, want %d\nstdout %q\nwant   %q\nstderr %q\nwant   %q", args, got, code, out, stdout, errs, stderr)
	}
}

func (rp *reloadProject) board(t *testing.T) string {
	t.Helper()
	code, out, errs := cli(t, "board", "--config", rp.cfg)
	if code != 0 {
		t.Fatalf("board: exit %d, %s", code, errs)
	}
	return out
}

const loadedGadgets = "Loaded gadgets and started project/gadgets. Running workers load it on their next heartbeat, within 15 seconds.\n"

// TestFR15AC6_ReloadLoadsAnEntryAddedByHand: a dry run says that a reload would
// load the project and starts nothing. The reload starts its workflow with its
// own config and the server's clock, and puts it on the board. After that it is
// a project like any other. The project that ran before gets no signal.
func TestFR15AC6_ReloadLoadsAnEntryAddedByHand(t *testing.T) {
	rp := newReloadProject(t, cleanProfile)
	rp.serve(t)
	path := rp.addGadgets(t, gadgets)
	rp.reloadCLI(t, 0, "The server doesn't run gadgets: a reload would load and start it.\nDry run: nothing was sent to gadgets.\n", "", "--dry-run", "gadgets")
	if b := rp.board(t); len(rp.c.running) != 0 || strings.Contains(b, "gadgets") {
		t.Fatalf("a dry run started %v; board:\n%s", rp.c.running, b)
	}
	rp.reloadCLI(t, 0, loadedGadgets, "", "gadgets")
	cfg, ok := rp.c.running["project/gadgets"]
	if !ok || len(rp.c.running) != 1 || cfg.Name != "gadgets" || cfg.Pick.WIP != 4 || cfg.ClockOffset != 90*time.Minute {
		t.Fatalf("running %+v, want gadgets with wip 4 and the server's clock", rp.c.running)
	}
	if b := rp.board(t); !strings.Contains(b, "Project gadgets") || !strings.Contains(b, "Project widgets") {
		t.Fatalf("board:\n%s\nwant both projects", b)
	}
	if err := os.WriteFile(path, []byte("merge_method = \"rebase\"\n"+strings.Replace(gadgets, "wip = 4", "wip = 5", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	rp.reloadCLI(t, 0, "Reloaded project/gadgets\nServer settings applied: wip\nWorker settings changed since the server loaded the project (they apply when the workers restart): merge_method\n", "", "gadgets")
	if got := rp.wf.take(); len(got) != 1 || got[0].ID != "project/gadgets" {
		t.Errorf("signals %+v, want one, to gadgets", got)
	}
}

// TestFR15AC6_ReloadLoadsASkippedProjectOnceItsProfileIsFixed: while the profile
// is broken a reload is refused and changes nothing.
func TestFR15AC6_ReloadLoadsASkippedProjectOnceItsProfileIsFixed(t *testing.T) {
	two := newTwoProjects(t, cleanProfile, "wip = 99\n"+cleanProfile, nil)
	code, out, errs := cli(t, "project", "reload", "--config", two.cfg, "gadgets")
	if code != 1 || !strings.Contains(out, "gadgets: 1 error(s)") || !strings.Contains(errs, "gadgets's profile has errors") {
		t.Fatalf("exit %d, stdout %q, stderr %q; want a refusal", code, out, errs)
	}
	if _, b, _ := cli(t, "board", "--config", two.cfg); !strings.Contains(b, "Project gadgets: not loaded: ") {
		t.Fatalf("board:\n%s\nwant gadgets still skipped", b)
	}
	if err := os.WriteFile(filepath.Join(two.dir, "gadgets.toml"), []byte(gadgets), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, out, errs := cli(t, "project", "reload", "--config", two.cfg, "gadgets"); code != 0 || out != loadedGadgets {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, out, errs)
	}
	if _, b, _ := cli(t, "board", "--config", two.cfg); strings.Contains(b, "not loaded: ") || two.c.running["project/gadgets"].Pick.WIP != 4 {
		t.Errorf("running %+v, board:\n%s\nwant gadgets loaded", two.c.running, b)
	}
}

// TestFR15AC6_ReloadDropsAnEntryDeletedByHand (#665 D5): the server stops no
// workflow, says which still run, and names the command that stops them. A
// second reload doesn't know the project.
func TestFR15AC6_ReloadDropsAnEntryDeletedByHand(t *testing.T) {
	rp := newReloadProject(t, cleanProfile)
	rp.serve(t)
	rp.addGadgets(t, gadgets)
	rp.reloadCLI(t, 0, loadedGadgets, "", "gadgets")
	rp.c.fakeTemporal.running = []string{"item/gadgets/1", "project/gadgets", "item/widgets/1", "project/widgets"}
	if err := unregisterProject(rp.cfg, "gadgets"); err != nil {
		t.Fatal(err)
	}
	still := "A reload stops no workflow, and these still run: project/gadgets, item/gadgets/1\n" +
		"Stop them with agent-loop project remove gadgets: until then they wait, and server start refuses to start.\n"
	rp.reloadCLI(t, 0, "gadgets isn't in the deployment config any more: a reload would drop it.\n"+still+"Dry run: nothing was sent to gadgets.\n", "", "--dry-run", "gadgets")
	if b := rp.board(t); !strings.Contains(b, "Project gadgets") {
		t.Fatalf("a dry run dropped gadgets:\n%s", b)
	}
	rp.reloadCLI(t, 0, "Dropped gadgets: it isn't in the deployment config any more.\n"+still, "", "gadgets")
	if b := rp.board(t); strings.Contains(b, "gadgets") || !strings.Contains(b, "Project widgets") || len(rp.c.terminated) != 0 {
		t.Fatalf("terminated %q, board:\n%s\nwant only gadgets gone, and nothing stopped", rp.c.terminated, b)
	}
	rp.reloadCLI(t, 1, "", `project "gadgets" isn't registered in the deployment config`, "gadgets")
}

// TestFR15AC6_ReloadWithAnUnreadableConfigChangesNothing: broken, missing, or
// without the server's Temporal to ask what still runs.
func TestFR15AC6_ReloadWithAnUnreadableConfigChangesNothing(t *testing.T) {
	rp := newReloadProject(t, cleanProfile)
	good, err := os.ReadFile(rp.cfg)
	if err != nil {
		t.Fatal(err)
	}
	for name, spoil := range map[string]func() error{
		"broken":  func() error { return os.WriteFile(rp.cfg, []byte("[projects\n"), 0o600) },
		"missing": func() error { return os.Remove(rp.cfg) },
	} {
		if err := spoil(); err != nil {
			t.Fatal(err)
		}
		for _, project := range []string{"widgets", "gadgets"} {
			_, err := rp.svc.ProjectReload(context.Background(), &apiv1.ProjectReloadRequest{Project: project})
			if status.Code(err) != codes.FailedPrecondition || !strings.Contains(err.Error(), "the deployment config can't be read") {
				t.Errorf("%s, reload %s: %v, want a refusal that names the config", name, project, err)
			}
		}
		if err := os.WriteFile(rp.cfg, good, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := unregisterProject(rp.cfg, "widgets"); err != nil {
		t.Fatal(err)
	}
	rp.c.listErr = context.DeadlineExceeded
	if _, err := rp.svc.ProjectReload(context.Background(), &apiv1.ProjectReloadRequest{Project: "widgets"}); err == nil {
		t.Error("a drop that can't tell what runs succeeded")
	}
	if b, err := rp.svc.Board(context.Background(), &apiv1.BoardRequest{}); err != nil || len(b.GetProjects()) != 1 || len(rp.wf.take())+len(rp.c.running) != 0 {
		t.Errorf("board %v, %v; want widgets as it was", b, err)
	}
}

// TestFR15AC6_ReloadReadsTheProfileAtTheEntrysPath (#665 D8): only the list of
// projects is read again, not the deployment's other settings.
func TestFR15AC6_ReloadReadsTheProfileAtTheEntrysPath(t *testing.T) {
	rp := newReloadProject(t, cleanProfile)
	b, err := os.ReadFile(rp.cfg)
	if err != nil {
		t.Fatal(err)
	}
	moved := filepath.Join(rp.dir, "moved.toml")
	if err := os.WriteFile(moved, []byte("wip = 7\n"+cleanProfile), 0o600); err != nil {
		t.Fatal(err)
	}
	text := strings.Replace(string(b), rp.profile, moved, 1)
	text = strings.Replace(text, "secrets.env", "no-such.env", 1)
	if err := os.WriteFile(rp.cfg, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	if r := rp.reload(t); r.GetRefused() || r.GetLoaded() || !slices.Equal(r.GetServerChanges(), []string{"wip"}) {
		t.Errorf("reply %v, want wip changed", r)
	}
	if d, err := withProjectsNow(loadDep(t, rp.cfg)); err != nil || d.Projects["widgets"].Profile != moved {
		t.Errorf("projects %+v, %v", d, err)
	}
	start := *loadDep(t, rp.cfg)
	start.Secrets.Path = "as at the start"
	if d, err := withProjectsNow(&start); err != nil || d.Secrets.Path != "as at the start" {
		t.Errorf("deployment %+v, %v; want the secrets as at the start", d, err)
	}
}

// TestFR15AC6_ReloadRefusesANewProjectWithStaleKeychainItems (TECHNICAL-SPEC
// §7.2 "Unattended commands"): before anything reads them, which would wait at a
// password prompt.
func TestFR15AC6_ReloadRefusesANewProjectWithStaleKeychainItems(t *testing.T) {
	rp := newReloadProject(t, cleanProfile)
	rp.addGadgets(t, gadgets)
	s := useTrustStore(t, stableSig, "github-app/coder/app_id")
	openAdapters = func(context.Context, *localProject) (*projectAdapters, []ports.Problem, error) {
		t.Error("the validation read the project's secrets")
		return nil, nil, nil
	}
	rp.svc.Reloader.(*serverReloader).backend = s
	r, err := rp.svc.ProjectReload(context.Background(), &apiv1.ProjectReloadRequest{Project: "gadgets"})
	if err != nil || !r.GetRefused() || len(r.GetProblems()) != 1 || !strings.Contains(r.GetProblems()[0].GetMessage(), "github-app/coder/app_id") || len(rp.c.running) != 0 {
		t.Errorf("reply %v, %v, running %v; want a refusal that names the item", r, err, rp.c.running)
	}
}

// TestFR15AC6_CLINamesTheHostsWithOlderSettings (#665 D22): on the first load, a
// reload and a dry run.
func TestFR15AC6_CLINamesTheHostsWithOlderSettings(t *testing.T) {
	rp := newReloadProject(t, cleanProfile)
	rp.serve(t)
	rp.addGadgets(t, gadgets)
	if err := recordHost(context.Background(), rp.db, "mac", []string{"agent"}, projectLoads{"gadgets": {settings: "older"}}, time.Now()); err != nil {
		t.Fatal(err)
	}
	const line = "The worker on mac runs gadgets with older settings: restart it.\n"
	rp.reloadCLI(t, 0, loadedGadgets+line, "", "gadgets")
	rp.reloadCLI(t, 0, "Reloaded project/gadgets\nNo server setting changed.\n"+line, "", "gadgets")
	rp.reloadCLI(t, 0, "No server setting would change.\n"+line+"Dry run: nothing was sent to gadgets.\n", "", "--dry-run", "gadgets")
	p, err := profile.LoadProfile(filepath.Join(rp.dir, "gadgets.toml"), loadDep(t, rp.cfg))
	if err != nil {
		t.Fatal(err)
	}
	if err := recordHost(context.Background(), rp.db, "mac", []string{"agent"}, projectLoads{"gadgets": {settings: projection.SettingsHash(workerSettings(p))}}, time.Now()); err != nil {
		t.Fatal(err)
	}
	rp.reloadCLI(t, 0, "Reloaded project/gadgets\nNo server setting changed.\n", "", "gadgets")
}

// removeWith runs project remove gadgets with the server's Temporal.
func (rp *reloadProject) removeWith(t *testing.T) (int, string, string) {
	t.Helper()
	old := dialWorkflows
	dialWorkflows = func(*profile.Deployment) (temporalWorkflows, func(), error) { return rp.c, func() {}, nil }
	defer func() { dialWorkflows = old }()
	return cli(t, "project", "remove", "--config", rp.cfg, "--yes", "gadgets")
}

// TestFR15AC6_ProjectRemoveDropsItFromARunningServer: the other project stays,
// with its workflows. A server that doesn't know the project any more has
// nothing to drop, and that counts as done (#665 D21).
func TestFR15AC6_ProjectRemoveDropsItFromARunningServer(t *testing.T) {
	rp := newReloadProject(t, cleanProfile)
	rp.serve(t)
	rp.addGadgets(t, gadgets)
	rp.reloadCLI(t, 0, loadedGadgets, "", "gadgets")
	rp.c.fakeTemporal.running = []string{"project/gadgets", "item/gadgets/1", "project/widgets", "item/widgets/1"}
	code, out, errs := rp.removeWith(t)
	if code != 0 || errs != "" || !strings.HasSuffix(out, "The server dropped gadgets. Workers close it on their next heartbeat, within 15 seconds.\n") {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, out, errs)
	}
	if b := rp.board(t); strings.Contains(b, "gadgets") || !strings.Contains(b, "Project widgets") {
		t.Errorf("board:\n%s\nwant only widgets", b)
	}
	if want := []string{"project/gadgets", "item/gadgets/1"}; !slices.Equal(rp.c.terminated, want) {
		t.Errorf("terminated %q, want %q", rp.c.terminated, want)
	}

	// Its workflows still ran after a deletion by hand and a reload.
	code, out, errs = rp.removeWith(t)
	if code != 0 || errs != "" || !strings.HasSuffix(out, "The server had already dropped gadgets.\n") {
		t.Errorf("a project the server doesn't know: exit %d, stdout %q, stderr %q", code, out, errs)
	}
}

// oldServer answers ProjectReload as a server that can't drop a project.
type oldServer struct {
	apiv1.UnimplementedAgentLoopServer
	reply *apiv1.ProjectReloadReply
	err   error
}

func (s oldServer) ProjectReload(context.Context, *apiv1.ProjectReloadRequest) (*apiv1.ProjectReloadReply, error) {
	return s.reply, s.err
}

// TestFR15AC6_ProjectRemoveSaysWhatAServerDidntDo (#665 D21): the workflows are
// stopped and the entry is gone, and the command says so, names the reload that
// finishes the removal, and exits 1.
func TestFR15AC6_ProjectRemoveSaysWhatAServerDidntDo(t *testing.T) {
	for name, tc := range map[string]struct {
		srv  oldServer
		want string
	}{
		"fails":          {oldServer{err: status.Error(codes.Internal, "temporal is down")}, "the server didn't drop gadgets: temporal is down\n"},
		"no such method": {oldServer{err: status.Error(codes.Unimplemented, "unknown method")}, "the server didn't drop gadgets: unknown method\n"},
		"0.6.0 reloads":  {oldServer{reply: &apiv1.ProjectReloadReply{WorkflowId: "project/gadgets"}}, "still runs it\n"},
		"0.6.0 refuses": {oldServer{reply: &apiv1.ProjectReloadReply{Refused: true, Problems: []*apiv1.ValidationProblem{{Severity: "error", Message: "no profile"}}}},
			"didn't drop gadgets: no profile\n"},
	} {
		t.Run(name, func(t *testing.T) {
			rp := newReloadProject(t, cleanProfile)
			rp.addGadgets(t, gadgets)
			sock := filepath.Join(shortTemp(t), "api.sock")
			l, err := api.Listen(sock)
			if err != nil {
				t.Fatal(err)
			}
			g := grpc.NewServer()
			apiv1.RegisterAgentLoopServer(g, tc.srv)
			go g.Serve(l)
			t.Cleanup(g.Stop)
			rp.useServer(t, sock)
			rp.c.fakeTemporal.running = []string{"project/gadgets", "project/widgets"}
			code, out, errs := rp.removeWith(t)
			if code != 1 || !strings.Contains(errs, tc.want) || !strings.Contains(errs, "run agent-loop project reload gadgets") || !strings.Contains(out, "Removed [projects.gadgets]") {
				t.Errorf("exit %d, stdout %q, stderr %q", code, out, errs)
			}
			if d := loadDep(t, rp.cfg); !slices.Equal(d.ProjectNames(), []string{"widgets"}) || !slices.Equal(rp.c.terminated, []string{"project/gadgets"}) {
				t.Errorf("projects %q, terminated %q", d.ProjectNames(), rp.c.terminated)
			}
		})
	}
}

// TestFR15AC6_AHalfDoneRemovalCanBeRepeated: a removal that failed while it
// stopped the workflows stops the rest when it runs again, and one whose server
// call failed is finished by project reload. The other project is never touched.
func TestFR15AC6_AHalfDoneRemovalCanBeRepeated(t *testing.T) {
	rp := newReloadProject(t, cleanProfile)
	rp.serve(t)
	rp.addGadgets(t, gadgets)
	rp.reloadCLI(t, 0, loadedGadgets, "", "gadgets")
	rp.c.fakeTemporal.running = []string{"project/gadgets", "item/gadgets/1", "project/widgets"}
	rp.c.terminateErr = map[string]error{"item/gadgets/1": context.DeadlineExceeded}
	if code, _, errs := rp.removeWith(t); code != 1 || !strings.Contains(errs, "stopping item/gadgets/1") {
		t.Fatalf("exit %d, stderr %q; want the failed stop", code, errs)
	}
	if d := loadDep(t, rp.cfg); len(d.Projects) != 2 {
		t.Fatalf("projects %q, want gadgets still registered", d.ProjectNames())
	}
	// The next one stops what is left, and then the server can't answer.
	rp.c.terminateErr, rp.c.fakeTemporal.running = nil, []string{"item/gadgets/1", "project/widgets"}
	reloader := rp.svc.Reloader
	rp.svc.Reloader = nil
	if code, _, errs := rp.removeWith(t); code != 1 || !strings.Contains(errs, "run agent-loop project reload gadgets") {
		t.Fatalf("exit %d, stderr %q; want the reload named", code, errs)
	}
	rp.svc.Reloader, rp.c.fakeTemporal.running = reloader, []string{"project/widgets"}
	if code, _, errs := rp.removeWith(t); code != 1 || !strings.Contains(errs, "nothing to remove") || !strings.Contains(errs, "agent-loop project reload gadgets drops it") {
		t.Fatalf("exit %d, stderr %q; want the reload named", code, errs)
	}
	rp.reloadCLI(t, 0, "Dropped gadgets: it isn't in the deployment config any more.\n", "", "gadgets")
	if want := []string{"project/gadgets", "item/gadgets/1"}; !slices.Equal(rp.c.terminated, want) {
		t.Errorf("terminated %q, want %q", rp.c.terminated, want)
	}
	if b := rp.board(t); strings.Contains(b, "gadgets") || !strings.Contains(b, "Project widgets") {
		t.Errorf("board:\n%s\nwant only widgets", b)
	}
}

// serveInit serves the API of a server that started with no project on the
// socket that e's deployment config names.
func serveInit(t *testing.T, e *initEnv) (*api.Service, *startClient) {
	t.Helper()
	sock := filepath.Join(shortTemp(t), "api.sock")
	addConfig(t, e.cfg, "[api]\nsocket = \""+sock+"\"\n[projection]\npath = \""+filepath.Join(e.home, "projection.db")+"\"\n")
	dep := loadDep(t, e.cfg)
	db, err := projection.Open(context.Background(), dep.Projection.Path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	c := &startClient{}
	svc := serverService(nil, reloaderFor(t, dep, c, 0), &fakeWorkflows{projects: map[string]workflows.ProjectView{}}, db, "")
	l, err := api.Listen(sock)
	if err != nil {
		t.Fatal(err)
	}
	g := api.NewServer(svc)
	go g.Serve(l)
	t.Cleanup(g.Stop)
	return svc, c
}

// TestFR15AC6_InitHasARunningServerLoadTheProject (INTEGRATION-SPEC §12.2 step
// 9): after the validation, so the labels and push rules exist before the first
// poll. A second run asks again, and a check never calls the server.
func TestFR15AC6_InitHasARunningServerLoadTheProject(t *testing.T) {
	e := newInitEnv(t)
	_, c := serveInit(t, e)
	if code, out, _ := e.run(t, "", "--check"); code != 1 || strings.Contains(out, "running server") {
		t.Fatalf("--check: exit %d\n%s", code, out)
	}
	code, out, errs := e.run(t, "", "--yes")
	if code != 0 || errs != "" {
		t.Fatalf("exit %d\n%s\n%s", code, out, errs)
	}
	valid, loaded := strings.Index(out, "widgets: 0 error(s)"), strings.Index(out, "Loaded widgets and started project/widgets.")
	if valid < 0 || loaded < valid || strings.Contains(out, "server start") || c.running["project/widgets"].Name != "widgets" {
		t.Errorf("running %+v, stdout\n%s\nwant widgets loaded after the validation", c.running, out)
	}
	if code, out, _ := e.run(t, "", "--yes"); code != 0 || !strings.Contains(out, "Reloaded project/widgets\n") {
		t.Errorf("a second run: exit %d\n%s", code, out)
	}
	if code, out, _ := e.run(t, "", "--check"); code != 0 || !strings.Contains(out, "nothing to change") || strings.Contains(out, "running server") {
		t.Errorf("--check after it: exit %d\n%s", code, out)
	}
}

// TestFR15AC6_InitNamesTheReloadWhenTheServerDidntLoadTheProject: declined,
// refused, or failed (#665 D21). What the earlier steps did stays.
func TestFR15AC6_InitNamesTheReloadWhenTheServerDidntLoadTheProject(t *testing.T) {
	const later = "to load it later: agent-loop project reload widgets"
	e := newInitEnv(t)
	svc, c := serveInit(t, e)
	c.failOn = "project/widgets"
	code, out, _ := e.run(t, "", "--yes")
	if code != 1 || !strings.Contains(out, "error: the running server didn't load widgets: starting project/widgets: temporal is down") || !strings.Contains(out, later) {
		t.Errorf("a failed start: exit %d\n%s", code, out)
	}
	if d := loadDep(t, e.cfg); !slices.Equal(d.ProjectNames(), []string{"widgets"}) {
		t.Errorf("projects %q, want widgets registered", d.ProjectNames())
	}
	c.failOn = ""
	code, out, _ = e.run(t, "n\n")
	if code != 1 || !strings.Contains(out, "have the running server load project widgets, with no restart\n   Load it? [y/N]") || !strings.Contains(out, later) || len(c.running) != 0 {
		t.Errorf("declined: exit %d, running %v\n%s", code, c.running, out)
	}
	// A project that isn't valid isn't offered to the server.
	perms := e.srv.AppBySlug("widgets-coder").Permissions
	perms["administration"] = "read"
	if code, out, _ = e.run(t, "", "--yes"); code == 0 || strings.Contains(out, "have the running server load project") || strings.Contains(out, "server start") {
		t.Errorf("not valid: exit %d\n%s", code, out)
	}
	if !strings.Contains(out, "fix the problems above, then have the running server load it: agent-loop project reload widgets") {
		t.Errorf("not valid:\n%s", out)
	}
	delete(perms, "administration")
	svc.Reloader = refusingReloader{}
	code, out, _ = e.run(t, "", "--yes")
	if code != 1 || !strings.Contains(out, "error   clash: another project uses the repository") || !strings.Contains(out, later) {
		t.Errorf("refused: exit %d\n%s", code, out)
	}
}

type refusingReloader struct{ api.Reloader }

func (refusingReloader) Reload(context.Context, string, bool) (api.Reload, error) {
	return api.Reload{Problems: []api.Problem{{Error: true, Code: "clash", Message: "another project uses the repository"}}}, nil
}

// TestFR15AC6_ReplaceFileIsOneStep (TECHNICAL-SPEC §6.4 "A half-written config",
// #665 D19): a reader never finds the file without its projects. Its mode, and
// the link it is reached by, stay, and nothing is left beside it.
func TestFR15AC6_ReplaceFileIsOneStep(t *testing.T) {
	dir := t.TempDir()
	real, link := filepath.Join(dir, "real", "deployment.toml"), filepath.Join(dir, "deployment.toml")
	if err := os.Mkdir(filepath.Dir(real), 0o700); err != nil {
		t.Fatal(err)
	}
	text := "[projects.a]\nprofile = \"/a.toml\"\n"
	if err := os.WriteFile(real, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(real, 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	var ended atomic.Bool
	reads := make(chan string, 1)
	go func() {
		n := 0
		for ; !ended.Load() || n == 0; n++ {
			if d, err := profile.LoadDeployment(link); err != nil || len(d.Projects) == 0 {
				reads <- "a reader found no projects"
				return
			}
		}
		reads <- ""
	}()
	for range 50 {
		if err := registerProject(link, true, "b", "/b.toml"); err != nil {
			t.Fatal(err)
		}
		if err := unregisterProject(link, "b"); err != nil {
			t.Fatal(err)
		}
	}
	ended.Store(true)
	if got := <-reads; got != "" {
		t.Error(got)
	}
	if fi, err := os.Lstat(link); err != nil || fi.Mode()&fs.ModeSymlink == 0 {
		t.Errorf("the link is %v, %v", fi, err)
	}
	if fi, err := os.Stat(real); err != nil || fi.Mode().Perm() != 0o640 {
		t.Errorf("the file is %v, %v; want mode 0640", fi, err)
	}
	for _, d := range []string{dir, filepath.Dir(real)} {
		if es, err := os.ReadDir(d); err != nil || slices.ContainsFunc(es, func(e fs.DirEntry) bool { return strings.HasPrefix(e.Name(), ".deployment-") }) {
			t.Errorf("%s holds %v, %v", d, es, err)
		}
	}
}

// TestFR15AC6_ReplaceFileCreatesTheTargetOfALink (review R7 of #693): a config
// that links, here through two links, to a file that doesn't exist yet stays a
// link, and the file is created.
func TestFR15AC6_ReplaceFileCreatesTheTargetOfALink(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "dot"), 0o700); err != nil {
		t.Fatal(err)
	}
	link, target := filepath.Join(dir, "deployment.toml"), filepath.Join(dir, "dot", "real.toml")
	for from, to := range map[string]string{link: filepath.Join("dot", "next.toml"), filepath.Join(dir, "dot", "next.toml"): "real.toml"} {
		if err := os.Symlink(to, from); err != nil {
			t.Fatal(err)
		}
	}
	if err := replaceFile(link, []byte("x")); err != nil {
		t.Fatal(err)
	}
	if to, err := os.Readlink(link); err != nil || to != filepath.Join("dot", "next.toml") {
		t.Errorf("the link names %q, %v", to, err)
	}
	if fi, err := os.Lstat(target); err != nil || !fi.Mode().IsRegular() || fi.Mode().Perm() != 0o600 {
		t.Errorf("the target is %v, %v; want a new file of mode 0600", fi, err)
	}
	plain := filepath.Join(dir, "plain.toml")
	if err := replaceFile(plain, []byte("x")); err != nil {
		t.Errorf("a new file with no link: %v", err)
	}
	circle := filepath.Join(dir, "circle.toml")
	if err := os.Symlink("circle.toml", circle); err != nil {
		t.Fatal(err)
	}
	if err := replaceFile(circle, []byte("x")); err == nil {
		t.Error("a link to itself was replaced")
	}
	if err := replaceFile(filepath.Join(dir, "none", "deployment.toml"), []byte("x")); err == nil {
		t.Error("a file in a missing directory was written")
	}
}

// TestFR15AC6_ASocketThatCantBeProbedIsAFailedServer (#665 D21, review R8 of
// #693): nobody can tell whether a server runs, so init and project remove
// count it as one that didn't answer, not as no server.
func TestFR15AC6_ASocketThatCantBeProbedIsAFailedServer(t *testing.T) {
	file := filepath.Join(shortTemp(t), "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(file, "api.sock")

	rp := newReloadProject(t, cleanProfile)
	rp.addGadgets(t, gadgets)
	rp.useServer(t, sock)
	code, out, errs := rp.removeWith(t)
	if code != 1 || !strings.Contains(errs, "the server didn't drop gadgets: ") || !strings.Contains(errs, "run agent-loop project reload gadgets") || !strings.Contains(out, "Removed [projects.gadgets]") {
		t.Errorf("project remove: exit %d, stdout %q, stderr %q", code, out, errs)
	}

	e := newInitEnv(t)
	addConfig(t, e.cfg, "[api]\nsocket = \""+sock+"\"\n")
	code, out, _ = e.run(t, "", "--yes")
	if code != 1 || !strings.Contains(out, "error: the running server didn't load widgets: ") || !strings.Contains(out, "to load it later: agent-loop project reload widgets") || !strings.Contains(out, "1 step(s) failed") {
		t.Errorf("init: exit %d\n%s", code, out)
	}
}
