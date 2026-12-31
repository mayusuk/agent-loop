// Package stage holds the stage subcommands' bodies: each builds the
// prompt, runs Claude Code in the workspace, converts the agent's draft and
// does the stage's git work (plan T5–T7).
package stage

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/handlers/internal/claude"
	"github.com/mayusuk/agent-loop/handlers/internal/draft"
	"github.com/mayusuk/agent-loop/handlers/internal/gitx"
	"github.com/mayusuk/agent-loop/handlers/internal/prompt"
	"github.com/mayusuk/agent-loop/handlers/internal/run"
)

// EnvDraft is the draft path in claude's environment (plan D1).
const EnvDraft = "AGENT_LOOP_CLAUDE_DRAFT"

// DraftName is the draft's file name in its private directory (work plan D1).
const DraftName = "agent-draft.json"

// environmentNothingPushed is the reason of an environment fix that
// committed nothing, in the worker's words (INTEGRATION-SPEC §3.6).
const environmentNothingPushed = "an environment_failed run pushed nothing (FR-3 AC5)"

// Env is what a stage reads from the handler's environment.
type Env struct {
	// Getenv reads one variable.
	Getenv func(string) string
	// Environ is the environment claude starts with; EnvDraft is added.
	Environ []string
	// InContainer checks that the run is in the docker runner's
	// container (claude.SandboxMode). Nil means claude.InContainer.
	InContainer func() error
	// withDeadline is claude.Options.WithDeadline. Nil outside tests.
	withDeadline func(context.Context, time.Time) (context.Context, context.CancelFunc)
}

// Implement runs the implement stage (plan T5). An environment fix
// (environment_failed mode) differs in its prompt and in the reason when
// nothing was committed (INTEGRATION-SPEC §3.6).
func Implement(ctx context.Context, r *run.Run, f prompt.Flags, env Env) contract.Result {
	in := r.Input
	ws := in.Workspace
	// git after claude is bounded by the input deadline itself.
	if dl, err := time.Parse(time.RFC3339, in.Deadline); err == nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, dl)
		defer cancel()
	}

	if err := checkWorkspace(ctx, ws); err != nil {
		return run.Failed(err.Error())
	}

	res := agent(ctx, r, f, env, nil, nil)
	if res.Result != contract.OutcomeDone {
		return res
	}

	head, err := gitx.Head(ctx, ws.Path)
	if err != nil {
		return withUsage(run.Failed(err.Error()), res.Usage)
	}
	if head == ws.Head && prompt.EnvironmentFix(in) {
		return withUsage(run.Failed(environmentNothingPushed), res.Usage)
	}
	if head == ws.Head {
		return withUsage(run.Failed("no new commit since "+ws.Head), res.Usage)
	}
	if ok, err := gitx.IsAncestor(ctx, ws.Path, ws.Head, head); err != nil {
		return withUsage(run.Failed(err.Error()), res.Usage)
	} else if !ok {
		return withUsage(run.Failed(fmt.Sprintf("HEAD %s does not build on %s; nothing was pushed", head, ws.Head)), res.Usage)
	}
	if dirty, err := gitx.Dirty(ctx, ws.Path); err == nil && dirty {
		r.Logf("uncommitted changes in the workspace are not pushed")
	}
	if err := gitx.Push(ctx, ws.Path, head, ws.Branch, r.Log()); err != nil {
		return withUsage(run.Failed(fmt.Sprintf("push to %s failed: %v", ws.Branch, err)), res.Usage)
	}
	r.Logf("pushed %s to %s", head, ws.Branch)
	res.Done.Implement.Head = head
	return res
}

// checkWorkspace checks the workspace is on the input's branch at its
// head (work plan D2).
func checkWorkspace(ctx context.Context, ws contract.Workspace) error {
	branch, err := gitx.Branch(ctx, ws.Path)
	if err != nil {
		return fmt.Errorf("the workspace is not usable: %v", err)
	}
	if branch != ws.Branch {
		if branch == "" {
			branch = "a detached HEAD"
		}
		return fmt.Errorf("the workspace is on %s, not %s", branch, ws.Branch)
	}
	head, err := gitx.Head(ctx, ws.Path)
	if err != nil {
		return fmt.Errorf("the workspace is not usable: %v", err)
	}
	if head != ws.Head {
		return fmt.Errorf("the workspace head is %s, not %s", head, ws.Head)
	}
	return nil
}

// agent builds the prompt, runs claude and converts its draft, applying
// fix to a done draft if fix is not nil. Problems, when not empty, makes
// it a fix pass whose prompt lists them (real-mint plan D4). A claude
// that did not end cleanly is failed, whatever draft it left (work plan
// D5). Usage is set on every result once claude started (work plan D6).
func agent(ctx context.Context, r *run.Run, f prompt.Flags, env Env, fix draft.Fix, problems []string) contract.Result {
	in := r.Input
	stopAt, err := claude.StopAt(in.Deadline, f.Margin(claude.DefaultMargin))
	if err != nil {
		return run.Failed(err.Error())
	}
	// The sandbox is required unless --unsandboxed; claude never starts
	// without it (plan T8, D12, TECHNICAL-SPEC §7.2). In the docker
	// runner's container, the container is the sandbox (work plan #206).
	inContainer := env.InContainer
	if inContainer == nil {
		inContainer = claude.InContainer
	}
	mode, err := claude.SandboxMode(env.Getenv, f.Unsandboxed, inContainer)
	if err != nil {
		return run.Failed(err.Error())
	}
	switch {
	case mode.Container:
		r.Logf("%s", claude.ContainerNote)
	case mode.Unsandboxed():
		r.Logf("%s", claude.UnsandboxedWarning)
	}
	bin, err := claude.Find(f.Claude, env.Getenv)
	if err != nil {
		return run.Failed(err.Error())
	}
	dir, err := os.MkdirTemp("", "agent-loop-claude-")
	if err != nil {
		return run.Failed("cannot make the draft directory: " + err.Error())
	}
	defer os.RemoveAll(dir)
	draftPath := filepath.Join(dir, DraftName)

	p, err := prompt.Build(ctx, prompt.Options{
		Input:     in,
		InputPath: env.Getenv(run.EnvInput),
		DraftPath: draftPath,
		Skill:     f.Skill,
		// The container is known from AGENT_LOOP_SANDBOX, not from
		// environment, which a local environment fix has too (§3.6).
		InContainer: mode.Container,
		Logf:        r.Logf,
		Problems:    problems,
	})
	if err != nil {
		return run.Failed(err.Error())
	}

	if mode.Settings != "" {
		// A sandboxed run uses only some of the repository's own Claude Code
		// files (TECHNICAL-SPEC §7.2, agent-loop work plan #689 D8).
		notes, err := claude.ProjectFiles(ctx, in.Workspace.Path)
		if err != nil {
			return run.Failed(err.Error())
		}
		for _, n := range notes {
			r.Logf("%s", n)
		}
	}

	if len(f.Agent) > 0 {
		// The run log goes through the worker's redactor (TECHNICAL-SPEC
		// §7.2, work plan #479 D3).
		r.Logf("agent flags: %q", f.Agent)
	}
	out, err := claude.Run(ctx, claude.Options{
		Bin:    bin,
		Args:   mode.Args(f.Agent, p.Text),
		Dir:    in.Workspace.Path,
		Env:    append(append([]string(nil), env.Environ...), EnvDraft+"="+draftPath),
		StopAt: stopAt,
		Stdout: r.Log(),
		Stderr: r.Log(),

		WithDeadline: env.withDeadline,
	})
	if err != nil && errors.Is(err, claude.ErrTimeLimit) {
		return withUsage(run.Failed("time limit reached"), out.Usage)
	}
	if l := out.Limit; l != nil && !l.RetryAt.IsZero() && ctx.Err() == nil {
		// Claude's usage or rate limit: agent-loop waits until it resets
		// without using an attempt (v0.2 plan D13).
		return withUsage(limited(l, claude.Scope(env.Getenv)), out.Usage)
	}
	if err != nil {
		return withUsage(run.Failed(err.Error()), out.Usage)
	}
	return withUsage(draft.ConvertWith(in, draftPath, r.Out, fix), out.Usage)
}

// limited is failed with retry_at and scope for a run Claude's limit
// stopped (INTEGRATION-SPEC §5.1, agent-loop work plan #178 D13).
func limited(l *claude.Limit, scope string) contract.Result {
	at := l.RetryAt.UTC().Format(time.RFC3339)
	res := run.Failed("Claude's usage limit is reached; it resets at " + at)
	res.Failed.RetryAt, res.Failed.Scope = &at, &scope
	return res
}

func withUsage(res contract.Result, u *contract.Usage) contract.Result {
	res.Usage = u
	return res
}
