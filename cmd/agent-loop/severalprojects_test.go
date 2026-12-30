package main

import (
	"bytes"
	"context"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/mayusuk/agent-loop/internal/api"
	"github.com/mayusuk/agent-loop/internal/core"
	"github.com/mayusuk/agent-loop/internal/profile"
	"github.com/mayusuk/agent-loop/internal/projection"
	"github.com/mayusuk/agent-loop/internal/workflows"
)

// bugsOnly is the profile of gadgets with bug as its only type, which tells the
// two projects' profiles apart.
var bugsOnly = "types = [\"bug\"]\n" + gadgets + "\n[follow_up]\ntype = \"bug\"\n"

// commandProjects are the projects widgets and gadgets on a running server. Both
// have an item 1 on the board and in the log, and a plan 003-auth that waits for
// the owner.
func commandProjects(t *testing.T) *twoProjects {
	t.Helper()
	two := newTwoProjects(t, cleanProfile, bugsOnly, nil)
	two.wf.deployment = &workflows.DeploymentState{}
	two.wf.mints, two.wf.abandons = map[string]workflows.MintReply{}, map[string]workflows.PlanAbandonReply{}
	for name, state := range map[string]core.State{"widgets": core.StateInReview, "gadgets": core.StateImplementing} {
		onBoard(t, two.db, name, "1", testNow, projection.ItemRow{State: state})
		two.wf.mints[name] = workflows.MintReply{WorkflowID: "mint/" + name}
		two.wf.abandons[name+"/003-auth"] = workflows.PlanAbandonReply{Abandoned: true}
	}
	two.c.fakeTemporal.running = []string{"project/widgets", "item/widgets/1", "project/gadgets", "item/gadgets/1"}
	old := dialWorkflows
	dialWorkflows = func(*profile.Deployment) (temporalWorkflows, func(), error) { return two.c, func() {}, nil }
	t.Cleanup(func() { dialWorkflows = old })
	return two
}

// did is everything a command sent or stopped.
func (two *twoProjects) did() []string {
	var out []string
	for _, s := range two.wf.take() {
		out = append(out, s.Name+" "+s.ID)
	}
	for _, a := range two.wf.abandoned {
		out = append(out, "abandon "+a)
	}
	for _, id := range two.c.terminated {
		out = append(out, "stop "+id)
	}
	two.wf.abandoned, two.c.terminated = nil, nil
	return out
}

// TestFR15AC8_AnAmbiguousCommandNamesTheProjects: with two projects that both
// have an item 1 and a plan 003-auth, a command that doesn't say which project
// it means is refused with both names and the argument or flag that chooses one,
// and does nothing. No command picks one by itself.
func TestFR15AC8_AnAmbiguousCommandNamesTheProjects(t *testing.T) {
	two := commandProjects(t)
	const registered = "name one project (registered: gadgets, widgets)\n"
	for _, c := range []struct {
		args string // {cfg} is the deployment config
		code int
		want string
	}{
		{"item pause --config {cfg} 1", 1, "item 1 is on the board of gadgets, widgets: name one with --project\n"},
		{"item resume --config {cfg} 1", 1, "item 1 is on the board of gadgets, widgets: name one with --project\n"},
		{"item abort --config {cfg} 1", 1, "item 1 is on the board of gadgets, widgets: name one with --project\n"},
		{"log --config {cfg} 1", 1, "item 1 is in the log of gadgets, widgets: name one with --project\n"},
		{"plan abandon --config {cfg} 003-auth", 1, "name the plan's project with --project: registered projects are gadgets, widgets\n"},
		{"mint --config {cfg}", 2, registered + "usage: agent-loop mint "},
		{"run --dry-run --config {cfg}", 2, registered},
		{"project validate --config {cfg}", 2, registered},
		{"project pause --config {cfg}", 2, registered + "usage: agent-loop project "},
		{"project resume --config {cfg}", 2, registered + "usage: agent-loop project "},
		{"project reload --config {cfg}", 2, registered + "usage: agent-loop project reload "},
		{"project remove --yes --config {cfg}", 2, registered + "usage: agent-loop project remove "},
	} {
		code, out, errs := cli(t, strings.Fields(strings.ReplaceAll(c.args, "{cfg}", two.cfg))...)
		command, _, _ := strings.Cut(c.args, " --")
		if code != c.code || out != "" || !strings.HasPrefix(errs, "agent-loop "+command+": "+c.want) {
			t.Errorf("%s: exit %d, want %d\nstdout %q\nstderr %q\nwant   %q", c.args, code, c.code, out, errs, c.want)
		}
		if got := two.did(); len(got) != 0 {
			t.Errorf("%s: did %q, want nothing", c.args, got)
		}
	}
}

// TestFR15AC8_ANamedProjectIsTheOnlyOneActedOn: the same commands, naming
// gadgets. widgets, whose item and plan have the same keys, gets nothing.
func TestFR15AC8_ANamedProjectIsTheOnlyOneActedOn(t *testing.T) {
	two := commandProjects(t)
	event, pause := workflows.SignalEvent, workflows.SignalPause
	// The task list has the type feature, which only widgets' profile allows.
	plan := writePlan(t, "auth", validTasks, "tasks/login-api.md", "tasks/login-ui.md")
	for _, c := range []struct {
		args string
		code int
		out  string   // in stdout
		did  []string // to workflows
	}{
		{"board --config {cfg} gadgets", 0, "Project gadgets", nil},
		{"item pause --config {cfg} --project gadgets 1", 0, "Sent pause to item/gadgets/1\n", []string{event + " item/gadgets/1"}},
		{"item resume --config {cfg} --project gadgets 1", 0, "Sent resume to item/gadgets/1\n", []string{event + " item/gadgets/1"}},
		{"item abort --config {cfg} --project gadgets 1", 0, "Sent abort to item/gadgets/1\n", []string{event + " item/gadgets/1"}},
		{"log --config {cfg} --project gadgets 1", 0, "-> implementing", nil},
		{"plan abandon --config {cfg} --project gadgets 003-auth", 0, "Abandoned plan/gadgets/003-auth\n", []string{"abandon gadgets/003-auth"}},
		{"plan validate --config {cfg} --project gadgets " + plan, 1, "feature", nil},
		{"mint --config {cfg} gadgets", 0, "Started mint/gadgets\n", nil},
		{"run --dry-run --config {cfg} gadgets", 0, "Dry run of gadgets: ", nil},
		{"project validate --config {cfg} gadgets", 0, "gadgets: 0 error(s)", nil},
		{"project pause --config {cfg} gadgets", 0, "Sent pause to project/gadgets\n", []string{pause + " project/gadgets"}},
		{"project resume --config {cfg} gadgets", 0, "Sent resume to project/gadgets\n", []string{pause + " project/gadgets"}},
		{"project reload --config {cfg} gadgets", 0, "Reloaded project/gadgets\n", []string{workflows.SignalConfig + " project/gadgets"}},
		{"project remove --yes --config {cfg} gadgets", 0, "The server dropped gadgets.", []string{"stop project/gadgets", "stop item/gadgets/1"}},
	} {
		code, out, errs := cli(t, strings.Fields(strings.ReplaceAll(c.args, "{cfg}", two.cfg))...)
		if code != c.code || !strings.Contains(out, c.out) || strings.Contains(out, "widgets") || strings.Contains(out, "in_review") {
			t.Errorf("%s: exit %d, want %d, stderr %q\n%s\nwant %q, and nothing of widgets", c.args, code, c.code, errs, out, c.out)
		}
		if got := two.did(); !slices.Equal(got, c.did) {
			t.Errorf("%s: did %q, want %q", c.args, got, c.did)
		}
	}
	// gadgets is gone, but the projection keeps its item: the key now means
	// widgets' alone.
	if code, out, errs := cli(t, "item", "pause", "--config", two.cfg, "1"); code != 0 || out != "Sent pause to item/widgets/1\n" {
		t.Errorf("item pause after the removal: exit %d, stdout %q, stderr %q", code, out, errs)
	}
	if code, out, errs := cli(t, "log", "--config", two.cfg, "1"); code != 0 || !strings.Contains(out, "-> in_review") {
		t.Errorf("log after the removal: exit %d, stdout %q, stderr %q", code, out, errs)
	}
}

// TestFR15AC8_CommandsOfTheWholeDeployment: board, pause, resume and host check
// take no project, or need none: they are about every project, and name each one
// they show. plan validate without --project and project check-environment read
// the profile in a directory, and no registered one.
func TestFR15AC8_CommandsOfTheWholeDeployment(t *testing.T) {
	two := commandProjects(t)
	if code, out, errs := cli(t, "board", "--config", two.cfg); code != 0 || !strings.Contains(out, "Project gadgets") || !strings.Contains(out, "Project widgets") {
		t.Errorf("board: exit %d, stderr %q\n%s", code, errs, out)
	}
	for _, command := range []string{"pause", "resume"} {
		code, _, errs := cli(t, command, "--config", two.cfg)
		if got := two.did(); code != 0 || !reflect.DeepEqual(got, []string{workflows.SignalPause + " " + workflows.DeploymentID}) {
			t.Errorf("%s: exit %d, stderr %q, did %q; want the deployment's workflow signalled", command, code, errs, got)
		}
	}
	pinned := pinnedFunc(func(context.Context) ([]api.PinnedWorkflow, error) {
		return []api.PinnedWorkflow{{WorkflowID: "item/widgets/1", Type: "ItemWorkflow", BuildID: "0.6.0"}, {WorkflowID: "item/gadgets/1", Type: "ItemWorkflow", BuildID: "0.6.0"}}, nil
	})
	var out bytes.Buffer
	if code, err := hostCheck(context.Background(), pinned, two.db, "0.7.0", testNow, &out); err != nil || code != 1 ||
		!strings.Contains(out.String(), "item/gadgets/1") || !strings.Contains(out.String(), "item/widgets/1") {
		t.Errorf("host check: exit %d, %v\n%s\nwant both items, by workflow ID", code, err, out.String())
	}
	plan := writePlan(t, "auth", validTasks, "tasks/login-api.md", "tasks/login-ui.md")
	repo := filepath.Join(two.dir, "repo") // of widgets, with the default types
	t.Chdir(repo)
	if code, out, errs := cli(t, "plan", "validate", plan); code != 0 || !strings.Contains(out, "valid, 2 task(s)") {
		t.Errorf("plan validate: exit %d, stderr %q\n%s", code, errs, out)
	}
	if code, out, errs := cli(t, "project", "check-environment"); code != 1 || !strings.Contains(out, "environment_missing") {
		t.Errorf("project check-environment: exit %d, stderr %q\n%s", code, errs, out)
	}
}

// TestFR15AC8_LogNamesEveryProjectWithTheItem: three projects have the item, and
// a fourth hasn't.
func TestFR15AC8_LogNamesEveryProjectWithTheItem(t *testing.T) {
	cfg, _, db := testServer(t, "p", "q", "r", "s")
	for _, p := range []string{"p", "q", "s"} {
		onBoard(t, db, p, "1", testNow, projection.ItemRow{State: core.StateInReview})
	}
	if code, _, errs := cli(t, "log", "--config", cfg, "1"); code != 1 || errs != "agent-loop log: item 1 is in the log of p, q, s: name one with --project\n" {
		t.Errorf("exit %d, stderr %q", code, errs)
	}
}

// TestFR15AC8_NoProjectsToName: with none registered, or a config that can't be
// read, a command without its project names none.
func TestFR15AC8_NoProjectsToName(t *testing.T) {
	bad := writeDeployment(t, nil)
	addConfig(t, bad, "nonsense = \n")
	for _, cfg := range []string{writeDeployment(t, nil), bad} {
		if code, _, errs := cli(t, "mint", "--config", cfg); code != 2 || errs != "agent-loop mint: name one project\nusage: agent-loop mint [--config <path>] <project>\n" {
			t.Errorf("exit %d, stderr %q", code, errs)
		}
	}
	// Nor does one with too many need the list (#670 D5).
	two := writeDeployment(t, map[string]string{"gadgets": gadgets, "widgets": cleanProfile})
	for command, want := range map[string]string{
		"mint":             "usage: agent-loop mint ",
		"project pause":    "usage: agent-loop project ",
		"project resume":   "usage: agent-loop project ",
		"project reload":   "usage: agent-loop project reload ",
		"project remove":   "usage: agent-loop project remove ",
		"project validate": "agent-loop project validate: name one project\n",
		"run --dry-run":    "agent-loop run: name one project\n",
	} {
		args := append(strings.Fields(command), "--config", two, "gadgets", "widgets")
		if code, _, errs := cli(t, args...); code != 2 || !strings.HasPrefix(errs, want) || strings.Contains(errs, "registered") {
			t.Errorf("%s with two projects: exit %d, stderr %q, want %q", command, code, errs, want)
		}
	}
}
