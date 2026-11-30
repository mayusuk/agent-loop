# Work plan: Run the handlers' setup hook from `agent-loop init`

**Issue:** [#167](https://github.com/mayusuk/agent-loop/issues/167) (feature)
**Branch:** `issue/167-run-the-handlers-setup-hook-from-agent`
**Base:** `origin/main @ 04b1997` (checked before branching)
**Status:** Done

## Summary

`agent-loop init` step 6 now runs each distinct handler program's optional setup hook: `<program> init --check` first, then, after the owner agrees (or with `--yes`), `<program> init`. Exit 64 means the handler has no setup. `init --check` counts a failing check as drift. The hook runs in the repository root with the owner's environment minus agent-loop's secrets, under a time limit that stops its whole process group.

## Context

- Plan `docs/plans/2026-11-25-v0-2-minter-materialise-and-multiple.md`, task T14 and decision D12 (owner: add the hook to agent-loop; the Claude-specific checks live in `agent-loop-claude init`, planned separately).
- INTEGRATION-SPEC §3 (handler invocation) and §12.2 step 6 (`init` handlers step); PRODUCT-SPEC FR-1 AC5, NFR-4.
- `cmd/agent-loop/init.go`: the nine steps, the `confirm` helper (shows changes, counts them as drift with `--check`, accepts with `--yes`), the step-6 code that lists each stage's command and runs `claudeCheck`.
- `internal/runners/local.go`: how a stage run is put in its own process group and stopped (SIGTERM, then SIGKILL to the group); `secrets.EnvPrefix` (`AGENT_LOOP_SECRET_`).
- `handlers/cmd/agent-loop-claude`: the starter handler exits 2 on an unknown subcommand, so today `agent-loop-claude init --check` would read as "needs setup".

## Approach

- New `cmd/agent-loop/handlerhook.go`:
  - `handlerPrograms(stages)`: the distinct `command[0]` values of the profile's stages, in stage order (implement, review, address, then any other stage, sorted).
  - `runHook(ctx, prog, args, dir, interactive)`: runs the program in the repository root with `hookEnv()`, in its own process group, under `hookTimeout` (seam, default 10 minutes). The check form captures its output and has no stdin; the interactive form gets init's stdin and stdout when they are files. When stdin is a terminal, the hook's group is put in the terminal's foreground and init's group is put back after, so the hook can read the terminal. At the limit, SIGTERM to the group, SIGKILL after a grace period.
  - `hookEnv(environ, secrets)`: the owner's environment without any `AGENT_LOOP_*` variable and without any variable whose value is a secret init holds (the owner's login).
- `init.go` step 6: after listing the stages (and the claude check), for each program: run the check; 64 → "no setup"; 0 → "ready"; a timeout or start failure → a warning that counts as a failed step (drift with `--check`); other → show the output, then `confirm("Run it?", ["run <prog> init in <repo>"])`; if accepted, run `<prog> init` interactively and report done, its exit code, or the timeout.
- `agent-loop-claude init`: answers exit 64 ("no repository setup in this release") until its own `init` lands (D12), so the starter handler counts as "no setup".
- Specs and docs: INTEGRATION-SPEC §3.5 (new subsection: the optional setup hook, outside the stage contract) and §12.2 step 6; GETTING-STARTED step 6; the handlers' README and CHANGELOG.

## Steps

- [x] Hook runner: `handlerPrograms`, `hookEnv`, `runHook` with process group and time limit, with tests.
- [x] Step 6 runs the hook; tests with fake handlers that exit 0, 1 and 64, `--yes`, decline, `--check`, the environment and the timeout.
- [x] `agent-loop-claude init` exits 64, with a test.
- [x] INTEGRATION-SPEC §3 and §12.2, GETTING-STARTED, handlers README and CHANGELOG.

## Acceptance criteria

- FR-1 AC5: `init` runs `init --check` for each distinct handler program once, and runs `<program> init` only after the owner agrees (or with `--yes`). Tested with fake handler executables that exit 0, 1 and 64.
- FR-1 AC5: `init --check` reports a handler whose check fails as drift and exits 1, and a handler that exits 64 as "no setup", not drift.
- NFR-4: no agent-loop secret is in the hook's environment (test inspects the environment a fake handler records).
- A hook that runs past the time limit is stopped, with its process group, and `init` reports it and goes on to the next step.
- INTEGRATION-SPEC §3 and §12.2 describe the hook.

## Decisions

- **D1** [ambiguity] INTEGRATION-SPEC §3.5, NFR-4: following plan D12 (an owner ruling: the hook "runs … with the owner's environment and no agent-loop secrets"), the hook gets the owner's environment minus agent-loop's secrets and the stage-contract variables: every `AGENT_LOOP_SECRET_*` variable (the env-file secrets) and `AGENT_LOOP_INPUT`, `AGENT_LOOP_RESULT`, `AGENT_LOOP_OUT`, `AGENT_LOOP_CONTRACT` and `AGENT_LOOP_CLAUDE_SETTINGS` (§3.1), so a hook never mistakes itself for a stage run. Everything else is kept, including agent-loop's non-secret settings such as `AGENT_LOOP_CLAUDE_BIN` and the owner's own `GH_TOKEN`: they are the owner's environment, not agent-loop's secrets. Why: D12 promises the owner's environment, and the starter handler's later `init` must find the same `claude` the stages use. (Review R2 replaced an earlier reading that dropped every `AGENT_LOOP_*` variable and any variable holding the owner's login.)
- **D2** [gap] §12.2 step 6: the distinct programs are the stages' `command[0]` strings compared as written, in the order implement, review, address, then any other configured stage by name. The hook is `<command[0]> init [--check]`; the stage's other arguments aren't passed. Why: D12 names `<command[0]> init`.
- **D3** [gap] §12.2 step 6: a check that exits 0 is reported "ready", 64 "no setup", any other code "needs setup", with the check's output shown (indented, redacted). With `--check` a needed setup counts as one drift. Why: the plan names the codes, not the messages.
- **D4** [gap] §12.2 step 6: a hook program that can't be started, or that runs past the time limit, is a warning naming the program; it counts as a failed step (as drift with `--check`) and init goes on to step 7. `<program> init` exiting non-zero also counts as a failed step. Why: the plan says init reports a timeout and goes on, and the existing failed-step count drives init's exit code.
- **D5** [gap] §3.5: at the time limit the hook's process group gets SIGTERM, then SIGKILL 5 seconds later if it hasn't ended. The limit isn't configurable in this release (10 minutes). Why: matches the stage runner's stop (FR-18 AC4); the plan gives only the default.
- **D6** [gap] §3.5: `init --check` gets no stdin and its output is captured; `init` gets init's own stdin and stdout, and when stdin is a terminal its process group is made the terminal's foreground group for the run and init's group is restored after; init ignores SIGTTOU only around that restore, so the hook starts with SIGTTOU at its default (an ignored signal is inherited). Why: the hook runs in its own process group (to stop it), and a background group can't read the terminal.
- **D7** [gap] §12.4, D12: until `agent-loop-claude init` is built, the starter handler answers `init` (with or without `--check`) with exit 64 and "agent-loop-claude: no repository setup in this release", so it counts as "no setup". Without it, its usage exit (2) would read as "needs setup" and every `init --check` would report drift.
- **D8** [gap] §12.4: the handlers' CHANGELOG gets no entry for the `init` stub: its newest section must be the current release (`TestI12_4_ChangelogNamesTheRelease`), and there is no unreleased section. The README describes it. Why: the next release's notes add it.

## Verification

`wf.py verify --plan`; also `GOOS=linux go build ./...` and `CGO_ENABLED=0 GOOS=darwin go build ./...` (the hook uses `golang.org/x/sys/unix`).

## Risks and open questions

- The terminal hand-over (D6) is tested with a pty (`TestFR1AC5_HookTerminalHandOver`). When stdin is a file but not a terminal it is passed as it is; when it isn't a file (the tests' reader) the hook gets no stdin.

## Outcome

- `cmd/agent-loop/handlerhook.go`: `handlerPrograms`, `hookEnv`, `runHook` (own process group, time limit, terminal hand-over) and `setupHooks`, called from step 6 of `init.go`. Tests in `handlerhook_test.go` use fake handlers that exit 0, 1, 64, 3/5 and hang, and a fake that records its environment.
- `agent-loop-claude init [--check]` exits 64 (D7).
- INTEGRATION-SPEC gets §3.5 (the hook) and a longer §12.2 step 6; GETTING-STARTED step 6 and the handlers' README describe it.
- Deviation: none from the approach. No follow-up issues; the spec decisions go to the spec follow-up.
- Review round 1: R2 changed the hook's environment to the owner's environment minus `AGENT_LOOP_SECRET_*` and the stage-contract variables (D1 rewritten from plan D12); R3–R5 added tests for ready/no-setup without `--check`, the SIGKILL escalation, the setup's time limit and start failure, and a timed-out check under `--check`; R6 fixed `signal.Ignore(SIGTTOU)` leaking into the hook (now only around the restore) and added a pty test of the hand-over; R7 made §3.5 say the starter handler's checks are planned (D12) and that it exits 64 today. Coverage added for a cancelled init and a check whose output outlives it. No pushbacks.
