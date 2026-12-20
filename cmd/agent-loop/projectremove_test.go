package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	commonpb "go.temporal.io/api/common/v1"
	"go.temporal.io/api/serviceerror"
	workflowpb "go.temporal.io/api/workflow/v1"
	"go.temporal.io/api/workflowservice/v1"

	"github.com/mayusuk/agent-loop/internal/profile"
	"github.com/mayusuk/agent-loop/internal/workflows"
)

// fakeTemporal lists running workflows two to a page, and records
// terminations and signals.
type fakeTemporal struct {
	running    []string
	terminated []string
	signals    []workflows.RegisterSignal
	reasons    []string
	gone       map[string]bool // terminate answers NotFound
}

func (f *fakeTemporal) ListWorkflow(_ context.Context, req *workflowservice.ListWorkflowExecutionsRequest) (*workflowservice.ListWorkflowExecutionsResponse, error) {
	if req.GetQuery() != "ExecutionStatus = 'Running'" {
		return nil, serviceerror.NewInvalidArgument("query " + req.GetQuery())
	}
	start := 0
	if len(req.GetNextPageToken()) > 0 {
		start = int(req.GetNextPageToken()[0])
	}
	end := min(start+2, len(f.running))
	r := &workflowservice.ListWorkflowExecutionsResponse{}
	for _, id := range f.running[start:end] {
		r.Executions = append(r.Executions, &workflowpb.WorkflowExecutionInfo{Execution: &commonpb.WorkflowExecution{WorkflowId: id}})
	}
	if end < len(f.running) {
		r.NextPageToken = []byte{byte(end)}
	}
	return r, nil
}

func (f *fakeTemporal) TerminateWorkflow(_ context.Context, id, _, reason string, _ ...any) error {
	if f.gone[id] {
		return serviceerror.NewNotFound("gone")
	}
	f.terminated = append(f.terminated, id)
	f.reasons = append(f.reasons, reason)
	return nil
}

func (f *fakeTemporal) SignalWorkflow(_ context.Context, id, _, name string, arg any) error {
	if id != workflows.DeploymentID || name != workflows.SignalRegister {
		return serviceerror.NewInvalidArgument("signal " + id + " " + name)
	}
	f.signals = append(f.signals, arg.(workflows.RegisterSignal))
	return nil
}

func loadDep(t *testing.T, cfg string) *profile.Deployment {
	t.Helper()
	dep, err := profile.LoadDeployment(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return dep
}

// TECHNICAL-SPEC §6.1 "Project scoping", §11, FR-15 AC3, #477: server
// start refuses while a project workflow of an unregistered project runs,
// naming it and the command that stops it. Registered projects' workflows
// and other workflows don't count.
func TestFR15AC3_ServerStartRefusesARemovedProjectsWorkflow(t *testing.T) {
	cfg := writeDeployment(t, map[string]string{"mayusuk-focus": testProfile})
	f := &fakeTemporal{running: []string{"deployment", "project/mayusuk-focus", "item/mdtoc-e2e/3", "project/mdtoc-e2e", "project/old", "mint/old", "temporal-sys-x"}}
	err := checkNoStrayProjects(context.Background(), f, loadDep(t, cfg))
	if err == nil {
		t.Fatal("server start went ahead with mdtoc-e2e's workflow running")
	}
	for _, want := range []string{cfg, "project/mdtoc-e2e: stop it with agent-loop project remove mdtoc-e2e", "project/old: stop it with agent-loop project remove old"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q doesn't say %q", err, want)
		}
	}
	if strings.Contains(err.Error(), "remove mayusuk-focus") {
		t.Errorf("error names the registered project: %q", err)
	}
	f.running = []string{"deployment", "project/mayusuk-focus", "item/mayusuk-focus/1", "item/mdtoc-e2e/3"}
	if err := checkNoStrayProjects(context.Background(), f, loadDep(t, cfg)); err != nil {
		t.Fatalf("refused with only registered projects' project workflows: %v", err)
	}
}

// removeEnv is a deployment config with two projects and a fake Temporal.
type removeEnv struct {
	cfg string
	f   *fakeTemporal
}

func newRemoveEnv(t *testing.T, running ...string) *removeEnv {
	t.Helper()
	cfg := writeDeployment(t, map[string]string{"mdtoc-e2e": testProfile})
	b, err := os.ReadFile(cfg)
	if err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(filepath.Dir(cfg), "focus.toml")
	text := string(b) + "\n# the owner's project\n[projects.\"mayusuk-focus\"]\nprofile = \"" + other + "\"\n"
	if err := os.WriteFile(cfg, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	f := &fakeTemporal{running: running}
	old := dialWorkflows
	dialWorkflows = func(*profile.Deployment) (temporalWorkflows, func(), error) { return f, func() {}, nil }
	t.Cleanup(func() { dialWorkflows = old })
	return &removeEnv{cfg: cfg, f: f}
}

func (e *removeEnv) run(t *testing.T, answer string, args ...string) (int, string, string) {
	t.Helper()
	old := projectRemoveIn
	projectRemoveIn = strings.NewReader(answer)
	defer func() { projectRemoveIn = old }()
	var out, errb bytes.Buffer
	code := run(append([]string{"project", "remove", "--config", e.cfg}, args...), &out, &errb)
	return code, out.String(), errb.String()
}

// TECHNICAL-SPEC §11, FR-15 AC3: project remove asks, then stops the
// project's workflows, the project workflow first, frees its deployment
// slots and removes its entry, leaving the rest of the config.
func TestFR15AC3_ProjectRemoveStopsWorkflowsAndUnregisters(t *testing.T) {
	e := newRemoveEnv(t, "deployment", "plan/mdtoc-e2e/plan-1", "item/mdtoc-e2e/3", "project/mdtoc-e2e", "mint/mdtoc-e2e", "project/mayusuk-focus", "item/mayusuk-focus/3")
	e.f.gone = map[string]bool{"item/mdtoc-e2e/3": true} // ended meanwhile
	code, out, errs := e.run(t, "y\n", "mdtoc-e2e")
	if code != 0 {
		t.Fatalf("exit %d: %s%s", code, out, errs)
	}
	if want := []string{"project/mdtoc-e2e", "mint/mdtoc-e2e", "plan/mdtoc-e2e/plan-1"}; !slices.Equal(e.f.terminated, want) {
		t.Fatalf("terminated %v, want %v", e.f.terminated, want)
	}
	if e.f.reasons[0] != removeReason {
		t.Errorf("reason %q", e.f.reasons[0])
	}
	if len(e.f.signals) != 1 || e.f.signals[0] != (workflows.RegisterSignal{WorkflowID: "project/mdtoc-e2e", Fresh: true}) {
		t.Errorf("deployment signals %+v", e.f.signals)
	}
	for _, want := range []string{"stop project/mdtoc-e2e", "stop item/mdtoc-e2e/3", "remove [projects.mdtoc-e2e]", "tracker and repository aren't changed", "Remove it? [y/N]",
		"Stopped project/mdtoc-e2e", "Removed [projects.mdtoc-e2e]", "Restart agent-loop server and every worker"} {
		if !strings.Contains(out, want) {
			t.Errorf("output doesn't say %q:\n%s", want, out)
		}
	}
	dep := loadDep(t, e.cfg)
	if _, ok := dep.Projects["mdtoc-e2e"]; ok {
		t.Error("mdtoc-e2e is still registered")
	}
	if _, ok := dep.Projects["mayusuk-focus"]; !ok {
		t.Error("mayusuk-focus was removed too")
	}
	b, _ := os.ReadFile(e.cfg)
	if !strings.Contains(string(b), "# the owner's project\n[projects.\"mayusuk-focus\"]") || !strings.Contains(string(b), "[secrets]") {
		t.Errorf("the rest of the config changed:\n%s", b)
	}
}

// TECHNICAL-SPEC §11: it asks before it stops anything; any answer but y
// changes nothing.
func TestFR15AC3_ProjectRemoveDeclinedChangesNothing(t *testing.T) {
	e := newRemoveEnv(t, "project/mdtoc-e2e")
	before, _ := os.ReadFile(e.cfg)
	for _, answer := range []string{"n\n", "", "maybe\n"} {
		code, out, _ := e.run(t, answer, "mdtoc-e2e")
		if code != 1 || !strings.Contains(out, "Nothing changed.") {
			t.Errorf("answer %q: exit %d\n%s", answer, code, out)
		}
	}
	after, _ := os.ReadFile(e.cfg)
	if len(e.f.terminated) != 0 || len(e.f.signals) != 0 || !bytes.Equal(before, after) {
		t.Fatalf("declining changed something: terminated %v, signals %v", e.f.terminated, e.f.signals)
	}
}

// Work plan #477 D6, D8: --yes doesn't ask; a project no longer registered
// (the issue's case) has its workflows stopped and the config left alone.
func TestFR15AC3_ProjectRemoveUnregisteredProject(t *testing.T) {
	e := newRemoveEnv(t, "project/old", "item/old/7")
	before, _ := os.ReadFile(e.cfg)
	code, out, errs := e.run(t, "", "--yes", "old")
	if code != 0 || strings.Contains(out, "[y/N]") {
		t.Fatalf("exit %d: %s%s", code, out, errs)
	}
	if !slices.Equal(e.f.terminated, []string{"project/old", "item/old/7"}) {
		t.Fatalf("terminated %v", e.f.terminated)
	}
	if after, _ := os.ReadFile(e.cfg); !bytes.Equal(before, after) || strings.Contains(out, "Removed [projects") {
		t.Fatalf("the config changed:\n%s", after)
	}
}

// Work plan #477 D8: a registered project with nothing running only loses
// its entry; an unknown project with nothing running is an error.
func TestFR15AC3_ProjectRemoveNothingRunning(t *testing.T) {
	e := newRemoveEnv(t, "deployment")
	code, out, errs := e.run(t, "", "--yes", "mdtoc-e2e")
	if code != 0 || len(e.f.terminated) != 0 || len(e.f.signals) != 0 {
		t.Fatalf("exit %d, terminated %v: %s%s", code, e.f.terminated, out, errs)
	}
	if _, ok := loadDep(t, e.cfg).Projects["mdtoc-e2e"]; ok {
		t.Fatal("still registered")
	}
	code, _, errs = e.run(t, "", "--yes", "nope")
	if code != 1 || !strings.Contains(errs, `project "nope" isn't registered`) || !strings.Contains(errs, "nothing to remove") {
		t.Fatalf("exit %d: %s", code, errs)
	}
	if code, _, _ := e.run(t, ""); code != 2 {
		t.Fatalf("no project named: exit %d", code)
	}
}

// Work plan #477 D7: an entry written in a form the command doesn't edit
// leaves the file as it was and says to remove it by hand.
func TestFR15AC3_UnregisterProjectOtherForms(t *testing.T) {
	dir := t.TempDir()
	prof := filepath.Join(dir, "p.toml")
	cfg := filepath.Join(dir, "deployment.toml")
	for _, c := range []struct {
		name, text string
		ok         bool
	}{
		{"quoted", "[projects.'a.b']\nprofile = \"" + prof + "\"\n\n[projects.c]\nprofile = \"" + prof + "\"\n", true},
		{"comment after header", "[projects.web] # mine\nprofile = \"" + prof + "\"\n", true},
		{"dotted key", "projects.web.profile = \"" + prof + "\"\n", false},
	} {
		if err := os.WriteFile(cfg, []byte(c.text), 0o600); err != nil {
			t.Fatal(err)
		}
		name := "web"
		if c.name == "quoted" {
			name = "a.b"
		}
		err := unregisterProject(cfg, name)
		after, _ := os.ReadFile(cfg)
		switch {
		case c.ok && err != nil:
			t.Errorf("%s: %v", c.name, err)
		case c.ok && strings.Contains(string(after), name):
			t.Errorf("%s: left\n%s", c.name, after)
		case !c.ok && (err == nil || !strings.Contains(err.Error(), "by hand") || string(after) != c.text):
			t.Errorf("%s: %v\n%s", c.name, err, after)
		}
		if c.name == "quoted" && !strings.Contains(string(after), "[projects.c]") {
			t.Errorf("quoted: removed the next project too\n%s", after)
		}
	}
}
