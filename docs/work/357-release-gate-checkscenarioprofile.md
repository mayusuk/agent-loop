# Work plan: Release gate: CheckScenarioProfile hardcodes the capability and step 9 limit the live test also defines

**Issue:** [#357](https://github.com/mayusuk/agent-loop/issues/357) (bug)
**Branch:** `issue/357-release-gate-checkscenarioprofile`
**Base:** `origin/main @ 4c20b1d` (checked before branching)
**Status:** Done

## Summary

`releasegate.CheckScenarioProfile` hardcoded the §11.2 review capability `"x"`, and the step 9 daily limit of 4 was defined twice (`internal/releasegate/runconfig.go` and `cmd/agent-loop/scenario_live_test.go`). The check now reads the review capabilities from the Variant, and releasegate exports the scenario's values (`ScenarioCapability`, `ScenarioReviewCapabilities`, `Step9Limit`) for the gate's run list and the live test to share, so one value can't drift from the check.

## Context

- #353 review R4 (score 2): the check, the gate's tier 3 run list (`run.go`) and the live scenario test each spelled the values out. Changing one in the live test would leave the shared check checking the old one.
- docs/LIVE-SCENARIO.md §3: steps 1–8 have no review capabilities, step 9 sets `limits.daily_agent_runs = 4`, §11.2 adds `capabilities = ["x", "agent"]` on `[stages.review]`.
- Root cause: duplicated literals, no single exported source.

## Approach

- `internal/releasegate/runconfig.go`: export `Step9Limit` (was `step9Limit`), add `ScenarioCapability = "x"` and `ScenarioReviewCapabilities()` (a fresh `[]string{"x", "agent"}` per call, so no caller can change the shared value).
- `CheckScenarioProfile`: the review stage's capabilities must be the Variant's `ReviewCapabilities` as a set (order and duplicates ignored); with none in the Variant the review stage must have the default, `["agent"]` (TECHNICAL-SPEC §6.4, `profile.DefaultCapabilities`). No literal capability remains in the check.
- `internal/releasegate/run.go`: the 11.2 run's Variant uses `ScenarioReviewCapabilities()`.
- `cmd/agent-loop/scenario_live_test.go`: drop its own `liveCapability` and `step9Limit` and use the releasegate ones.

## Steps

- [x] Tests that fail on the hardcoded check: a Variant with other capabilities is checked against those, and a steps 1–8 profile whose review stage needs any capability is refused.
- [x] Export the values, make the check read the Variant, use them in run.go and the live test.

## Acceptance criteria

- CheckScenarioProfile hardcodes no capability: it checks the Variant's.
- The step 9 limit and the scenario capability are defined once, in releasegate, and the live test uses them.

## Decisions

- **D1** [gap] docs/LIVE-SCENARIO.md §3, §11.2 setup: the scenario check compares the loaded `[stages.review] capabilities` with the Variant's as a set (order and duplicates ignored), and for a Variant with none requires the default `["agent"]` (TECHNICAL-SPEC §6.4). Before, it only checked whether `x` was present, so a steps 1–8 profile whose review needed, say, `docker` passed. Why: the 11.1 setup names no review capabilities, and a review stage needing one the test's worker lacks would stall the scenario.

## Verification

`wf.py verify --plan`, `GOOS=linux go build ./...`, `CGO_ENABLED=0 GOOS=darwin go build ./...`. The live test (`AGENT_LOOP_LIVE=1`) is not run: it compiles under `go vet`.

## Risks and open questions

None.

## Outcome

Done as planned. `releasegate` exports `Step9Limit`, `ScenarioCapability` and `ScenarioReviewCapabilities()`; the tier 3 run list and the live scenario test use them, and `CheckScenarioProfile` reads the review capabilities from the Variant (default `["agent"]` when it names none, D1). Tests: `TestI357_TheScenarioCheckReadsTheVariantsCapabilities` (fails on the old check: a Variant needing `gpu,agent` passed a profile with `x,agent`, and a steps 1–8 profile needing `docker` passed), `TestI357_TheGateUsesTheExportedScenarioValues`. Deviation: an empty Variant means the default capability set, not none, because the profile loader fills in `["agent"]`. No follow-up issues.
