package main

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mayusuk/agent-loop/internal/api"
	apiv1 "github.com/mayusuk/agent-loop/internal/api/v1"
	"github.com/mayusuk/agent-loop/internal/profile"
	"github.com/mayusuk/agent-loop/internal/projection"
	"github.com/mayusuk/agent-loop/internal/workflows"
)

// reloadProject is a test project with the server's reloader for it, as
// server start builds it, and the API service over fake workflows.
type reloadProject struct {
	*testProject
	profile string
	wf      *fakeWorkflows
	c       *startClient // starts project workflows
	db      *projection.DB
	svc     *api.Service
}

// reloaderFor is the reloader of a server that started with dep.
func reloaderFor(t *testing.T, dep *profile.Deployment, c projectStarter, clockOffset time.Duration) *serverReloader {
	t.Helper()
	b, err := openBackend(dep.Secrets)
	if err != nil {
		t.Fatal(err)
	}
	return &serverReloader{dep: dep, backend: b, c: c, clockOffset: clockOffset}
}

func newReloadProject(t *testing.T, prof string) *reloadProject {
	t.Helper()
	tp := newTestProject(t, prof)
	dep, err := profile.LoadDeployment(tp.cfg)
	if err != nil {
		t.Fatal(err)
	}
	wf := &fakeWorkflows{}
	db, err := projection.Open(context.Background(), dep.Projection.Path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	c := &startClient{}
	svc := serverService(loadServer(t, dep, 90*time.Minute), reloaderFor(t, dep, c, 90*time.Minute), wf, db, "")
	return &reloadProject{testProject: tp, profile: filepath.Join(tp.dir, "repo", ".agent-loop.toml"), wf: wf, c: c, db: db, svc: svc}
}

func (rp *reloadProject) edit(t *testing.T, prof string) {
	t.Helper()
	if err := os.WriteFile(rp.profile, []byte(prof), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (rp *reloadProject) reload(t *testing.T) *apiv1.ProjectReloadReply {
	t.Helper()
	r, err := rp.svc.ProjectReload(context.Background(), &apiv1.ProjectReloadRequest{Project: "widgets"})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// FR-12 AC5, TECHNICAL-SPEC §11, #525: after the owner raises wip in the
// profile, a reload validates the file and sends the project workflow a
// config with the new WIP, keeping the server's live test clock (work plan
// #525 D7). The reply names wip as the server change, and no worker
// change.
func TestFR12AC5_ReloadAppliesAWIPChange(t *testing.T) {
	rp := newReloadProject(t, cleanProfile)
	rp.edit(t, "wip = 5\n"+cleanProfile)
	r := rp.reload(t)
	if r.GetRefused() || !slices.Equal(r.GetServerChanges(), []string{"wip"}) || len(r.GetWorkerChanges()) != 0 {
		t.Fatalf("reply %+v, want wip applied and no worker change", r)
	}
	got := rp.wf.take()
	if len(got) != 1 || got[0].ID != "project/widgets" || got[0].Name != workflows.SignalConfig {
		t.Fatalf("signals %+v, want one config signal to project/widgets", got)
	}
	cfg := got[0].Arg.(workflows.ConfigSignal).Config
	if cfg.Pick.WIP != 5 || cfg.ClockOffset != 90*time.Minute {
		t.Fatalf("config sent: wip %d, clock offset %s; want 5 and the server's 1h30m", cfg.Pick.WIP, cfg.ClockOffset)
	}
}

// FR-12 AC5, TECHNICAL-SPEC §11, #525 D2: a profile with an error is
// refused with project validate's problems, and nothing is signalled.
func TestFR12AC5_ReloadRefusesAnInvalidProfileFile(t *testing.T) {
	for name, prof := range map[string]string{
		"out of range": "wip = 99\n" + cleanProfile,
		"not TOML":     "wip = \n" + cleanProfile,
		"missing":      "",
	} {
		t.Run(name, func(t *testing.T) {
			rp := newReloadProject(t, cleanProfile)
			if prof == "" {
				if err := os.Remove(rp.profile); err != nil {
					t.Fatal(err)
				}
			} else {
				rp.edit(t, prof)
			}
			r := rp.reload(t)
			if !r.GetRefused() || len(r.GetProblems()) == 0 || r.GetProblems()[0].GetSeverity() != "error" {
				t.Fatalf("reply %+v, want refused with an error", r)
			}
			if got := rp.wf.take(); len(got) != 0 {
				t.Fatalf("a refused reload signalled %+v", got)
			}
		})
	}
}

// FR-12 AC5, TECHNICAL-SPEC §11, §13, #525: a change to a worker setting
// only, a stage command, changes no server setting and is reported as a
// worker change, by its stage. A change to a both setting (types) is in
// both lists.
func TestFR12AC5_ReloadReportsWorkerChanges(t *testing.T) {
	rp := newReloadProject(t, cleanProfile)
	rp.edit(t, strings.Replace(cleanProfile, `command  = ["agent-loop-claude", "implement"]`, `command  = ["agent-loop-claude", "implement", "--skill", "x"]`, 1))
	r := rp.reload(t)
	if r.GetRefused() || len(r.GetServerChanges()) != 0 || !slices.Equal(r.GetWorkerChanges(), []string{"stages.implement.command"}) {
		t.Fatalf("reply %+v, want only the worker change stages.implement.command", r)
	}
	rp.edit(t, "types = [\"feature\"]\n"+cleanProfile)
	r = rp.reload(t)
	// The type markers and the default priority follow types, so they
	// change too.
	if !slices.Contains(r.GetServerChanges(), "types") || !slices.Contains(r.GetWorkerChanges(), "types") || slices.Contains(r.GetWorkerChanges(), "stages.implement.command") {
		t.Fatalf("types: server %v, worker %v; want types in both, and the command change gone", r.GetServerChanges(), r.GetWorkerChanges())
	}
}

// TECHNICAL-SPEC §11, work plan #525 D4: the worker changes name each worker
// and both key that differs, with the stage's or connector's name; a stage
// or connector only one side has counts; server keys and unchanged
// profiles name nothing.
func TestFR12AC5_WorkerChangesNamesTheKeys(t *testing.T) {
	a := loadEffectProfile(t)
	if got := api.ChangedSettings(workerSettings(a), workerSettings(loadEffectProfile(t))); len(got) != 0 {
		t.Fatalf("an unchanged profile names %v", got)
	}
	b := loadEffectProfile(t)
	b.WIP++
	b.MergeMethod = "rebase"
	st := b.Stages["review"]
	st.AgentSecrets = []string{"X_TOKEN"}
	b.Stages["review"] = st
	c := b.Connectors["buildkite"]
	c.Hint = "other"
	b.Connectors["buildkite"] = c
	b.Connectors["circle"] = profile.Connector{BuildSystems: []string{"circleci"}}
	b.Identities.Owners = append(b.Identities.Owners, profile.Owner{Login: "o2", ID: "2"})
	delete(b.Stages, "mint")
	want := []string{"connectors.buildkite.hint", "connectors.circle.build_systems", "identities", "merge_method",
		"stages.mint.command", "stages.mint.contract", "stages.mint.runner", "stages.review.agent_secrets"}
	if got := api.ChangedSettings(workerSettings(a), workerSettings(b)); !slices.Equal(got, want) {
		t.Fatalf("worker changes\n got %v\nwant %v", got, want)
	}
}

// serve serves the reload project's API on a socket and points its
// deployment config at it.
func (rp *reloadProject) serve(t *testing.T) {
	t.Helper()
	serveAPI(t, rp.testProject, rp.svc)
}

// FR-12 AC5, TECHNICAL-SPEC §11, work plan #525 D5: `project reload`
// prints the server settings it applied and the worker settings that need
// a worker restart, and exits 0; with nothing changed it says so.
func TestFR12AC5_CLIProjectReloadPrintsTheChanges(t *testing.T) {
	rp := newReloadProject(t, cleanProfile)
	rp.serve(t)
	code, out, errs := cli(t, "project", "reload", "--config", rp.cfg, "widgets")
	if code != 0 || out != "Reloaded project/widgets\nNo server setting changed.\n" {
		t.Fatalf("unchanged: exit %d, stdout %q, stderr %q", code, out, errs)
	}
	rp.edit(t, "wip = 4\nmax_rounds = 5\n"+strings.Replace(cleanProfile, `"review"]`, `"review", "--skill", "r"]`, 1))
	code, out, errs = cli(t, "project", "reload", "--config", rp.cfg, "widgets")
	want := "Reloaded project/widgets\n" +
		"Server settings applied: max_rounds, wip\n" +
		"Worker settings changed since the server loaded the project (they apply when the workers restart): stages.review.command\n"
	if code != 0 || out != want {
		t.Fatalf("exit %d, stderr %q, stdout\n%s\nwant\n%s", code, errs, out, want)
	}
	if got := rp.wf.take(); len(got) != 2 {
		t.Fatalf("%d signals, want one per reload", len(got))
	}
}

// TECHNICAL-SPEC §11, work plan #532 D6: project reload --dry-run prints
// the server and worker settings that differ from the running config, says
// nothing was sent, and sends no signal; a later reload still applies them.
// A dry run of a profile with errors prints them and exits 1.
func TestFR12AC5_CLIProjectReloadDryRunSendsNothing(t *testing.T) {
	rp := newReloadProject(t, cleanProfile)
	rp.serve(t)
	code, out, errs := cli(t, "project", "reload", "--dry-run", "--config", rp.cfg, "widgets")
	if want := "No server setting would change.\nDry run: nothing was sent to widgets.\n"; code != 0 || out != want {
		t.Fatalf("unchanged: exit %d, stdout %q, stderr %q", code, out, errs)
	}
	rp.edit(t, "wip = 4\nmax_rounds = 5\n"+strings.Replace(cleanProfile, `"review"]`, `"review", "--skill", "r"]`, 1))
	code, out, errs = cli(t, "project", "reload", "--dry-run", "--config", rp.cfg, "widgets")
	want := "Server settings a reload would apply: max_rounds, wip\n" +
		"Worker settings changed since the server loaded the project (they apply when the workers restart): stages.review.command\n" +
		"Dry run: nothing was sent to widgets.\n"
	if code != 0 || out != want {
		t.Fatalf("exit %d, stderr %q, stdout\n%s\nwant\n%s", code, errs, out, want)
	}
	if got := rp.wf.take(); len(got) != 0 {
		t.Fatalf("a dry run signalled %+v", got)
	}
	code, out, _ = cli(t, "project", "reload", "--config", rp.cfg, "widgets")
	if code != 0 || !strings.Contains(out, "Server settings applied: max_rounds, wip\n") {
		t.Fatalf("the reload after the dry run: exit %d\n%s", code, out)
	}
	rp.edit(t, "wip = 99\n"+cleanProfile)
	code, out, errs = cli(t, "project", "reload", "--dry-run", "--config", rp.cfg, "widgets")
	if code != 1 || !strings.Contains(out, "error   profile: ") ||
		!strings.Contains(errs, "agent-loop project reload: widgets's profile has errors; a reload would be refused") {
		t.Fatalf("errors: exit %d, stdout %q, stderr %q", code, out, errs)
	}
}

// FR-12 AC5, TECHNICAL-SPEC §11, work plan #525 D2, D5: a profile with
// errors is refused: the problems are printed as project validate prints
// them, the command exits 1, and the workflow gets no signal. A usage error
// exits 2.
func TestFR12AC5_CLIProjectReloadRefusesAnInvalidProfile(t *testing.T) {
	rp := newReloadProject(t, cleanProfile)
	rp.serve(t)
	rp.edit(t, "wip = 99\n"+cleanProfile)
	code, out, errs := cli(t, "project", "reload", "--config", rp.cfg, "widgets")
	if code != 1 || !strings.Contains(out, "error   profile: ") || !strings.Contains(out, "widgets: 1 error(s)") ||
		!strings.Contains(errs, "agent-loop project reload: widgets's profile has errors; the running config is unchanged") {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, out, errs)
	}
	if got := rp.wf.take(); len(got) != 0 {
		t.Fatalf("a refused reload signalled %+v", got)
	}
	if code, _, _ := cli(t, "project", "reload", "--config", rp.cfg); code != 2 {
		t.Fatalf("no project: exit %d, want 2", code)
	}
	if code, _, errs := cli(t, "project", "reload", "--config", rp.cfg, "nope"); code != 1 || !strings.Contains(errs, "isn't registered") {
		t.Fatalf("unknown project: exit %d, stderr %q", code, errs)
	}
}

// Work plan #525 D2: a warning doesn't refuse a reload; it is printed
// before the changes.
func TestFR12AC5_CLIProjectReloadPrintsWarnings(t *testing.T) {
	rp := newReloadProject(t, cleanProfile)
	rp.serve(t)
	rp.edit(t, "gates = []\n"+cleanProfile)
	code, out, errs := cli(t, "project", "reload", "--config", rp.cfg, "widgets")
	if code != 0 || !strings.HasPrefix(out, "warning no_gates: ") || !strings.Contains(out, "widgets: 0 error(s), 1 warning(s)\nReloaded project/widgets\n") {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, out, errs)
	}
	if got := rp.wf.take(); len(got) != 1 {
		t.Fatalf("%d signals, want the reload sent", len(got))
	}
}
