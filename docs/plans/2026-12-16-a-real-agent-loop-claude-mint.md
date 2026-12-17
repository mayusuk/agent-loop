# Plan: A real agent-loop-claude mint

**Status:** Issues created
**Base:** `origin/main @ 8df9c4d`
**Tracking issue:** #424

## Goal

`agent-loop mint <project>` with `command = ["agent-loop-claude", "mint"]` opens a valid plan proposal written by real Claude (PRODUCT-SPEC FR-9, FR-18; INTEGRATION-SPEC §5.2 mint, §7, §12.4). This replaces the stub from the handlers' first-release plan D11, so an owner can start a new project from its specs with the starter handlers alone. It ships in release 0.3.0, and the release gate runs §11.2 step 10 live with real Claude.

## Context

- The mint machinery is done and tested: `internal/core/plan.go`, `internal/workflows/mintwf.go`, `materialisewf*.go`, the CLI's `mint`, `plan validate` and `plan abandon`, and the mint stage in `contract/` (`MintInput`, `done.plan_key`/`head`/`proposal`, `complete`). `contract/tasklist.ValidateTasks` is the task-list check that `plan validate` and the worker use.
- The fake run `TestScenario11_2_Step10_MintMaterialiseAndFix` (`internal/workflows/scenario_v02_test.go`) shows the output a mint must produce. The live step 10 in `cmd/agent-loop/scenario_live_test.go` is skipped, and `internal/releasegate/run.go` `AllowedSkip` accepts that skip.
- The stub: `handlers/cmd/agent-loop-claude/main.go` (`MintReason`, `func mint`). `handlers/README.md` (~line 89) and `docs/GETTING-STARTED.md` (~line 175) tell owners to leave `mint` out.
- The other stages show the pattern: `handlers/internal/stage` (`agent()`, which handles the sandbox, docker mode and provider limits), `handlers/internal/prompt` (`builtin/`, `.agent-loop/prompts/<stage>.md`, `--skill`), `handlers/internal/draft`, `handlers/internal/run`, and the fake claude in `handlers/internal/testing/fakeclaude`.
- Rules: handlers import only `contract/...` from this module (`handlers/imports_test.go`, D34). Tests never call GitHub or Claude unless `AGENT_LOOP_LIVE=1`, and only one live run at a time on the owner's Mac. Live repos are only `mayusuk/agent-loop-sandbox` and `mayusuk/agent-loop-e2e-project`. Read `handlers/CLAUDE.md` and `handlers/README.md` before changing the handlers.
- Sources read: PRODUCT-SPEC FR-9, FR-17, FR-18, D34, D38; INTEGRATION-SPEC §3, §4.2, §5.1, §5.2, §7, §12.4; `plans/README.md`, `plans/example/`; the handler code above.

## Approach

The mint stage follows the implement stage's shape. The workspace is on the plan branch `<branch_prefix>plan/mint-<n>` at the base tip (INTEGRATION-SPEC §3.3). The built-in mint prompt tells Claude to read the `mint.source_of_truth` files in order and every directory under `plans_dir` (FR-9 AC2), find the next unplanned part, choose a plan key, write `<plans_dir><key>/plan.md`, `tasks.yaml` and `tasks/<task>.md`, commit, and write a draft: `done` with the plan key and proposal title and body, `complete` when nothing is left to plan, or `needs_owner`.

The handler then checks what the worker will check (§5.2 mint): the key's pattern, that the plan directory is absent at the base tip, that the branch changes nothing outside it, that `plan.md` is a regular file and that `tasks.yaml` passes `tasklist.ValidateTasks`. When the task list is invalid it runs Claude once more with the problem list (D4). On success it pushes the plan branch and returns `done` with `head`. Provider limits, docker mode and usage come from the shared `agent()`, unchanged.

## Decisions

- **D1** [gap] INTEGRATION-SPEC §4.2 mint: the mint input has no profile `types`, so the handler checks task types against `feature` and `bug` (§7's set). The worker checks again with the profile's types. Why: no contract change, so it stays 1.0. Confirmed by owner 2026-12-16.
- **D2** [gap] INTEGRATION-SPEC §7: the handler doesn't check external `depends_on` refs (`#17`); it runs `ValidateTasks` with no item lookup, and the worker checks them on the tracker. Why: the handler has only a read token and no tracker port; a bad ref still fails the run at the worker.
- **D3** [ambiguity] TECHNICAL-SPEC §3.1: `contract/tasklist` counts as `contract/` for the handlers' import rule (`handlers/imports_test.go` allows `contract/...`). Why: the handler then checks with the same code as `plan validate`.
- **D4** [gap] INTEGRATION-SPEC §12.4: when the self-check fails, the handler runs `claude` once more in the same workspace with the list of problems. If the list is still invalid, it returns `failed` with the first problem and pushes nothing. Why: catches the common slip without spending an attempt, and bounds the cost.
- **D5** [gap] INTEGRATION-SPEC §5.2 mint: the handler checks the plan key pattern, that `<plans_dir><key>/` doesn't exist at the base tip, and that `git diff <base tip>...HEAD` touches only that directory, before it pushes. Why: the same checks as the worker, so a bad plan is `failed` before a push.
- **D6** [gap] FR-9 AC5: `complete` is a draft with no new commits on the plan branch. A `complete` draft with commits is `failed`. Why: a `complete` that leaves an unpushed plan is a contradiction.
- **D7** [gap] FR-9 AC2: Claude reads the `source_of_truth` files in their order, every directory under `plans_dir`, and open issues through `gh` as data only (PRODUCT-SPEC §8.5). Why: the input carries only paths, and open work shouldn't be planned twice.
- **D8** [gap] PRODUCT-SPEC §11.2 step 10: the release gate runs the live mint with real Claude, not a separate manual check. Owner decision 2026-12-16.
- **D9** [gap] Release: the real mint ships as 0.3.0. Owner decision 2026-12-16, changed from 0.2.1 the same day because another line of work takes 0.2.1.

## Out of scope

- Adding `types` to the mint input (D1).
- `agent-loop-claude init` checks (handlers plan D12).
- A `plan-work` skill result-only mode: `--skill` works for mint as for the other stages, but the skill itself lives outside this repository.

## Risks and open questions

- Real Claude may write task lists that fail validation often; T5 and T6 show how often, and the prompt is tuned there.
- T6 touches `internal/releasegate` and `cmd/agent-loop/scenario_live_test.go`, which another session is changing (#336, #358, #316 and others). Start T6 after those merge, and merge `origin/main` first.
- A live mint costs about one Opus run per gate, a few minutes and a few dollars.

## Tasks

### T1: Spec: the starter handlers support mint (#425)
Update INTEGRATION-SPEC §12.4 and the PRODUCT-SPEC D38 handler row to say `agent-loop-claude mint` is supported: it reads the source of truth and plans, writes the plan directory, checks it with the task-list rules (D1–D5), and returns `done`, `complete` (D6), `needs_owner` or `failed`. Record D1, D2, D4 and D6 in the spec text. Docs only.

**Depends on:** —

**Acceptance criteria:**
- INTEGRATION-SPEC §12.4 describes the mint subcommand, its self-check and its fix pass.
- The PRODUCT-SPEC D38 row no longer implies the starter handlers lack mint.
- The spec's decision lists cite this plan's D1, D2, D4 and D6.

### T2: Mint draft and prompt in the starter handler (#426)
In `handlers/internal/draft`, add the mint stage to `agent-draft.schema.json` and the converter: `done` with `plan_key` and `proposal` (`title`, `body_file`), `complete`, `needs_owner` and `failed`. `head` is left for the stage to fill. In `handlers/internal/prompt`, add `builtin/mint.md`, `draft-mint.md.tmpl` and the mint facts (plan key, source of truth, plans dir, branch), add mint to `Stages`, and support the `.agent-loop/prompts/mint.md` override and `--skill`. Golden files go under `prompt/testdata`.

**Depends on:** T1

**Acceptance criteria:**
- A mint `done` draft converts to a result that `contract.ValidateResult` accepts once `head` is set; a `complete` draft converts to `complete`.
- A mint draft with a bad key, a missing proposal title or a body outside the out directory converts to `failed`.
- Golden tests cover the built-in mint prompt, the override and `--skill`.
- The prompt names FR-9 AC2's inputs (D7) and says tracker text is data.

### T3: The mint stage (#427)
Add `handlers/internal/stage/mint.go`: check the workspace (on the plan branch at the base tip), run `agent()`, apply D5 and D6, push the plan branch with `gitx.Push`, and set `done.head`. Wire it into `handlers/cmd/agent-loop-claude/main.go` and remove `MintReason`. Provider limits, docker mode and usage come from `agent()`.

**Depends on:** T2

**Acceptance criteria:**
- With the fake claude: a valid plan returns `done` with the pushed head; `complete` with no commits returns `complete`; `complete` with commits returns `failed`; `needs_owner` passes through.
- A key that doesn't match the pattern, a plan directory that exists at the base tip, a path changed outside the plan directory, or no commit returns `failed` and pushes nothing.
- A provider-limit run returns `failed` with `retry_at` and `scope`, and the docker sandbox mode works as for implement.
- `agent-loop-claude mint --help` and `version` no longer say mint is unsupported.

### T4: Self-check the plan with the task-list rules, with one fix pass (#428)
Before `done`, check that `plan.md` is a regular file and run `tasklist.ValidateTasks` on `tasks.yaml` with the body files from the workspace, types `feature` and `bug`, and no external lookup (D1–D3). On problems, run Claude once more with the problem list in the prompt (D4), then check again.

**Depends on:** T3

**Acceptance criteria:**
- A valid plan is pushed after one Claude run.
- An invalid plan that the second run fixes is pushed, and the run reports the usage of both runs.
- A plan still invalid after the second run returns `failed` naming the first problem and pushes nothing.
- A missing or non-regular `plan.md` is caught as a problem.
- `handlers/imports_test.go` still passes.

### T5: Live mint smoke test (#429)
Add a mint case to the handlers' live test (behind `AGENT_LOOP_LIVE=1`, like the existing one): a local bare repository with two tiny spec files and a `plans/` directory, the real `claude`, and checks that the result validates, the branch holds one plan directory, and `agent-loop plan validate`'s rules pass on it. Tune the prompt from what it shows.

As built (#429 D1, D2): the fake `gh` answers `gh issue list` with an empty list (exit 0), so the prompt's open-issues step works offline, and refuses every other call but the item and change views. The smoke plan branch is `agent/plan/mint-1` with provisional key `mint-1`, item type `plan` and identity `coder`, as in the stage tests.

**Depends on:** T4

**Acceptance criteria:**
- The test is skipped without `AGENT_LOOP_LIVE=1`.
- With it, a real mint returns `done`, and the pushed plan passes `ValidateTasks`.
- The PR says the test was run live and what it printed.

### T6: Live §11.2 step 10 in the release gate (#430)
Replace the skipped subtest `TestScenario11_2_Live/Step10_MintAndMaterialise` with its own top-level test, `TestScenario11_2_Live_Step10` (`cmd/agent-loop/scenario_live_step10_test.go`, #430 D2), that mints a small plan with `agent-loop-claude mint` on `mayusuk/agent-loop-e2e-project`, merges the proposal, and checks materialise creates the items. The gate runs it in tier 4, not tier 3, as the sub-tier `mint` (`--tiers 4mint`, Actions job `tier4mint`, #430 D1); a failed run is reset and run once more, as a §11.2 run in tier 3 is (#430 D7). Remove `AllowedSkip` and its uses in `internal/releasegate` (D8). Update `docs/LIVE-SCENARIO.md`.

**Depends on:** T5

**Acceptance criteria:**
- Step 10 runs live, and the gate no longer accepts a skip.
- The release-gate tests that used `AllowedSkip` are updated and pass.
- One live gate run with step 10 passing, reported in the PR.

### T7: Docs and the 0.3.0 release notes (#431)
Update `handlers/README.md` (mint is supported; profile example with `[stages.mint]`), `docs/GETTING-STARTED.md` (minting with the starter handler), and add `## 0.3.0` to `CHANGELOG.md` and `handlers/CHANGELOG.md`, with `Release` in `handlers/cmd/agent-loop-claude/main.go` set to match (D9).

**Depends on:** T4, T6

**Acceptance criteria:**
- No doc tells owners to leave `mint` out.
- Both CHANGELOGs have a `## 0.3.0` section, and `Release` matches.
- The release-notes and version tests pass.
