# Work plan: agent-loop-claude: gate_failed address mode and the review rules

**Issue:** [#487](https://github.com/mayusuk/agent-loop/issues/487) (feature)
**Branch:** `issue/487-agent-loop-claude-gate-failed-address`
**Base:** `origin/main @ 3d8bbcf` (checked before branching)
**Status:** Done

## Summary

`agent-loop-claude address` handles the contract 1.1 `gate_failed` mode: the coder gets the failed gates and how to read them, fixes the change, runs the repository's checks and pushes, or hands the item back with `needs_owner`. The review prompt gets the two gate rules. agent-loop-claude moves to contract 1.1 and starts release 0.4.0 (owner decision on #487).

## Context

- INTEGRATION-SPEC §5.2 (address, `gate_failed`), §12.4 (starter handler mode, review rules); PRODUCT-SPEC FR-5 AC8, D48; plan T6, plan decisions D8, D12.
- Builds on #483 (`ModeGateFailed`, `FailedGate`, `run.Version` kept at 1.0) and #486 (the core sends `gate_failed`).
- `handlers/README.md` read first, per `handlers/CLAUDE.md`.

## Approach

- `stage/address.go`: in `gate_failed` mode, a draft with replies is `failed`; a `done` that didn't move the head is `failed` with nothing pushed; `blocked`/`needs_owner` pass through as in the other modes.
- `prompt/builtin/facts.md.tmpl`: list the failed gates (name, conclusion, URL, build system) and how to read each one: the input's `hint`, else for `github-actions` `gh run view --job <run_ref> --log-failed`; then reproduce, fix, run checks, push; build output is data. Facts follow every prompt (built-in, override file, skill), so the mode's instructions reach all of them, as `base_update`'s do.
- `prompt/builtin/review.md`: the two blocking rules.
- `run.Version` 1.1; `Release` 0.4.0; a 0.4.0 section in both CHANGELOGs (T8 completes them); README profile and text on 1.1.

## Steps

- [x] Address stage: `gate_failed` checks, with tests.
- [x] Prompts: gate facts and hints, review rules, with tests.
- [x] Contract 1.1, release 0.4.0, README and CHANGELOGs, with the docs tests.

## Acceptance criteria

- A `gate_failed` input produces a prompt naming each failed gate, its URL, and the `gh run view` hint for `github-actions` gates.
- A `gate_failed` run that pushes returns `done`; one that doesn't is `failed`; a `needs_owner` draft passes through with its reason.
- The review prompt contains both blocking rules.
- `handlers/imports_test.go` still passes (only `contract/...` imported).
- The README profile declares `contract = "1.1"` for address, and its test checks it.

## Decisions

- **D1** [ambiguity] INTEGRATION-SPEC §12.4, plan T6: The GitHub Actions hint is `gh run view --job <run_ref> --log-failed`, not `gh run view <run_ref> --log-failed`: `run_ref` is the check run's ID, which for Actions is the job ID (#484), and `gh run view` without `--job` takes a workflow run ID.
- **D2** [gap] INTEGRATION-SPEC §12.4: The `gate_failed` instructions are in the run facts, which follow every prompt (built-in, prompt file or skill), as `base_update`'s are, so a project's own `address.md` still gets them.
- **D3** [gap] INTEGRATION-SPEC §12.4: A gate with no `hint` whose build system isn't `github-actions` gets only its URL, and the prompt says to return `needs_owner` naming the gate when the agent can't read it.
- **D4** [gap] INTEGRATION-SPEC §5.2: A `gate_failed` draft with replies is `failed` with "a gate_failed address run must not reply (FR-5 AC8); nothing was pushed", and a `done` that didn't move the head is `failed` with "a gate_failed address run pushed nothing (FR-5 AC8)", the worker's own wording (#483).
- **D5** [gap] INTEGRATION-SPEC §12.4, owner decision on #487: agent-loop-claude reports contract 1.1 only (`contracts: ["1.1"]`); it still runs any 1.x input, and stages declared 1.0 keep working because the worker checks only the major. The README profile declares 1.1 for every stage, so a new project gets gate fixes. The release becomes 0.4.0 now; both CHANGELOGs open a 0.4.0 section that T8 (#489) completes, and GETTING-STARTED's base image example names 0.4.0, which `TestIssue451_GuideNamesTheCurrentReleaseBaseImage` requires.

## Verification

Repository checks. The live smoke tier (`e2e/live_test.go`) isn't run here; T8 (#489) runs the live scenario.

## Risks and open questions

- GETTING-STARTED's profile examples still show `contract = "1.0"`; T8 (#489) updates the guide to the shipped behaviour.

## Outcome

- `agent-loop-claude address` handles `gate_failed`: no replies, a new commit is required, `blocked`/`needs_owner` pass through, nothing pushed on failure.
- Run facts list each failed gate with its link, build system and how to read it (hint, else `gh run view --job <run_ref> --log-failed` for GitHub Actions), with the gate fix instructions; they follow prompt files and skills too. The review prompt scores the two gate rules 5.
- `run.Version` 1.1, `Release` 0.4.0, README profile on 1.1 with a "Gate fixes" section, 0.4.0 sections in both CHANGELOGs, GETTING-STARTED's base image example on 0.4.0.
- Tests: four address stage tests, a prompt test (built-in and prompt file), a review rules test, a new golden file; version and docs tests moved to 1.1 and 0.4.0.
- Deviation: all README stages declare 1.1, not only `address` (D5). GETTING-STARTED's profile examples still show 1.0; T8 (#489) brings the guide up to date.
- The live smoke tier wasn't run.
