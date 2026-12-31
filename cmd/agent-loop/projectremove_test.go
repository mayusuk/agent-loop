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
	// The errors list, terminate (by workflow ID) and signal answer.
	listErr      error
	terminateErr map[string]error
	signalErr    error
}

func (f *fakeTemporal) ListWorkflow(_ context.Context, req *workflowservice.ListWorkflowExecutionsRequest) (*workflowservice.ListWorkflowExecutionsResponse, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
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
	if err := f.terminateErr[id]; err != nil {
		return err
	}
	f.terminated = append(f.terminated, id)
	f.reasons = append(f.reasons, reason)
	return nil
}

func (f *fakeTemporal) SignalWorkflow(_ context.Context, id, _, name string, arg any) error {
	if id != workflows.DeploymentID || name != workflows.SignalRegister {
		return serviceerror.NewInvalidArgument("signal " + id + " " + name)
	}
	if f.signalErr != nil {
		return f.signalErr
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
	t.Setenv("HOME", shortTemp(t)) // the default API socket is there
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
		"Stopped project/mdtoc-e2e", "Removed [projects.mdtoc-e2e]", "No server answers on ", "The next agent-loop server start won't load mdtoc-e2e."} {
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

// Work plan #477 D8, #695 D2: a registered project with nothing running
// loses its entry, and the deployment is told to free its slots all the same.
// An unknown project with nothing running is an error.
func TestFR15AC3_ProjectRemoveNothingRunning(t *testing.T) {
	e := newRemoveEnv(t, "deployment")
	if code, _, _ := e.run(t, "n\n", "mdtoc-e2e"); code != 1 || len(e.f.signals) != 0 {
		t.Fatalf("declined: exit %d, deployment signals %+v", code, e.f.signals)
	}
	code, out, errs := e.run(t, "", "--yes", "mdtoc-e2e")
	if code != 0 || len(e.f.terminated) != 0 || !slices.Equal(e.f.signals, freed("mdtoc-e2e")) {
		t.Fatalf("exit %d, terminated %v, deployment signals %+v: %s%s", code, e.f.terminated, e.f.signals, out, errs)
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

// freed is the signal that has the deployment free the named project's slots.
func freed(name string) []workflows.RegisterSignal {
	return []workflows.RegisterSignal{{WorkflowID: "project/" + name, Fresh: true}}
}

// #695, FR-16 AC2: when the deployment can't be told to free the project's
// slots, the command fails and leaves the entry. Repeating it, with the
// workflows gone, fails the same way until the deployment is told, and then
// finishes the removal.
func TestFR15AC3_ProjectRemoveIsRepeatedUntilTheSlotsAreFree(t *testing.T) {
	e := newRemoveEnv(t, "deployment", "project/mdtoc-e2e", "item/mdtoc-e2e/3", "project/mayusuk-focus")
	before, _ := os.ReadFile(e.cfg)
	e.f.signalErr = serviceerror.NewUnavailable("temporal is down")
	for _, try := range []string{"first", "second"} {
		code, out, errs := e.run(t, "", "--yes", "mdtoc-e2e")
		if code != 1 {
			t.Fatalf("%s try: exit %d, want 1\n%s%s", try, code, out, errs)
		}
		for _, want := range []string{"the deployment wasn't told to free mdtoc-e2e's agent-run slots: temporal is down", "[projects.mdtoc-e2e] is still in " + e.cfg, "run agent-loop project remove mdtoc-e2e again"} {
			if !strings.Contains(errs, want) {
				t.Errorf("%s try: error doesn't say %q:\n%s", try, want, errs)
			}
		}
		if after, _ := os.ReadFile(e.cfg); !bytes.Equal(before, after) || strings.Contains(out, "Removed [projects") {
			t.Fatalf("%s try: the entry was removed:\n%s\n%s", try, after, out)
		}
		e.f.running = []string{"deployment", "project/mayusuk-focus"} // the others are stopped
	}
	e.f.signalErr = nil
	code, out, errs := e.run(t, "", "--yes", "mdtoc-e2e")
	if code != 0 || !slices.Equal(e.f.signals, freed("mdtoc-e2e")) {
		t.Fatalf("last try: exit %d, deployment signals %+v\n%s%s", code, e.f.signals, out, errs)
	}
	if p := loadDep(t, e.cfg).Projects; len(p) != 1 || p["mayusuk-focus"].Profile == "" {
		t.Errorf("projects left %+v, want mayusuk-focus alone", p)
	}
	if !slices.Equal(e.f.terminated, []string{"project/mdtoc-e2e", "item/mdtoc-e2e/3"}) {
		t.Errorf("terminated %v", e.f.terminated)
	}
}

// #695 D2: the same for a project whose entry is already gone, for example
// because 0.6.0 removed it. "Nothing to remove" is said only once the
// deployment was told.
func TestFR15AC3_ProjectRemoveFreesAnUnregisteredProjectsSlots(t *testing.T) {
	e := newRemoveEnv(t, "deployment", "project/old")
	e.f.signalErr = serviceerror.NewUnavailable("temporal is down")
	left := map[string]string{"first": "Its workflows are stopped", "second": "Nothing else is left to remove"}
	for _, try := range []string{"first", "second"} {
		code, out, errs := e.run(t, "", "--yes", "old")
		if code != 1 || !strings.Contains(errs, "the deployment wasn't told to free old's agent-run slots") || !strings.Contains(errs, left[try]+": run agent-loop project remove old again") {
			t.Fatalf("%s try: exit %d\n%s", try, code, errs)
		}
		// The command stops there: it doesn't go on to call the server.
		if stopped := strings.Contains(out, "Stopped project/old"); stopped != (try == "first") || strings.Contains(out, "No server answers on") {
			t.Errorf("%s try: output\n%s", try, out)
		}
		if strings.Contains(errs, "nothing to remove") || strings.Contains(errs, "is still in") {
			t.Errorf("%s try: %s", try, errs)
		}
		e.f.running = []string{"deployment"}
	}
	e.f.signalErr = nil
	code, _, errs := e.run(t, "", "old")
	if code != 1 || !strings.Contains(errs, "nothing to remove. The deployment was told to free any agent-run slots it still held.") {
		t.Fatalf("last try: exit %d\n%s", code, errs)
	}
	if !slices.Equal(e.f.signals, freed("old")) {
		t.Errorf("deployment signals %+v", e.f.signals)
	}
}

// Review R1 of #699: the deployment workflow signals the workflow a register
// signal names, and one whose ID Temporal doesn't take would stall it for every
// project. So a name that can't have been a project's isn't sent.
func TestFR15AC3_ProjectRemoveSendsNoNameThatCantBeAProjects(t *testing.T) {
	longest := strings.Repeat("x", 1000-len("project/"))
	for _, c := range []struct {
		what, name string
		told       bool
	}{
		{"the longest name", longest, true},
		{"a name one too long", longest + "x", false},
		{"a slash", "acme/web", false},
		{"a space", "my project", false},
		{"a line break", "web\n", false},
		{"a leading dash", "-web", false},
	} {
		e := newRemoveEnv(t, "deployment")
		code, _, errs := e.run(t, "", "--yes", "--", c.name)
		if code != 1 || !strings.Contains(errs, "nothing to remove") || strings.Contains(errs, "was told") != c.told {
			t.Errorf("%s: exit %d\n%s", c.what, code, errs)
		}
		if got := len(e.f.signals) > 0; got != c.told {
			t.Errorf("%s: deployment told %v, want %v", c.what, got, c.told)
		}
	}
	// The config takes a name of any length: its entry can still be removed.
	e := newRemoveEnv(t, "deployment")
	b, _ := os.ReadFile(e.cfg)
	long := longest + "x"
	if err := os.WriteFile(e.cfg, []byte(strings.Replace(string(b), "[projects.mdtoc-e2e]", "[projects."+long+"]", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok := loadDep(t, e.cfg).Projects[long]; !ok {
		t.Fatal("setup: the long name isn't registered")
	}
	code, out, errs := e.run(t, "", "--yes", long)
	if _, still := loadDep(t, e.cfg).Projects[long]; code != 0 || still || len(e.f.signals) != 0 {
		t.Fatalf("registered: exit %d, still registered %v, %d signals\n%s%s", code, still, len(e.f.signals), out, errs)
	}
}

// #695: a deployment workflow that doesn't run holds no slots, so it is no
// error that it can't be told.
func TestFR15AC3_ProjectRemoveWithoutADeploymentWorkflow(t *testing.T) {
	e := newRemoveEnv(t, "project/mdtoc-e2e")
	e.f.signalErr = serviceerror.NewNotFound("workflow not found for ID: deployment")
	code, out, errs := e.run(t, "", "--yes", "mdtoc-e2e")
	if _, still := loadDep(t, e.cfg).Projects["mdtoc-e2e"]; code != 0 || errs != "" || still {
		t.Fatalf("exit %d, still registered %v\n%s%s", code, still, out, errs)
	}
	e.f.running = nil
	code, _, errs = e.run(t, "", "--yes", "mdtoc-e2e")
	if code != 1 || !strings.Contains(errs, "nothing to remove") || strings.Contains(errs, "was told") {
		t.Fatalf("repeated: exit %d\n%s", code, errs)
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
		// A multi-line string with a line that looks like a table: the
		// edit would break the file, so it isn't made.
		{"broken by the edit", "[projects.web]\nprofile = \"" + prof + "\"\nnote = \"\"\"\n[x]\n\"\"\"\n", false},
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

// Review R2, work plan #477 D8: project remove's failures. A failed listing
// or dial changes nothing; a failed stop ends the command before the
// config is edited or the deployment is told, and so does a deployment that
// can't be told (#695).
func TestFR15AC3_ProjectRemoveFailures(t *testing.T) {
	unavailable := serviceerror.NewUnavailable("temporal is down")
	for _, c := range []struct {
		name       string
		set        func(*fakeTemporal)
		dialErr    error
		code       int
		stderr     string
		terminated []string
	}{
		{name: "dial fails", dialErr: errors.New("connecting to Temporal at localhost:7233: refused"), code: 1, stderr: "connecting to Temporal"},
		{name: "listing fails", set: func(f *fakeTemporal) { f.listErr = unavailable }, code: 1, stderr: "listing the running workflows"},
		{name: "stop fails", set: func(f *fakeTemporal) { f.terminateErr = map[string]error{"item/mdtoc-e2e/3": unavailable} },
			code: 1, stderr: "stopping item/mdtoc-e2e/3", terminated: []string{"project/mdtoc-e2e"}},
		{name: "signal fails", set: func(f *fakeTemporal) { f.signalErr = unavailable },
			code: 1, stderr: "wasn't told to free mdtoc-e2e's agent-run slots", terminated: []string{"project/mdtoc-e2e", "item/mdtoc-e2e/3"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newRemoveEnv(t, "project/mdtoc-e2e", "item/mdtoc-e2e/3")
			if c.set != nil {
				c.set(e.f)
			}
			if c.dialErr != nil {
				dialWorkflows = func(*profile.Deployment) (temporalWorkflows, func(), error) { return nil, nil, c.dialErr }
			}
			before, _ := os.ReadFile(e.cfg)
			code, out, errs := e.run(t, "", "--yes", "mdtoc-e2e")
			if code != c.code || !strings.Contains(errs, c.stderr) {
				t.Fatalf("exit %d, want %d, stderr %q, want %q\n%s", code, c.code, errs, c.stderr, out)
			}
			if !slices.Equal(e.f.terminated, c.terminated) {
				t.Errorf("terminated %v, want %v", e.f.terminated, c.terminated)
			}
			if len(e.f.signals) > 0 {
				t.Errorf("deployment told: %+v", e.f.signals)
			}
			if after, _ := os.ReadFile(e.cfg); !bytes.Equal(before, after) {
				t.Errorf("config edited:\n%s", after)
			}
		})
	}
}

// Review R3, work plan #477 D7: when the config's entry can't be removed,
// project remove says so before it stops anything.
func TestFR15AC3_ProjectRemoveChecksTheConfigEditFirst(t *testing.T) {
	e := newRemoveEnv(t, "project/web", "item/web/1")
	prof := filepath.Join(filepath.Dir(e.cfg), "web.toml")
	b, _ := os.ReadFile(e.cfg)
	text := "projects.web.profile = \"" + prof + "\"\n" + string(b)
	if err := os.WriteFile(e.cfg, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok := loadDep(t, e.cfg).Projects["web"]; !ok {
		t.Fatal("setup: web isn't registered")
	}
	code, out, errs := e.run(t, "", "--yes", "web")
	if code != 1 || !strings.Contains(errs, "by hand") || !strings.Contains(errs, "nothing was changed") {
		t.Fatalf("exit %d: %s%s", code, out, errs)
	}
	if len(e.f.terminated) != 0 || len(e.f.signals) != 0 {
		t.Fatalf("stopped %v before finding the config can't be edited", e.f.terminated)
	}
	if after, _ := os.ReadFile(e.cfg); string(after) != text {
		t.Fatalf("config changed:\n%s", after)
	}
	if left, _ := filepath.Glob(filepath.Join(filepath.Dir(e.cfg), ".deployment-*")); len(left) != 0 {
		t.Fatalf("left the check's files %v", left)
	}
}

// Review R4: server start and project remove read project workflow IDs
// the same way, so the command server start names finds the workflows,
// for a name with a slash too.
func TestFR15AC3_ServerStartNamesACommandThatFindsTheWorkflows(t *testing.T) {
	running := []string{"project/acme/web", "item/acme/web/3", "mint/acme/web", "plan/acme/web/plan-1", "item/acme/other/1", "project/acme"}
	e := newRemoveEnv(t, running...)
	err := checkNoStrayProjects(context.Background(), e.f, loadDep(t, e.cfg))
	if err == nil || !strings.Contains(err.Error(), "project/acme/web: stop it with agent-loop project remove acme/web") {
		t.Fatalf("server start: %v", err)
	}
	code, out, errs := e.run(t, "", "--yes", "acme/web")
	if code != 0 {
		t.Fatalf("exit %d: %s%s", code, out, errs)
	}
	if want := []string{"project/acme/web", "item/acme/web/3", "mint/acme/web", "plan/acme/web/plan-1"}; !slices.Equal(e.f.terminated, want) {
		t.Fatalf("terminated %v, want %v", e.f.terminated, want)
	}
}

// server start's check: a failed listing stops the start, and without a
// config file the message names the deployment config.
func TestFR15AC3_ServerStartCheckFailures(t *testing.T) {
	f := &fakeTemporal{listErr: serviceerror.NewUnavailable("down")}
	if err := checkNoStrayProjects(context.Background(), f, profile.DefaultDeployment()); err == nil || !strings.Contains(err.Error(), "listing the running workflows") {
		t.Fatalf("listing failure: %v", err)
	}
	f = &fakeTemporal{running: []string{"project/old"}}
	if err := checkNoStrayProjects(context.Background(), f, profile.DefaultDeployment()); err == nil || !strings.Contains(err.Error(), "registered in the deployment config") {
		t.Fatalf("no config file: %v", err)
	}
}

// project remove changes nothing when the config doesn't load, or when it
// can't write the check's file beside the config.
func TestFR15AC3_ProjectRemoveConfigFailures(t *testing.T) {
	e := newRemoveEnv(t, "project/mdtoc-e2e")
	bad := filepath.Join(t.TempDir(), "bad.toml")
	if err := os.WriteFile(bad, []byte("[temporal\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	if code := run([]string{"project", "remove", "--config", bad, "--yes", "mdtoc-e2e"}, &out, &errb); code != 1 || len(e.f.terminated) != 0 {
		t.Fatalf("bad config: exit %d, terminated %v: %s", code, e.f.terminated, errb.String())
	}
	dir := filepath.Dir(e.cfg)
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	code, _, errs := e.run(t, "", "--yes", "mdtoc-e2e")
	if code != 1 || len(e.f.terminated) != 0 || errs == "" {
		t.Fatalf("read-only config directory: exit %d, terminated %v: %s", code, e.f.terminated, errs)
	}
}

// Review R6, work plan #477 D2: removing project acme stops only acme's
// workflows, not those of a project acme/web, and the other way round;
// server start reads both names exactly.
func TestFR15AC3_ProjectRemoveLeavesALongerNamedProject(t *testing.T) {
	running := []string{"project/acme", "item/acme/1", "plan/acme/plan-1", "mint/acme",
		"project/acme/web", "item/acme/web/3", "plan/acme/web/plan-1", "mint/acme/web"}
	e := newRemoveEnv(t, running...)
	err := checkNoStrayProjects(context.Background(), e.f, loadDep(t, e.cfg))
	for _, want := range []string{"project/acme: stop it with agent-loop project remove acme\n", "project/acme/web: stop it with agent-loop project remove acme/web"} {
		if err == nil || !strings.Contains(err.Error()+"\n", want) {
			t.Errorf("server start: %v, want %q", err, want)
		}
	}
	if code, out, errs := e.run(t, "", "--yes", "acme"); code != 0 {
		t.Fatalf("exit %d: %s%s", code, out, errs)
	}
	if want := []string{"project/acme", "item/acme/1", "mint/acme", "plan/acme/plan-1"}; !slices.Equal(e.f.terminated, want) {
		t.Fatalf("remove acme stopped %v, want %v", e.f.terminated, want)
	}
	e.f.terminated = nil
	if code, out, errs := e.run(t, "", "--yes", "acme/web"); code != 0 {
		t.Fatalf("exit %d: %s%s", code, out, errs)
	}
	if want := []string{"project/acme/web", "item/acme/web/3", "mint/acme/web", "plan/acme/web/plan-1"}; !slices.Equal(e.f.terminated, want) {
		t.Fatalf("remove acme/web stopped %v, want %v", e.f.terminated, want)
	}
}
