# Work plan: Run tiers 0–3 and write the report

**Issue:** [#273](https://github.com/mayusuk/agent-loop/issues/273) (feature)
**Branch:** `issue/273-run-tiers-0-3-and-write-the-report`
**Base:** `origin/main @ 146df23` (checked before branching)
**Status:** Done

## Summary

`release-gate run` (and `scripts/release-gate.sh`) runs tiers 0 to 3: it writes each run's profile and deployment config, starts and stops `agent-loop server`, runs the live tests with `go test -json`, fails the tier on any failure or unexpected skip, stops at the first failed tier, and writes `release-gate-report.md` and `release-gate-result.json` with no secrets.

## Context

TECHNICAL-SPEC §14 (tiers, "a skipped test fails its tier, except §11.2 step 10"), release-gate plan T4 and D1, D3, D8, D10, docs/LIVE-SCENARIO.md (the live tests' environment and profile settings). Builds on `internal/releasegate` and `tools/release-gate` from #272.

## Approach

Logic in `internal/releasegate/run.go` (tiers, runner, `go test -json` parser, report, `ExecServer`) and `runconfig.go` (per-run config, step 9 zone, secrets check); every process is behind a hook so tests use fake test output and a fake server script. `tools/release-gate/runcmd.go` wires the real hooks: builds `agent-loop`, mints the apps' tokens, runs `go test`, and defines the preflight checks. Configs are written by editing the sandbox clone's init-written profile (BurntSushi/toml) and loaded back with `internal/profile` to validate.

## Steps

- [x] Runner, parser, report and secrets scrubbing, with tests.
- [x] Config writing and the step 9 zone, with tests.
- [x] `run` subcommand, preflight checks and `scripts/release-gate.sh`.
- [x] Docs pointer in docs/LIVE-SCENARIO.md.

## Acceptance criteria

- Unit tests with fake `go test -json` output and a fake server: all passing, failure stops later tiers, unexpected skip fails, step 10 skip passes, server that will not start fails tier 0 (`TestT4_*`).
- Step 9 timezone puts 00:00 25 to 40 minutes after the start (`TestT4_Step9Zone...`, `TestT4_Step9WaitsBeforeItsServerStarts`).
- Report and result JSON hold no secrets (`TestT4_ReportAndResultHoldNoSecrets`, `TestT4_APrivateKeyIsScrubbedInFullAndBlocksTheReport`).

## Decisions

- **D1** [gap] TECHNICAL-SPEC §14 / plan D8: Etc/GMT zones put 00:00 only on the hour, so a 25 to 40 minute window exists only when the start minute is 20 to 35 (the gate aims for 30 to 40 to leave setup slack). Otherwise the gate waits, at most 49 minutes, before step 9's server and test start. Why: D8 says the gate picks the zone, and a fixed start cannot always fit.
- **D2** [gap] TECHNICAL-SPEC §14 tier 3: the tier runs three servers in turn, one per test (steps 1-8 with no daily limit, step 9 with limit 4 and the D8 zone, §11.2 with `capabilities = ["x","agent"]` on review), each on its own fresh Temporal and state directory (D9) so it loads its profile. Why: a server restart alone does not reload a profile (the ProjectWorkflow keeps its first config).
- **D3** [gap] TECHNICAL-SPEC §14 tier 0: the checks are secrets present, owner token matches `--owner`, apps and HUMAN/BOT on both repositories, `init --check` and `project validate` on both, `docker info`, the `temporal` CLI is on PATH, and the server starts and stops. Every check runs even if an earlier one failed, so one run lists all gaps. Why: the spec lists the checks only by name.
- **D4** [gap] TECHNICAL-SPEC §14 / plan D10: the gate starts its own Temporal dev servers (D9), on free ports, so nothing needs to be running and port 7233 stays free for tier 1's Compose test. The `--temporal` flag is gone. T7's Actions job (#276) must install the `temporal` CLI. Why: the two uses of port 7233 conflict, and a shared server breaks D2.
- **D5** [gap] TECHNICAL-SPEC §14: `release-gate-result.json` has `complete` (every tier 0-4 ran) and `passed` (complete with no failure). Tier 4 is T5's, so a run is never `passed` until T5 lands; a `--tiers` subset is never complete. Why: T6 must read one field and never treat a subset as a pass.
- **D6** [gap] TECHNICAL-SPEC §14: tier timeouts are 30 minutes (tier 1), 1 hour (tier 2), 12 hours (11.1 steps 1-8) and 4 hours (step 9 and 11.2), from docs/LIVE-SCENARIO.md; each `go test` also gets the timeout plus 2 minutes as a context deadline. Tier 1 sets `AGENT_LOOP_COMPOSE=1`. Why: the spec gives no values.
- **D7** [gap] TECHNICAL-SPEC §14: recorded failure output is the last 20 lines per failed test, scrubbed of known secret values, token shapes (the live scenario's `noCredentials` pattern) and Anthropic keys, and capped at 4000 characters; the files are not written if any pattern still matches. Why: the report must never hold secrets.
- **D8** [gap] docs/LIVE-SCENARIO.md: tier 2 gets installation tokens for coder (push scope), reviewer (worker scope) and loop, minted fresh at the start of each run; the apps' bot logins are `<slug>[bot]`. Why: the secrets table stores app IDs and keys only.
- **D9** [gap] TECHNICAL-SPEC §14 tier 0/3: every server run (tier 0's server check, tier 3's three runs) starts a fresh in-memory `temporal server start-dev` on a free port, with the versioning dynamic config, and its own state directory and projection DB, and stops them after. They share one workspace cache (the Go build and module caches and the clones under the work directory); this is safe because those caches are content-addressed or read-only for the run and hold no Temporal or server state, so a shared cache cannot carry one run's profile into another. The child environment drops the caller's `AGENT_LOOP_TEMPORAL_ADDRESS` and `_NAMESPACE`, so a tier only reaches a Temporal the gate started. Why: `server start` reuses a running ProjectWorkflow (USE_EXISTING), so a shared Temporal keeps the first run's profile (review R1).
- **D10** [gap] TECHNICAL-SPEC §14 / D7: at startup the gate reads every secret in `SecretNames` into the scrub list, with each line of a multi-line value of 6+ characters; PEM private-key blocks are redacted whole, and `Ensure` refuses a report that has one. Why: a key body must never reach the report (review R4).
- **D11** [gap] TECHNICAL-SPEC §14: the run directory (configs, `server.log`, `temporal.log`) is a temp directory deleted when the run ends; after a failed run only the scrubbed 20-line tail in the report remains. The server waits up to 90 s for its API socket and stops with SIGINT then a kill after 30 s; Temporal waits 60 s to answer and stops with SIGINT then a kill after 15 s. Tier 0's server check uses the unmodified init profile. Why: logs may hold secrets, and the spec gives no values (review R3).
- **D12** [gap] TECHNICAL-SPEC §15: the result records `dirty` (`git status --porcelain` not empty) and a dirty run is never `passed`; the gate still runs. Why: the commit status must vouch only for the tested commit (review R6).
- **D13** [gap] TECHNICAL-SPEC §14 tier 1: tier 1 runs `TestLiveTemporal_*` as listed, so `TestLiveTemporal_CapableHostWait` (FR-14 AC1-AC3) is required to run and pass. Why: §14 names the pattern (review R2).

## Verification

`go test -race -count=1 ./internal/releasegate ./tools/...`, plus the standard checks and the two cross builds. The real services are not run here (the gate is exercised by the owner and T6).

## Risks and open questions

_If a question needs the owner, block the issue instead of guessing._

## Outcome

Review round 1: R1 (a fresh Temporal and state per server run, D9), R2 (tier 1 runs all of `TestLiveTemporal_*`, D13), R3-R4, R6 (D10-D12), R5, R7 and R9 led to changes. R8 (zones with :15/:30/:45 offsets) was not taken: plan D8 says Etc/GMT zones, and changing it needs a plan decision on #289.

_Filled in before shipping: what was done, deviations from this work plan's approach and why, follow-up issues filed. Details the specs should record go in Decisions, not here._

Review round 2: R9 (TestT4_ rename), R10 (ChildEnv strips the caller's Temporal variables), R11 (shared cache in D9) and R12 (the dirty-tree test now runs Execute) led to changes.
