package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"go.temporal.io/api/serviceerror"
	"go.temporal.io/api/workflowservice/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/mayusuk/agent-loop/internal/profile"
	"github.com/mayusuk/agent-loop/internal/workflows"
)

// Project scoping (TECHNICAL-SPEC §6.1 "Project scoping", §11, PRODUCT-SPEC
// FR-15 AC3, #477): server start refuses to start while a removed
// project's workflow runs, and project remove stops a project's workflows
// and removes it from the deployment config.

// temporalWorkflows is the part of the Temporal client these commands use;
// tests replace it with a fake.
type temporalWorkflows interface {
	ListWorkflow(ctx context.Context, req *workflowservice.ListWorkflowExecutionsRequest) (*workflowservice.ListWorkflowExecutionsResponse, error)
	TerminateWorkflow(ctx context.Context, workflowID, runID, reason string, details ...any) error
	SignalWorkflow(ctx context.Context, workflowID, runID, signalName string, arg any) error
}

// runningWorkflowIDs lists the IDs of the namespace's running workflows.
// The IDs are filtered here, not in the query, so any visibility store
// answers it (work plan #477 Risks).
func runningWorkflowIDs(ctx context.Context, c temporalWorkflows) ([]string, error) {
	var ids []string
	var token []byte
	for {
		r, err := c.ListWorkflow(ctx, &workflowservice.ListWorkflowExecutionsRequest{Query: "ExecutionStatus = 'Running'", NextPageToken: token})
		if err != nil {
			return nil, fmt.Errorf("listing the running workflows: %w", err)
		}
		for _, e := range r.GetExecutions() {
			ids = append(ids, e.GetExecution().GetWorkflowId())
		}
		if token = r.GetNextPageToken(); len(token) == 0 {
			return ids, nil
		}
	}
}

// runningProjects are the projects with a project/<name> workflow among the
// running workflows, sorted.
func runningProjects(ids []string) []string {
	var out []string
	for _, id := range ids {
		// The same parse project remove uses, so the command named for a
		// stray project finds the workflow (review R4).
		if name, ok := workflows.ProjectOfWorkflow(id); ok && id == workflows.ProjectID(name) {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// strayProjects are the running projects that the deployment config doesn't
// register, sorted.
func strayProjects(ids []string, dep *profile.Deployment) []string {
	return slices.DeleteFunc(runningProjects(ids), func(name string) bool {
		_, registered := dep.Projects[name]
		return registered
	})
}

// checkNoStrayProjects refuses, before the server starts its workflows,
// while a project workflow of a project the deployment config doesn't
// register runs (TECHNICAL-SPEC §6.1, work plan #477 D4).
func checkNoStrayProjects(ctx context.Context, c temporalWorkflows, dep *profile.Deployment) error {
	ids, err := runningWorkflowIDs(ctx, c)
	if err != nil {
		return err
	}
	stray := strayProjects(ids, dep)
	if len(stray) == 0 {
		return nil
	}
	var b strings.Builder
	fmt.Fprintf(&b, "workflows of projects that aren't registered in %s are still running, and a worker would refuse their work:", configName(dep))
	for _, p := range stray {
		fmt.Fprintf(&b, "\n  %s: stop it with agent-loop project remove %s", workflows.ProjectID(p), p)
	}
	b.WriteString("\nthen start the server again")
	return errors.New(b.String())
}

// configName is the deployment config's path for messages.
func configName(dep *profile.Deployment) string {
	if dep.Path == "" {
		return "the deployment config"
	}
	return dep.Path
}

// projectWorkflowIDs are the running workflows of project p: its project
// workflow first, then its items, mint and plans in ID order (work plan
// #477 D5). An ID's project is read with the parser server start and the
// worker use, so a project whose name extends p's (p/web) is not p's
// (work plan #477 D2, review R4, R6).
func projectWorkflowIDs(ids []string, p string) []string {
	var first, rest []string
	for _, id := range ids {
		switch got, ok := workflows.ProjectOfWorkflow(id); {
		case !ok || got != p:
		case id == workflows.ProjectID(p):
			first = append(first, id)
		default:
			rest = append(rest, id)
		}
	}
	slices.Sort(rest)
	return slices.Compact(append(first, rest...))
}

// removeReason is the termination reason Temporal records.
const removeReason = "agent-loop project remove"

// dialWorkflows dials Temporal for project remove; tests replace it.
var dialWorkflows = func(dep *profile.Deployment) (temporalWorkflows, func(), error) {
	c, err := dialTemporal(dep)
	if err != nil {
		return nil, nil, err
	}
	return c, c.Close, nil
}

// maxWorkflowID is the length of the longest workflow ID Temporal takes, by
// default. The deployment workflow signals the project a register signal names,
// and a longer ID there fails its workflow task, again on each retry, so it
// would handle nothing more for any project (review R1 of #699).
const maxWorkflowID = 1000

// freeSlots has the deployment workflow free the agent-run slots that project
// name held, as it does for a project's fresh run (work plan #477 D9). It is
// sent only once the project's workflows are stopped, touches no other
// project's slots, and can be repeated. told is false when the project can't
// hold a slot: no deployment workflow runs, or Temporal takes no workflow of
// that name.
func freeSlots(ctx context.Context, c temporalWorkflows, name string) (told bool, err error) {
	if len(workflows.ProjectID(name)) > maxWorkflowID {
		return false, nil
	}
	err = c.SignalWorkflow(ctx, workflows.DeploymentID, "", workflows.SignalRegister, workflows.RegisterSignal{WorkflowID: workflows.ProjectID(name), Fresh: true})
	var nf *serviceerror.NotFound
	switch {
	case errors.As(err, &nf):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("the deployment wasn't told to free %s's agent-run slots: %w", name, err)
	}
	return true, nil
}

// projectRemoveIn is where project remove reads the owner's answer.
var projectRemoveIn io.Reader = os.Stdin

// runProjectRemove is agent-loop project remove (TECHNICAL-SPEC §11,
// FR-15 AC3): it stops the project's running workflows, frees its agent-run
// slots and removes its entry from the deployment config, after asking, and
// has a running server drop it. Each step can be repeated. It never writes
// to the project's tracker or repository.
func runProjectRemove(args []string, stdout, stderr io.Writer) int {
	const usage = "project remove [--config <path>] [--yes] <project>"
	fs, cfg := newFlags("project remove", stderr)
	yes := fs.Bool("yes", false, "don't ask before stopping and removing")
	if fs.Parse(args) != nil {
		return usageErr(stderr, usage)
	}
	if fs.NArg() != 1 || fs.Arg(0) == "" {
		return usageProject(stderr, "project remove", usage, *cfg, fs.NArg())
	}
	name := fs.Arg(0)
	fail := func(err error) int {
		fmt.Fprintf(stderr, "agent-loop project remove: %v\n", err)
		return 1
	}
	dep, err := loadDeployment(*cfg)
	if err != nil {
		return fail(err)
	}
	_, registered := dep.Projects[name]
	c, closeC, err := dialWorkflows(dep)
	if err != nil {
		return fail(err)
	}
	defer closeC()
	ctx, stop := untilSignal()
	defer stop()
	ids, err := runningWorkflowIDs(ctx, c)
	if err != nil {
		return fail(err)
	}
	running := projectWorkflowIDs(ids, name)
	if !registered && len(running) == 0 {
		// An earlier removal may have left its slots taken (#695), if the
		// name can have been a project's.
		var told bool
		var err error
		if profile.ValidProjectName(name) {
			told, err = freeSlots(ctx, c, name)
		}
		if err != nil {
			return fail(fmt.Errorf("%w\nNothing else is left to remove: run agent-loop project remove %s again to free them", err, name))
		}
		slots := ""
		if told {
			slots = " The deployment was told to free any agent-run slots it still held."
		}
		return fail(fmt.Errorf("project %q isn't registered in %s and has no running workflows: nothing to remove.%s If a running server still shows it, agent-loop project reload %s drops it", name, configName(dep), slots, name))
	}
	// The config edit is checked before anything is stopped, so a config
	// it can't edit changes nothing (review R3, work plan #477 D7).
	if registered {
		if _, err := unregisteredText(dep.Path, name); err != nil {
			return fail(err)
		}
	}
	fmt.Fprintf(stdout, "Removing project %s:\n", name)
	for _, id := range running {
		fmt.Fprintf(stdout, "  stop %s\n", id)
	}
	if registered {
		fmt.Fprintf(stdout, "  remove [projects.%s] from %s\n", name, configName(dep))
	}
	fmt.Fprintln(stdout, "Its tracker and repository aren't changed: items keep their labels and comments.")
	if !*yes {
		fmt.Fprint(stdout, "Remove it? [y/N] ")
		a, _ := bufio.NewReader(projectRemoveIn).ReadString('\n')
		if a = strings.ToLower(strings.TrimSpace(a)); a != "y" && a != "yes" {
			fmt.Fprintln(stdout, "Nothing changed.")
			return 1
		}
	}
	for _, id := range running {
		if err := c.TerminateWorkflow(ctx, id, "", removeReason); err != nil {
			var nf *serviceerror.NotFound
			if !errors.As(err, &nf) {
				return fail(fmt.Errorf("stopping %s: %w", id, err))
			}
		}
		fmt.Fprintf(stdout, "Stopped %s\n", id)
	}
	// Before the entry goes, so that the same command can be repeated until
	// the slots are free (#695).
	if _, err := freeSlots(ctx, c, name); err != nil {
		left := "Its workflows are stopped"
		if registered {
			left += fmt.Sprintf(", and [projects.%s] is still in %s", name, configName(dep))
		}
		return fail(fmt.Errorf("%w\n%s: run agent-loop project remove %s again to finish", err, left, name))
	}
	if registered {
		if err := unregisterProject(dep.Path, name); err != nil {
			return fail(err)
		}
		fmt.Fprintf(stdout, "Removed [projects.%s] from %s\n", name, configName(dep))
	}
	r, answered, err := tellServer(ctx, dep.API.Socket, name)
	switch {
	case !answered && err == nil:
		fmt.Fprintf(stdout, "No server answers on %s. The next agent-loop server start won't load %s.\n", dep.API.Socket, name)
	case status.Code(err) == codes.NotFound:
		fmt.Fprintf(stdout, "The server had already dropped %s.\n", name)
	case err == nil && r.GetDropped():
		fmt.Fprintf(stdout, "The server dropped %s. Workers close it on their next heartbeat, within 15 seconds.\n", name)
	default:
		if err == nil {
			err = errors.New("the server read the project again and still runs it")
			if ps := r.GetProblems(); r.GetRefused() && len(ps) > 0 {
				err = errors.New(ps[0].GetMessage())
			}
		}
		return fail(fmt.Errorf("the server didn't drop %s: %s\nIts workflows are stopped and it isn't in %s any more. To try again, run agent-loop project reload %s; if the server is older than 0.7.0, restart it", name, rpcMessage(err), configName(dep), name))
	}
	return 0
}

// projectTable matches a [projects.<name>] table header, with the name
// bare or quoted.
var projectTable = regexp.MustCompile(`^\s*\[\s*projects\s*\.\s*("(?:[^"\\]|\\.)*"|'[^']*'|[A-Za-z0-9_-]+)\s*\]\s*(#.*)?$`)

// anyTable matches any table header.
var anyTable = regexp.MustCompile(`^\s*\[`)

// unregisterProject removes the [projects.<name>] table, its keys and the
// blank lines after it from the deployment config at cfg, leaving the rest
// as it was. If the project would still be registered afterwards (it was
// written another way), the file is left as it was and the owner is told
// to remove it by hand (work plan #477 D7).
func unregisterProject(cfg, name string) error {
	text, err := unregisteredText(cfg, name)
	if err != nil {
		return err
	}
	return replaceFile(cfg, text)
}

// unregisteredText is the deployment config at cfg without project name's
// entry; cfg itself isn't changed. It fails when the result doesn't load or
// still registers the project.
func unregisteredText(cfg, name string) ([]byte, error) {
	old, err := os.ReadFile(cfg)
	if err != nil {
		return nil, err
	}
	text := []byte(withoutProject(string(old), name))
	refuse := func(err error) ([]byte, error) {
		return nil, fmt.Errorf("can't remove [projects.%s] from %s (%v), so nothing was changed: remove the project's entry by hand, then run this again", name, cfg, err)
	}
	dep, err := loadText(cfg, text)
	if err != nil {
		return refuse(err)
	}
	if _, still := dep.Projects[name]; still {
		return refuse(errors.New("it is still registered after removing its table"))
	}
	return text, nil
}

// withoutProject is text without the [projects.<name>] table: its header,
// its keys and the blank lines after it. The comments just before the next
// table belong to that table and stay.
func withoutProject(text, name string) string {
	var out, section []string
	in := false
	endSection := func() {
		keep := len(section)
		for keep > 0 {
			t := strings.TrimSpace(section[keep-1])
			if t != "" && !strings.HasPrefix(t, "#") {
				break
			}
			keep--
		}
		for keep < len(section) && !strings.HasPrefix(strings.TrimSpace(section[keep]), "#") {
			keep++
		}
		out = append(out, section[keep:]...)
		section, in = nil, false
	}
	for _, l := range strings.SplitAfter(text, "\n") {
		if in && anyTable.MatchString(l) {
			endSection()
		}
		if m := projectTable.FindStringSubmatch(strings.TrimRight(l, "\r\n")); m != nil && tableKey(m[1]) == name {
			in = true
			continue
		}
		if in {
			section = append(section, l)
		} else {
			out = append(out, l)
		}
	}
	if in {
		endSection()
	}
	return strings.Join(out, "")
}

// tableKey is a TOML key as written: bare, "basic" or 'literal'.
func tableKey(k string) string {
	switch {
	case strings.HasPrefix(k, `"`):
		if s, err := strconv.Unquote(k); err == nil {
			return s
		}
	case strings.HasPrefix(k, `'`):
		return strings.Trim(k, `'`)
	}
	return k
}
