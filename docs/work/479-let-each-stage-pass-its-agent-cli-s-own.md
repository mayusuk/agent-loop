# Work plan: Let each stage pass its agent CLI's own flags (model, effort and others) through the handler

**Issue:** [#479](https://github.com/mayusuk/agent-loop/issues/479) (feature)
**Branch:** `issue/479-let-each-stage-pass-its-agent-cli-s-own`
**Base:** `origin/main @ 11c60df` (checked before branching)
**Status:** Done

## Summary

A stage can choose its agent's model, effort, fallback model and an appended system prompt in its own `command`: `agent-loop-claude <stage> [handler flags] -- <claude flags>` passes the flags to `claude`, within an allow list (`--model`, `--fallback-model`, `--effort`, `--append-system-prompt`), and refuses any other flag before `claude` starts. A new optional handler hook, `<program> check-args <stage> <args...>`, lets `project validate` (and so `init`) report a refused flag before any run, as `stage_args_refused`.

## Context

- TECHNICAL-SPEC §7.2 "Agent flags" (0.5.0 plan D10 to D12): the allow list, `--flag value` or `--flag=value`, passed in order before the handler's fixed arguments and the prompt, any other flag fails the run naming it, the run log records the flags after redaction, no profile-wide default.
- INTEGRATION-SPEC §3.5 "Argument check": `<program> check-args <stage> <args after command[1]>`, run like `init --check` (working directory, environment, no stdin, captured output, 10 minute limit). Exit 0 accepts, 64 means no such check, any other exit refuses with the reason on stderr, shown indented and redacted. `project validate` runs it for each stage whose program is on the owner's `PATH`; docker stages are skipped. Error code `stage_args_refused` on the stage's `command`. `init` runs it through `project validate`. INTEGRATION-SPEC §12.4 "Agent flags" bullet.
- Owner decision on #479 (2026-12-20): allow list, not deny list; no profile default; no `claude` version reporting.
- Code: `handlers/internal/prompt/flags.go` (`ParseFlags`, the stage subcommands' flags), `handlers/internal/claude/claude.go` (`Args`) and `container.go` (`Mode.Args`, `ContainerArgs`), `handlers/internal/stage/implement.go` (`agent`, the one place claude runs), `handlers/cmd/agent-loop-claude/main.go` (subcommands). Core: `cmd/agent-loop/validate.go` (`checkStages`), `cmd/agent-loop/handlerhook.go` (`runHook`, `hookEnv`, used by init's setup hook), `cmd/agent-loop/init.go` step 8 calls `validateProject`.
- Rules: handlers import only `contract/` from this module; handler tests use the fake `claude`; tests named after the requirement.
- 0.5.0 plan T7 (#533) writes both changelogs and sets `Release` to 0.5.0, so this issue leaves `CHANGELOG.md`, `handlers/CHANGELOG.md` and `Release` alone. It documents the flags in handlers/README.md and GETTING-STARTED §7 here, since the feature is unusable without them.

## Approach

Handler:
- `claude.AgentFlags` (the allow list) and `claude.CheckAgentArgs(args) error`: each argument must be an allowed `--flag value` or `--flag=value`; anything else is refused, naming it.
- `prompt.ParseFlags` splits at the first `--`: before it, the handler flags as today; after it, `Flags.Agent`, checked with `CheckAgentArgs`. `prompt.Usage` gains `[-- <claude flags>]`.
- `claude.Args(agent, prompt, settings)`, `ContainerArgs(agent, prompt)` and `Mode.Args(agent, prompt)` put the agent flags first, then `-p --output-format json` and the sandbox arguments, then `--` and the prompt.
- `stage.agent` logs `agent flags: [...]` (the run log goes through the worker's redactor) when there are any, then passes `f.Agent`.
- `agent-loop-claude check-args <stage> <args...>`: the stage must be one of the four; the arguments get the same `ParseFlags` as a run. Exit 0 accepts, 1 refuses with the reason on stderr, 2 for a missing stage.

Core:
- `runHookForm` adds a check form, `hookCheckStderr`, that captures stderr alone and sends stdout to the null device, for check-args; `runHook` keeps one shared writer for `init --check`, so its output keeps the hook's write order (review R1).
- `checkStages` runs `<command[0]> check-args <stage> <command[2:]...>` for each agent stage whose runner isn't docker, whose program was found and whose command is `<program> <stage> <args...>` (D9), in the profile's directory with `hookEnv`. Exit 0 and 64 pass; another exit is the error `stage_args_refused` with the redacted stderr indented under it; a check that can't start or runs past the limit is a warning `stage_args_unchecked`.

Docs: handlers/README.md "Flags" (agent flags and `check-args`), the subcommand list, and GETTING-STARTED §7.

## Steps

- [x] 1. Handler: the allow list, `ParseFlags` after `--`, the claude argument order, the run log line (tests first: `TestTS7_2_*` for the allow list, order and log).
- [x] 2. Handler: the `check-args` subcommand (tests first: `TestI3_5_CheckArgs*`).
- [x] 3. Core: `project validate` runs `check-args` and reports `stage_args_refused` / `stage_args_unchecked`; docker stages skipped; init's hook tests updated for the extra calls (tests first: `TestI3_5_Validate*`).
- [x] 4. Docs: handlers/README.md and GETTING-STARTED §7.
- [x] 5. Outcome, verify, ship.

## Acceptance criteria

- A stage's `command` can carry `-- <claude flags>`; the allowed ones reach `claude`, in order, before the handler's fixed arguments and the prompt, under the local and docker runners.
- Any flag outside the allow list fails the run before `claude` starts, naming the flag.
- The run log records the agent flags used.
- `project validate` (and `init`) report a refused flag before any run, as `stage_args_refused`; docker stages aren't checked.
- handlers/README.md and GETTING-STARTED §7 show how.

## Decisions

- **D1** [gap] TECHNICAL-SPEC §7.2: in the `--flag value` form, a value that starts with `-` is refused ("--model needs a value"); such a value must use `--flag=value`. An empty value (`--model=` or `--model ""`) is refused too. Why: `claude`'s own parser might read a dash-led value as a flag, which would get past the allow list.
- **D2** [gap] TECHNICAL-SPEC §7.2: an argument after `--` that isn't an allowed long flag (a bare word, a single-dash flag such as `-m`, a second `--`) is refused, naming it. A flag given twice is refused. `--` with nothing after it is accepted and passes nothing. Why: the spec allows only flags with their values; a repeat has no clear meaning.
- **D3** [gap] TECHNICAL-SPEC §7.2: the run log line is `agent flags: ["--model" "opus" ...]` (Go-quoted, as given), written before `claude` starts and only when there are any. Why: the spec says only that the flags are recorded.
- **D4** [gap] INTEGRATION-SPEC §3.5, §12.4: `agent-loop-claude check-args <stage> <args...>` runs the same argument parse as the stage run, so it also refuses a bad handler flag (`--skill` name, `--deadline-margin`), not only the agent flags. A stage other than implement, review, address or mint is refused (exit 1); no stage is a usage error (exit 2). The reason is on stderr as `agent-loop-claude check-args: <stage>: <reason>`. Why: a typo in a handler flag also costs a run; one parser keeps the check and the run in step.
- **D5** [gap] INTEGRATION-SPEC §3.5: `project validate` runs `check-args` for the agent stages it already checks (implement, review, address, mint) whose command has extra arguments (D9), only when the program was found (no `handler_not_found`), in the profile's directory (the repository), with `init`'s hook environment (without agent-loop secrets and stage-contract variables). A `local-unsandboxed` stage is checked like a `local` one. Why: the spec names the working directory as `init --check`'s, which is the repository.
- **D6** [gap] INTEGRATION-SPEC §3.5: a `check-args` that can't start or runs past the time limit is the warning `stage_args_unchecked` on that stage's command, not an error. Why: like `init`'s hook, a check that didn't answer isn't a refusal; the run still refuses a bad flag.
- **D7** [ambiguity] INTEGRATION-SPEC §3.5 "its stderr": only the hook's stderr is shown under a refusal; its stdout is dropped. The message is `stages.<stage>.command: <program> check-args refused the arguments (exit <n>):` followed by each non-empty stderr line indented. Why: the spec names stderr; `init --check`'s combined output is a different form.
- **D8** [gap] #479 proposal: no first-class handler flags (`--model`, `--effort`) are added before `--`. Why: TECHNICAL-SPEC §7.2 names only the `--` form; one way to write them keeps the allow list in one place.
- **D9** [conflict] INTEGRATION-SPEC §3.5, TECHNICAL-SPEC §7.2: the spec says `project validate` runs `check-args` for each stage whose program is on `PATH`, and any exit but 0 or 64 refuses. But a stage program not written for agent-loop (`["sh", "-c", "..."]`, `["python3", "handler.py"]`) gets `check-args` as its first argument and usually exits otherwise, so a working custom handler (GETTING-STARTED §7 level 2, "any program") would become a validate error after the upgrade. Owner: check only extra args (2026-12-20). Rule applied: a stage is checked only when its command is `<program> <stage> <args...>`, that is, `command[1]` is the stage's own name and at least one argument follows it, which is the shape of `agent-loop-claude` commands with flags. Every other command (a program alone, `<program> <stage>` with nothing after, or a command whose `command[1]` isn't the stage, such as `sh -c ...` or `python3 handler.py`) isn't checked. INTEGRATION-SPEC §3.5 (and TECHNICAL-SPEC §7.2's "check each stage's command") need amending to say so.

## Verification

Standard checks. Handler tests use the fake `claude` and check the exact arguments it got.

## Risks and open questions

- D9: settled by the owner: only commands of the form `<program> <stage> <args...>` are checked.

## Outcome

Done as planned. `agent-loop-claude` passes allowed `claude` flags after `--` (`claude/agent.go` holds the allow list, `prompt.ParseFlags` splits at `--`, `Args`/`ContainerArgs`/`Mode.Args` put them first, the stage logs them), has a `check-args` subcommand that runs the stage's own argument parse, and `project validate` (so `init` step 8) runs it for each non-docker stage whose program was found and whose command is `<program> <stage> <args...>` (D9), reporting `stage_args_refused` or the warning `stage_args_unchecked`. `runHookForm` adds a check form that captures stderr alone, for check-args. The init hook tests filter step 8's `check-args` calls out of the setup-hook call lists and check them separately.

Deviations: none from the approach. Left to 0.5.0 plan T7 (#533): both changelogs and `Release = "0.5.0"`.

Follow-ups: D9 went to the owner, who ruled "check only extra args"; validate now checks only `<program> <stage> <args...>` commands, and the spec follow-up asks for INTEGRATION-SPEC §3.5 to say so.

Review round 1 (PR #549): R1 (init --check's combined output lost its write order once `runHook` split the streams) led to a change: the check form shares one writer again, and check-args uses its own form (`hookCheckStderr`) that captures stderr alone. No pushbacks.

Review round 2 (PR #549): R2 (the Approach and Outcome still described check-args before the R1 fix and the D9 ruling) led to updating both. No pushbacks.
