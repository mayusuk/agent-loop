# Work plan: Release gate: run never resets the repos, and C14/C10/C17 leave protection and rulesets changed for later cases

**Issue:** [#330](https://github.com/mayusuk/agent-loop/issues/330) (bug)
**Branch:** `issue/330-release-gate-run-never-resets-the-repos`
**Base:** `origin/main @ 6deeb74` (checked before branching)
**Status:** Done

## Summary

`release-gate run` now resets both gate repositories before tier 0, and records it in the report. `Reset` also restores main's classic protection and repairs the rulesets through `agent-loop init`, and deletes the C10 helper branches. Conformance cases C10, C14 and C17 undo their config changes with `t.Cleanup`.

## Context

Root cause: (1) `Gate.Reset` was only called by the `reset` command; (2) it never touched protection or rulesets; (3) the suite changed shared repo config (approvals, rulesets, admin) without undoing it, so a failed case leaked into later cases and runs. TECHNICAL-SPEC §14: the gate resets between runs.

## Approach

- `internal/releasegate/gate.go`: `Reset` calls `Repo.Protect` (setup's shape) and `Gate.Init` (agent-loop init, which repairs rulesets) first, then closes items, deletes loop branches and `ConformanceBranches` (checked with a ref read first, since GitHub answers 422 to deleting a missing ref). New `ResetAll`.
- `run.go`: `Runner.Reset` hook, called once by `Execute` before tier 0 when a live tier is selected; lines go to `Result.Resets` and the report; failure stops the run ("reset before the run").
- `tools/release-gate`: `run` builds the reset gate (owner token from the secrets backend, seed dir, init through `setupInit`); the `reset` command wires init too.
- `conformance`: `suite.setRuleset`, `requireApprovals`, `addAdmin` register undos with `t.Cleanup`; new Driver action `RulesetRevert` (fake and githubtest).

## Steps

- [x] Reset restores protection, repairs rulesets, deletes helper branches (tests first in gate_test.go)
- [x] Runner calls Reset before tier 0 when a live tier runs, and reports it
- [x] Wire run and reset commands
- [x] Conformance cleanups and RulesetRevert, with tests

## Acceptance criteria

- Unit tests: run calls reset before the tiers; reset restores protection and repairs rulesets; a failed C14/C10/C17 case leaves no approvals or changed rulesets.

## Decisions

- **D1** [ambiguity] TECHNICAL-SPEC §14 / issue #330: "make the agent-loop rulesets match setup again" is done by running `agent-loop init` (the Gate's `Init`) inside Reset, not by a second ruleset implementation in the gate. Why: init is setup's own repair and owns the ruleset shapes (ref patterns are being changed in #329).
- **D2** [gap] §14: `run` resets both repositories before tier 0 whenever the run includes any live tier (1 to 4), so `--tiers 2` resets and `--tiers 0` does not (review R4). Why: tier 0 runs `agent-loop init --check`, which counts a missing ruleset as drift, so a reset after tier 0 could never repair the state #330 reports; every live tier needs a clean start. Cost: a run with a broken setup is reset before tier 0 reports it; reset only restores the state setup made. A tier 0 only run stays free of writes.
- **D3** [gap] §14: a failed reset fails the run (FirstFailure "reset before the run"), and the report lists one line per repository under "Reset before the live tiers". Why: the issue asks that reset be recorded; a run on dirty repos proves nothing.
- **D4** [gap] §14: Reset deletes the branches `conformance-feature` and `conformance-fork` from the gate repository. The branch `conformance-fork` in the HUMAN account's fork is not deleted; closing its PR is enough to let the next run open a new one. Why: the owner token has no write access to the fork.
- **D5** [gap] INTEGRATION-SPEC §11: Driver gains the ruleset action `revert`, which undoes `change` and `add_bypass`; conformance cases undo every Driver config change with `t.Cleanup`, and a failed undo of a ruleset, approvals or admin fails the case (`t.Errorf`, review R2), so a broken undo can't pass silently. Why: no existing action inverted those two.
- **D6** [gap] §14: Reset restores protection before it moves main, so an enforce-admins protection left behind cannot block the force move.

## Verification

_Anything beyond the repository's standard checks._

## Risks and open questions

_If a question needs the owner, block the issue instead of guessing._

## Outcome

_Filled in before shipping: what was done, deviations from this work plan's approach and why, follow-up issues filed. Details the specs should record go in Decisions, not here._

Review round 1: R1 (stub models required_pull_request_reviews on PUT protection, reset test asserts approvals cleared), R2 (revert tested against the stub and the fake end state; a failed ruleset undo now fails the case), R3 (ResetAll and Reset error-path tests), R4 (reset moved before tier 0, D2 updated) and R5 (docs/LIVE-SCENARIO.md) were all fixed.
