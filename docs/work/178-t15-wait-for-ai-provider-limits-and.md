# Work plan: T15: Wait for AI provider limits and resume by themselves

**Issue:** [#178](https://github.com/mayusuk/agent-loop/issues/178) (feature)
**Branch:** `issue/178-t15-wait-for-ai-provider-limits-and`
**Base:** `origin/main @ 16fd62e` (checked before branching)
**Status:** Done

## Summary

A handler that hits its AI provider's rate or usage limit reports `failed` with an optional `retry_at` (and `scope`). Such a run uses no attempt: the item waits in `waiting_limit` with reason `provider_limit` until `retry_at`, then goes to the next stage with the same attempt. The project holds its other agent stages of that scope and stops picking until the limit resets; the total provider wait of an item is bounded by `limits.provider_wait` (default 7 days). `agent-loop-claude` detects Claude Code's usage-limit stop and reports its reset time.

## Context

- Owner rulings on #177 and v0.2 plan D13 and T15: optional `retry_at` and `scope` on `failed`; `waiting_limit` widened with reasons `daily_limit` and `provider_limit` (not `blocked`); no cap on the number of waits, total wait bounded by `limits.provider_wait`; hold per project; board only, no tracker label.
- Core today: `failed` retries with `Attempt+1` and escalates at the attempt limit; a crash rerun keeps the attempt (D42, `stages.go`). The daily-limit refusal keeps the refused run as the pending run in `waiting_limit` and `nextStage` reuses its attempt (`nextstage.go`), which a provider wait reuses too.
- Each start gets a fresh deadline from the admitted start (#12 D17), so waiting never counts toward a stage's time limit.
- T8 (#161): admission is the `admit` / `admission` signal pair; the answer is a string (D1), so a provider hold answers `waiting_limit` with a reason. `admitUnit` is the one place both direct admissions and slot grants take their daily unit.
- Mint runs decide with `DecidePlan` in `MintWorkflow`, which has no signals and runs its stages in a simple loop.
- Parallel work: #209 changes `project.go`'s supervisor (keep changes to admission and hold), #206 changes `agent-loop-claude`'s sandbox startup (keep handler changes to limit detection and the result).

## Approach

**Contract.** `Failed` gains `retry_at` (RFC 3339 string) and `scope` (1 to 200 characters, one line). `ValidateResult` rejects a malformed `retry_at`, and a `scope` without `retry_at` (D2), so the result becomes a plain `failed` with no wait (FR-18 AC3). Schema updated to match. The contract stays `1.0` (D1).

**Core.**
- `StageResult` carries `RetryAt` and `Scope`. New events `ProviderLimitReached` (the project's hold refused the run at admission) and `ProviderLimitEnded` (the wait's timer fired). New actions `ProviderHold` (tell the project) and `ReleaseProviderHold` (owner resumed the wait).
- `ItemState.LimitWait` holds the wait's reason (`daily_limit` or `provider_limit`), scope and end; `ItemState.ProviderWaited` the total time committed to provider waits. A `failed` with `RetryAt` (or a hold refusal) keeps the run as the pending run, clamps `retry_at` to between 1 minute and the time left of `limits.provider_wait` (D4), adds it to `ProviderWaited`, and waits. With no time left it escalates with reason `provider_limit`. `ProviderLimitEnded` at or after the end runs `nextStage`, which keeps the attempt.
- The day boundary wakes only daily-limit waits. An owner resume during a provider wait ends it at once and lets that item's resumed stage start despite the project's hold, which stays until `retry_at` (D7). A pause drops the wait; leaving the pause picks the next stage as today.
- `DecidePlan` does the same for mint: the plan stays `minting` with its run, waits, then runs the same attempt again.
- `Policy.ProviderWait`, `ProjectView.ProviderLimited` and the pick exclusion `provider_limit`.

**Workflows.**
- Item: carries out `ProviderHold`/`ReleaseProviderHold` with a `provider_wait` signal to the project; while in a provider wait it keeps a timer for its end, which survives continue-as-new because the end is in the state; an admission answer `waiting_limit` with reason `provider_limit` becomes `ProviderLimitReached`. Admission requests carry the stage.
- Mint: the same, sleeping until the end and deciding `ProviderLimitEnded`.
- Project: `ProviderHolds` (scope → latest end) and `StageScopes` (stage → last reported scope) in `ProjectState`; admission (both direct and at slot grant, in `admit` and `admitUnit`) refuses an agent stage that a live hold covers; picking stops while any hold is live; the owner is notified once when a hold for a scope starts.

**Profile.** `limits.provider_wait`, a duration that also takes whole days (`7d`), default `7d`, range `1h` to `30d` (D5). Wired into `core.Policy`.

**Handler.** `claude.Outcome.Limit` from Claude Code's output: `Claude AI usage limit reached|<unix time>`, or a limit message with `resets <time>`; `agent()` turns a limited run into `failed` with `retry_at` and `scope = claude:<AGENT_LOOP_CLAUDE_ACCOUNT or default>`; a limit with no readable reset time fails as before.

**Specs.** INTEGRATION-SPEC §5.1 (the fields), §12.4 (the starter handler), PRODUCT-SPEC §6 and FR-16 (the reason, wait, bound, hold), TECHNICAL-SPEC §13 (`limits.provider_wait`).

## Steps

- [x] Contract: `retry_at` and `scope` on `failed`, schema and validation.
- [x] Core: provider waits for items and mints, daily-limit reason, pick exclusion, policy.
- [x] Workflows: item and mint waits, project hold, notification, profile wiring.
- [x] Handler: detect Claude Code's usage limit and report `retry_at`.
- [x] Specs.

## Acceptance criteria

- FR-16 AC1: a `failed` result with `retry_at` uses no attempt, and the item is in `waiting_limit` with reason `provider_limit` until `retry_at`. It then runs the next stage with the same attempt number (Temporal testsuite, time skipping).
- FR-16 AC1: a `failed` result without `retry_at` behaves as before: it uses an attempt, then escalates.
- FR-16: an item whose provider waits add up past `limits.provider_wait` escalates with reason `provider_limit`. A stage's time limit doesn't count the time spent waiting.
- D13: a provider wait in project A holds A's other agent stages with the same scope and stops picking in A. A second `ProjectWorkflow`, B, goes on (the hold is per project, as with FR-15 AC2).
- FR-18 AC3: a malformed `retry_at` makes the result invalid (`failed` with no wait).
- FR-11 AC1, FR-10 AC1: the board shows the scope and the resume time, there's no label on the item, and two items limited in the same scope give one notification.
- `agent-loop-claude`: a fake `claude` that prints a usage-limit message with a reset time makes the handler write `failed` with that `retry_at`. One without a reset time writes `failed` with no `retry_at`.
- An owner resume during the wait ends it at once (FR-10 AC2), and an owner pause holds the item past `retry_at`.
- The wait survives `ProjectWorkflow` continue-as-new and a full reconcile (replay test).

## Decisions

- **D1** [gap] INTEGRATION-SPEC §2, §5.1: `retry_at` and `scope` are added to contract `1.0` without a minor bump, as T1 added the mint fields. Why: a bump would make every `1.0` handler profile and the starter handler change at once for two optional fields; §2 says a minor only adds optional fields but nothing yet ships a `1.1`.
- **D2** [gap] INTEGRATION-SPEC §5.1, FR-18 AC3: `retry_at` must parse as RFC 3339; `scope` is 1 to 200 characters on one line and is allowed only with `retry_at`. Either problem makes the result invalid, so the run is a plain `failed` that uses an attempt. Why: the ruling says the scope goes with `retry_at`, and the core rejects mistakes early (§2).
- **D3** [gap] PRODUCT-SPEC §6, FR-16: a provider wait keeps the limited run as the pending run, so the next stage reuses its attempt and crash count, as the daily-limit wait does (#12 D12). Why: "uses no attempt" (D13) and the existing `nextStage` rule.
- **D4** [ambiguity] T15 "clamped to it", FR-16: each wait lasts from 1 minute to the time left of `limits.provider_wait`: a `retry_at` in the past or under a minute away waits 1 minute, one past the budget waits what is left. The planned wait (not the time actually waited) is added to the item's total when it starts. When nothing is left, the limited result escalates with reason `provider_limit`. Why: a past `retry_at` taken as "now" would rerun at once and could loop without bound; counting at the start keeps the bound simple and an owner resume or pause can only shorten a wait.
- **D5** [gap] TECHNICAL-SPEC §13: `limits.provider_wait` is a duration that also takes whole days (`7d`), from `1h` to `30d`, default `7d`. Why: the issue sets only the default; Go durations have no day unit.
- **D6** [gap] FR-10 AC8, FR-16 AC5 (Owner: round-1 ruling 1; amended): every owner resume, of an escalated item or of an item in a provider wait, resets the item's provider-wait total, and a resume of a provider wait gives the next stage a new attempt count and time limit (the limited run stops being the pending run). Why: a resume gives a new attempt count and time limit (FR-10 AC8); without it a resumed `provider_limit` escalation would escalate again at its next limit.
- **D7** [gap] FR-10 AC2, FR-16 AC5 (Owner: round-1 ruling 2; replaces the first D7): an owner resume during a provider wait ends that item's wait at once and lets that one item's resumed agent stage start despite the project's hold (a one-time bypass, kept in the project's state and used up by the item's next admission). The hold itself is not released: it stays until `retry_at` for every other item and for the same item's later stages. Why: FR-16 AC5 holds the scope until `retry_at`; with the hold in place and no bypass the resumed stage would be refused at once.
- **D8** [gap] D13 "the stage's scope is the handler's last reported scope": the project keys the scope by stage (each stage of a project has one handler command). A hold with no scope holds every agent stage, and a stage with no reported scope is held by every hold. Why: admission knows the stage, not the handler; an unscoped limit can't be matched.
- **D9** [gap] D13: a stage refused by the project's hold waits in `waiting_limit` with reason `provider_limit` until the hold's end, and that wait counts toward the item's `limits.provider_wait` total. A stage already waiting for an agent-run slot is checked again when it is granted. Why: the hold refuses "with `waiting_limit`"; the slot grant is where such a stage would start.
- **D10** [gap] FR-11 AC1: the board's wait text is `provider limit (<scope>) until <RFC 3339 UTC time>`, or `provider limit until <time>` with no scope; the daily-limit wait keeps `daily limit reached`. Why: the issue's text leaves the time format open.
- **D11** [gap] FR-10 AC1, D13: the project notifies the owner (reason `provider_limit`) when a hold starts for a scope that has no live hold; later waits in the same scope while it is live don't notify. Why: "once per project and scope when the wait starts".
- **D12** [gap] FR-9, D13: a mint run limited by its provider, or refused by the hold, stays `minting` and waits in the mint workflow, then runs the same attempt again; over the bound it goes to `mint_escalated` with reason `provider_limit`. The board shows nothing new for it. Why: "Mint runs follow the same rule", and plans have no `waiting_limit` state.
- **D14** [gap] TECHNICAL-SPEC §6.3: the project reads every pending `provider_wait` signal before it answers an admission request, so a hold an item reported, or the owner's release (D7), counts for the request sent right after it. Why: the two signals can arrive in the same workflow task, and the release must win over the resumed stage's admission.
- **D15** [gap] FR-16 AC5 (review R2): the project's hold lasts until the reported `retry_at` (at least a minute from now), whatever the item's own wait is after the clamp to `limits.provider_wait`, and is set even when the limited result escalates the item for exceeding it. A stage the hold then refuses finds the item's budget used up and escalates. Why: the provider is still limited, so other items must not start stages that would fail on the same limit.
- **D16** [gap] FR-16 AC5 (review R6): at the end of the wait the item goes to its next stage (FR-10 AC2), which keeps the attempt only when that is the limited stage; PRODUCT-SPEC's AC5 and diagram now say so.
- **D13** [gap] INTEGRATION-SPEC §12.4: `agent-loop-claude` reads a limit from Claude Code's output in two forms, `Claude AI usage limit reached|<unix seconds>` and a message with `limit` and `resets <h>[:mm]am|pm [(<IANA zone>)]` (the next such time after now, in that zone or local time). Its scope is `claude:<AGENT_LOOP_CLAUDE_ACCOUNT>`, or `claude:default` when that is unset; runs of whitespace in the account become `_` and the scope is cut at 200 characters (`contract.MaxScope`, never inside a multibyte one). Only a run that ended in error (claude exited non-zero, or its output has `"is_error":true`) is read for a limit, so a successful run whose text mentions a limit stays done. The message form accepts only the phrases `usage limit`, `rate limit`, `rate_limit`, `limit reached`, `hit your limit` and `limit will reset`. Why: the starter handler can't see which account Claude Code uses.

## Verification

Core table tests for each transition; Temporal testsuite (time skipping) for the item wait and attempt, the bound, the project hold across two projects, one notification for two items, owner resume and pause, item and project continue-as-new; the recorded histories replay, including two recorded for the provider wait (`item_provider_wait_to_merge.json`, `project_provider_hold_run.json`, `TestT15_RecordProviderWaitHistories`); handler tests with the fake `claude`.

## Risks and open questions

- No history is recorded for the mint's provider-wait sleep loop; it is covered by the testsuite only.

## Outcome

Built as planned. Deviations: D14 (the project reads pending provider-wait signals before it answers an admission) came up in testing; the per-project test checks a second project with no hold, not two projects in one test environment. Round 1: R1 (resume resets the attempt, D6), R2 (hold until `retry_at`, D15), R3 (workflow tests of a live hold: admission, slot grant, bypass), R4 (two histories recorded on the dev server, all nine replay), R5 (D13 extended), R6 (D16, spec wording), R7 and R8 (tests, and the scope now cut by characters). Owner rulings 1 and 2 are D6 and D7. All eight were fixed, none pushed back. Claude Code's limit message text is not a stable interface, so ParseLimit may need updating when it changes; a limit with no readable reset time fails as before.
