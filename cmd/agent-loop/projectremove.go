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

// strayProjects are the projects with a running project/<name> workflow
// that the deployment config doesn't register, sorted.
func strayProjects(ids []string, dep *profile.Deployment) []string {
	var out []string
	for _, id := range ids {
		name, ok := strings.CutPrefix(id, "project/")
		if !ok || name == "" {
			continue
		}
		if _, reg := dep.Projects[name]; !reg && !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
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
// #477 D5).
func projectWorkflowIDs(ids []string, p string) []string {
	var first, rest []string
	for _, id := range ids {
		if got, ok := workflows.ProjectOfWorkflow(id); !ok || got != p {
			continue
		}
		if id == workflows.ProjectID(p) {
			first = append(first, id)
		} else {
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

// projectRemoveIn is where project remove reads the owner's answer.
var projectRemoveIn io.Reader = os.Stdin

// runProjectRemove is agent-loop project remove (TECHNICAL-SPEC §11,
// FR-15 AC3): it stops the project's running workflows and removes its
// entry from the deployment config, after asking. It never writes to the
// project's tracker or repository.
func runProjectRemove(args []string, stdout, stderr io.Writer) int {
	const usage = "project remove [--config <path>] [--yes] <project>"
	fs, cfg := newFlags("project remove", stderr)
	yes := fs.Bool("yes", false, "don't ask before stopping and removing")
	if fs.Parse(args) != nil || fs.NArg() != 1 || fs.Arg(0) == "" {
		return usageErr(stderr, usage)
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
		return fail(fmt.Errorf("project %q isn't registered in %s and has no running workflows: nothing to remove", name, configName(dep)))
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
	if len(running) > 0 {
		// The deployment frees the slots the project's run held, as it does
		// for a project's fresh run (work plan #477 D6).
		err := c.SignalWorkflow(ctx, workflows.DeploymentID, "", workflows.SignalRegister, workflows.RegisterSignal{WorkflowID: workflows.ProjectID(name), Fresh: true})
		var nf *serviceerror.NotFound
		if err != nil && !errors.As(err, &nf) {
			fmt.Fprintf(stderr, "agent-loop project remove: warning: the deployment wasn't told to free %s's agent-run slots: %v\n", name, err)
		}
	}
	if registered {
		if err := unregisterProject(dep.Path, name); err != nil {
			return fail(err)
		}
		fmt.Fprintf(stdout, "Removed [projects.%s] from %s\n", name, configName(dep))
	}
	fmt.Fprintln(stdout, "Restart agent-loop server and every worker so they stop serving it.")
	return 0
}

// projectTable matches a [projects.<name>] table header, with the name
// bare or quoted.
var projectTable = regexp.MustCompile(`^\s*\[\s*projects\s*\.\s*("(?:[^"\\]|\\.)*"|'[^']*'|[A-Za-z0-9_-]+)\s*\]\s*(#.*)?$`)

// anyTable matches any table header.
var anyTable = regexp.MustCompile(`^\s*\[`)

// unregisterProject removes the [projects.<name>] table, its keys and the
// blank lines after it from the deployment config at cfg, leaving the rest
// as it was. If the project is still registered afterwards (it was written
// another way), the file is restored and the owner is told to remove it
// by hand (work plan #477 D7).
func unregisterProject(cfg, name string) error {
	old, err := os.ReadFile(cfg)
	if err != nil {
		return err
	}
	var out, section []string
	in := false
	// endSection keeps the comments just before the next table, which
	// belong to it, and drops the rest of the removed table.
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
	for _, l := range strings.SplitAfter(string(old), "\n") {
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
	if err := os.WriteFile(cfg, []byte(strings.Join(out, "")), 0o600); err != nil {
		return err
	}
	dep, err := profile.LoadDeployment(cfg)
	if err == nil {
		if _, still := dep.Projects[name]; !still {
			return nil
		}
		err = errors.New("it is still registered")
	}
	_ = os.WriteFile(cfg, old, 0o600)
	return fmt.Errorf("couldn't remove [projects.%s] from %s (%v), so the file is left as it was: remove the project's entry by hand", name, cfg, err)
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
