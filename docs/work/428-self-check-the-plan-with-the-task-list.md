# Work plan: Self-check the plan with the task-list rules, with one fix pass

**Issue:** [#428](https://github.com/mayusuk/agent-loop/issues/428) (feature)
**Branch:** `issue/428-self-check-the-plan-with-the-task-list` (merged with `origin/mint-0.2.1`; the PR targets `mint-0.2.1`, owner decision)
**Base:** `origin/main @ 4578ccf` (checked before branching)
**Status:** Done

## Summary

Before the mint stage pushes, `agent-loop-claude` checks the committed plan as `plan validate` and the worker do: `plan.md` must be a regular file and `tasks.yaml` must pass `tasklist.ValidateTasks`. On problems it runs Claude once more with the problem list in the prompt, checks again, and fails with the first problem if the plan is still invalid. The run reports the usage of both Claude runs.

## Context

- Real-mint plan `docs/plans/2026-12-16-a-real-agent-loop-claude-mint.md` T4 and D1–D4; INTEGRATION-SPEC §7 (task list rules) and §12.4 (mint: only plan.md / tasks.yaml problems get the fix pass; bad key, existing dir, outside change and no commit fail at once).
- T3 (#427) added `handlers/internal/stage/mint.go`, with the hook between `checkPlanBranch` and the push.
- The worker's check is `checkPlan` in `internal/workflows/mint.go`: it reads the plan directory from the committed tree into an `fstest.MapFS` and runs `ValidateTasks` with the profile's types and a tracker lookup.
- `handlers/imports_test.go`: handlers may import only `contract/...` from this module (D3: `contract/tasklist` counts).

## Approach

- `handlers/internal/gitx`: `TreeFiles(ctx, dir, commit, sub, max)` lists the files under `sub/` in a commit's tree (`ls-tree -r -l -z`), with symlinks and submodules marked by mode and blob data read up to `max`.
- `handlers/internal/stage/mint.go`: `selfCheck` builds a `MapFS` from the committed plan directory at HEAD (never untracked files), checks `plan.md` and `tasks.yaml` are regular files, `tasks.yaml` at most 1 MiB, and runs `ValidateTasks(key, data, tree, [feature bug], nil)`. The flow: run claude → settle the draft (complete / not done pass through, D5/D6 checks fail at once) → self-check → on problems one fix run → settle and D5/D6 checks again → self-check → push or `failed` with the first problem. Usage is summed over both runs.
- `agent()` takes the problem list and passes it to `prompt.Options.Problems`.
- `handlers/internal/prompt`: a `fix.md.tmpl` section, placed after the stage prompt (built-in, override or skill) and before the rules, rendered only when there are problems; golden test `mint-fix`.

## Steps

- [x] Prompt: `Options.Problems` and the fix-pass section, with a golden test.
- [x] `gitx.TreeFiles` with tests.
- [x] Mint self-check and the fix pass, usage summed, tests with the fake claude for every acceptance criterion.

## Acceptance criteria

- A valid plan is pushed after one Claude run.
- An invalid plan that the second run fixes is pushed, and the run reports the usage of both runs.
- A plan still invalid after the second run returns `failed` naming the first problem and pushes nothing.
- A missing or non-regular `plan.md` is caught as a problem.
- `handlers/imports_test.go` still passes.

## Decisions

- **D1** [gap] INTEGRATION-SPEC §12.4 mint, real-mint plan D4: the self-check reads the plan directory from the committed tree at HEAD, not the working tree, so an untracked or uncommitted file never makes a plan pass. Why: the worker checks the pushed commit.
- **D2** [gap] INTEGRATION-SPEC §7: the handler also refuses a missing, non-regular or larger than 1 MiB `tasks.yaml` as a fix-pass problem, with the worker's wording. Why: the worker refuses the same files.
- **D3** [gap] real-mint plan D4: the fix pass's prompt is the same stage prompt with a "Fix the plan" section listing every problem, after the stage part (built-in, override or `--skill`) and before the rules. Why: the stage prompt and run facts still apply; one section keeps overrides working.
- **D4** [gap] real-mint plan D4: the fix run's draft replaces the first one; if it is not `done` (blocked, needs_owner, failed, a provider limit) it is the result as it is, and a `complete` after commits is failed by D6. The D5/D6 checks run again on the fix run's HEAD and fail at once. Why: the second run is a full run, and its draft is the latest word.
- **D5** [gap] INTEGRATION-SPEC §6 usage: the result's usage is the sum of both runs: cost and tokens added, the currency of the first run that has one; a field missing from one run counts as that run's 0. Why: the AC asks for "the usage of both runs".
- **D6** [gap] §12.4: the failure reason when the plan is still invalid is the first problem, as `<plan dir>tasks.yaml: <problem>` or the `plan.md` / `tasks.yaml` file problem, followed by "; nothing was pushed". Why: the AC names the first problem; the suffix matches T3's other failures.
- **D7** [gap] INTEGRATION-SPEC §5.2 mint, §12.4: every git command the handler runs (`gitx`) sets `GIT_NO_REPLACE_OBJECTS=1`, as the worker's do, so a `refs/replace/` ref the agent wrote can't make the self-check or the branch checks read other objects than the worker will. Why: §12.4 says the handler checks what the worker checks (review R3).
- **D8** [gap] real-mint plan D4, §12.4: the fix pass's prompt and the run log list at most the first 50 problems (`prompt.MaxProblems`), each cut to 512 bytes (`prompt.MaxProblemLen`) with "…", then "and K more problem(s)". The failure reason is still the first problem (D6). Why: the prompt is one command-line argument, and Linux limits one argument to 128 KiB; a 1 MiB `tasks.yaml` can give thousands of problems (review R4).

## Verification

`$WF verify`, `GOOS=linux go build ./...`, `CGO_ENABLED=0 GOOS=darwin go build ./...`.

## Risks and open questions

None.

## Outcome

Done as planned. `Mint` now settles each claude run (`settleMint`), self-checks the committed plan (`selfCheck`, `gitx.TreeFiles`) and runs one fix pass with the problem list (`prompt.Options.Problems`, `fix.md.tmpl`, golden `mint-fix`). `agent()` takes the problem list. The fake agent's `writePlan` in the existing mint tests now writes a valid `tasks.yaml`. The README still says mint isn't supported; T7 (#431) changes that. No follow-up issues.

Review round 1 (PR #450): all four findings led to changes, none pushed back. R1 and R2 added tests (the fix run's complete-after-commits and taken-key re-checks; the `tasks.yaml` 1 MiB boundary). R3 made `gitx` run git with `GIT_NO_REPLACE_OBJECTS=1` (D7). R4 bounded the fix pass's problem list (D8).
