# Work plan: Spec follow-up from #665: Specs: several projects, live add and remove, and the Docker hand-back

**Issue:** [#675](https://github.com/mayusuk/agent-loop/issues/675) (feature)
**Branch:** `issue/675-spec-follow-up-from-665-specs-several`
**Base:** `origin/main @ 952c42b` (checked before branching), with `0ea58cf` merged in
**Status:** Done

## Summary

Folds the decisions of the 0.7.0 spec follow-ups into the specs, as the rules the merged code follows: #675 (from #665), #678 (#667), #681 (#666), #684 (#650), #686 (#668), #692 (#669), #696 (#670), #698 (#695), #701 (#671), #706 (#672), #709 (#705), #712 (#694) and #714 (#704). Docs only.

## Context

- Earlier folds: #266, #466, #605, #610, #643. The last one is the model for this plan.
- The pull requests since 0.6.0 changed the specs as they went, and later ones replaced decisions of earlier ones. So each entry was checked against the specs and the code on `origin/main`, and only the final behaviour is written.
- `main` is frozen for 0.7.0. This change merges after v0.7.0 is tagged. PR #707, which changes the user docs, is merged.

## Approach

PRODUCT-SPEC is "PRODUCT", INTEGRATION-SPEC "INT" and TECHNICAL-SPEC "TECH". The results:

- **covered:** the specs had the rule already.
- **folded:** this change adds the rule, or the part of it that was missing.
- **replaced:** a later decision took its place, and the specs have the later one.
- **left open:** the owner has to decide.
- **not for the specs:** a record of the release or a matter of the user guide.

| Issue | ID | Result | Where |
|---|---|---|---|
| #675 | D1 | covered | TECH §6.4 "Loading projects", "The shared queues of 0.6.0", "The Docker hand-back" |
| #675 | D2 | covered | TECH §10 `hosts`, in the form of #692 D1 |
| #675 | D3 | covered | TECH §6.4 "Capable-host wait", §10 "A project that isn't loaded" |
| #675 | D4 | covered | TECH §10 "A project that isn't loaded" |
| #675 | D5 | covered | TECH §11 "Project reload" |
| #675 | D6 | covered | TECH §11 "Project reload" |
| #675 | D7 | covered | TECH §6.4 "No project", PRODUCT FR-15 AC6 |
| #675 | D8 | covered | TECH §6.4, §11, §13 |
| #675 | D9 | covered | INT §12.2 step 9 |
| #675 | D10 | covered | INT §12.2 step 1, TECH §11, PRODUCT FR-15 AC7 |
| #675 | D11 | covered | TECH §6.4 "The Docker hand-back" |
| #675 | D12 | covered | TECH §7.2 "Unattended commands" |
| #675 | D13 | covered | INT §9.1 |
| #675 | D14 | covered | TECH §14 "Several projects" |
| #675 | D15 | covered | PRODUCT FR-15 AC8, TECH §11 "Which project" |
| #675 | D16 | covered | TECH §6.4 "Loading projects", "The shared queues of 0.6.0", "The Docker hand-back" |
| #675 | D17 | covered | TECH §6.3 "A run that no worker takes", PRODUCT FR-14 AC2, FR-15 AC2, FR-16 AC2 |
| #675 | D18 | covered | TECH §6.4 "Loading projects", "The shared queues of 0.6.0", "The Docker hand-back" |
| #675 | D19 | covered | TECH §6.4 "Loading projects", "The shared queues of 0.6.0", "The Docker hand-back" |
| #675 | D20 | covered | TECH §6.4 "Loading projects", "The shared queues of 0.6.0", "The Docker hand-back" |
| #675 | D21 | covered | TECH §11 "Project remove", INT §12.2 step 9 |
| #675 | D22 | covered | TECH §6.4 "Loading projects", "The shared queues of 0.6.0", "The Docker hand-back" |
| #678 | D1 | folded | TECH §10 "A project that isn't loaded" |
| #678 | D2 | folded | TECH §10 "A project that isn't loaded", §11 `mint` |
| #678 | D3 | folded | TECH §11 "Server start" |
| #678 | D4 | folded | TECH §7.2 "Unattended commands" |
| #678 | D5 | replaced by #669 | TECH §11 "Project reload": a reload loads a skipped project |
| #678 | D6 | folded | TECH §13 "Problems and secrets", §10 |
| #678 | D7 | folded | TECH §7.2 "Unattended commands", §11 "Server start" |
| #681 | D1 | folded | TECH §14 "Upgrade test" |
| #681 | D2 | folded | TECH §6.4 "The shared queues of 0.6.0", "Queues of items in progress" |
| #681 | D3 | folded | TECH §6.4 "The shared queues of 0.6.0", "Queues of items in progress" |
| #681 | D4 | folded | TECH §6.4 "The shared queues of 0.6.0", "Queues of items in progress" |
| #681 | D5 | replaced by #686 D1 | TECH §6.3 "A queue with work and no new worker" |
| #681 | D6 | not for the specs | `docs/GETTING-STARTED.md` §8 "Going back to 0.6.0" (PR #707) |
| #681 | D7 | folded | TECH §14 "Upgrade test" |
| #684 | D1 | folded | TECH §6.4 "The Docker hand-back", "Older histories" |
| #684 | D2 | folded | TECH §6.4 "The Docker hand-back", "At most once" |
| #684 | D3 | folded | TECH §6.4 "The Docker hand-back", first paragraph |
| #684 | D4 | folded | TECH §6.4 "The Docker hand-back", "What is recorded" |
| #686 | D1 | folded | TECH §6.3 "A queue with work and no new worker" |
| #686 | D2 | folded | TECH §10 `hosts`. #692 D1 replaced its `failed` and `reason` by an entry for each worker |
| #686 | D3 | folded | TECH §10 "A project that isn't loaded". Since #692 D1 the reason goes as soon as its own worker has loaded the project |
| #686 | D4 | folded | TECH §10 "A project that isn't loaded" |
| #686 | D5 | left open | The code differs for a project that is opened while the worker runs (D1 below). TECH §6.4 "Loading projects" says what it does today and that this is open. The rest of the entry is folded there and in the host paragraph |
| #686 | D6 | done by #689 |  |
| #686 | D7 | folded | TECH §6.4 "A queue per project" |
| #686 | D8 | covered | TECH §6.3 "A run that no worker takes", §10 `stage_runs` |
| #686 | D9 | covered | TECH §6.3 "A run that no worker takes", §10 `stage_runs` |
| #686 | D10 | covered | TECH §6.3 "A run that no worker takes", §10 `stage_runs` |
| #686 | D11 | covered | TECH §8.4 "The record" |
| #692 | D1 | covered | TECH §6.4 "Older settings", §10 `hosts` |
| #692 | D2 | folded | TECH §6.4 "Loading projects", §11 "Project reload", "Project remove", INT §12.2 step 9 |
| #692 | D3 | folded | INT §12.2 step 9 |
| #692 | D4 | folded | TECH §7.2 "Unattended commands", §11 "Project reload" |
| #692 | D5 | folded | TECH §6.4 "Opening and revoking" |
| #692 | D6 | folded | TECH §6.4 "Opening and revoking" |
| #692 | D7 | folded | TECH §11 "Project remove" |
| #692 | D8 | replaced by #670 | TECH §6.4 "Two projects on one repository", §11 |
| #692 | D9 | folded | TECH §11 "Project reload" |
| #696 | D1 | folded | TECH §11 "Server start", "Project reload", §6.4 "Two projects on one repository", INT §12.2 step 1 |
| #696 | D2 | covered | TECH §11 "Server start", "Project reload", §6.4 "Two projects on one repository" |
| #696 | D3 | covered | TECH §11 "Server start", "Project reload", §6.4 "Two projects on one repository" |
| #696 | D4 | folded | TECH §6.4 "Two projects on one repository" |
| #696 | D5 | folded | TECH §11 "Which project" |
| #696 | D6 | folded | TECH §11 "Which project" |
| #696 | D7 | folded | INT §12.2 step 1 |
| #698 | D1 | folded | TECH §11 "Project remove" |
| #698 | D2 | covered | TECH §11 "Project remove" |
| #698 | D3 | covered | TECH §6.2, last paragraph |
| #698 | D4 | covered | TECH §11 "Project remove" |
| #701 | D1 | covered | TECH §14 "Several projects", "Resets", "Retries", "The result" |
| #701 | D2 | covered | TECH §14 "Several projects", "Resets", "Retries", "The result" |
| #701 | D3 | covered | TECH §14 "Several projects", "Resets", "Retries", "The result" |
| #701 | D4 | covered | TECH §14 "Several projects", "Resets", "Retries", "The result" |
| #701 | D5 | covered | TECH §14 "Several projects", "Resets", "Retries", "The result" |
| #701 | D6 | covered | TECH §14 "Several projects", "Resets", "Retries", "The result" |
| #701 | D7 | folded | TECH §14 "Several projects" |
| #701 | D8 | covered | TECH §14 "Several projects", as the rule is today. #703 stays open |
| #706 | D1 | covered | TECH §6.3 "The refusal", "Restart", PRODUCT FR-12 AC5, D55 |
| #706 | D2 | covered | TECH §6.2 "Missing runs", PRODUCT FR-12 AC1 |
| #706 | D3 | folded | TECH §6.3 "Going back from 0.7.0 to 0.6.0". Items that were left need no second setup after the next upgrade, only plans do (finding R8 of the review of #707) |
| #706 | D4 | not for the specs | Which known issues the 0.7.0 changelog lists |
| #706 | D5 | not for the specs | Why PR #707 doesn't close #672. TECH §14 "Release step" has the corpus rule |
| #706 | D6 | not for the specs | Which commands of the guide weren't run for PR #707 |
| #709 | D1 | folded | TECH §6.2 "Which items", PRODUCT FR-12 AC1 |
| #709 | D2 | folded | TECH §6.2 "What happened meanwhile", INT §8.3 |
| #709 | D3 | covered | TECH §6.1, INT §6.5 |
| #709 | D4 | covered | TECH §6.2 "The wait" |
| #709 | D5 | folded | TECH §6.2 "What it continues from", §10 |
| #709 | D6 | folded | TECH §6.2 "What it continues from", §10 |
| #709 | D7 | folded | TECH §6.2 "The start", PRODUCT FR-2 AC3 |
| #709 | D8 | covered | TECH §6.2 "What happened meanwhile" |
| #709 | D9 | folded | TECH §6.2 "The start" |
| #709 | D10 | folded | TECH §6.2 "Plans", §10 `plans` |
| #709 | D11 | covered | TECH §11 "Project remove" |
| #709 | D12 | folded | TECH §11 `run --dry-run`, PRODUCT FR-1 AC6, INT §12.3 |
| #709 | D13 | folded | TECH §6.2 "Missing runs" |
| #709 | D14 | covered | TECH §6.2 "What happened meanwhile" |
| #709 | D15 | covered | TECH §6.2 "What it continues from" |
| #712 | D1 | left open | The owner decides how soon a handler stops after its item closes. TECH §6.5 stays without a limit |
| #714 | D1 | covered | TECH §6.3 "The refusal", "Restart", §11, PRODUCT FR-9 AC1, INT §8.3 |
| #714 | D2 | folded | TECH §6.4 "Build wait", §11 `host check`. It replaces #529 D2 and D9 for the wait |
| #714 | D3 | covered | TECH §6.3 "Restart" |
| #714 | D4 | covered | TECH §6.3 "The refusal", "Restart", §11, PRODUCT FR-9 AC1, INT §8.3 |
| #714 | D5 | covered | TECH §6.3 "The refusal", "Restart", §11, PRODUCT FR-9 AC1, INT §8.3 |
| #714 | D6 | covered | TECH §6.3 "The refusal", "Restart", §11, PRODUCT FR-9 AC1, INT §8.3 |
| #714 | D7 | covered | TECH §6.3 "The refusal", "Restart", §11, PRODUCT FR-9 AC1, INT §8.3 |
| #714 | D8 | covered | TECH §6.2 "Plans", §6.3 "Restart" |
| #714 | D9 | covered | TECH §6.3 "The refusal", "Restart", §11, PRODUCT FR-9 AC1, INT §8.3 |

Sentences that a rule contradicted, corrected as well:

- PRODUCT FR-2 AC3 said that the claimed items never exceed the WIP limit (#709 D7).
- TECH §11 `run --dry-run` said that only the candidates are listed without a server (#709 D12).
- TECH §14 said that the upgrade test uses four projects (#681 D7).

## Steps

- [x] TECHNICAL-SPEC
- [x] INTEGRATION-SPEC and PRODUCT-SPEC
- [x] Look for sentences that contradict a folded rule

## Acceptance criteria

Every decision in the listed issues is in the specs, marked as covered or replaced, or left open for the owner. No other sentence in the specs contradicts a folded rule. Every requirement and criterion keeps its ID.

## Decisions

- **D1** [open] TECHNICAL-SPEC §6.4 "Loading projects" (#686 D5): #686 D5 says that a Temporal worker that can't start ends the whole worker process, whichever project it was for. The code does that only when the process starts. Since #669, a project that is opened while the worker runs is skipped instead, and tried again, when one of its queues can't be started (`liveProjects.open`), and no decision of #669 records the change. The owner hasn't ruled yet whether the code or the decision is right. Until then §6.4 says what the code does and that this is open, and #686 stays open. Why: the specs describe the merged code, and a recorded decision isn't replaced without the owner. A Temporal worker that stops with a fatal error always ends the process, as #686 D5 says.

## Verification

`wf.py verify --plan`.

## Risks and open questions

- For the owner: how soon must a handler or check stop after its item closes (#712 D1)? #712 stays open.
- For the owner: when a queue of a project that is opened while the worker runs can't be started, should the worker skip the project, as today, or end the process (D1, #686 D5)? #686 stays open.

## Outcome

Done as in Approach. No decision contradicts PRODUCT-SPEC, and no ID changed. #712 stays open for D1, and #686 for D5 (D1 here), because the owner hasn't answered either. All other issues are settled. The user docs don't change here: nothing a user sees does.

Review round 1: R1 recorded the #686 D5 question as D1 and keeps #686 open. R2 and R3 corrected the `run --dry-run` line (TECH §11) and the definition of a missing run (PRODUCT FR-12 AC1). Nothing was pushed back. #706 was added after the review.
