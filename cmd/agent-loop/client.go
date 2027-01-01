package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"google.golang.org/grpc/status"

	"github.com/mayusuk/agent-loop/internal/api"
	apiv1 "github.com/mayusuk/agent-loop/internal/api/v1"
	"github.com/mayusuk/agent-loop/internal/ports"
	"github.com/mayusuk/agent-loop/internal/profile"
)

// callTimeout bounds one API call from the CLI.
const callTimeout = 30 * time.Second

// newFlags returns a command's flag set with the --config flag every
// server command takes.
func newFlags(name string, stderr io.Writer) (*flag.FlagSet, *string) {
	fs := flag.NewFlagSet("agent-loop "+name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	cfg := fs.String("config", "", "the deployment config (default ~/.config/agent-loop/deployment.toml)")
	return fs, cfg
}

// loadDeployment loads the deployment config at path, or at the default
// path when path is empty. A missing default config is the defaults, so
// the CLI finds the default socket (work plan #22 D5).
func loadDeployment(path string) (*profile.Deployment, error) {
	explicit := path != ""
	if !explicit {
		p, err := profile.DefaultDeploymentPath()
		if err != nil {
			return nil, err
		}
		path = p
	}
	if _, err := os.Stat(path); !explicit && errors.Is(err, fs.ErrNotExist) {
		return profile.DefaultDeployment(), nil
	}
	return profile.LoadDeployment(path)
}

// withClient dials the server named by the deployment config and calls fn.
func withClient(cfgPath string, stderr io.Writer, name string, fn func(ctx context.Context, c apiv1.AgentLoopClient) error) int {
	return withClientTimeout(cfgPath, stderr, name, callTimeout, fn)
}

// reloadTimeout is how long project reload waits: the server validates the
// profile, which calls the tracker and code host (work plan #525 D6).
const reloadTimeout = 2 * time.Minute

func withClientTimeout(cfgPath string, stderr io.Writer, name string, timeout time.Duration, fn func(ctx context.Context, c apiv1.AgentLoopClient) error) int {
	dep, err := loadDeployment(cfgPath)
	if err != nil {
		fmt.Fprintf(stderr, "agent-loop %s: %v\n", name, err)
		return 1
	}
	c, closer, err := api.Dial(dep.API.Socket)
	if err != nil {
		fmt.Fprintf(stderr, "agent-loop %s: %v\n", name, err)
		return 1
	}
	defer closer.Close()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	if err := fn(ctx, c); err != nil {
		fmt.Fprintf(stderr, "agent-loop %s: %s\n", name, rpcMessage(err))
		return 1
	}
	return 0
}

// rpcMessage is err without gRPC's prefix.
func rpcMessage(err error) string {
	if st, ok := status.FromError(err); ok {
		return st.Message()
	}
	return err.Error()
}

// tellServer has the server on the socket read the project again, as project
// reload does: init and project remove end with it (TECHNICAL-SPEC §11). With
// no server there, answered is false and there is no error.
func tellServer(ctx context.Context, socket, project string) (r *apiv1.ProjectReloadReply, answered bool, err error) {
	if answered, err = serverListens(socket); err != nil || !answered {
		return nil, answered, err
	}
	c, closer, err := api.Dial(socket)
	if err != nil {
		return nil, true, err
	}
	defer closer.Close()
	ctx, cancel := context.WithTimeout(ctx, reloadTimeout)
	defer cancel()
	r, err = c.ProjectReload(ctx, &apiv1.ProjectReloadRequest{Project: project})
	return r, true, err
}

// serverListens is api.Listening; TestMain keeps the tests from the owner's
// own server with it.
var serverListens = api.Listening

func usageErr(stderr io.Writer, usage string) int {
	fmt.Fprintf(stderr, "usage: agent-loop %s\n", usage)
	return 2
}

// usageProject is usageErr for a command that needs one project. When the call
// has none, it names the registered ones to choose from (PRODUCT-SPEC FR-15 AC8).
func usageProject(stderr io.Writer, name, usage, cfg string, given int) int {
	if given == 0 {
		fmt.Fprintf(stderr, "agent-loop %s: name one project%s\n", name, registeredHint(cfg))
	}
	return usageErr(stderr, usage)
}

// registeredHint lists the projects that the deployment config registers, for
// the end of a message, or is empty when it has none or can't be read.
func registeredHint(cfg string) string {
	dep, err := loadDeployment(cfg)
	if err != nil || len(dep.Projects) == 0 {
		return ""
	}
	return " (registered: " + strings.Join(dep.ProjectNames(), ", ") + ")"
}

func runBoard(args []string, stdout, stderr io.Writer) int {
	fs, cfg := newFlags("board", stderr)
	if fs.Parse(args) != nil || fs.NArg() > 1 {
		return usageErr(stderr, "board [--config <path>] [project]")
	}
	return withClient(*cfg, stderr, "board", func(ctx context.Context, c apiv1.AgentLoopClient) error {
		b, err := c.Board(ctx, &apiv1.BoardRequest{Project: fs.Arg(0)})
		if err != nil {
			return err
		}
		printBoard(stdout, b)
		return nil
	})
}

// printBoard writes the board (FR-11 AC1): the waits that have no label
// first, then one table per project.
func printBoard(w io.Writer, b *apiv1.BoardReply) {
	switch {
	case b.GetDeploymentUnknown():
		fmt.Fprintln(w, "Deployment: state unknown (the deployment workflow isn't answering)")
	case b.GetDeploymentPaused():
		fmt.Fprintln(w, "Deployment: paused (agent-loop resume to resume)")
	}
	for i, p := range b.GetProjects() {
		if i > 0 || b.GetDeploymentPaused() || b.GetDeploymentUnknown() {
			fmt.Fprintln(w)
		}
		var waits []string
		if e := p.GetNotLoaded(); e != "" {
			// First among the waits (TECHNICAL-SPEC §10 "A project that
			// isn't loaded", FR-15 AC5).
			waits = append(waits, "not loaded: "+e)
		}
		for _, h := range p.GetHostsNotLoaded() {
			waits = append(waits, "not loaded on host "+h.GetHost()+": "+h.GetReason())
		}
		if p.GetNoHost() {
			waits = append(waits, "no healthy host has loaded the project")
		}
		if p.GetUnknown() {
			waits = append(waits, "state unknown: "+p.GetError())
		}
		if p.GetPaused() {
			waits = append(waits, "paused")
		}
		if p.GetDailyLimitReached() {
			waits = append(waits, "daily limit reached")
		}
		for _, pl := range p.GetPlans() {
			waits = append(waits, planWait(pl))
		}
		head := "Project " + p.GetName()
		if h := p.GetConfigHash(); h != "" {
			// The config the project runs with (TECHNICAL-SPEC §10, work
			// plan #532 D5).
			head += " (config " + h + " applied " + p.GetConfigApplied() + ")"
		}
		if len(waits) > 0 {
			head += ": " + strings.Join(waits, "; ")
		}
		fmt.Fprintln(w, head)
		if len(p.GetItems()) == 0 {
			fmt.Fprintln(w, "  no claimed items")
			continue
		}
		tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
		fmt.Fprintln(tw, "  ITEM\tSTATE\tROUND\tBLOCKING\tHOST\tIN STATE\tNEXT ACTION\tWAITING ON")
		for _, it := range p.GetItems() {
			fmt.Fprintf(tw, "  %s\t%s\t%d/%d\t%d\t%s\t%s\t%s\t%s\n", it.GetItem(), it.GetState(), it.GetRound(), it.GetRoundsAllowed(),
				it.GetBlocking(), dash(it.GetHost()), (time.Duration(it.GetTimeInStateSeconds()) * time.Second).String(),
				dash(it.GetNextAction()), dash(it.GetWaitReason()))
		}
		tw.Flush()
	}
	printHosts(w, b.GetHosts(), len(b.GetProjects()) > 0 || b.GetDeploymentPaused() || b.GetDeploymentUnknown())
}

// printHosts writes the board's hosts section (FR-11 AC4, work plan #162
// D5): every host with its capabilities, health and the time since its
// last heartbeat.
func printHosts(w io.Writer, hosts []*apiv1.BoardHost, gap bool) {
	if gap {
		fmt.Fprintln(w)
	}
	fmt.Fprintln(w, "Hosts")
	if len(hosts) == 0 {
		fmt.Fprintln(w, "  no workers have started")
		return
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "  NAME\tCAPABILITIES\tHEALTH\tLAST SEEN")
	for _, h := range hosts {
		health, seen := "unhealthy", "-"
		if h.GetHealthy() {
			health = "healthy"
		}
		if s := h.GetLastSeenSecondsAgo(); s >= 0 {
			seen = (time.Duration(s) * time.Second).String() + " ago"
		}
		fmt.Fprintf(tw, "  %s\t%s\t%s\t%s\n", h.GetName(), dash(strings.Join(h.GetCapabilities(), ",")), health, seen)
	}
	tw.Flush()
}

// planWait is a planning wait in the project's header (FR-11 AC1, work
// plan #158 D8).
func planWait(pl *apiv1.BoardPlan) string {
	var detail []string
	for _, s := range []string{pl.GetReason(), pl.GetPlanKey(), pl.GetMintId()} {
		if s != "" {
			detail = append(detail, s)
		}
	}
	if pl.GetProposal() != "" {
		detail = append(detail, "proposal "+pl.GetProposal())
	}
	out := pl.GetState()
	if len(detail) > 0 {
		out += " (" + strings.Join(detail, ", ") + ")"
	}
	if n := pl.GetNextAction(); n != "" {
		out += " -> " + n
	}
	return out
}

// runMint is `agent-loop mint <project>`: it starts the project's mint, or
// prints why it can't and exits 1 (FR-9 AC1, work plan #158 D7).
func runMint(args []string, stdout, stderr io.Writer) int {
	const usage = "mint [--config <path>] <project>"
	fs, cfg := newFlags("mint", stderr)
	if fs.Parse(args) != nil {
		return usageErr(stderr, usage)
	}
	if fs.NArg() != 1 {
		return usageProject(stderr, "mint", usage, *cfg, fs.NArg())
	}
	return withClient(*cfg, stderr, "mint", func(ctx context.Context, c apiv1.AgentLoopClient) error {
		r, err := c.Mint(ctx, &apiv1.MintRequest{Project: fs.Arg(0)})
		if err != nil {
			return err
		}
		fmt.Fprintf(stdout, "Started %s\n", r.GetWorkflowId())
		return nil
	})
}

func dash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

var itemKinds = map[string]apiv1.ItemCommandKind{
	"pause":  apiv1.ItemCommandKind_ITEM_COMMAND_KIND_PAUSE,
	"resume": apiv1.ItemCommandKind_ITEM_COMMAND_KIND_RESUME,
	"abort":  apiv1.ItemCommandKind_ITEM_COMMAND_KIND_ABORT,
}

func runItem(args []string, stdout, stderr io.Writer) int {
	const usage = "item pause|resume|abort [--config <path>] [--project <project>] <item>"
	if len(args) == 0 {
		return usageErr(stderr, usage)
	}
	kind, ok := itemKinds[args[0]]
	fs, cfg := newFlags("item "+args[0], stderr)
	project := fs.String("project", "", "the item's project, when its key is on the board of more than one")
	if !ok || fs.Parse(args[1:]) != nil || fs.NArg() != 1 {
		return usageErr(stderr, usage)
	}
	return withClient(*cfg, stderr, "item "+args[0], func(ctx context.Context, c apiv1.AgentLoopClient) error {
		r, err := c.ItemCommand(ctx, &apiv1.ItemCommandRequest{Project: *project, Item: fs.Arg(0), Command: kind})
		if err != nil {
			return err
		}
		if r.GetEndedStuck() {
			fmt.Fprintf(stdout, "%s The item is set to aborted in about 2 minutes, once no agent of that run can still act.\n", endedText(r.GetWorkflowId(), r.GetAlreadyEnded()))
			return nil
		}
		fmt.Fprintf(stdout, "Sent %s to %s\n", args[0], r.GetWorkflowId())
		return nil
	})
}

// endedText says what a restart or an abort did with the workflow's run. It
// never claims to have ended a run that was over before (#717 D2).
func endedText(id string, already bool) string {
	if already {
		return fmt.Sprintf("The run of %s had already ended.", id)
	}
	return fmt.Sprintf("Ended the stuck run of %s.", id)
}

// runRestart is `agent-loop restart <workflow>`: it ends the run of an item,
// mint or plan that the server couldn't move to its build, and the project
// starts the work again (FR-12 AC5, TECHNICAL-SPEC §11, #704). A plan whose run
// was stopped by something else is started again too (#717 D2).
func runRestart(args []string, stdout, stderr io.Writer) int {
	fs, cfg := newFlags("restart", stderr)
	if fs.Parse(args) != nil || fs.NArg() != 1 {
		return usageErr(stderr, "restart [--config <path>] <workflow>, for example restart item/my-project/42")
	}
	return withClient(*cfg, stderr, "restart", func(ctx context.Context, c apiv1.AgentLoopClient) error {
		r, err := c.Restart(ctx, &apiv1.RestartRequest{Workflow: fs.Arg(0)})
		if err != nil {
			return err
		}
		id := r.GetWorkflowId()
		fmt.Fprint(stdout, endedText(id, r.GetAlreadyEnded()), " ")
		if project, ok := strings.CutPrefix(id, "mint/"); ok {
			fmt.Fprintf(stdout, "To mint again, wait 2 minutes, close its plan proposal if it opened one, and run agent-loop mint %s.\n", project)
			return nil
		}
		if strings.HasPrefix(id, "plan/") && r.GetAlreadyEnded() {
			// What else stopped it can have done so after the plan was finished.
			fmt.Fprintln(stdout, "If the plan isn't finished, it starts again now, and continues in about 2 minutes, once no agent of that run can still act.")
			return nil
		}
		fmt.Fprintln(stdout, "It starts again now, and continues in about 2 minutes, once no agent of that run can still act.")
		return nil
	})
}

var pauseKinds = map[string]apiv1.PauseCommandKind{
	"pause":  apiv1.PauseCommandKind_PAUSE_COMMAND_KIND_PAUSE,
	"resume": apiv1.PauseCommandKind_PAUSE_COMMAND_KIND_RESUME,
}

func runProject(args []string, stdout, stderr io.Writer) int {
	const usage = "project validate|pause|resume|reload [--dry-run]|remove [--config <path>] <project> | project check-environment [<dir>]"
	if len(args) == 0 {
		return usageErr(stderr, usage)
	}
	switch args[0] {
	case "validate":
		return runValidate(args[1:], stdout, stderr)
	case "check-environment":
		return runCheckEnvironment(args[1:], stdout, stderr)
	case "reload":
		return runProjectReload(args[1:], stdout, stderr)
	case "remove":
		return runProjectRemove(args[1:], stdout, stderr)
	}
	kind, ok := pauseKinds[args[0]]
	fs, cfg := newFlags("project "+args[0], stderr)
	if !ok || fs.Parse(args[1:]) != nil {
		return usageErr(stderr, usage)
	}
	if fs.NArg() != 1 {
		return usageProject(stderr, "project "+args[0], usage, *cfg, fs.NArg())
	}
	return withClient(*cfg, stderr, "project "+args[0], func(ctx context.Context, c apiv1.AgentLoopClient) error {
		r, err := c.ProjectCommand(ctx, &apiv1.ProjectCommandRequest{Project: fs.Arg(0), Command: kind})
		if err != nil {
			return err
		}
		fmt.Fprintf(stdout, "Sent %s to %s\n", args[0], r.GetWorkflowId())
		return nil
	})
}

// runProjectReload is `agent-loop project reload <project>` (FR-12 AC5, FR-15
// AC6, TECHNICAL-SPEC §11): the server reads the project's entry and profile
// again, and loads, reloads or drops it. A profile with errors is refused: the
// problems are printed as project validate prints them, and it exits 1
// (work plan #525 D2, D5).
func runProjectReload(args []string, stdout, stderr io.Writer) int {
	const usage = "project reload [--dry-run] [--config <path>] <project>"
	fs, cfg := newFlags("project reload", stderr)
	dry := fs.Bool("dry-run", false, "list what a reload would change, and send nothing")
	if fs.Parse(args) != nil {
		return usageErr(stderr, usage)
	}
	if fs.NArg() != 1 {
		return usageProject(stderr, "project reload", usage, *cfg, fs.NArg())
	}
	project := fs.Arg(0)
	return withClientTimeout(*cfg, stderr, "project reload", reloadTimeout, func(ctx context.Context, c apiv1.AgentLoopClient) error {
		r, err := c.ProjectReload(ctx, &apiv1.ProjectReloadRequest{Project: project, DryRun: *dry})
		if err != nil {
			return err
		}
		return printReload(stdout, project, r, *dry)
	})
}

// printReload prints what a reload, or a dry run of one, did (TECHNICAL-SPEC
// §11 "Project reload"). A refused one is an error.
func printReload(stdout io.Writer, project string, r *apiv1.ProjectReloadReply, dry bool) error {
	if r.GetDropped() {
		if dry {
			fmt.Fprintf(stdout, "%s isn't in the deployment config any more: a reload would drop it.\n", project)
		} else {
			fmt.Fprintf(stdout, "Dropped %s: it isn't in the deployment config any more.\n", project)
		}
		if ids := r.GetRunning(); len(ids) > 0 {
			fmt.Fprintf(stdout, "A reload stops no workflow, and these still run: %s\n", strings.Join(ids, ", "))
			fmt.Fprintf(stdout, "Stop them with agent-loop project remove %s: until then they wait, and server start refuses to start.\n", project)
		}
		if dry {
			fmt.Fprintf(stdout, "Dry run: nothing was sent to %s.\n", project)
		}
		return nil
	}
	var probs []ports.Problem
	for _, p := range r.GetProblems() {
		probs = append(probs, ports.Problem{Severity: ports.Severity(p.GetSeverity()), Code: p.GetCode(), Message: p.GetMessage(), Hint: p.GetHint()})
	}
	if len(probs) > 0 {
		printProblems(stdout, project, probs)
	}
	if r.GetRefused() {
		if dry {
			return fmt.Errorf("%s's profile has errors; a reload would be refused", project)
		}
		return fmt.Errorf("%s's profile has errors; the running config is unchanged", project)
	}
	switch ch := strings.Join(r.GetServerChanges(), ", "); {
	case r.GetLoaded() && dry:
		fmt.Fprintf(stdout, "The server doesn't run %s: a reload would load and start it.\n", project)
	case r.GetLoaded():
		fmt.Fprintf(stdout, "Loaded %s and started %s. Running workers load it on their next heartbeat, within 15 seconds.\n", project, r.GetWorkflowId())
	case dry && ch != "":
		// The same lists, as a preview (work plan #532 D6).
		fmt.Fprintf(stdout, "Server settings a reload would apply: %s\n", ch)
	case dry:
		fmt.Fprintln(stdout, "No server setting would change.")
	case ch != "":
		fmt.Fprintf(stdout, "Reloaded %s\nServer settings applied: %s\n", r.GetWorkflowId(), ch)
	default:
		fmt.Fprintf(stdout, "Reloaded %s\nNo server setting changed.\n", r.GetWorkflowId())
	}
	if ch := r.GetWorkerChanges(); len(ch) > 0 {
		fmt.Fprintf(stdout, "Worker settings changed since the server loaded the project (they apply when the workers restart): %s\n", strings.Join(ch, ", "))
	}
	for _, h := range r.GetOlderHosts() {
		fmt.Fprintf(stdout, "The worker on %s runs %s with older settings: restart it.\n", h, project)
	}
	if dry {
		fmt.Fprintf(stdout, "Dry run: nothing was sent to %s.\n", project)
	}
	return nil
}

func runDeploymentCommand(name string) func(args []string, stdout, stderr io.Writer) int {
	return func(args []string, stdout, stderr io.Writer) int {
		fs, cfg := newFlags(name, stderr)
		if fs.Parse(args) != nil || fs.NArg() != 0 {
			return usageErr(stderr, name+" [--config <path>]")
		}
		return withClient(*cfg, stderr, name, func(ctx context.Context, c apiv1.AgentLoopClient) error {
			r, err := c.DeploymentCommand(ctx, &apiv1.DeploymentCommandRequest{Command: pauseKinds[name]})
			if err != nil {
				return err
			}
			fmt.Fprintf(stdout, "Sent %s to %s\n", name, r.GetWorkflowId())
			return nil
		})
	}
}

func runLog(args []string, stdout, stderr io.Writer) int {
	fs, cfg := newFlags("log", stderr)
	project := fs.String("project", "", "the item's project, when its key is in the log of more than one")
	if fs.Parse(args) != nil || fs.NArg() != 1 {
		return usageErr(stderr, "log [--config <path>] [--project <project>] <item>")
	}
	return withClient(*cfg, stderr, "log", func(ctx context.Context, c apiv1.AgentLoopClient) error {
		r, err := c.ItemLog(ctx, &apiv1.ItemLogRequest{Project: *project, Item: fs.Arg(0)})
		if err != nil {
			return err
		}
		printLog(stdout, r)
		return nil
	})
}

// printLog writes an item's log, one line per entry (FR-11 AC2).
func printLog(w io.Writer, r *apiv1.ItemLogReply) {
	for _, e := range r.GetEntries() {
		at := time.Unix(0, e.GetAtUnixNano()).Local().Format(time.RFC3339)
		switch e.GetKind() {
		case "decision":
			line := fmt.Sprintf("%s  decision  %s: %s -> %s", at, e.GetEvent(), e.GetFromState(), e.GetToState())
			if e.GetRule() != "" {
				line += " (" + e.GetRule() + ")"
			}
			if len(e.GetActions()) > 0 {
				line += "; " + strings.Join(e.GetActions(), ", ")
			}
			fmt.Fprintln(w, line)
		case "run_start":
			fmt.Fprintf(w, "%s  start     %s%s attempt %d on %s (run %s)\n", at, e.GetStage(), kindSuffix(e.GetRunKind()), e.GetAttempt(), dash(e.GetHost()), e.GetRunId())
		case "run_end":
			fmt.Fprintf(w, "%s  end       %s%s attempt %d: %s, log %s\n", at, e.GetStage(), kindSuffix(e.GetRunKind()), e.GetAttempt(), dash(e.GetResult()), dash(e.GetLogPath()))
		}
	}
}

func kindSuffix(k string) string {
	if k == "" {
		return ""
	}
	return " (" + k + ")"
}
