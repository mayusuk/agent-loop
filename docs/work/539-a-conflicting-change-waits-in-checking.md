# Work plan: A conflicting change waits in checking until time_limit: GitHub runs no CI, and the base update is only reachable from merging

**Issue:** [#539](https://github.com/mayusuk/agent-loop/issues/539) (bug)
**Branch:** `issue/539-a-conflicting-change-waits-in-checking`
**Base:** `origin/main @ 9213da7` (checked before branching)
**Status:** Done

## Summary

A change that conflicts with its base got no CI on GitHub, so it waited in `checking` until the time limit escalated it, and the base update that would have fixed it could only start from `merging`. Now, when no gate failed, one has no result yet, and the code host says the change conflicts with its base, the loop starts the base update from `checking`, then returns there for the same review (the owner's option 1). A change that is only behind its base behaves as before.

## Context

- Specs: TECHNICAL-SPEC §8.1 cause 3, §8.4, §10; INTEGRATION-SPEC §5.3, §8.3, §11; PRODUCT-SPEC FR-5 AC6, FR-6 AC6, AC7, AC10, D41, D48.
- Root cause: `gatesChecked` (`internal/core/gates.go`) had no rule for a conflict, `CheckGates` never read mergeability, and `beginBaseUpdate` was called only from `mergeChecked`. GitHub starts no `pull_request` workflow on a conflicting pull request, so the gate stays `missing`: a deadlock. Seen on mayusuk/Focus#94 and mayusuk/Focus#155.
- Replay: the core runs in the item workflow, so an open item's history must replay. `Decide` acts on the conflict only through the `CheckGates` activity's result (`GatesChecked.Conflicts`). A recorded result has no such field, decodes as false, and takes the same branch as before, so the commands don't change and no `workflow.GetVersion` guard is needed. The new state field is `omitempty` and nil in old state. The history corpora (`TestFR12AC5_ReplayPreviousReleaseCorpus`, `TestT16_ReplayRecordedHistories`) check this.

## Approach

- `ports.CodeHost.Conflicts(ctx, ref, commit)` returns `yes`, `no` or `unknown`. GitHub: `mergeable` and `mergeable_state` of `GET /pulls/{n}`. The fake and the GitHub stub derive it from file contents with a three-way comparison.
- `CheckGates` reads it only when no gate failed and one has no result; `core.GatesChecked` gets `Conflicts bool`.
- Core: `gatesChecked` rule 5 calls `updateBaseFromChecking`. `ItemState.BaseUpdateFrom` holds the kept review and the head the update started from while the update, its address run or that run's limit wait lasts. `baseUpdated`, `baseRefused` and `addressDone` return to `checking` when it is set.
- Live: a second step in `TestScenario_GateFix_Live`, so the release gate's `gate fix` run covers it with no new plumbing. `scripthandler` learns to merge the base in `base_update` mode.

## Steps

- [x] Port, fake, GitHub adapter, stub and conformance case C27
- [x] Core rule 5 with the tests from the issue
- [x] `CheckGates` reads the conflict; Temporal scenarios
- [x] Live step in the release gate's `gate fix` run
- [x] Docs and changelog

## Acceptance criteria

- With a gate pending or missing, none failed, and a conflict, the item leaves `checking` for a base update, also at the deadline.
- It returns to `checking` with the same kept review, never to `merging` or a `base_update` review.
- It counts against `max_base_updates`; when used up, `base_update_limit` with stage `review`.
- Only behind its base, or conflict unknown: as before.
- Histories recorded by the previous release replay.
- Unit, adapter, conformance and scenario tests pass; the live step exists, skipped without `AGENT_LOOP_LIVE=1`.

## Decisions

- **D1** [ambiguity] CLAUDE.md, issue #539 "spec PR first": the spec change is this PR's first commit, not a PR of its own. Why: asked for by the coordinating session, and the reviewer sees the rule with its code.
- **D2** [ambiguity] INTEGRATION-SPEC §8.3: the conflict is a separate read, `CodeHost.Conflicts(ref, commit)`, not a field of `Change`. Why: every `Change` read would otherwise promise a value GitHub often doesn't have yet. It takes the commit, as `Gates` does, and is `unknown` for a commit that isn't the head, so a lagging pull request can't start an update for a head that already moved.
- **D3** [ambiguity] INTEGRATION-SPEC §8.3: on GitHub only `mergeable: false` together with `mergeable_state: dirty` is `yes`; any other `false` is `unknown`.
- **D4** [gap] TECHNICAL-SPEC §8.4 rule 5: the conflict is read only when no gate failed. Why: rules 2 to 4 win over rule 5, so the read would change nothing.
- **D5** [ambiguity] TECHNICAL-SPEC §8.4, FR-6 AC10: a head whose gates all pass starts its review even if it conflicts (rule 1); `merging` handles the conflict later (§8.1 cause 3).
- **D6** [ambiguity] FR-6 AC6: a base update from `checking` returns there with the kept review and no `base_update` review follows. A kept review of another kind than `base_update` gets no `resolved_paths` (D16 covers a kept `base_update`). Why: the owed review hasn't happened and covers the merge commit; the contract gives `resolved_paths` only to `base_update` reviews.
- **D7** [gap] FR-6 AC7: one count for both entry points, and no base update counts twice. One from `checking` counts when it starts, also if its address run then fails; one from `merging` counts by its `base_update` review, and also while that review is owed (review R2), so one whose address run ended in an escalation isn't counted (review R8): only an owner's resume can start it again. The decision log's `base_updates` shows this count. An update from `checking` is uncounted when the head moved before the merge, or when the daily limit, a provider limit, a hold or the trust check (review R4) stopped the address run on its first start. Why: the update starts again after each of these, and would be counted twice. The owed one is derived from the state, so items in flight need no migration.
- **D8** [gap] TECHNICAL-SPEC §10: that count lives only in the workflow state. A new claim, or a workflow rebuilt from the tracker, counts only `base_update` reviews. Why: no record is posted for these updates, and the limit still bounds each claim.
- **D9** [gap] TECHNICAL-SPEC §8.4: when the update pushed nothing (the head already contained the base tip, or it moved first), the item waits a poll interval and keeps its old deadline. In the first case the update stays counted. Why: GitHub's answer can be out of date for a moment; an immediate re-read could use up the limit in seconds, and an uncounted one with a new deadline could go on for ever.
- **D10** [ambiguity] TECHNICAL-SPEC §8.4 "Stages": a `base_update_limit` escalation from `checking` has stage `review`, as the issue says and as every escalation from `checking` does. From `merging` it stays `address`.
- **D11** [gap] TECHNICAL-SPEC §8.4: rules 5 and 6 are now 6 and 7. Decision logs written before keep the old numbers.
- **D12** [gap] INTEGRATION-SPEC §11: the new conformance case is C27, because C25 and C26 are taken in the suite.
- **D13** [gap] TECHNICAL-SPEC §14: the live step is the second item of `TestScenario_GateFix_Live` (tier 3's `gate fix` run). It reports the gate as a commit status, as every scripted live run does, and also checks that the conflicting head got no check run.
- **D14** [open] TECHNICAL-SPEC §14, docs/LIVE-SCENARIO.md: the sandbox repository has no `pull_request` workflow, so the live step can't yet prove that GitHub withholds one. Adding one needs a credential allowed to write workflows. The evidence so far is mayusuk/Focus#94 and mayusuk/Focus#155.
- **D15** [gap] INTEGRATION-SPEC §11: C26 was in the suite with no row in the table (#498 D6). The row is added here.
- **D16** [gap] INTEGRATION-SPEC §5.2: a `base_update` review gets the resolved paths of every base merge since the latest reviewed commit, not only of the commit it reviews (review R5). Before, a second base update, or a gate fix on top of a merge, lost the first merge's paths. If a force push removed the latest reviewed commit from the clone, only the reviewed commit's own merge is listed.
- **D17** [gap] FR-10 AC8, TECHNICAL-SPEC §8.4: a project resume while a base update from `checking` runs gives the kept wait a new time limit, as in `checking` (review R3).

## Verification

The live step is written and not run: it writes to the sandbox repository.

## Risks and open questions

None.

## Outcome

Done as planned. The live step was written and compiles, but was not run. `wf.py start` reported the base as failing: timing limits in `internal/runners` were missed while the Mac was under load. The package passed alone on the same commit, so work went on.

Review round 1 (R1 to R7): R2 to R7 led to changes, none was pushed back. R1 is CI, which the coordinating session handles. Tests were added for Focus items 141 and 145 (a conflict after a gate fix push, and after a round's address run). D14 stays open for the owner.
