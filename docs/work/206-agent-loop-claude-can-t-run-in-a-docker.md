# Work plan: agent-loop-claude can't run in a docker stage: it refuses to start without Claude sandbox settings (follow-up from #203 D10)

**Issue:** [#206](https://github.com/mayusuk/agent-loop/issues/206) (feature)
**Branch:** `issue/206-agent-loop-claude-can-t-run-in-a-docker`
**Base:** `origin/main @ 4f19f8b` (checked before branching)
**Status:** Done

## Summary

The docker runner now tells the handler that the container is its sandbox, with a new reserved variable `AGENT_LOOP_SANDBOX=docker`. `agent-loop-claude` then runs Claude Code with `--dangerously-skip-permissions` and no Claude sandbox settings, after checking as far as it can that it really runs in the docker runner's container. The local runner keeps requiring the settings, and can never set the variable.

## Context

- TECHNICAL-SPEC §7.2: "Agents may use skip-permissions only here" (the `docker` runner). Reserved variables are set only by the runner; a run's env or PassEnv naming one is refused.
- INTEGRATION-SPEC §3.1 lists what the worker gives a handler; §3.5 strips the stage-contract variables from the setup hook's environment.
- #164 work plan D5, D13: the handler's container runs with `--network none`; its only interface that is up or has an address is `lo`. D10 left this follow-up.
- `handlers/internal/claude/sandbox.go` (`Sandbox`, `ErrNoSandbox`), `claude.Args`, `stage.agent`; `internal/runners/docker.go` (`env`), `local.go` (`reservedEnv`), `cmd/agent-loop/handlerhook.go` (`stageEnv`).

## Approach

- Runner: `runners.SandboxEnv = "AGENT_LOOP_SANDBOX"`, `SandboxDocker = "docker"`. The docker runner sets it in the container's env; it joins `reservedEnv`, so no run env, PassEnv or local run can set it, and the setup hook strips it.
- Handler: `claude.Sandbox` takes the variable. Unset: today's behaviour. `docker`: refuse if `AGENT_LOOP_CLAUDE_SETTINGS` is also set, or if the container check fails; otherwise run with `--dangerously-skip-permissions` and no `--settings`, logging one line. Any other value: refuse.
- Container check (`claude.InContainer`): Linux, `/.dockerenv` exists, and no network interface but loopback is up or has an address.
- Specs: INTEGRATION-SPEC §3.1 row and §3.5 list, TECHNICAL-SPEC §7.2 reserved list. handlers README and CHANGELOG.
- Tests: claude unit tests (sandbox decision, container check with fakes, args), stage tests with the fake claude, runner env tests, a live docker test that runs the freshly built `agent-loop-claude` with a fake claude in the base image.

## Steps

- [x] Runner: reserved `AGENT_LOOP_SANDBOX`, set by the docker runner, stripped from the setup hook; specs updated.
- [x] Handler: container mode in `claude.Sandbox`, `Args`, the stages; README.
- [x] Live docker test with the base image and a fake claude.

## Acceptance criteria

- The Docker runner tells the handler it runs in the container sandbox, through a reserved variable written into INTEGRATION-SPEC §3.
- `agent-loop-claude` then runs Claude Code with skip-permissions and no Claude sandbox settings.
- The local runner keeps requiring the settings.
- Tests in `handlers/` and a live docker run with the base image (`AGENT_LOOP_LIVE=1`).

## Decisions

- **D1** [gap] INTEGRATION-SPEC §3.1, TECHNICAL-SPEC §7.2: the docker runner tells the handler that the container is its sandbox with the reserved variable `AGENT_LOOP_SANDBOX`, value `docker`. Only the docker runner sets it; it is reserved like `AGENT_LOOP_CLAUDE_SETTINGS`, so a run's env or PassEnv naming it is refused and the local runner never passes it on, and the setup hook (§3.5) doesn't get it. Why: an environment variable reaches every handler the same way as the other runner-set values, and a value (not a flag) leaves room for other sandboxes (`remote`).
- **D2** [ambiguity] TECHNICAL-SPEC §7.2 ("skip-permissions only here"): read as Claude Code's `--dangerously-skip-permissions`, passed instead of `--permission-mode acceptEdits` and with no `--settings`, only when `AGENT_LOOP_SANDBOX=docker` and the container check (D3) passes. The handler logs `running claude with --dangerously-skip-permissions: the docker runner's container is the sandbox (AGENT_LOOP_SANDBOX=docker)`. Why: the container's isolation and egress proxy replace the Claude sandbox, which needs bubblewrap and a network namespace the container doesn't give.
- **D3** [gap] handler refusal: since the variable could be set by hand, `agent-loop-claude` trusts `AGENT_LOOP_SANDBOX=docker` only when, as far as it can tell, it is in the docker runner's container: it runs on Linux, `/.dockerenv` exists, and no network interface but loopback is up or has an address (`--network none`, #164 D5, D13). Otherwise the run is `failed` with `AGENT_LOOP_SANDBOX=docker, but this is not the docker runner's container: <reason>`. It also fails when `AGENT_LOOP_CLAUDE_SETTINGS` is set too (`AGENT_LOOP_SANDBOX and AGENT_LOOP_CLAUDE_SETTINGS are both set; only one runner sets each`), and on any other value (`AGENT_LOOP_SANDBOX="<v>" is not a sandbox this handler knows`). These checks can't prove it: a process that can fake all three is already isolated as well. Why: refuse loudly rather than run with skip-permissions on the owner's machine.
- **D4** [gap] handler flags: `--unsandboxed` changes nothing in a docker run; the container mode wins and no unsandboxed warning is logged. Why: the container is still the sandbox, so the warning would be false.

## Verification

- `AGENT_LOOP_LIVE=1 go test -race -count=1 -run TestT8_LiveDockerClaudeSkipsPermissions ./internal/runners/` with `agent-loop-base:dev`.

## Risks and open questions

- Claude Code refuses `--dangerously-skip-permissions` as root; the docker runner already refuses root (#164).
- A docker image without `/.dockerenv` (another engine) fails the check; v0.2 supports Docker only.

## Outcome

Done as planned. The docker runner sets `AGENT_LOOP_SANDBOX=docker` (reserved, refused in a run's env or PassEnv, stripped from the setup hook); `agent-loop-claude` decides its mode with `claude.SandboxMode` and runs claude with `ContainerArgs` in the container. INTEGRATION-SPEC §3.1 and §3.5 and TECHNICAL-SPEC §7.2's reserved list name the variable.

Deviations: the runner constants live in `internal/runners/docker.go`, not `sandbox.go`, because `handlers/e2e` pins `sandbox.go`'s hash. No `handlers/CHANGELOG.md` entry: its newest section must be the current release (docs test), so the next release adds it. The vendored `handlers/docs/specs/agent-loop-excerpts.md` is pinned to an older commit and wasn't refreshed.

Live check: `AGENT_LOOP_LIVE=1 go test -run LiveDocker ./internal/runners/` passed on Docker Desktop 29.5.2 (arm64) with `agent-loop-base:dev`; in the real container the check passed and claude got `-p --output-format json --dangerously-skip-permissions -- <prompt>`. A real Claude call wasn't made.

Review round 1: R2 fixed (the two host-only container tests skip inside the docker runner's container); R3 fixed (D3 message quoted like the code); R4 deferred to a follow-up issue after merge.
