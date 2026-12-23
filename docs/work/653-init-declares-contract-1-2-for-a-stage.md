# Work plan: init declares contract 1.2 for a stage whose command the owner typed

**Issue:** [#653](https://github.com/mayusuk/agent-loop/issues/653) (bug), with [#630](https://github.com/mayusuk/agent-loop/issues/630) (D5) and [#646](https://github.com/mayusuk/agent-loop/issues/646) (D13)
**Branch:** `issue/653-init-declares-contract-1-2-for-a-stage`
**Base:** `origin/main @ 5ec82f6` (checked before branching)
**Status:** Done

## Summary

Applies three owner rulings of 2026-12-23: reviewers are told about the project's environment (#630 D5), INTEGRATION-SPEC §5.2 matches the code on gate fixes (#646 D13), and TECHNICAL-SPEC §8.5 states the ruling on rebased coder commits (#640 D16). It also folds in the decisions of #630 and #646 that their cited sections still lacked.

The fourth ruling, on #653, is **not built**: it relies on a default contract version, and there is none (D4). #653 stays open for the owner.

## Context

- #630 D5: §3.6 says a tool missing from the environment is a review finding, but the starter handler told only implement and address runs about the environment. The worker already sends `environment` to a review run that uses the docker runner and declares contract 1.2 (`internal/workflows/stage.go`), so the contract doesn't change.
- #646 D13: `contract/validate.go` never ends its reasons for a gate fix with "; nothing was pushed". The starter handler does for a fix that replied (`handlers/internal/stage/address.go`), because it checks before it pushes.
- #653: `init` writes `contract = "1.2"` for every stage, also for a command the owner typed. `contract` is a required key: `profile.schema.json` lists it under `required`, INTEGRATION-SPEC §13 gives its default as "required", and `internal/profile/profile_test.go` ("missing contract") tests that a stage without it is refused.

## Approach

- `handlers/internal/prompt`: the run facts of a review with `environment` get their own text. It names the Dockerfile, asks for a finding when the change needs a tool the environment lacks, and tells the reviewer not to edit the Dockerfile. Every other golden file stays as it is, which shows that other review prompts and all mint prompts don't change.
- Specs: INTEGRATION-SPEC §3.6, §5.2 and §12.4, and TECHNICAL-SPEC §6.3 and §8.5. No behaviour changes there.
- Docs: `handlers/README.md` and `handlers/CHANGELOG.md`.

## Steps

- [x] #630 D5: a failing test, the review text, its golden file, spec and handler docs
- [x] #646 D13, #640 D16: correct §5.2 and state the ruling in §8.5
- [x] Fold the decisions that #630 and #646 still lack in a cited section

## Acceptance criteria

- Review prompts with `environment` ask for a finding on a missing tool, and no other review prompt and no mint prompt changes.
- §5.2 gives the reasons that `contract/validate.go` gives.
- §8.5 says that a rebased, squashed or amended coder commit gets no environment check, and that the owner accepted this for a rebase.
- Every decision of #630 and #646 is in the section it cites.
- #653's criterion (which contract `init` declares for a typed command) is not met, see D4.

## Decisions

- **D1** [conflict] INTEGRATION-SPEC §12.4: §3.6 makes a tool missing from the environment a review finding, but review prompts say nothing about the environment (#630 D5). Owner: 2026-12-23, tell reviewers about the project's environment, so they report tools that a change needs but the Dockerfile lacks. Mint prompts stay as they are. Reading: "the project's environment" is the input's `environment`, which an ordinary run has only under the docker runner with contract 1.2 (§3.6), so a review under the local runner is told nothing.
- **D2** [conflict] INTEGRATION-SPEC §5.2: it says the worker's reason for a gate fix that replied ends with "; nothing was pushed" (#646 D13). Owner: 2026-12-23, correct INTEGRATION-SPEC §5.2 to match the code, which never adds "nothing was pushed" for CI (gate) fixes. Reading: "the code" is the worker's check, `contract/validate.go`, which D13 is about. The starter handler does add it to that reason, so §5.2 says so, as §3.6 does for environment fixes.
- **D3** [gap] TECHNICAL-SPEC §8.5: whether a coder's unchecked commit that the owner rebases, squashes or amends may go without an environment check (#640 D16). Owner: 2026-12-23, accepted that a rebased commit then counts as the owner's own push and gets no environment check. CI and the review still apply. Reading: a squash or an amend is treated the same, because each also replaces the coder's commit with a new SHA, and the code can't tell them apart. The code already works this way (#647), so only the spec text changes.
- **D4** [open] INTEGRATION-SPEC §12.2 step 6, §13: which contract `init` declares for a command the owner typed (#653). Owner: 2026-12-23, `init` leaves `contract` out for a command the owner typed, so the default applies, and tells the owner to set it if their handler supports a newer version. Not built, because it can't be applied as worded: `contract` is required and has no default (§13, `profile.schema.json`), so the profile `init` wrote would not load. The owner must choose, for example, between giving the key a default (and which version), and `init` writing or asking for a version. `init` is unchanged.

## Verification

The golden files: only `review-environment.golden.md` is new, and no existing one changes.

## Risks and open questions

- #653 waits for the owner (D4).

## Outcome

- #630 D5, #646 D13 and the ruling on #640 D16 are done as planned.
- Of the other decisions in #630 and #646, two were missing from a section they cite and are added: #630 D2 in INTEGRATION-SPEC §3.6 (it was only in §12.4), and #640 D6 in TECHNICAL-SPEC §6.3 (it was only in §8.5). The rest were already there.
- #653 is not done. Its ruling needs a default contract version that doesn't exist (D4), so `init`, §12.2 step 6 and the guide are unchanged.
- No change to `docs/GETTING-STARTED.md`: no command, key, state or default changes. `handlers/README.md` has the new review text.
