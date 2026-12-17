# Work plan: Stale 'agent-loop: other branches' ruleset isn't repaired when another ruleset covers other branches

**Issue:** [#336](https://github.com/mayusuk/agent-loop/issues/336) (bug)
**Branch:** `issue/336-stale-agent-loop-other-branches-ruleset`
**Base:** `origin/main @ 1175ba1` (checked before branching)
**Status:** Done

## Summary

`agent-loop init` now repairs a stale `agent-loop: other branches` ruleset (one whose exclude still has the old `refs/heads/<prefix>**`, #329 D5) even when another ruleset already covers other branches, and `project validate` warns about it in that case (`ruleset_other_branches_stale`). Before, both checks only looked for the stale ruleset when nothing else covered other branches, so it kept blocking the coder on `<prefix>plan/<key>`.

## Context

INTEGRATION-SPEC §9.8 step 1 (optional fourth ruleset), work plan #329 D4/D5. Root cause: in `internal/adapters/github/setup.go` `Setup.Rulesets`, the search for the stale ruleset sits inside `if !s.h.othersCovered(ds, fit)`; in `hostvalidate.go` `validateRulesets` the only other-branches problem is `ruleset_other_branches_missing`, emitted when `othersCovered` is false. `othersCovered` skips stale rulesets but returns true if any other ruleset covers `~ALL` or `refs/heads/**/*`, so with such a ruleset present the stale one is neither repaired nor reported, yet GitHub still enforces it on `<prefix>plan/<key>`. Found in the PR #333 review (R6).

## Approach

- `setup.go`: look for the stale repository ruleset named `agent-loop: other branches` before checking coverage. If one exists, offer the repair (PUT, as today) whether or not others are covered; otherwise, when nothing covers other branches, offer to create the ruleset as today.
- `hostvalidate.go`: when other branches are covered but a stale `agent-loop: other branches` repository ruleset exists, warn `ruleset_other_branches_stale` with a hint to run `agent-loop init`. When they aren't covered, `ruleset_other_branches_missing` stays the only warning (unchanged, its hint already leads to init, which repairs).
- A shared helper `staleOthersRuleset(ds)` in `trust.go` finds the ruleset, so both use the same rule.

## Steps

- [x] Tests that fail because of the bug: setup with a covering non-agent-loop ruleset plus a stale `agent-loop: other branches` ruleset offers and applies the repair; validate warns `ruleset_other_branches_stale` for the same repository.
- [x] Fix `Setup.Rulesets` and `validateRulesets` with the shared helper.

## Acceptance criteria

- A setup test with a covering non-agent-loop ruleset plus a stale "agent-loop: other branches" ruleset shows the stale one is reported and repaired.

## Decisions

- **D1** [gap] INTEGRATION-SPEC §9.8 step 1 (optional ruleset), #329 D5: when other branches are covered by another ruleset but the ruleset named `agent-loop: other branches` (a repository ruleset) still has the old exclude, `project validate` warns with a new code `ruleset_other_branches_stale` (warning, hint: run `agent-loop init` to repair it), and `init` repairs it in place. When other branches aren't covered, only `ruleset_other_branches_missing` is warned, as before, so the same drift isn't reported twice. Only the ruleset named `agent-loop: other branches` is reported and repaired; an owner's own ruleset with the old exclude is left alone. Why: the issue asks for the agent-loop ruleset; init never edits the owner's rulesets (#24 D18), and a new code says what is wrong (the ruleset is stale, not missing).

## Verification

`wf.py verify --plan`, `GOOS=linux go build ./...`, `CGO_ENABLED=0 GOOS=darwin go build ./...`. No live run (the stub server reproduces the rulesets).

## Risks and open questions

None: the change only widens when the existing repair and a warning apply.

## Outcome

Done as planned: `staleOthersRuleset` in `trust.go` is used by `Setup.Rulesets` (repair offered before the coverage check) and `validateRulesets` (new warning `ruleset_other_branches_stale` when other branches are covered). Tests `TestI336_StaleOthersRepairedWhenCovered` and `TestI336_ValidateStaleOthersWhenCovered` in `internal/adapters/github/rulesetnested_test.go`. No deviations, no follow-ups.
