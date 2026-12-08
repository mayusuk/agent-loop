# Work plan: Specify the release gate in TECHNICAL-SPEC

**Issue:** [#270](https://github.com/mayusuk/agent-loop/issues/270) (feature)
**Branch:** `issue/270-specify-the-release-gate-in-technical`
**Base:** `origin/main @ 8a12959` (checked before branching)
**Status:** Done

## Summary

Specify the release gate in TECHNICAL-SPEC §14 (live tiers 0 to 4) and §15 (hard block, tags, creator check, waiver, where it runs), and point to it from docs/LIVE-SCENARIO.md. Docs only.

## Context

Release-gate plan (docs/plans/2026-12-08-real-integration-release-gate.md) Approach and Decisions D1 to D12; TECHNICAL-SPEC §14 and §15.

## Approach

Add five rows and a paragraph to the §14 table, a "Release gate" bullet after "Release tags" in §15, mark nightly as not yet scheduled, and add a pointer line under the title of LIVE-SCENARIO.md.

## Steps

- [x] Edit TECHNICAL-SPEC §14 and §15 and LIVE-SCENARIO.md.

## Acceptance criteria

- §14 lists tiers 0 to 4, what runs and when, and that a skipped test fails its tier except §11.2 step 10.
- §15 states the hard block, tags (D5), creator check (D11), and the waiver.
- No product behaviour change; `$WF verify` passes.

## Decisions

- **D1** [gap] TECHNICAL-SPEC §15: the release gate is a bullet in the release-build list after "Release tags", not a new section. Why: it is a release mechanic like the others there.
- **D2** [gap] TECHNICAL-SPEC §14: the real-delivery tier is named "Live tier 4" and the paragraph under the table holds the detail the plan gives (retry once, sandbox repositories, reset, per-tier Actions jobs). Why: the table rows stay short.
- **D3** [gap] TECHNICAL-SPEC §14: the step 10 exception is worded as allowed "until a starter `mint` handler exists". Why: the issue says "until a mint handler exists".
- **D4** [conflict] TECHNICAL-SPEC §12/§15: Owner: ruling (2026-12-08) replaces `pass_env`, which no spec defines. The agent's provider credential lives in the secrets backend (`anthropic_api_key`), a stage lists names in the new profile key `agent_secrets`, and the worker hands the values over like the read token, in both runners, never in a container env, never logged. Implementation is a separate issue.
- **D5** [gap] TECHNICAL-SPEC §14/§15 and LIVE-SCENARIO.md: `TestLiveConformance` runs C1 to C24, so the text says C1 to C24. Plan decisions D4 and D8 are cited where they apply.

## Verification

`$WF verify --plan` only.

## Risks and open questions

_If a question needs the owner, block the issue instead of guessing._

## Outcome

Done as planned. Round 1: fixed R1 to R4; `pass_env` replaced by the owner-ruled `agent_secrets` (D4). Implementation is a separate issue.