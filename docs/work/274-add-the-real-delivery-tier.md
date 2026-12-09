# Work plan: Add the real-delivery tier, `TestRealDelivery_Live`

**Issue:** [#274](https://github.com/mayusuk/agent-loop/issues/274) (feature)
**Branch:** `issue/274-add-the-real-delivery-tier`
**Base:** `origin/main @ c2e6c6d` (checked before branching)
**Status:** Done

## Summary

Adds `TestRealDelivery_Live` (tier 4): the real loop with `agent-loop-claude` on the seed project, once per runner, checking outcomes (D3). Adds tier 4 to `release-gate run`, with each issue's attempts, rounds and duration in the report, so a full run can be `passed`. The step-8 credential check becomes a helper both live tests share.

## Context

TECHNICAL-SPEC §14 tier 4, §7 "Agent secrets"; release-gate plan D3 (every tier required, one retry per failed issue), D7, D13 (`agent_secrets`, built in #283). Builds on `internal/releasegate` (`run.go`, `runconfig.go`, seed issues) and `cmd/agent-loop/scenario_live_test.go`.

## Approach

- `cmd/agent-loop/real_delivery_live_test.go`: a `delivery` type over the tracker, code host, board and a `githubtest.Driver`. It files one seed issue at a time, waits for it to merge or the deadline, checks the outcomes, and on failure closes the issue and its change, deletes the branch and refiles once. Subtests `LocalRunner` and `DockerRunner` skip unless the profile uses that runner. It writes a `[]releasegate.DeliveryRun` to `AGENT_LOOP_LIVE_DELIVERY_REPORT`.
- `credentialCheck` helper in `scenario_live_test.go`, used by `lv.noCredentials` and the delivery test.
- `internal/releasegate`: tier 4 with two runs (local, docker) on the e2e project; `Variant.Claude` rewrites the three stages (handler, runner, `agent_secrets`, image, `daily_agent_runs` cap); runner reads the delivery report into the tier result and report; `anthropic_api_key` joins the required secrets.
- `tools/release-gate`: builds `agent-loop-claude`, `--docker-image`, tier 4's repo in the live env.
- Harness test with `fakeclaude` (the agent) and `githubtest` (GitHub).

## Steps

- [x] Shared credential helper
- [x] Tier 4 in `internal/releasegate` (runs, variant, report, secrets) with tests
- [x] `tools/release-gate` wiring
- [x] `TestRealDelivery_Live` and its harness test
- [x] Docs (LIVE-SCENARIO) and Outcome

## Acceptance criteria

- Skipped without `AGENT_LOOP_LIVE=1`.
- Harness test with fake claude and githubtest covers the outcome checks and the one-retry rule (fail then pass passes; two failures fail).
- The shared credential helper keeps `TestScenario11_1_Live`'s behaviour; its harness test passes.
- Tier 4 in the report lists each issue's attempts, review rounds and duration.

## Decisions

- **D1** [gap] TECHNICAL-SPEC §14 tier 4: the gate runs tier 4 as two `go test` runs, `^TestRealDelivery_Live$/^LocalRunner$` and `/^DockerRunner$`, each with its own server and profile, because a stage's runner is fixed per server. Standalone, a subtest whose runner differs from the profile's skips. Why: one server cannot switch runners.
- **D2** [gap] D3: issues run one at a time, in seed order, each with its own deadline (default 40 minutes, `AGENT_LOOP_LIVE_DELIVERY_DEADLINE`). Why: a failed issue is reset and refiled without disturbing others, and WIP 2 would make a shared deadline unfair.
- **D3** [gap] D3: a reset closes the issue as not done, closes its open change, deletes the change's branch as the owner, and waits for the item to leave the board before refiling. The retry is per issue; a second failure fails the subtest.
- **D4** [ambiguity] D3 "findings at or above the threshold answered": every finding with score at or above the profile's `blocking_threshold` in any review of the merged change must be `addressed` or `withdrawn` in the last review that lists it; `open` and `partially_addressed` fail (a partly fixed blocking finding is not answered).
- **D5** [gap] D3 "board always shows a state and a next action or wait": the board is read on every poll of the issue's wait, plus a final read; a row with no state, or with neither a next action nor a wait, fails the issue.
- **D6** [gap] D7/D13: both runner variants set `agent_secrets = ["ANTHROPIC_API_KEY"]` on all three stages, so the backend secret `anthropic_api_key` is required for the whole gate (added to the required secrets); the local runner's logged-in `claude` is not used by the gate. Why: one profile shape, and Actions needs the key anyway.
- **D7** [gap] tier 4 profile: `limits.daily_agent_runs = 60` and `time_limit = "30m"` per stage. Why: caps real spend; three issues with one retry need about 45 runs.
- **D8** [gap] report: `release-gate-result.json` tiers carry `delivery`, a list of runs (runner, issues with attempts: item, merged, rounds, duration, failures). Rounds are the review records with a round number on the merged change.
- **D9** [gap] credentials helper: also flags `sk-ant-` keys, and requires at least one known token (the delivery test knows the owner token and the Anthropic key; the scenario needs the run tokens it collects).
- **D10** [gap] tier 4 wiring: `release-gate run` builds `agent-loop-claude` from `./handlers/cmd/agent-loop-claude` for the local runner; the docker runner uses the command inside `--docker-image` (default `ghcr.io/mayusuk/agent-loop-base:latest`).
- **D11** [gap] D3: the merged change is found from the changes seen while the issue ran, the item's change records, and the repository's closed pulls whose body names the issue or whose branch has `/<item>`. Why: a change merged between two polls is never seen open.
- **D12** [gap] release-gate plan D10, tier 4 and the 6-hour Actions job limit: the two runners are separate sub-tiers, selected with `--tiers 4local` and `--tiers 4docker` (a bare `4` runs both; a sub-tier run is never `Complete`), so T7 (#276) runs each as its own job. One sub-tier's worst case is 3 issues x 2 attempts x (40m deadline + 10m settle) = 5h, so the per-run `go test` timeout is 5h30m and one job holds a run with an hour for setup. The release-gate plan's D10 is updated to say so.
- **D13** [gap] D3 limits and edge cases: `wait` ends an attempt at once when the board shows `escalated` or `blocked` (the loop gave up on the issue; waiting would only burn the deadline), or when the issue is closed other than as completed; either uses up the issue's retry. A reset waits up to 10 minutes (`settle`) for the item to leave the board, because the loop may still be finishing a stage and a refiled issue must start clean. The board is polled every 15s, which is how often D5 samples. The `go test` timeout per run is 5h30m (D12).
- **D14** [gap] D5: an attempt also fails when fewer than one board read returned the item's row (the board was never read, or the item never appeared), and a failed read in a reset does not count as the item leaving the board. Why: a check that sees nothing proves nothing.

## Verification

_Anything beyond the repository's standard checks._

## Risks and open questions

_If a question needs the owner, block the issue instead of guessing._

## Outcome

Done as planned. The stand-in loop in the harness uses the fake claude as its agent and githubtest as GitHub; the stub's merge does not close the issue, so the stand-in closes it. No tier-4 run was made against real services. Follow-up: none filed; the pass rate over the first real runs is for the owner to record (plan risk).

Review round 1 (R1 to R10): all ten led to changes, none pushed back. D4 reworded (R1), D12 to D14 added (R2, R5, R6), tier 4 split into `4local` and `4docker` sub-tiers with a 40m deadline and 5h30m timeout (R6), tests for later-round findings, early stops and an unreadable board (R3, R4, R5), merged changes kept for the credential check (R7), `merged` set only with a merged change (R8), `postedTexts` shares `postedTextsOf` (R9), work-plan nits fixed (R10).
