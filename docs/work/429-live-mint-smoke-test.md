# Work plan: Live mint smoke test

**Issue:** [#429](https://github.com/mayusuk/agent-loop/issues/429) (feature)
**Branch:** `issue/429-live-mint-smoke-test`
**Base:** `origin/mint-0.3.0 @ f7fc6bc` (the mint-0.3.0 integration branch; branched from 4578ccf, which is on both)
**Status:** Done

## Summary

Adds a mint case to agent-loop-claude's live smoke test (`handlers/e2e`): a bare local repository with two tiny spec files and an empty `plans/`, the real `claude` running `agent-loop-claude mint`, and checks that the result validates, is `done`, and the pushed branch holds exactly one plan directory that passes `tasklist.ValidateTasks`. A dry run with the fake claude tests the same harness in CI.

## Context

- Real-mint plan T5 (`docs/plans/2026-12-16-a-real-agent-loop-claude-mint.md`), handlers plan D15: the live test is skipped unless `AGENT_LOOP_LIVE=1`, runs the real `claude` against a bare local remote, and never calls GitHub.
- `handlers/e2e/harness_test.go` has the smoke harness (fake gh, isolated HOME/PATH, sandbox settings); `handlers/internal/stage/mint.go` is the mint stage with its self-check and fix pass.
- The mint prompt (`handlers/internal/prompt/builtin/mint.md`) tells the agent to run `gh issue list --state open`.

## Approach

- `newSmoke` takes the seed files, so the mint smoke seeds its own repository (`CLAUDE.md`, `specs/01-greet.md`, `specs/02-farewell.md`, `plans/.gitkeep`).
- The fake gh answers `gh issue list` with no issues.
- `mintFlow` in `handlers/e2e/mint_test.go` builds the input (plan branch `agent/plan/mint-1` from `origin/main`), runs the handler, requires `done`, the head on the remote, exactly one directory under `plans/` changed since main, and `ValidateTasks` passing on it as pushed.
- `TestPlanT5_LiveMint` (live, skipped without `AGENT_LOOP_LIVE=1`) and `TestPlanT5_MintDryRun` (fake claude) share it. The live setup moves into a helper both live tests use.

## Steps

- [x] Mint smoke harness, dry run and live test.
- [x] Run the live test once; tune the mint prompt if it shows a problem.

## Acceptance criteria

- The test is skipped without `AGENT_LOOP_LIVE=1`.
- With it, a real mint returns `done`, and the pushed plan passes `ValidateTasks`.
- The PR says the test was run live and what it printed.

## Decisions

- **D1** [gap] Real-mint plan T5: the fake gh answers `gh issue list` with an empty list (exit 0; `[]` when `--json` is given, as real gh prints), so the mint prompt's step 4 works offline; every other call but the item and change views is still refused. Why: the smoke repository has no issues, and a refusal would make the agent guess.
- **D2** [gap] Real-mint plan T5: the smoke plan branch is `agent/plan/mint-1` and the provisional key `mint-1`, with item type `plan` and identity `coder`, matching the stage tests. Why: the worker's naming is not needed to test the handler.

## Verification

`AGENT_LOOP_LIVE=1 go test -run TestPlanT5_LiveMint ./handlers/e2e/`, once, reported in the PR.

## Risks and open questions

A live run costs one or two Opus runs; the specs are kept tiny.

## Outcome

Added `TestPlanT5_LiveMint` and `TestPlanT5_MintDryRun` (`handlers/e2e/mint_test.go`), with `newSmokeWith` and the shared `liveSmoke` setup, the fake gh's `issue list`, and a README section. Ran live once: `done` in 47s, cost 0.4124, plan `greet-hello` with 2 tasks passing `ValidateTasks`, no fix pass needed; the agent planned only the first spec, as the prompt asks. The prompt needed no change. The fake gh logged no calls, so the agent skipped `gh issue list` in that run. No follow-up issues.

Review round 1 (PR #457): all three findings led to changes, none pushed back. R1: the fake gh prints `[]` for `gh issue list --json …` (`TestPlanT5_GhIssueListIsEmpty`). R2: mintFlow's plan-branch checks moved into `mintPlanProblems`, and `TestPlanT5_MintDryRunRejectsBadPlanBranch` shows each failing (stray file, second plan directory, missing plan.md) on a pushed branch broken after a good dry-run mint, since the handler itself refuses to push such a branch. R3: the base line names origin/mint-0.3.0.
