package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"slices"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/mayusuk/agent-loop/internal/profile"
	"github.com/mayusuk/agent-loop/internal/runners"
	"github.com/mayusuk/agent-loop/internal/secrets"
)

// The handler setup hook (INTEGRATION-SPEC §3.5, plan D12): a handler may
// provide `<program> init --check`, which reports whether the repository
// is set up for it, and `<program> init`, which sets it up after asking.
// agent-loop init runs them in step 6.

// HookNoSetup is the exit code of a handler that has no setup hook (the
// usage exit code of sysexits.h, EX_USAGE).
const HookNoSetup = 64

// Seams the tests replace.
var (
	// hookTimeout stops a hung hook (work plan #167 D5).
	hookTimeout = 10 * time.Minute
	// hookGrace is how long a stopped hook has between SIGTERM and SIGKILL.
	hookGrace = 5 * time.Second
)

// hookResult is how a hook run ended.
type hookResult struct {
	code     int    // the exit code, or -1 when a signal ended it
	output   string // the check form's output (see hookForm)
	timedOut bool
}

// hookForm is how a hook runs and what of its output is kept.
type hookForm int

const (
	// hookCheck has no stdin; stdout and stderr share one pipe, so the
	// captured output keeps the order the hook wrote it (init --check).
	hookCheck hookForm = iota
	// hookCheckStderr has no stdin; only stderr is captured and stdout
	// goes to the null device (check-args, work plan #479 D7).
	hookCheckStderr
	// hookInteractive gets in and out, and the terminal when in is one
	// (init).
	hookInteractive
)

// handlerPrograms are the distinct programs (command[0]) of the stages, in
// the order implement, review, address, then the other stages by name
// (work plan #167 D2).
func handlerPrograms(stages map[string][]string) []string {
	names := []string{profile.StageImplement, profile.StageReview, profile.StageAddress}
	var rest []string
	for st := range stages {
		if !slices.Contains(names, st) {
			rest = append(rest, st)
		}
	}
	slices.Sort(rest)
	var out []string
	for _, st := range append(names, rest...) {
		if cmd := stages[st]; len(cmd) > 0 && !slices.Contains(out, cmd[0]) {
			out = append(out, cmd[0])
		}
	}
	return out
}

// stageEnv are the stage-contract variables (§3.1) a stage run gets from
// the worker. The hook isn't a stage run, so it never gets them, even when
// the owner's shell has them set.
var stageEnv = []string{"AGENT_LOOP_INPUT", "AGENT_LOOP_RESULT", "AGENT_LOOP_OUT", "AGENT_LOOP_CONTRACT", runners.ClaudeSettingsEnv, runners.SandboxEnv}

// hookEnv is the owner's environment without agent-loop's secrets (the
// env-file secrets, AGENT_LOOP_SECRET_*) and without the stage-contract
// variables. Everything else is kept, including agent-loop's non-secret
// settings such as AGENT_LOOP_CLAUDE_BIN and the owner's own GH_TOKEN
// (plan D12, work plan #167 D1).
func hookEnv(environ []string) []string {
	var out []string
	for _, kv := range environ {
		k, _, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(k, secrets.EnvPrefix) || slices.Contains(stageEnv, k) {
			continue
		}
		out = append(out, kv)
	}
	return out
}

// runHook runs `prog args...` in dir, in its own process group, and stops
// the group at hookTimeout. The check form (interactive false) has no stdin
// and its output is captured. The interactive form gets in and out, and,
// when in is a terminal, the terminal for the run (work plan #167 D6).
func runHook(ctx context.Context, prog string, args []string, dir string, env []string, interactive bool, in io.Reader, out io.Writer) (hookResult, error) {
	form := hookCheck
	if interactive {
		form = hookInteractive
	}
	return runHookForm(ctx, prog, args, dir, env, form, in, out)
}

// runHookForm is runHook with the form named (hookForm).
func runHookForm(ctx context.Context, prog string, args []string, dir string, env []string, form hookForm, in io.Reader, out io.Writer) (hookResult, error) {
	interactive := form == hookInteractive
	cmd := exec.Command(prog, args...)
	cmd.Dir = dir
	cmd.Env = env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = hookGrace
	var buf bytes.Buffer
	tty := -1
	if interactive {
		if f, ok := in.(*os.File); ok {
			cmd.Stdin = f
			if _, err := unix.IoctlGetInt(int(f.Fd()), unix.TIOCGPGRP); err == nil {
				tty = int(f.Fd())
				cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Foreground: true, Ctty: tty}
			}
		}
		cmd.Stdout, cmd.Stderr = out, out
	} else if form == hookCheckStderr {
		cmd.Stderr = &buf // stdout is nil: the null device
	} else {
		// One writer for both: exec gives the hook a single pipe, so the
		// output keeps its order.
		cmd.Stdout, cmd.Stderr = &buf, &buf
	}
	if tty >= 0 {
		// init's group gets the terminal back after the run; it is in the
		// background then, so SIGTTOU is ignored while it takes it back.
		// Only then: an ignored signal is inherited, and the hook must
		// start with the default.
		defer func() {
			signal.Ignore(syscall.SIGTTOU)
			_ = unix.IoctlSetPointerInt(tty, unix.TIOCSPGRP, syscall.Getpgrp())
			signal.Reset(syscall.SIGTTOU)
		}()
	}
	if err := cmd.Start(); err != nil {
		return hookResult{}, err
	}
	pgid := cmd.Process.Pid
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	limit := time.NewTimer(hookTimeout)
	defer limit.Stop()

	var res hookResult
	var werr error
	select {
	case werr = <-done:
	case <-limit.C:
		res.timedOut = true
		werr = stopHook(pgid, done)
	case <-ctx.Done():
		werr = stopHook(pgid, done)
	}
	res.output = buf.String()
	res.code = -1
	var ee *exec.ExitError
	switch {
	case werr == nil:
		res.code = 0
	case errors.As(werr, &ee):
		res.code = ee.ExitCode()
	case errors.Is(werr, exec.ErrWaitDelay):
		res.code = cmd.ProcessState.ExitCode()
	}
	if res.timedOut {
		res.code = -1
	}
	return res, ctx.Err()
}

// stopHook sends SIGTERM to the process group, then SIGKILL after
// hookGrace if the hook hasn't ended, and returns its wait error.
func stopHook(pgid int, done <-chan error) error {
	_ = syscall.Kill(-pgid, syscall.SIGTERM)
	t := time.NewTimer(hookGrace)
	defer t.Stop()
	select {
	case err := <-done:
		_ = syscall.Kill(-pgid, syscall.SIGKILL)
		return err
	case <-t.C:
	}
	_ = syscall.Kill(-pgid, syscall.SIGKILL)
	return <-done
}

// setupHooks is step 6's hook part: for each program, the check, then, if
// the repository needs setup and the owner agrees, the setup (§12.2 step 6,
// work plan #167 D3, D4).
func (o *initOptions) setupHooks(ctx context.Context, red *secrets.Redactor, progs []string, repoDir string) {
	env := hookEnv(os.Environ())
	failed := func() {
		if o.check {
			o.drift++
		} else {
			o.errs++
		}
	}
	for _, prog := range progs {
		res, err := runHook(ctx, prog, []string{"init", "--check"}, repoDir, env, false, nil, nil)
		switch {
		case err != nil:
			o.warn("%s init --check couldn't run: %s", prog, red.Redact(err.Error()))
			failed()
			continue
		case res.timedOut:
			o.warn("%s init --check ran past %s and was stopped", prog, hookTimeout)
			failed()
			continue
		case res.code == HookNoSetup:
			o.note("%s: no setup", prog)
			continue
		case res.code == 0:
			o.note("%s: the repository is ready", prog)
			continue
		}
		o.note("%s: the repository needs setup (init --check exited %d):", prog, res.code)
		for _, l := range strings.Split(strings.TrimRight(red.Redact(res.output), "\n"), "\n") {
			if l != "" {
				o.note("  %s", l)
			}
		}
		if !o.confirm("Run it?", []string{fmt.Sprintf("run %s init in %s (it may change files there; it asks before it does)", prog, repoDir)}) {
			continue
		}
		res, err = runHook(ctx, prog, []string{"init"}, repoDir, env, true, stdin, o.out)
		switch {
		case err != nil:
			o.warn("%s init couldn't run: %s", prog, red.Redact(err.Error()))
			o.errs++
		case res.timedOut:
			o.warn("%s init ran past %s and was stopped", prog, hookTimeout)
			o.errs++
		case res.code != 0:
			o.warn("%s init exited %d", prog, res.code)
			o.errs++
		default:
			o.note("done")
		}
	}
}
