# Work plan: Release gate effort: retry a failed tier 3 step once, require tier 3 only for major releases, and drop step 9's wait for 00:00

**Issue:** [#392](https://github.com/mayusuk/agent-loop/issues/392) (feature)
**Branch:** `issue/392-release-gate-effort-retry-a-failed-tier`
**Base:** `origin/main @ e866b18` (checked before branching)
**Status:** Done

## Summary

The release gate costs less to pass: a failed tier 3 run is reset and retried once, tier 3 is needed only for a major release (`vX.0.0`, X ≥ 1), and step 9 no longer waits up to 49 minutes for a time zone whose 00:00 fits, because a live-only test clock moves the project's day boundary instead.

## Context

- Owner ruling in #392 (2026-12-16). TECHNICAL-SPEC §14 (tier table, gate rule) and §15 (release gate rule) change first.
- `internal/releasegate/run.go`: `Tiers()`, `Runner.Execute`, `runTier`, `runOne`, `RequiredTiers`, `Report`. `status.go`: `PostableDescription`, `CheckTag`. `merge.go`: `Merge` for the per-tier Actions jobs. `runconfig.go`: `Step9Zone` and the wait.
- `tools/release-gate`: `run`, `merge`, `status` subcommands; `.github/workflows/release-gate.yml` (one job per tier, `post` merges); `.github/workflows/release.yml` runs `scripts/check-release-gate.sh`, i.e. `release-gate status --check`.
- The daily limit: `core.Admit`, `core.DayReset`, `core.NextDayBoundary` take `now` and a `*time.Location`; `ProjectWorkflow` passes `workflow.Now` and the profile zone; `DailyRuns` activity rebuilds the count from the projection.
- `TestScenario11_1_Live_Step9` (`cmd/agent-loop`) computes 00:00 in the profile zone and needed it 20 minutes or more after it starts (now 7, D10).

## Approach

1. **Retry.** In `runTier`, a tier 3 run that fails, with no skipped test among its results, is recorded as a first attempt (`TierResult.Retried`: run name, failure, tests, logs, the reset lines), the gate repositories are reset, and the run runs once more in a fresh run directory (`tier3-<i>-retry`). The tier's tests are the second attempt's. A second failure fails the tier as today. The report has a "Retried" subsection per retried run.
2. **Release kind.** `ReleaseKind(s)` reads `major`, `minor` or a tag `vX.Y.Z` (major when X ≥ 1, Y = 0, Z = 0; every other tag is minor). `TiersFor(kind)`: major 0–4, minor 0, 1, 2, 4. `release-gate run --release` (default `minor`) runs those tiers; `Result.Release` records the kind; `Complete` means every tier of the kind ran. `PostableDescription` writes `tiers 0,1,2,4 passed; report sha256:…`. `CheckTag` reads the owner's newest `release-gate` status description and fails unless it lists every tier the tag needs (old `tiers 0-4` descriptions still parse). `release-gate merge --release` checks the merged parts against the kind. `release-gate.yml` gets a `release` input (minor or major, default minor); tier 3's steps run only for major, and `post` merges with that kind.
3. **Test clock.** `AGENT_LOOP_LIVE_CLOCK_OFFSET` (a Go duration, |offset| < 24h) is read by `agent-loop server start` through `profile.LiveClockOffset`, which refuses it unless `AGENT_LOOP_LIVE=1`. It goes into `ProjectConfig.ClockOffset` (workflow input, so replay stays deterministic) and `DailyRequest.ClockOffset`. `core.DayLocation(loc, offset, at)` turns it into the zone the day is counted in: loc's UTC offset at `at` plus the clock offset, as a fixed zone. The core is unchanged otherwise: time still reaches it as `now` and `loc`. The gate's step 9 profile uses `timezone = "Etc/UTC"`, and the gate sets the offset so 00:00 in that shifted day falls 10 minutes after it writes the config, with no wait. The live step 9 test reads the same variable to compute 00:00.

## Steps

- [x] Spec: TECHNICAL-SPEC §14 table and gate rule, §15 release gate rule.
- [x] Retry a failed tier 3 run once (run.go, report), with tests.
- [x] Release kind and tier selection: run, merge, status post and check, release-gate.yml, release.yml comment, with tests.
- [x] Test clock: `profile.LiveClockOffset`, `core.DayLocation`, project workflow and activity, server start, gate step 9 config, live step 9 test, with tests.
- [x] Docs: LIVE-SCENARIO.md, RELEASING.md.

## Acceptance criteria

- TECHNICAL-SPEC §14 table and §15 release gate rule describe all three; record each choice not settled above in the work plan's Decisions.
- Unit tests prove: a step that fails once then passes passes the tier with both attempts in the report; a step that fails twice fails the tier; a skip is not retried; tier selection per tag (`v1.0.0` → 0–4, `v1.2.0` → 0,1,2,4, `v0.5.0` → 0,1,2,4); release.yml's check rejects a status missing a required tier; the test clock is refused outside live mode.
- No test calls real GitHub, Claude or Temporal.

## Decisions

- **D1** [gap] TECHNICAL-SPEC §14 tier 3 retry: any failure of a tier 3 run is retried (a failed test, a missing expected test, a server that won't start, a profile the scenario check refuses), except when a test other than §11.2 step 10's allowed skip skipped. The allowed skip does not stop a retry. Why: the ruling exempts only skips; a failure's cause is not visible to the gate.
- **D2** [gap] TECHNICAL-SPEC §14 tier 3 retry: "reset" is the same reset of both gate repositories that runs between tiers, and the retry runs in a fresh run directory `tier3-<i>-retry` with its own Temporal and state. The tier's test table is the second attempt's; the first attempt (run name, scrubbed first failure, its tests, the reset lines) is in `TierResult.retried` and the report's "Retried: <run>" subsection; both attempts' logs are kept. A failed reset before the retry fails the tier without a retry. Why: the ruling says the report keeps both attempts but not in what shape.
- **D3** [gap] TECHNICAL-SPEC §14 release kind: `release-gate run --release` takes `major`, `minor` or a tag and defaults to `minor`. Why: every release is minor while the version is 0.x, and a minor run's status cannot pass the check for a major tag, so a forgotten flag fails safe.
- **D4** [gap] TECHNICAL-SPEC §15 status description: it lists the tiers passed as a comma list, `tiers 0,1,2,4 passed; report sha256:<hex>` (a major run `tiers 0,1,2,3,4`), and the check also reads the older range form `tiers 0-4`. A status whose description lists no tiers fails the check. A result with no `release` field (written before #392) counts as major. Why: the ruling says the description lists the tiers but not how; old statuses on commits must keep their meaning.
- **D5** [gap] TECHNICAL-SPEC §14 kind of a tag: a patch tag (not gated) reads as minor; `v0.0.0` is minor; only X >= 1 with Y = Z = 0 is major. Why: the ruling's rule, applied to the edge cases.
- **D6** [gap] TECHNICAL-SPEC §15 Actions: `release-gate.yml` takes a `release` choice input (`minor`, `major`, default `minor`). Tier 3's job stays in the chain but every step is skipped for `minor`, so the job succeeds and the tier 4 jobs and `post` (which need it to succeed) still run; `post` runs `release-gate merge --release <kind>`, which requires that kind's tiers. Why: skipping the job itself would skip every job after it.
- **D7** [gap] TECHNICAL-SPEC §14: a `--tiers` run still records its release kind (default minor) but is never complete, as before; a merge may hold tiers beyond the kind's (a minor merge with tier 3 lists it in the description). Why: extra tiers only add evidence.
- **D8** [gap] TECHNICAL-SPEC §14 test clock: an environment variable, `AGENT_LOOP_LIVE_CLOCK_OFFSET`, a Go duration strictly between -24h and 24h, not a deployment setting. `agent-loop server start` reads it right after loading the config and exits 1 when it is set without `AGENT_LOOP_LIVE=1` (or is malformed), before it touches secrets, Temporal or the socket; it prints a line when it is in effect. Workers do not read it: the offset travels in `ProjectConfig.ClockOffset` (the workflow input) and `DailyRequest.ClockOffset`. Why: an env var cannot reach a deployment by accident through a config file, and the gate already passes its live settings as env.
- **D9** [gap] TECHNICAL-SPEC §14 test clock semantics: the offset moves only the project's day (the daily agent-run count, the spend day, the 00:00 timer and the board's daily-limit flag), not workflow time, timers or anything else. It is applied as a fixed zone (`core.DayLocation`): the profile zone's UTC offset when the ProjectWorkflow run starts, plus the clock offset, so a DST change during a live run is ignored. Why: the ruling asks for the daily-limit reset only and for the core to keep getting time as `now` and a location.
- **D10** [gap] TECHNICAL-SPEC §14 step 9: the gate's step 9 profile uses `timezone = "Etc/UTC"` and an offset (whole seconds) that puts 00:00 10 minutes (`Step9Lead`) after the gate writes the run's config, and the test needs 00:00 at least 7 minutes after it starts (it was 20). The run no longer waits; `Runner.Sleep` is gone. Why: the owner asked for step 9 to cross midnight "within a few minutes" (#392). Nothing in the step needs 20 minutes: before 00:00 it makes two claims, two scripted implements and two scripted round reviews, which take a minute or two live (step 1, with more runs, took 1m28s in gate run 20261214-120041). The test keeps its last 2 minutes before 00:00 (it was 5) for its checks of the waiting item, the count and Z, which are a few reads; the other 3 minutes of the lead cover the server's start and the test's setup (review R2 of #397).
- **D11** [open] Actions: tier 3's job limit (345 minutes) was sized for one attempt per run; a retried run in Actions can now exceed it.

## Verification

Standard checks plus `GOOS=linux go build ./...` and `CGO_ENABLED=0 GOOS=darwin go build ./...`. The live gate is not run (owner's constraint for this issue).

## Risks and open questions

- A retried tier 3 run can double that job's time in Actions (345-minute job limit).

## Outcome

All three changes are in, spec first (TECHNICAL-SPEC §14 table and gate rule, §15 release gate rule):

- Tier 3 retry in `internal/releasegate/run.go` (`TierResult.retried`, the report's "Retried" subsection), with tests in `retry_test.go`.
- Release kinds: `ReleaseKind`, `TiersFor`, `release-gate run --release`, `release-gate merge --release`, the status description `tiers 0,1,2,4 passed; ...`, and `CheckTag` (what `release.yml` runs) requiring the tag's tiers; `release-gate.yml` takes a `release` input and skips tier 3's steps for minor. Tests in `release_test.go`, `tools/release-gate/{status,merge,workflow}_test.go`.
- Test clock: `profile.LiveClockOffset` (refused without `AGENT_LOOP_LIVE=1`), `core.DayLocation`, `ProjectConfig.ClockOffset` and `DailyRequest.ClockOffset`, `server start` reading it, the gate's step 9 config (`Step9ClockOffset`, `Etc/UTC`, no wait) and the live step 9 test. Tests in `internal/profile`, `internal/core`, `internal/workflows`, `cmd/agent-loop`, `internal/releasegate`.

Deviations: none from the approach. `Runner.Sleep` was removed, since nothing waits any more. The live gate was not run for this change (owner's constraint); D11 is open for the Actions job limit.

Review round 1 (#397): R1 (a run error such as a server that won't start is retried; new test), R3 (the `DailyRuns` activity counts the shifted day; new test) and R5 (typo) fixed. R4: a run that fails because the gate was cancelled is no longer reset or retried, and its failure says the gate was cancelled. R2: step 9 now crosses 00:00 10 minutes after its config is written (was 30) and the test needs 7 (was 20); D10 updated with the reason. No pushbacks.
