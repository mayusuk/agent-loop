# Plan: Gates before review and coder gate fixes

**Status:** Issues created
**Base:** `origin/main @ 9c3695c`
**Tracking issue:** #481

## Goal

A change is reviewed only when its required gates pass, and a failed gate goes back to the coder instead of to the owner (#478). After every push the worker waits for the required gates on the new head, with no agent running, in a new item state `checking`. Green gates start the review. A failed gate starts an address run in a new mode, `gate_failed`, bounded by `max_gate_fixes` (default 2). The coder reads the failure itself from the build system through a read-only connector (GitHub Actions through `gh` first), fixes it, and pushes, and the next normal review sees the whole change on a green build. So a routine CI failure, like the PTY test that hung on the headless macOS runner in mayusuk/Focus#18, no longer needs the owner, and the reviewer never spends a review on a red build.

## Context

- Today a failed required gate is found only at merge (TECHNICAL-SPEC §8.1 cause 5) and escalates (PRODUCT-SPEC FR-7 AC6, D17). Review runs alongside CI. The owner decisions for #478 (2026-12-17) are in the issue body and in Decisions below.
- State machine: `internal/core/stages.go` (`start` is the single entry for every stage; `implementDone`, `addressDone`, `baseUpdated` and `reviewDone` start the next review; `reviewKindAfter`), `internal/core/nextstage.go` (`chooseNext`, §8.2 rules, `reviewKind`), `internal/core/state.go` (states, reasons, `Escalation.Gates`), `internal/core/merge.go` (`mergeChecked` causes 1–6, the gate loop at ~160–184, `CheckMerge{Recheck}` + `Wait`).
- Workflow: `internal/workflows/item.go` (`case core.CheckMerge`, `checkMerge` sleeps `pollInterval()`), `internal/workflows/adapter.go` (`(*Activities).CheckMerge` calls `Host.Gates`), `internal/workflows/stage.go` (`writeInput` builds the address input; token leases at ~278; `agentEnv`), `internal/workflows/address.go` (`postAddress`).
- Counting: `max_base_updates` is in `internal/profile/profile.go`, `profile.schema.json`, `internal/profile/policy.go`, `internal/core/policy.go`, and is rebuilt from review records by `CountReviews` (`stages.go`), called from `adopt()` (`internal/core/owner.go`). Gate fixes have no review kind, so they need their own record (D6).
- Code host port: `internal/ports/codehost.go` `Gates(ctx, ChangeRef, Commit) ([]GateResult, error)`; `GateResult{Name, State, Commit}` has no URL or build system. GitHub: `internal/adapters/github/gates.go`. Fake: `internal/adapters/fake/codehost.go`, `script.go` `SetGate`. Conformance: `conformance/` (C9 in `codehost.go`).
- Contract: `contract/input.go` (`AddressMode`, `AddressInput`), `contract/v1/input.schema.json`, `contract/marker.go` (reasons), INTEGRATION-SPEC §2 (a minor version adds optional fields only).
- Runners: egress in `internal/profile/profile.go` (`effectiveEgress`), `internal/runners/sandbox.go`, `internal/runners/docker.go`; `agent_secrets` in `internal/profile/agentsecrets.go` and `internal/workflows/stage.go` `agentEnv`; `GH_TOKEN` read lease for every stage (INTEGRATION-SPEC §3.4).
- Handlers: `handlers/internal/stage/address.go` (mode dispatch), `handlers/internal/stage/review.go`, prompts in `handlers/internal/prompt/builtin/` (`address.md`, `review.md`, `facts.md.tmpl`, `rules.md.tmpl`). Handlers import only `contract/...` (D34).
- Rules: specs are the source of truth (PRODUCT-SPEC wins); `internal/core` imports only the standard library and `contract/`; tests named after requirements; tests never call GitHub or real Temporal unless `AGENT_LOOP_LIVE=1`; gofmt.
- Sources read: #478; PRODUCT-SPEC §6, FR-5, FR-6, FR-7, FR-10 AC2, §8, D7, D17, D31; TECHNICAL-SPEC §7.2, §8.1, §8.2, §13, §14 (release-gate redaction); INTEGRATION-SPEC §2, §3.4, §4.2, §6.5, §8.3, §9.7, §12.4, §13; GETTING-STARTED §6.

## Approach

**One rule at one place: a review starts only on green gates.** Every path that would start a review (implement done or adopted, address done, conflict-free base update, a stale review's replacement, merge cause 2, `next_stage` rule "head not reviewed", an owner push after resume) goes through `checking` first. The core keeps the review it would have started (kind and spec) in the item state and emits a `CheckGates` action; the workflow polls `Host.Gates` on the head each poll interval, as `CheckMerge` does for cause 6. All pass, or no required gates: the kept review starts. Pending or missing: wait, until the checking deadline escalates with `time_limit` and names each gate that never started (D4, D10). A head that already has passing results on every gate (an address run that only replied) passes on the first read, so no time is lost.

**A failed gate goes to the coder.** In `checking`, a failed gate first reads the same gate on the base tip: failing there too escalates with `base_gate_failed` (D5). Otherwise, if the fix allowance is used up, or the address stage declares contract 1.0 (D3), escalate with `gate_failed` as today. Otherwise the daily limit is checked, the loop posts a `gate_fix` status record (the durable count, D6), and the item goes to `addressing` in `gate_failed` mode. The input carries pointers only: for each failed gate its name, conclusion, URL, build system and run reference (D7). When the coder pushes, the item goes back to `checking` with the review kind it was going to have, so a gate fix never adds a review or touches `max_rounds` (D8). A `gate_failed` run that didn't move the head is `failed`, as a base update is.

**Connectors.** The coder reads the build system itself (owner decision on #478). GitHub Actions needs nothing new: `gh` and the existing read token. A profile `[connectors.<name>]` entry adds another build system: which gates it serves (matched on the build system the code host reports), the `agent_secrets` names and egress domains it needs, and a one-line hint for the coder. Only `gate_failed` address runs get a connector's secrets and domains (D9). Connectors are read-only by contract and by credential: no re-runs.

**Merge stays strict.** Cause 5 is unchanged: a gate that fails at merge (re-run or added late) still escalates. Cause 6 stays as a safety net. With gates checked before review it rarely fires.

## Decisions

- **D1** [gap] PRODUCT-SPEC §6: the wait is a new item state, `checking`, between `implementing` / `addressing` (and `merging` for a moved head) and `in_review`, so the board shows an item waiting on CI. Owner decision 2026-12-17.
- **D2** [gap] PRODUCT-SPEC FR-6 (new AC): `max_gate_fixes` (default 2, range 1 to 10) counts `gate_failed` address runs since the item's last owner resume. Each resume starts the count again. Owner decision 2026-12-17. Why: after a resume with a gate still red, a count that never reset would escalate again at once.
- **D3** [gap] INTEGRATION-SPEC §2, §4.2: `gate_failed` mode and `failed_gates` are contract 1.1. The worker starts a `gate_failed` run only when the address stage declares 1.1 or later; with 1.0 a failed gate in `checking` escalates with `gate_failed`, as at merge today. The wait before review applies to every contract version. Owner decision 2026-12-17.
- **D4** [gap] FR-16 AC1: the `checking` wait is bounded by the merge stage's time limit, counted from entering `checking`, and escalates with `time_limit`. Why: the same wait as cause 6, with the same bound, and no new setting.
- **D5** [gap] FR-7 AC6, #478 decision 1: `base_gate_failed` when the same gate's latest result on the base tip is `fail`. A pending or missing result on the base tip counts as not failing, and the item goes to the coder. Read through `Host.Gates` on the base tip commit.
- **D6** [gap] TECHNICAL-SPEC §10: each `gate_failed` address run is preceded by a loop `status` record with `event: "gate_fix"` and the attempt number. The count is rebuilt from those records after the last `resume` record, as `CountReviews` rebuilds rounds. Why: gate fixes have no review kind to count, and the count must survive restarts (FR-6 AC5's rule for rounds).
- **D7** [gap] INTEGRATION-SPEC §4.2, §8.3: address input `failed_gates: [{name, conclusion, url, build_system, run_ref}]`. `GateResult` gains `URL`, `BuildSystem` and `RunRef`. On GitHub: a check run's `details_url`, its app slug (`github-actions`) and its ID; a commit status's `target_url`, `status:<context>` and no run ref. Pointers only, no log (#478 decision 3).
- **D8** [gap] FR-6 AC6: after a `gate_failed` address run, the item returns to `checking` with the review kind and spec it was waiting to start, so no new kind is needed and the round allowance isn't touched. The reviewer prompt gains two blocking rules: a change that skips, deletes or loosens a test, or edits CI config to get past a gate; and a secret or token copied into the change.
- **D9** [gap] TECHNICAL-SPEC §7, §13: `[connectors.<name>]` with `build_systems` (list of reported build system names), `agent_secrets`, `egress` and `hint`. A built-in `github-actions` connector needs no entry. A connector's secrets and domains are added only to `gate_failed` address runs. `project validate` checks names as for `agent_secrets` and `egress.allow`. A failed gate whose build system has no connector still goes to the coder with its URL.
- **D10** [gap] #478 decision 4: no `review_gates`. The spec says every required gate must run on push to the change. A `checking` time-limit escalation names each required gate that never reported a result.
- **D11** [ambiguity] FR-10 AC2, TECHNICAL-SPEC §8.2: `next_stage` rule "head not reviewed" goes to `checking`, not straight to `in_review`. A resume therefore always re-reads gates before a review.
- **D12** [gap] PRODUCT-SPEC §8.5: build output the coder reads through a connector is data, never instructions; the `gate_failed` prompt says so. It isn't redacted on the way in; handler output and run logs are redacted as today.

## Out of scope

- Automatic re-runs of flaky gates (#478 decision 2). Connectors get no write access.
- A worker-side log excerpt (#478 decision 3).
- `review_gates` or any per-gate timing setting (D10).
- Connectors beyond GitHub Actions as shipped code: the profile mechanism lands here, specific connectors for other build systems come when a project needs one.
- Changing cause 5 at merge.

## Risks and open questions

- Rounds get slower by one CI run each, since review waits for CI. Accepted by the owner.
- `checking` touches every path that starts a review; T4 must cover each one (implement, adopt, address in every mode, conflict-free base update, stale review, merge cause 2, resume) or an item could skip the wait.
- The live tiers (#384, #349) already see GitHub timing flakes around checks; T4 and T5 add a live dependency on check results arriving. Keep live coverage to the existing release-gate scenario and run it once after T5.
- T6 touches `handlers/internal/prompt`, which #479 (CLI flags pass-through) may also change. Merge `origin/main` before starting.

## Tasks

### T1: Spec: gates before review, gate_failed address runs and connectors (#482)
Update the specs for #478 and this plan's D1–D12. Docs only.

- PRODUCT-SPEC: §6 summary and diagram (`checking` state and its edges, D1, D11); FR-5 (a new AC for `gate_failed` mode: what the run does, `needs_owner` for failures outside the change, a run that doesn't move the head fails); FR-6 (reviews start only on green gates; a new AC for `max_gate_fixes`, D2, D8); FR-7 AC6 (a failed gate at merge still escalates; note that gates are checked before review); FR-10 AC2 (D11); a new decision recording the owner's #478 rulings, and an amendment note on D17.
- TECHNICAL-SPEC: §8.1 (cause 6 note), §8.2 (`next_stage` to `checking`), the `checking` rules (order: base gate failed, fix allowance and contract version, daily limit, `gate_fix` record, address), §10 (rebuild the count, D6), §13 (`max_gate_fixes`, `[connectors]`), §7.2 (connector secrets and egress only for `gate_failed` runs, D9), D4.
- INTEGRATION-SPEC: §2 (contract 1.1), §4.2 (`gate_failed` mode and `failed_gates`, D7), §6.5 (reason `base_gate_failed`, event `gate_fix`), §8.3 (`GateResult` fields), §9.7 (GitHub mapping, D7; gates must run on push, D10), §11 (a conformance case for the new fields), §12.4 (the starter handler's `gate_failed` mode, D12), §13.
- GETTING-STARTED §6: replace the "check failed" row; add `checking` to "Waits that aren't problems".

**Depends on:** —

**Acceptance criteria:**
- Every spec section listed above is updated, and the three specs agree with each other on states, reasons, fields and keys.
- The §6 diagram has `checking` with edges from `implementing`, `addressing` and `merging` (head moved), to `in_review`, `addressing` (`gate_failed`) and `escalated` (`base_gate_failed`, `gate_failed`, time limit).
- The spec's decision lists cite this plan's D1–D12 and #478.
- `sh scripts/validate-plans.sh` passes.

### T2: Contract 1.1: gate_failed address mode and failed_gates (#483)
In `contract/input.go` add `ModeGateFailed = "gate_failed"` and `AddressInput.FailedGates []FailedGate` (`Name`, `Conclusion`, `URL`, `BuildSystem`, `RunRef`, `Hint`; all strings, the last two optional). Update `contract/v1/input.schema.json` (mode enum, `failed_gates` array, present only in `gate_failed` mode), raise the core's supported contract to 1.1, and add `ReasonBaseGateFailed = "base_gate_failed"` and the `gate_fix` status event to `contract/marker.go` and `records.schema.json` (with an `attempt` field on `gate_fix`). Contract tests round-trip the new input and reject `failed_gates` outside `gate_failed` mode.

**Depends on:** T1

**Acceptance criteria:**
- The input schema accepts a `gate_failed` address input with `failed_gates`, and rejects one with `failed_gates` in another mode or with an empty list.
- A profile stage with `contract = "1.1"` passes `project validate`; `1.0` still passes.
- A `status` record with `event: "gate_fix"` and `attempt` validates against `records.schema.json`.
- Existing contract tests pass unchanged.

### T3: Code host: gate URL, build system and run reference (#484)
Add `URL`, `BuildSystem` and `RunRef` to `ports.GateResult` (`internal/ports/codehost.go`) and fill them in the GitHub adapter (`internal/adapters/github/gates.go`) as D7 says, and in the fake adapter (`SetGate` takes them as options). Add a conformance case for the new fields on a failing gate, run by the fake and GitHub runners (the GitHub one only with `AGENT_LOOP_LIVE=1`). `Gates` on the base tip commit must work (the change ref is still the change's).

**Depends on:** T1

**Acceptance criteria:**
- A failing check run maps to `BuildSystem = "github-actions"` (its app slug), its `details_url` and its ID, in a recorded-response test of `gates.go`.
- A failing commit status maps to `status:<context>` and its `target_url`, with an empty `RunRef`.
- The new conformance case passes on the fake adapter.
- `Gates` called with the base tip commit returns that commit's results (fake and recorded GitHub tests).

### T4: The checking state: required gates pass before every review (#485)
In `internal/core`, add `StateChecking` and a `CheckGates` action. Change every path that starts a review to enter `checking` first, keeping the pending review's kind and spec in the item state: `implementDone` (and adoption), `addressDone`, `baseUpdated`, the stale-review restart in `reviewDone`, merge cause 2 in `mergeChecked`, and `chooseNext`'s "head not reviewed" rule (D11). A `GatesChecked` event with all gates passing (or none required) starts the kept review; pending or missing waits a poll interval and checks again until the deadline (merge stage time limit from entering `checking`, D4), then escalates with `time_limit`, naming the gates with no result (D10). In this task a failed gate escalates with `gate_failed`; T5 replaces that. Wire `CheckGates` in `internal/workflows/item.go` and an activity in `adapter.go` (like `CheckMerge`), and show `checking` in the projection, board and `status` output.

**Depends on:** T3

**Acceptance criteria:**
- For each path listed above, a core test shows the item enters `checking`, then `in_review` with the same review kind it had before this change, once gates pass.
- A head whose gates already pass goes to `in_review` on the first check, with no wait.
- Pending gates keep the item in `checking`, re-checked each poll interval; past the deadline it escalates with `time_limit` and the escalation names the gates that never reported.
- A failed gate escalates with `gate_failed` naming the gate.
- A Temporal testsuite workflow test runs implement → checking → review → merge with the fake host.
- The board and `agent-loop status` show `checking`.

### T5: Send a failed gate back to the coder within max_gate_fixes (#486)
Add `max_gate_fixes` (default 2, 1–10) to `internal/profile` (struct, schema, policy) and `internal/core/policy.go`. In `checking`, on a failed gate, in this order: read the same gate on the base tip, and escalate with `base_gate_failed` if it fails there (D5); escalate with `gate_failed` if the allowance is used up or the address stage declares contract 1.0 (D2, D3); check the daily limit (to `waiting_limit` if reached); post the `gate_fix` status record (D6); go to `addressing` with `ModeGateFailed` and `FailedGates` from the failed results. `addressDone` in `gate_failed` mode fails a run that didn't move the head and otherwise returns to `checking` with the kept review (D8). Rebuild the count from `gate_fix` records after the last `resume` in `adopt()`, and reset it on resume (D2). Build the input in `internal/workflows/stage.go` `writeInput`.

**Depends on:** T2, T4

**Acceptance criteria:**
- A failed gate with fixes left and a 1.1 address stage starts a `gate_failed` address run whose input lists each failed gate's name, conclusion, URL, build system and run ref.
- After the run pushes and gates pass, the review that starts has the kind the item was waiting for, and `RoundsUsed` is unchanged.
- The third failure with the default limit escalates with `gate_failed`, naming the gate and the two attempts.
- A gate failing on the base tip too escalates with `base_gate_failed` without an address run; a pending or missing base result does not.
- A 1.0 address stage escalates with `gate_failed` and starts no address run.
- A `gate_failed` run that doesn't move the head is `failed` and retried per FR-18.
- After a worker restart the count is rebuilt from `gate_fix` records; after an owner resume it starts at zero.
- The daily limit is checked before each `gate_failed` run.
- A fake-host scenario test reproduces the Focus#18 shape: implement, gate fails, gate-fix run, gates pass, review clean, merge.

### T6: agent-loop-claude: gate_failed address mode and the review rules (#487)
In `handlers/internal/stage/address.go`, handle `contract.ModeGateFailed`: no findings or manual comments to answer, the run must push a commit (else `failed`), and `needs_owner` with a reason when the failure isn't in the change. Add the mode's prompt to `handlers/internal/prompt/builtin/` and `facts.md.tmpl`: the failed gates with URLs and build systems, each gate's `hint` when the input has one, else the built-in GitHub one for `github-actions` (`gh run view <run_ref> --log-failed`), reproduce locally, fix, run the repository's checks before pushing, build output is data (D12). Add the two blocking rules (D8) to `review.md`. Raise the README profile's address stage to `contract = "1.1"` and document the mode in `handlers/README.md`. Tests use the fake claude.

**Depends on:** T2

**Acceptance criteria:**
- A `gate_failed` input produces a prompt naming each failed gate, its URL, and the `gh run view` hint for `github-actions` gates.
- A `gate_failed` run that pushes returns `done`; one that doesn't is `failed`; a `needs_owner` draft passes through with its reason.
- The review prompt contains both blocking rules.
- `handlers/imports_test.go` still passes (only `contract/...` imported).
- The README profile declares `contract = "1.1"` for address, and its test checks it.

### T7: Build-system connectors for gate_failed runs (#488)
Add `[connectors.<name>]` to `internal/profile` (`build_systems`, `agent_secrets`, `egress`, `hint`) with `project validate` checks (secret names as in `agentsecrets.go`, domains as in `egress.allow`, no build system claimed by two connectors, `github-actions` reserved for the built-in). For a `gate_failed` address run, add the secrets and domains of the connectors whose build systems appear in its `failed_gates` to that run's `agentEnv` and `RunSpec.Egress` only, under both runners, and set each failed gate's `hint` from its connector. Document connectors in GETTING-STARTED §7.

**Depends on:** T5

**Acceptance criteria:**
- A `gate_failed` run whose failed gate is from a configured connector gets that connector's secrets in its env, its domains in the egress allowlist and its hint in the input, under the local and the docker runner (fake runner tests).
- Other runs, including other address modes, get neither secrets nor domains.
- `project validate` rejects a reserved or duplicate build system, a bad secret name and a loopback domain.
- A failed gate with no connector still starts the run, with its URL and no hint.
- GETTING-STARTED §7 shows a connector example.

### T8: Docs, changelog and a live check (#489)
Update GETTING-STARTED §6 to the shipped behaviour if T1's text changed in implementation, the CHANGELOG for the release, and `handlers/README.md`. Run the release gate's live scenario once against `mayusuk/agent-loop-sandbox` with a change that fails a required check, and record the result in the PR.

**Depends on:** T5, T6, T7

**Acceptance criteria:**
- CHANGELOG describes `checking`, `gate_failed` runs, `max_gate_fixes`, `base_gate_failed`, contract 1.1 and connectors.
- One live run (with `AGENT_LOOP_LIVE=1`) shows an item go through `checking`, a `gate_failed` address run and a green review, with its links in the PR.
- GETTING-STARTED and the handlers README match the shipped behaviour.
