# Work plan: A raised daily limit wakes waiting items, and the board shows the running config

**Issue:** [#532](https://github.com/mayusuk/agent-loop/issues/532) (feature)
**Branch:** `issue/532-a-raised-daily-limit-wakes-waiting`
**Base:** `origin/main @ 00d6dbb` (checked before branching)
**Status:** Done

## Summary

A `config` signal that raises `limits.daily_agent_runs` or `limits.daily_spend` past what the day has used now wakes the items waiting for the daily limit, as the 00:00 reset does, behind `workflow.GetVersion`. The board's project line shows the running config's hash and when it was applied, and `agent-loop project reload --dry-run` lists the server and worker settings that differ from the profile file without sending anything. With #524 and #525 this covers what #480 asked for.

Closes #480.

## Context

- Issue #532 (T6 of `docs/plans/2026-12-20-release-0-5-0-safe-upgrades-and-live.md`, plan D7, D8, D13), corrected 2026-12-20: only a project `config` signal changes the daily limit; the deployment's `[limits]` holds only slots (#527 D1).
- TECHNICAL-SPEC §6.5 "Raised daily limit": a config signal that raises either daily limit above what the day has used wakes every item in `waiting_limit` for the daily limit, as the day boundary does; provider-limit waits stay; a lowered limit applies only to stages not yet started. §6.2 "Profile changes" (config signal, #524). §10: the board's project line shows `config <hash> applied <RFC 3339 UTC>`, the hash being the first 12 hex digits of the SHA-256 of the `ProjectConfig` as the server sent it, both from the workflow's state query. §11: `project reload [--dry-run]` prints the same lists and sends nothing.
- Code: `internal/workflows/config.go` (`configSignal` guarded by `project-config-signal`, `applyConfig`, `ConfigChanges`), `project.go` (`dayBoundary` wakes `st.Waiting` by broadcasting `core.DayBoundary`; `limitReached`), `internal/core` (`DayBoundary` wakes a daily-limit wait, not a provider wait), `internal/api/reload.go` (`ProjectReload`, `Running`), `cmd/agent-loop/client.go` (`printBoard`, `runProjectReload`), `profileeffect.go` (`workerChanges`).
- Rules: workflow changes need `GetVersion` and a replay history; tests named after requirements; no real Temporal or GitHub in tests (recorders run only with `AGENT_LOOP_LIVE=1 AGENT_LOOP_RECORD=1`).

## Approach

- **Wake (§6.5).** `applyConfig` notes whether the daily limit was reached under the old config. When a config that changes `daily_agent_runs` or `daily_spend` leaves the limit no longer reached and items wait for it, the project (behind `GetVersion("project-config-raises-daily-limit")`, asked only then, so other histories are untouched) wakes them the way `dayBoundary` does: it clears `Waiting` and signals each running waiting item. The item gets a new core event, `DailyLimitRaised` (`daily_limit_raised`), which core handles as `DayBoundary`, so the decision log says why the item woke. Replay: a history recorded before the change (a raise with no wake) and one after.
- **Running config (§10).** `ProjectState` carries `ConfigHash` and `ConfigApplied`; a run sets them at its start when the hash of its config differs from the carried one, and a taken config signal does the same. `ProjectView` returns them; the board's `ProjectBoard` gets `config_hash` and `config_applied`, and `agent-loop board` prints them on the project line.
- **Dry run (§11).** `ProjectReloadRequest.dry_run`: the server reads and validates the profile as a reload does and answers with the same lists, counted from the running config, without signalling or changing `Running`. The CLI takes `--dry-run` and words its output as a preview.
- **Docs**: GETTING-STARTED "Changing the profile", CHANGELOG 0.5.0.

## Steps

- [x] 1. Recorder test for a project run whose config signal raises the daily limit while an item waits; record its pre-change history with the current code and add it to the replayed histories.
- [x] 2. Core event `DailyLimitRaised` and its item signal; core and wire tests.
- [x] 3. The project wakes daily-limit waiters on a raising config signal, behind `GetVersion`; testsuite tests (wakes; still reached; provider wait stays; lowered limit doesn't stop a running stage); record the post-change history.
- [x] 4. Config hash and applied time in the project state and query, the board reply and `agent-loop board`.
- [x] 5. `project reload --dry-run` in the API and the CLI.
- [x] 6. Docs and changelog.

## Acceptance criteria

- Temporal testsuite: an item in `waiting_limit` (daily limit) starts its next stage after a config signal that raises `daily_agent_runs`, with no day boundary. A lowered limit doesn't stop a running stage (FR-16 AC4).
- The board shows the config hash and applied time, and both change after a reload.
- `project reload --dry-run` prints the changed keys, sorted into server and worker settings, and sends no signal (API test with a fake workflow client).
- Replay tests pass for histories recorded before the change, including the 0.4.0 corpus.

## Decisions

- **D1** [gap] TECHNICAL-SPEC §6.5 "Raised daily limit", §8.1: the project wakes each waiting item with a new item event, `daily_limit_raised` (`core.DailyLimitRaised`), which the core handles exactly as `day_boundary`: a daily-limit wait goes to the next stage, a provider-limit wait stays, and in any other state it is ignored. Why: the spec says "in the same way the day boundary does"; a separate event keeps the decision log truthful about why the item woke (NFR-5 AC1) instead of logging a day boundary at, say, 15:00.
- **D2** [gap] TECHNICAL-SPEC §6.5: "raises ... above what the day has used" is read as: the config changes `daily_agent_runs` or `daily_spend`, the limit was reached under the old config and isn't under the new one. So taking a spend limit away (0) wakes too, and a raise that leaves the limit reached (spend 1.5 against a limit raised from 1.0 to 1.2) wakes nothing. The wake sends no owner notification (the owner made the change), and the day's "limit reached" notice isn't sent again if the raised limit is reached later that day. Mints refused at the limit ended and aren't woken (§6.3).
- **D3** [gap] TECHNICAL-SPEC §6.5, §14: the wake is behind `workflow.GetVersion("project-config-raises-daily-limit")`, asked only when a config would wake items, so other runs record no marker. Replay histories: `project_limit_raise_pre_change.json` (recorded before the change: the raise wakes nobody) and `project_limit_raise.json` (the item wakes and merges), by `TestFR16AC4_RecordLimitRaiseHistory`.
- **D4** [ambiguity] TECHNICAL-SPEC §10: the hash is over the `ProjectConfig`'s JSON (`encoding/json`, the encoding the server sends it in), computed in the workflow (`workflows.ConfigHash`). "When the workflow took it" is read as when it took a config that differs from the one it ran with: the first start, or a config signal with other settings. A `server start` or `project reload` that sends the same config, and continue-as-new, keep the time; a refused config (bad time zone) changes neither. `ProjectState` carries `ConfigHash` and `ConfigApplied`; a run started from a state that lacks them (an older build's) records its own start time. Why: the time then says how long the current settings have applied, and an unchanged restart doesn't look like a change. Setting them writes only workflow state, so it needs no `GetVersion`.
- **D5** [gap] TECHNICAL-SPEC §10: on `agent-loop board` the project line reads `Project <name> (config <hash> applied <RFC 3339 UTC>): <waits>`; a project whose state can't be read, or that recorded no hash, shows no config part. The board reply carries `config_hash` and `config_applied` (RFC 3339 UTC string, empty when unknown).
- **D6** [gap] TECHNICAL-SPEC §11 `project reload --dry-run`: the dry run is `ProjectReloadRequest.dry_run`. The server reads and validates the profile as a reload does and answers with the same lists: the server settings counted from the config the server last sent (at start or by a reload, #525 D4), not from the workflow's query, and the worker settings counted from the profile the server started with. It sends no signal, changes no running config or capability set, and returns no workflow ID. It is serialised with reloads (#525 D6). A profile with errors is refused as a reload is: the problems are printed and the command exits 1 with `<project>'s profile has errors; a reload would be refused`. Otherwise it prints `Server settings a reload would apply: <keys>` or `No server setting would change.`, the worker line as a reload prints it, then `Dry run: nothing was sent to <project>.`
- **D7** [open] #532 acceptance criterion 4, TECHNICAL-SPEC §14: the 0.4.0 history corpus is #531's and isn't on main, so this work replays every history on main (including the two new ones) and leaves replaying the 0.4.0 corpus against this code to #531. The 0.4.0 project histories have no config signal, so the new guard is never asked on them; the hash fields are state only.

## Verification

- `go test ./internal/core ./internal/workflows ./internal/api ./cmd/agent-loop`.
- Histories recorded on a local dev server with `AGENT_LOOP_LIVE=1 AGENT_LOOP_RECORD=1`; the replay test replays them.

## Risks and open questions

- The 0.4.0 corpus is #531's and isn't on main yet; the replay test here covers every history on main, and #531 replays its corpus against this code when it lands.

## Outcome

- `ProjectWorkflow` wakes the items waiting for the daily limit when a config signal changes a daily limit so that it is no longer reached, behind `GetVersion("project-config-raises-daily-limit")`; the items get the new core event `daily_limit_raised`, handled as `day_boundary` (D1 to D3). `dayBoundary` and the raise share `wakeWaiting`. Two replay histories recorded (before and after the change).
- `ProjectState` carries `ConfigHash` and `ConfigApplied` (D4); the board reply carries them and `agent-loop board` prints them on the project line (D5).
- `project reload --dry-run` (`ProjectReloadRequest.dry_run`) reuses the reload's validation and reply lists, and sends nothing (D6).
- Docs: GETTING-STARTED (daily limit, "Changing the profile"); CHANGELOG 0.5.0.
- Deviation: the `dry_run` proto field was added in step 4's regeneration and used in step 5. The 0.4.0 corpus isn't on main yet (D7); #531 covers it. No follow-up issues filed. The PR closes #480 (plan D13) along with #532.
- Review round 1 (PR #563): R1 (tests) added the testsuite test that a provider-limit wait stays when a config raises the daily limit, which step 3 listed; R2 (tests) added the test that a run started from a carried state keeps the applied time for the same config and records its own start otherwise. No pushbacks.
