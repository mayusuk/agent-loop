# Changelog

All notable changes to `agent-loop-claude`. Versions follow semantic versioning; each release's
git tag is the version with a leading `v`.

## 0.7.0

Released with agent-loop 0.7.0 (#672), which runs several projects on one deployment. Upgrade through each
minor release, with agent-loop (see agent-loop's `CHANGELOG.md`), and upgrade both programs together.

**Check before you upgrade** if you run stages with `runner = "local"`:

- Claude Code 2.1.126 or later is needed. An older one isn't supported, and its runs can fail.
- A run no longer uses the hooks, `env`, plugins and helper commands in the repository's own
  `.claude/settings.json`, the servers in its `.mcp.json`, or its skills and commands that declare hooks.

Contract versions: 1.2

### Changed

- A sandboxed local run uses only some of the repository's own Claude Code files (#689, TECHNICAL-SPEC §7.2).
  CLAUDE.md, rules, agents and skills and commands without hooks work as before, and the settings files keep
  their `deny` and `ask` permission rules, the model and a few other keys. What is left out is named in
  the run log, and Git doesn't show or commit the change. Runs with `--unsandboxed`, and runs in a
  container, use the files as they are.
- With agent-loop 0.7.0, a sandboxed local run can't read the other runs' and projects' directories in
  agent-loop's work area (#689). The handler passes the run's `allowRead` list to `claude` with
  `--managed-settings`, and `Read` rules for the other directories with `--disallowedTools`.
  `sandbox.filesystem.allowRead` entries in your own Claude Code settings have no effect in a run.

## 0.6.0

Released with agent-loop 0.6.0 (#657). It supports project environments: containers that the
project's Dockerfile describes. Upgrade through each minor release, with agent-loop (see agent-loop's
`CHANGELOG.md`).

Contract versions: 1.2

### Added

- Project environments, contract 1.2 (#519, INTEGRATION-SPEC §3.6). When the input has `environment`,
  the run facts of `implement` and `address` name the project's Dockerfile and check command, and say
  that every tool the change needs must be added to that Dockerfile in the same change. In a docker
  run they also say that Claude may install what it needs in the container.
- `review` is told about the project's environment too (#630): when the input has `environment`, the
  run facts name the Dockerfile and the check command, and ask for a finding when the change needs a
  tool that the environment lacks. Other review prompts, and all mint prompts, are unchanged.
- `implement` and `address` handle the `environment_failed` mode (#519): Claude reads the environment
  check's log as data, reproduces the failure, fixes the change and commits, and the stage pushes the
  fix. A run that commits nothing, or an address run that replies, is `failed`. `needs_owner` hands a
  failure that isn't the change's back to the owner.

### Changed

- `version` reports contract 1.2 only. Declare `contract = "1.2"` on the stages to get environment
  fixes; stages on `"1.0"` or `"1.1"` keep working as before.

### Fixed

- A result names the worker's contract version when that is lower than the handler's (#519). A worker
  rejects a result for a later minor than its own, so before this a newer `agent-loop-claude` failed
  every run under an older agent-loop.

## 0.5.0

Released with agent-loop 0.5.0 (release plan `docs/plans/2026-12-20-release-0-5-0-safe-upgrades-and-live.md`, #526).
Upgrade through each minor release, with agent-loop: each release takes over the work of the
release before it (see agent-loop's `CHANGELOG.md`).

Contract versions: 1.1

### Added

- Agent flags (#479): everything after `--` in a stage's command goes to `claude`, in order,
  before the handler's own arguments and the prompt, under the local and docker runners alike:
  `command = ["agent-loop-claude", "implement", "--", "--model", "opus", "--effort", "high"]`.
  Only `--model`, `--fallback-model`, `--effort` and `--append-system-prompt` are allowed, each
  with a value (`--flag value` or `--flag=value`) and at most once. Any other argument after `--`
  fails the run before `claude` starts, naming it, so a profile edit can't weaken the sandbox. The
  run log records the flags used.
- `agent-loop-claude check-args <stage> [args...]` (#479, INTEGRATION-SPEC §3.5): parses a stage's
  arguments as its run would and exits 1 with the reason on stderr for arguments the run would
  refuse, including a bad handler flag. `agent-loop project validate` runs it before any run, for
  a stage whose command is `agent-loop-claude <stage>` followed by more arguments, and reports a
  refusal as `stage_args_refused`.

### Changed

- The built-in review prompt says open findings go back to the coder while review rounds remain,
  at every score by default, so the reviewer scores by how much a problem matters (#564).
- `version` reports 0.5.0. The contract stays 1.1: `check-args` is a hook, not part of the stage
  contract.

## 0.4.0

Released with agent-loop 0.4.0 (gates-before-review plan, `docs/plans/2026-12-17-gates-before-review-and-coder-gate-fixes.md`).

Contract versions: 1.1

### Added

- `agent-loop-claude address` handles contract 1.1's `gate_failed` mode (#487). The run facts list
  each failed gate with its link and build system and how to read it (the gate's hint, or
  `gh run view --job <run_ref> --log-failed` for GitHub Actions). Claude reproduces the failure,
  fixes the change, runs the repository's checks and commits; the stage pushes the fix and returns
  `done` with no replies. A run that commits nothing, or replies, is `failed`. `needs_owner` hands a
  failure that isn't the change's back to the owner.
- The built-in review prompt makes two findings always block: skipping, deleting or loosening a
  test, or editing CI configuration, to get past a gate; and a secret or token copied into the change.
- The run facts show each failed gate's run reference, so a connector's hint can use it (#488).

### Changed

- `version` reports contract 1.1, and the README profile declares `contract = "1.1"` for every
  stage. Stages declared `"1.0"` keep working; only `address` needs 1.1 for gate fixes.

## 0.3.0

Released with agent-loop 0.3.0 (real-mint plan, `docs/plans/2026-12-16-a-real-agent-loop-claude-mint.md`).

Contract versions: 1.0

### Added

- `agent-loop-claude mint` proposes the next plan (#425–#429; INTEGRATION-SPEC §12.4). It
  replaces 0.2's stub, which always returned `failed`. On the plan branch, Claude reads the
  `source_of_truth` files in their order, every plan under `plans_dir` and the open issues (as data
  only), chooses a plan key, writes `<plans_dir><key>/plan.md`, `tasks.yaml` and
  `tasks/<task>.md`, commits, and returns `done`, `complete` (nothing left to plan, and no commits)
  or `needs_owner`.
- The mint self-check: before it pushes, the handler checks what the worker checks: the key
  matches `[a-z0-9-]{1,64}`, `<plans_dir><key>/` is new at the base tip and is the only thing the
  branch changes, `plan.md` is a regular file, and `tasks.yaml` passes the task-list rules with
  task types `feature` and `bug`. External `depends_on` refs are left to the worker. A bad key, an
  existing plan directory, a change outside it, no commit or a `complete` with commits is `failed`
  with nothing pushed.
- The fix pass: when the plan files fail the self-check, Claude runs once more in the same
  workspace with the list of problems. A plan still invalid after that is `failed` with the first
  problem, and nothing is pushed. The run reports the usage of both passes.
- The mint prompt can be replaced like the others: `.agent-loop/prompts/mint.md` on the base
  branch, or `--skill <name>`.
- `TestPlanT5_LiveMint`, a live smoke test of `mint` with the real Claude, skipped unless
  `AGENT_LOOP_LIVE=1`.

## 0.2.1

Released with agent-loop 0.2.1. No changes to the handlers beyond the version: the release
publishes the base image `ghcr.io/mayusuk/agent-loop-base:0.2.1`, which ships `agent-loop-claude`
for Docker stages (0.2.0's image was not published, agent-loop #451).

Contract versions: 1.0

## 0.2.0

For agent-loop v0.2, released with it from the agent-loop repository (one `v*` tag releases both,
PRODUCT-SPEC D34). The handlers moved here from `mayusuk/agent-loop-handlers`, which is archived.

Contract versions: 1.0

### Added

- Docker stages: `agent-loop-claude` runs in a container from the base image
  `ghcr.io/mayusuk/agent-loop-base:<version>`, which ships it with Claude Code, git and the GitHub
  CLI. In a docker stage it runs without `AGENT_LOOP_CLAUDE_SETTINGS`, since the container is the
  sandbox.
- AI provider limits: when Claude Code reports a rate or usage limit, the stage returns `failed`
  with `retry_at`, so agent-loop waits for the limit to reset instead of retrying at once.
- `agent-loop-claude init [--check]`: the repository setup hook that `agent-loop init` runs. It
  has no setup to do in this release.
- Release-gate coverage: every release's minor or major tag is checked by real delivery of three
  issues with real Claude, under the local and Docker runners.

### Not in this release

- `agent-loop-claude mint` still returns `failed` ("mint is not supported in this release").

## 0.1.0

The first release, for agent-loop v0.1 (INTEGRATION-SPEC §12.4, PRODUCT-SPEC D38).

Contract versions: 1.0

### Added

- `agent-loop-claude implement`: implements a work item with Claude Code headless, pushes the
  branch and returns the change's title and body.
- `agent-loop-claude review`: reviews a change and returns findings and rulings, without pushing.
- `agent-loop-claude address`: answers review findings and owner comments and pushes fixes
  (`findings` and `manual` modes), or merges the base into the branch (`base_update` mode).
- `agent-loop-claude mint`: a stub that always returns `failed`; minting comes with agent-loop v0.2.
- `agent-loop-claude version [--json]`: prints the release and the supported contract versions.
- Built-in stage prompts, project overrides in `.agent-loop/prompts/<stage>.md` read from the base
  branch, and `--skill <name>` to run a Claude Code skill in result-only mode.
- The agent draft format (`docs/agent-draft.md`), turned into a valid `result.json`; every problem
  becomes a `failed` result.
- Claude Code runs in its sandbox with the settings in `AGENT_LOOP_CLAUDE_SETTINGS`;
  `--unsandboxed` only for `runner = "local-unsandboxed"`.
- A live smoke test (`AGENT_LOOP_LIVE=1`) against a local bare repository.

### Known issues

- [#43](https://github.com/mayusuk/agent-loop-handlers/issues/43): in the live smoke test
  (`AGENT_LOOP_LIVE=1`) the fake `gh` writes its `calls.log` outside the sandbox's allowed write
  paths. The write is denied but the fake `gh` still serves the item and the change, so the log of
  gh calls is empty until #43 is fixed. This affects only the test, not the handler.
