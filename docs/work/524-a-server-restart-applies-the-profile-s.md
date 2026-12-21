# Work plan: A server restart applies the profile's server settings to the project workflow

**Issue:** [#524](https://github.com/mayusuk/agent-loop/issues/524) (bug)
**Branch:** `issue/524-a-server-restart-applies-the-profile-s`
**Base:** `origin/main @ 11c60df` (checked before branching)
**Status:** Done

## Summary

`server start` now sends the freshly loaded `ProjectConfig` to the project workflow as a `config` signal with signal-with-start, so a running project takes the profile's server settings on every restart. `ProjectWorkflow` replaces its config, logs the keys that changed, re-arms its poll, supervisor and day timers when their settings change, and carries the latest config across continue-as-new. Items, mints and materialise runs started after the signal get the new settings; running ones keep theirs.

## Context

- Specs: TECHNICAL-SPEC §6.2 "Profile changes", §13 "Takes effect" column and paragraph, §6.4 capable-host wait; PRODUCT-SPEC FR-12 AC5 "Profile changes", D49; owner rulings D-a to D-c on #523. Plan `docs/plans/2026-12-20-release-0-5-0-safe-upgrades-and-live.md` (#524 row, "Risks": guard with `workflow.GetVersion`).
- **Root cause.** `startServerWorkflows` (`cmd/agent-loop/serverstart.go`) starts `ProjectWorkflow` with `ExecuteWorkflow` and `WORKFLOW_ID_CONFLICT_POLICY_USE_EXISTING`. When the project's workflow is already running, Temporal returns the running execution and drops the new input, so the freshly loaded `ProjectConfig` never reaches it. `ProjectWorkflow` (`internal/workflows/project.go`) then continues as new with `in.Config`, the config of its first start, forever. So every server setting (pick order, WIP, limits, intervals, time zone, mint enabled, and the item settings) stays at its first value until the workflow is terminated. Reproduced by the step 1 tests: the second `startServerWorkflows` call sends nothing a running workflow sees, and the workflow has no way to take a new config.
- The deployment limit already reaches a running deployment workflow with signal-with-start (`SignalLimits`, work plan #161 D4); this follows that pattern.
- `ProjectWorkflow` is an auto-upgrade workflow (TECHNICAL-SPEC §6.3), so a running 0.4.0 project run continues on this code mid-run: the signal handler must be guarded so histories without it still replay.
- #525 (`project reload`) and #532 (raised daily limit wakes items, board shows the running config) reuse the `config` signal; they are not done here.

## Approach

- `internal/workflows`: `SignalConfig = "config"` and `ConfigSignal{Config ProjectConfig}` (a struct, so #525/#532 can add fields). `ProjectWorkflow` adds the channel to its selector and drains it before continue-as-new. Handling a signal calls `workflow.GetVersion(ctx, "project-config-signal", DefaultVersion, 1)` lazily, at the first config signal of a run; on the default version (a history from before this change) the signal is ignored, so it replays. Otherwise `p.applyConfig`:
  - refuses a config whose time zone does not load (keeps the old config, logs an error);
  - replaces `p.cfg`, recomputes `p.loc` when `Timezone` or `ClockOffset` changed;
  - logs `config applied` with the changed profile keys (`ConfigChanges`, exported so #525's dry run can build on it; a reflection test makes every `ProjectConfig` field name a key);
  - re-arms the poll, supervisor and day timers whose settings changed. The replaced timer is left to fire unheard (the selector waits only on the current one) and is cancelled at continue-as-new with the rest, so the timer contexts of runs recorded before the change are unchanged;
  - asks for an agent-run slot again (`askSlot`), so a raised `limits.agent_runs` reaches waiters at once.
  Continue-as-new carries `p.cfg`.
- `cmd/agent-loop/serverstart.go`: `startServerWorkflows` uses `SignalWithStartWorkflow(ProjectID, SignalConfig, ConfigSignal{pcfg}, ..., ProjectInput{Config: pcfg})`.
- Guard test in `cmd/agent-loop`: a table classifying every leaf field of `profile.Profile` (`server`, `worker`, `both`, or not a setting), checked three ways: every field is classified; each field's class matches §13's "Takes effect" column (parsed from `specs/TECHNICAL-SPEC.md`); and changing a `server`/`both` field changes `projectConfig`'s output while changing a `worker` field doesn't.
- Replay: a history of a project run that takes a config signal recorded with the new code (covers the guard's new branch) and one recorded with the code before the change (the signal sits unhandled; covers the old branch). Both added to `histories`.

## Steps

- [x] 1. Failing tests for the bug: `startServerWorkflows` sends the config with signal-with-start (extend `startClient`); a Temporal testsuite run where item 1 keeps config A, a config B signal raises WIP and `max_rounds`, item 2 is picked under B's WIP and runs with B's policy, and continue-as-new carries B. Declare `SignalConfig` and `ConfigSignal` only. Record `project_config_signal_pre_change.json` with this code (the signal is unhandled) and add it to the replay list.
- [x] 2. `ProjectWorkflow` handles the `config` signal behind `GetVersion`, re-arms timers, carries the config across continue-as-new; `ConfigChanges` with a reflection test over `ProjectConfig`; testsuite tests for timer re-arming and a bad time zone.
- [x] 3. `startServerWorkflows` signals-with-start the project; record `project_config_signal.json` with the new code and add it to the replay list.
- [x] 4. Profile guard test: every `profile.Profile` field classified, matching §13 and `projectConfig`.
- [x] 5. Outcome, decisions review, verify.

## Acceptance criteria

- Temporal testsuite: start the project with config A and pick item 1. Signal config B (a different `wip` and `max_rounds`). Item 1 keeps A's policy, a newly picked item 2 runs with B, and the project's pick uses B's WIP. The config survives continue-as-new.
- Server-start test: the second `startServerWorkflows` call sends the new config to a running project workflow (extend `startClient` in `serverstart_test.go`).
- Guard test: walk every field of `profile.Profile` (reflection) against a table that gives each field its class: server restart or reload, worker restart, or not a setting (for example `Path`). An unclassified field fails the test. The table must match TECHNICAL-SPEC §13's "takes effect" column.
- Replay tests pass for histories recorded before the change.

## Decisions

- **D1** [ambiguity] TECHNICAL-SPEC §6.2: "logs a decision that names the keys that changed" is read as the workflow's log (`config applied`, with the changed profile keys), not a row in the projection's `decisions` table. Why: that table is per item (a row needs an item and writes the item's board row), and a project has no row there; #532 shows the running config on the board from the state query.
- **D2** [gap] TECHNICAL-SPEC §6.2: the `GetVersion("project-config-signal")` guard is checked lazily, at the first config signal a run handles; on a history from before the change the signal is ignored for that run. Why: a check at the start of the run would make a 0.4.0 run that is already going ignore the first restart's config until it next continues as new; the lazy check applies it at once and still replays old histories.
- **D3** [gap] TECHNICAL-SPEC §6.2: a re-armed poll or supervisor timer starts a full new interval from when the signal was taken, not the rest of the old one. The day timer is set to the next 00:00 in the new time zone. Timers whose settings didn't change are left alone.
- **D4** [gap] TECHNICAL-SPEC §6.2: a config whose time zone doesn't load is refused as a whole: the workflow keeps its config and logs an error. Why: the server validates the profile first, so this only keeps a bad signal from failing the workflow.
- **D5** [gap] TECHNICAL-SPEC §6.2, FR-16 AC4: after a time zone change, the day's count and spend follow the new zone's date: when the new zone is already on another date, they start again from zero. Raising the daily limit doesn't wake waiting items here (#532).
- **D6** [gap] FR-2 AC3, FR-16 AC2: a raised `wip` takes effect at the next poll's pick; a raised `limits.agent_runs` asks for a slot at once for stages already waiting. Lowered values don't stop or take back anything already claimed or held.
- **D7** [gap] TECHNICAL-SPEC §6.2: the `config` signal's payload is `ConfigSignal{Config ProjectConfig}`, the whole config every time, as `server start` builds it; the workflow compares it with its own and only re-arms what changed. Why: a struct lets #525 and #532 add fields without a new signal.
- **D8** [conflict] TECHNICAL-SPEC §13 "Takes effect" vs PRODUCT-SPEC FR-12 AC5: §13 lists `stages.<stage>.contract` (and `command`) among the worker keys, but the address stage's contract decides whether the server's item settings allow gate fixes (`NoGateFixes`, INTEGRATION-SPEC §2, #481 D3), so the server reads it, like the mint stage's command. FR-12 AC5 says a setting takes effect when the process that reads it restarts, and PRODUCT-SPEC wins over TECHNICAL-SPEC (the repository's precedence rule), so the code applies a contract change on a server restart or reload and the guard table classes `stages.<stage>.command` and `stages.<stage>.contract` as `both`, with §13's text recorded as the class it differs from. §13 must be amended to name `stages.address.contract` as a server-read key next to the mint command (release plan D14, spec follow-up #545). Owner: no ruling yet; raised with the owner during review of #546 (R1). Until then this is settled by spec precedence, not by an owner decision.
- **D9** [gap] TECHNICAL-SPEC §6.2: the logged keys are the profile's key names (`wip`, `max_rounds`, `stages.review.attempts`, `limits.agent_runs`, ...); the address stage's gate-fix switch is logged as `stages.address.contract` and mint enabled as `source_of_truth or stages.mint.command`. Why: the owner edits the profile, so its names are the ones they recognise.

## Verification

- `go test ./internal/workflows -run 'Config|Replay'` and `go test ./cmd/agent-loop -run 'ServerStart|Profile'`.
- Histories recorded on a local Temporal dev server with `AGENT_LOOP_LIVE=1 AGENT_LOOP_RECORD=1`.

## Risks and open questions

- The 0.5.0 plan says #524 lands after #510's tasks (the build move, #529/#530). This change is guarded with `GetVersion`, so it replays either way; the order is the owner's merge call.

## Outcome

- `server start` sends the project its config with signal-with-start (`cmd/agent-loop/serverstart.go`); `ProjectWorkflow` takes the `config` signal behind `GetVersion("project-config-signal")`, re-arms the timers whose settings changed, gives waiting stages a slot when `limits.agent_runs` rises, and carries the config across continue-as-new (`internal/workflows/project.go`, `config.go`). `ConfigChanges` names the changed profile keys for the log; #525's dry run can build on it.
- Tests: `internal/workflows/config_test.go` (the acceptance run, timer re-arming for poll, supervisor and day, the bad time zone, the raised slot limit, `ConfigChanges` over every field), `cmd/agent-loop/serverstart_test.go` (a second start reaches the running project), `cmd/agent-loop/profileeffect_test.go` (the guard). Two new replay histories: `project_config_signal_pre_change.json`, recorded at step 1 by the code before the change, and `project_config_signal.json`. Removing the `GetVersion` guard makes the first fail to replay (checked by hand).
- Deviation: the approach first gave each re-armed timer its own cancellable context; it instead leaves a replaced timer to fire unheard and cancels it at continue-as-new, so the timer contexts of runs recorded before the change stay as they were.
- No follow-up issues filed. D8 (the address stage's `contract` is also a server key) goes to the spec follow-up.
- Review round 1 (#546): all four findings led to changes, none pushed back. R1: D8 re-filed as a conflict settled by PRODUCT-SPEC precedence, with release plan D14 saying §13 must be amended (no owner ruling yet). R2: test that a mint after a config signal uses the new config, including mint switched on. R3: test that an unchanged config re-arms no timer and asks for no slot. R4: the `ConfigChanges` reflection test changes each field inside existing map values.
