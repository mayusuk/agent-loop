# Work plan: Release gate effort: retry a failed tier 3 step once, require tier 3 only for major releases, and drop step 9's wait for 00:00

**Issue:** [#392](https://github.com/mayusuk/agent-loop/issues/392) (feature)
**Branch:** `issue/392-release-gate-effort-retry-a-failed-tier`
**Base:** `origin/main @ e866b18` (checked before branching)
**Status:** Draft

## Summary

The release gate costs less to pass: a failed tier 3 run is reset and retried once, tier 3 is needed only for a major release (`vX.0.0`, X ≥ 1), and step 9 no longer waits up to 49 minutes for a time zone whose 00:00 fits, because a live-only test clock moves the project's day boundary instead.

## Context

- Owner ruling in #392 (2026-12-16). TECHNICAL-SPEC §14 (tier table, gate rule) and §15 (release gate rule) change first.
- `internal/releasegate/run.go`: `Tiers()`, `Runner.Execute`, `runTier`, `runOne`, `RequiredTiers`, `Report`. `status.go`: `PostableDescription`, `CheckTag`. `merge.go`: `Merge` for the per-tier Actions jobs. `runconfig.go`: `Step9Zone` and the wait.
- `tools/release-gate`: `run`, `merge`, `status` subcommands; `.github/workflows/release-gate.yml` (one job per tier, `post` merges); `.github/workflows/release.yml` runs `scripts/check-release-gate.sh`, i.e. `release-gate status --check`.
- The daily limit: `core.Admit`, `core.DayReset`, `core.NextDayBoundary` take `now` and a `*time.Location`; `ProjectWorkflow` passes `workflow.Now` and the profile zone; `DailyRuns` activity rebuilds the count from the projection.
- `TestScenario11_1_Live_Step9` (`cmd/agent-loop`) computes 00:00 in the profile zone and needs it 20 minutes or more after it starts.

## Approach

1. **Retry.** In `runTier`, a tier 3 run that fails, with no skipped test among its results, is recorded as a first attempt (`TierResult.Retried`: run name, failure, tests, logs, the reset lines), the gate repositories are reset, and the run runs once more in a fresh run directory (`tier3-<i>-retry`). The tier's tests are the second attempt's. A second failure fails the tier as today. The report has a "Retried" subsection per retried run.
2. **Release kind.** `ReleaseKind(s)` reads `major`, `minor` or a tag `vX.Y.Z` (major when X ≥ 1, Y = 0, Z = 0; every other tag is minor). `TiersFor(kind)`: major 0–4, minor 0, 1, 2, 4. `release-gate run --release` (default `minor`) runs those tiers; `Result.Release` records the kind; `Complete` means every tier of the kind ran. `PostableDescription` writes `tiers 0,1,2,4 passed; report sha256:…`. `CheckTag` reads the owner's newest `release-gate` status description and fails unless it lists every tier the tag needs (old `tiers 0-4` descriptions still parse). `release-gate merge --release` checks the merged parts against the kind. `release-gate.yml` gets a `release` input (minor or major, default minor); tier 3's steps run only for major, and `post` merges with that kind.
3. **Test clock.** `AGENT_LOOP_LIVE_CLOCK_OFFSET` (a Go duration, |offset| < 24h) is read by `agent-loop server start` through `profile.LiveClockOffset`, which refuses it unless `AGENT_LOOP_LIVE=1`. It goes into `ProjectConfig.ClockOffset` (workflow input, so replay stays deterministic) and `DailyRequest.ClockOffset`. `core.DayLocation(loc, offset, at)` turns it into the zone the day is counted in: loc's UTC offset at `at` plus the clock offset, as a fixed zone. The core is unchanged otherwise: time still reaches it as `now` and `loc`. The gate's step 9 profile uses `timezone = "Etc/UTC"`, and the gate sets the offset so 00:00 in that shifted day falls 30 minutes after it writes the config, with no wait. The live step 9 test reads the same variable to compute 00:00.

## Steps

- [x] Spec: TECHNICAL-SPEC §14 table and gate rule, §15 release gate rule.
- [x] Retry a failed tier 3 run once (run.go, report), with tests.
- [ ] Release kind and tier selection: run, merge, status post and check, release-gate.yml, release.yml comment, with tests.
- [ ] Test clock: `profile.LiveClockOffset`, `core.DayLocation`, project workflow and activity, server start, gate step 9 config, live step 9 test, with tests.
- [ ] Docs: LIVE-SCENARIO.md, RELEASING.md.

## Acceptance criteria

- TECHNICAL-SPEC §14 table and §15 release gate rule describe all three; record each choice not settled above in the work plan's Decisions.
- Unit tests prove: a step that fails once then passes passes the tier with both attempts in the report; a step that fails twice fails the tier; a skip is not retried; tier selection per tag (`v1.0.0` → 0–4, `v1.2.0` → 0,1,2,4, `v0.5.0` → 0,1,2,4); release.yml's check rejects a status missing a required tier; the test clock is refused outside live mode.
- No test calls real GitHub, Claude or Temporal.

## Decisions

- **D1** [gap] TECHNICAL-SPEC §14 tier 3 retry: any failure of a tier 3 run is retried (a failed test, a missing expected test, a server that won't start, a profile the scenario check refuses), except when a test other than §11.2 step 10's allowed skip skipped. The allowed skip does not stop a retry. Why: the ruling exempts only skips; a failure's cause is not visible to the gate.
- **D2** [gap] TECHNICAL-SPEC §14 tier 3 retry: "reset" is the same reset of both gate repositories that runs between tiers, and the retry runs in a fresh run directory `tier3-<i>-retry` with its own Temporal and state. The tier's test table is the second attempt's; the first attempt (run name, scrubbed first failure, its tests, the reset lines) is in `TierResult.retried` and the report's "Retried: <run>" subsection; both attempts' logs are kept. A failed reset before the retry fails the tier without a retry. Why: the ruling says the report keeps both attempts but not in what shape.

## Verification

Standard checks plus `GOOS=linux go build ./...` and `CGO_ENABLED=0 GOOS=darwin go build ./...`. The live gate is not run (owner's constraint for this issue).

## Risks and open questions

- A retried tier 3 run can double that job's time in Actions (345-minute job limit).

## Outcome

_Filled in before shipping._
