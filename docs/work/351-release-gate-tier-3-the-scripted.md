# Work plan: Release gate tier 3: the scripted profile has no gate and the default daily limit, so every scenario fails its profile check (after a 35-minute wait)

**Issue:** [#351](https://github.com/mayusuk/agent-loop/issues/351) (bug)
**Branch:** `issue/351-release-gate-tier-3-the-scripted`
**Base:** `origin/main @ e2ccf0f` (checked before branching)
**Status:** Done

## Summary

The gate wrote a scripted tier 3 profile with no `gates`, the init default daily limit of 20 and whatever WIP/rounds the clone had, so `checkProfile` failed every scenario, step 9 after its 35-minute wait. `writeConfig` now writes every value the check needs, and runs the same checks on the loaded profile before any wait.

## Context

Root cause: `writeConfig` set only stage commands, review capabilities and step 9 limits. The loop always has a daily limit (default 20), so "none" in the scenario means nothing: it must be set to at least 100. Gates default to the base branch's required checks (`GatesFromBase`), which loads as no gates.

## Approach

In `internal/releasegate/runconfig.go`: for scripted variants set `gates = ["ci"]`, wip 2, max_rounds 3, resume_rounds 1, blocking_threshold 4 and daily_agent_runs 1000 (step 9 then overrides to 4). `CheckScenarioProfile` repeats `checkProfile` on the loaded profile at the end of `writeConfig`, which runs before step 9's sleep and before its server starts. Tier 4 is unchanged.

## Steps

- [x] Tests: init-default profile passes the check for each variant; a failing check does not wait.
- [x] Fix `writeConfig` and add `CheckScenarioProfile`.

## Acceptance criteria

- Each tier 3 run's profile, built from an init-default profile, passes the scenario checks (`TestI351_EveryTier3ProfilePassesTheScenarioCheck`).
- A step 9 config that fails the check does not wait (`TestI351_AStep9ProfileThatFailsTheCheckDoesNotWait`).

## Decisions

- **D1** [gap] docs/LIVE-SCENARIO.md §3 step 4: "leave `limits.daily_agent_runs` unset or at least 100" cannot be met by leaving it unset, since the default is 20 (FR-16 AC3). The gate sets 1000, the largest allowed. Why: the check needs at least 100.
- **D2** [gap] release-gate plan: the gate checks the scenario profile itself (`CheckScenarioProfile`, a copy of the test's `checkProfile`) in `writeConfig`, before step 9's wait, instead of importing the test. Why: a `_test.go` function can't be shared; the gate's own function is the up-front check.

## Verification

Live tier 3 result is in the PR.

## Risks and open questions

The two checks are copies; they must change together.

## Outcome

Done as in the approach; no deviations. No follow-up issues.
