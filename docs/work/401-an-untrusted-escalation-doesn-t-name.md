# Work plan: An untrusted escalation doesn't name its trust cause in the comment or status record (TECHNICAL-SPEC §8.3)

**Issue:** [#401](https://github.com/mayusuk/agent-loop/issues/401) (bug)
**Branch:** `issue/401-an-untrusted-escalation-doesn-t-name`
**Base:** `origin/main @ 7bf370b` (checked before branching)
**Status:** Done

## Summary

An untrusted-change escalation now names its trust causes. The status comment says in plain language which check failed and what the owner should do for each cause, and the `status` record carries the causes in a new `trust_causes` field (a fixed enum in `records.schema.json`). Records without the field still parse.

## Context

- TECHNICAL-SPEC §8.3: "An untrusted change escalates the item, naming the cause and the commits." INTEGRATION-SPEC §9.8 step 3: "The report names the cause and the commits". §6.5: an escalation comment says what the owner needs to do (FR-10 AC1).
- Root cause: `TrustReport.Check` (`internal/core/trust.go`) keeps the causes only to pick a reason code (`trustReason`), and drops them. `escalateUntrusted` builds the `Escalation` with the reason and commits only, so `announce`'s `PostStatus` and the `status` record (`internal/workflows/adapter.go` `PostStatus`) never see the causes. `untrusted_commit` covers `ruleset_missing`, `ruleset_changed`, `admin_not_owner` and `pushed_before_ruleset`, so the comment can't say which held (this hid #398's cause).
- PR #400 (open) adds the causes to the decision rule (`escalateUntrusted` gets a `causes` parameter) and to the trust activities' logs. This change keeps the causes on the verdict instead, so the two touch one line of `escalateUntrusted`; whichever merges second resolves it.

## Approach

1. `contract`: `Record.TrustCauses []string` (`trust_causes`, omitted when empty); `records.schema.json` status gets `trust_causes`: an array of the six §9.8 causes. Old records without it still decode and validate.
2. `internal/core`: `TrustVerdict.Causes` (the report's causes, in its order, set only when untrusted); `Escalation.TrustCauses` and `PostStatus.TrustCauses`, copied by `escalateUntrusted`, `announce` and `Clone`.
3. `internal/workflows/adapter.go`: `PostStatus` writes `trust_causes` in the record; `statusText` adds a "Trust checks that failed:" list, one line per cause: the code, what failed and what to do.

## Steps

- [x] Test (fails before the fix): an untrusted escalation before a stage and at merge carries the causes on its `PostStatus`; one test per cause asserts the comment text and the record's `trust_causes`; a status record without the field still decodes and validates. Then the fix in `contract`, `internal/core` and `internal/workflows`.

## Acceptance criteria

- The escalation comment says in plain language which trust cause(s) fired and what the owner should do for each.
- The status record carries the causes (records.schema.json, a fixed enum).
- A test per cause asserting the comment text and record field.
- Existing records without the field still parse.

## Decisions

- **D1** [gap] INTEGRATION-SPEC §6.5, `records.schema.json`: a `status` record of an untrusted escalation (reasons `untrusted_commit`, `branch_outside_prefix`, `fork_change`) carries `trust_causes`, an array of the code host's causes in its report's order, from the fixed set `fork`, `branch_outside_prefix`, `ruleset_missing`, `ruleset_changed`, `admin_not_owner`, `pushed_before_ruleset` (§9.8). It is left out when empty, so other records and older ones are unchanged and still valid. Why: §6.5 lists the fields and has no place for the cause TECHNICAL-SPEC §8.3 says the escalation names.
- **D2** [gap] TECHNICAL-SPEC §8.3, FR-10 AC1: the escalation names every cause the report has, not only the ones whose commits remain unapproved. Why: the report doesn't say which commits each cause covers (§9.8 step 3 names "the cause and the commits").
- **D3** [gap] INTEGRATION-SPEC §6.5, FR-10 AC1: the comment of an untrusted escalation adds a list "Trust checks that failed:", one line per cause: `` `<cause>` ``, what failed, and what to do. The texts:
  - `fork`: the change comes from a fork, and the loop never trusts or approves a fork's commits; push them to the item's loop branch in this repository, or abort the item.
  - `branch_outside_prefix`: the change's branch isn't under the loop's branch prefix; push the commits to the item's loop branch, or check them and resume to approve them.
  - `ruleset_missing`: a required ruleset (loop branches, base branch or tags) is missing or not active; restore it (`agent-loop init` creates it), check `agent-loop project validate`, then check the commits and resume to approve them.
  - `ruleset_changed`: a required ruleset changed, or its bypass list can't be verified; run `agent-loop project validate --owner-login` so the loop reads the bypass lists again, then check the commits and resume to approve them.
  - `admin_not_owner`: a repository admin isn't an owner account; remove their admin permission or add them to the owners, check `agent-loop project validate`, then check the commits and resume to approve them.
  - `pushed_before_ruleset`: commits were pushed before the loop-branch ruleset was in force; check them and resume to approve them.
  Why: §6.5 says the comment says what the owner needs to do, and the specs give the fix only for `ruleset_changed` (§9.8 step 8, getting-started §8).

## Verification

`wf.py verify --plan`, `GOOS=linux go build ./...`, `CGO_ENABLED=0 GOOS=darwin go build ./...`. No live tests.

## Risks and open questions

- Conflict with #400 in `escalateUntrusted` (one line); resolve by keeping both.

## Outcome

Done as planned. `TrustVerdict.Causes` carries the report's causes to `Escalation.TrustCauses` and `PostStatus.TrustCauses`; the status record writes them as `trust_causes` (schema enum), and the comment lists each cause with what failed and what to do. Tests: `TestFR13AC5_UntrustedEscalationNamesTheTrustCauses` (core, before a stage and at merge), `TestFR10AC1_UntrustedEscalationNamesEachTrustCause` (one subtest per cause: comment text and record field), `TestIssue401_StatusRecordTrustCauses` and a schema-reject case (contract: old records still decode and validate, an unknown cause is refused). No follow-up issues besides the spec follow-up.
