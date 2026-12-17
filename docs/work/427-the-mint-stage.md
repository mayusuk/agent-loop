# Work plan: The mint stage

**Issue:** [#427](https://github.com/mayusuk/agent-loop/issues/427) (feature)
**Branch:** `issue/427-the-mint-stage` (PR into the integration branch `mint-0.2.1`, owner decision)
**Base:** `origin/mint-0.2.1 @ 9afece4`
**Status:** Done

## Summary

`agent-loop-claude mint` stops being a stub. It runs Claude Code on the plan branch with the mint prompt (T2), checks the plan branch as the worker will (real-mint plan D5, D6), pushes it and returns `done` with the pushed head, or passes `complete` and `needs_owner` through.

## Context

- Plan `docs/plans/2026-12-16-a-real-agent-loop-claude-mint.md`, T3, D5, D6. INTEGRATION-SPEC §3.3 mint, §5.2 mint, §12.4 Mint bullet.
- `handlers/internal/stage/implement.go`: `checkWorkspace`, `agent()` (provider limits, docker mode, usage), `gitx.Push`.
- The worker's own checks: `internal/workflows/mint.go` `checkPlan`, with the base tip read from `refs/remotes/origin/<base>` right after `Prepare` (`internal/workspace` `FetchedHead`).
- The draft schema already refuses a plan key that doesn't match `[a-z0-9-]{1,64}` (work plan #426 D3).

## Approach

`stage.Mint` in `handlers/internal/stage/mint.go`:

1. `checkWorkspace` (on `workspace.branch` at `workspace.head`), then read the base tip from `refs/remotes/origin/<repo.base_branch>` before Claude runs, and require it to be an ancestor of the workspace head (equal on a new plan branch).
2. `agent()`. `needs_owner` and every `failed` pass through. `complete` is checked against D6. `done` goes on.
3. `checkPlanBranch`: a commit beyond the base tip, `<plans_dir><key>/` absent at the base tip, `git diff --name-only <base tip>...HEAD` only inside it, and HEAD builds on the workspace head. Any problem is `failed`, nothing pushed.
4. The T4 hook: the plan-file self-check and fix pass go between the checks and the push (#428).
5. `gitx.Push`, set `done.mint.head`.

`main.go` routes `mint` to `stage.Mint`, drops `MintReason`, and the usage text no longer says mint is unsupported.

## Steps

- [x] Mint stage with tests for every acceptance criterion; wire it into `main.go`, remove `MintReason`, update the usage text and its tests.

## Acceptance criteria

- With the fake claude: a valid plan returns `done` with the pushed head; `complete` with no commits returns `complete`; `complete` with commits returns `failed`; `needs_owner` passes through.
- A key that doesn't match the pattern, a plan directory that exists at the base tip, a path changed outside the plan directory, or no commit returns `failed` and pushes nothing.
- A provider-limit run returns `failed` with `retry_at` and `scope`, and the docker sandbox mode works as for implement.
- `agent-loop-claude mint --help` and `version` no longer say mint is unsupported.

## Decisions

- **D1** [gap] INTEGRATION-SPEC §5.2 mint, §12.4: the handler's base tip is `refs/remotes/origin/<repo.base_branch>` in the workspace, read before Claude runs, the same ref the worker records after `Prepare`. The input carries no base tip for mint. A workspace without that ref, or whose head doesn't build on it, is `failed` before Claude runs. Why: the workspace head is the base tip only on a new plan branch; a rerun's branch may hold an interrupted run's pushes (§4.1).
- **D2** [ambiguity] real-mint plan D5, D6: "new commits" are counted from the base tip, not from the workspace head. So a rerun whose interrupted run already pushed the plan can return `done` without a new commit, and a `complete` on a branch that already holds commits is `failed`. Why: the worker checks the plan branch against the base tip, and a `complete` that leaves a plan on the branch is the contradiction D6 names.
- **D3** [gap] real-mint plan D5: the handler also refuses a HEAD that doesn't build on the workspace head, as implement does. Why: the push is never forced, so it would be refused anyway; failing first gives a clear reason.
- **D4** [gap] INTEGRATION-SPEC §5.2 mint: `plans_dir` is read as the worker reads it: slashes trimmed, `plans` when empty, then `/` added. Why: the same plan directory as the worker's check.

## Verification

`wf.py verify`, plus `GOOS=linux go build ./...` and `CGO_ENABLED=0 GOOS=darwin go build ./...`.

## Risks and open questions

None.

## Outcome

`stage.Mint` and its tests (`handlers/internal/stage/mint_test.go`) cover every acceptance criterion, plus a crash rerun and a workspace that doesn't start from the base tip. `main.go` routes mint to it; `MintReason` is gone and the usage text lists mint as "propose the next plan". A bad plan key is caught by the draft schema (work plan #426 D3) before the stage's own checks, so the stage doesn't check the pattern again. The README still leaves mint out of its profile: that is T7 (#431), and the README test's comment now says so. The T4 hook is a comment between the checks and the push in `Mint`.

Review round 1 (R2, R3, both tests): added `TestD3_MintHeadNotOnWorkspaceHeadIsFailed` and `TestD1_MintWorkspaceWithoutBaseRefIsFailed`. No pushbacks.
