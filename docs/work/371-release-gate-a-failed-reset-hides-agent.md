# Work plan: Release gate: a failed reset hides agent-loop init's output; e2e-project's main lost strict protection

**Issue:** [#371](https://github.com/mayusuk/agent-loop/issues/371) (bug)
**Branch:** `issue/371-release-gate-a-failed-reset-hides-agent`
**Base:** `origin/main @ 97f145e` (checked before branching)
**Status:** Done

## Summary

A failed reset command now reports its output (scrubbed with `releasegate.Redact`, last 40 lines, at most 4000 bytes) in the error. `Repo.Protect` sent `strict: false`, so every setup and reset PUT turned off "require branches to be up to date" on main; it now sends `strict: true`.

## Context

Reset runs `gh repo clone`, `git checkout`, `git pull` and `agent-loop init --yes` via `initRepo`; `runCmd` wrote their output to the terminal only. Root cause of the lost `strict`: `Protect` (used by setup and `Reset`) PUT `strict:false`, and a PUT replaces the whole protection. Reset ran Protect then init; init turns strict on, so a failed init (the reported run) left it off. Nothing else in the code touches protection: tier 4 and conformance only PATCH required reviews (C14) or the test fake; init only edits rulesets. Read-only `gh api` shows both repos now have strict true and required `ci`.

## Approach

`runCmdTail` in tools/release-gate/main.go wraps `runCmd` for the four reset commands. `Protect` in internal/releasegate/repo.go sends strict true.

## Steps

- [x] Tests for init and clone output in the error; strict after setup and reset.
- [x] runCmdTail; Protect strict true.

## Acceptance criteria

- A unit test shows a failed init during reset puts init's output in the error.
- Reset restores strict and the required `ci` check on both repos.

## Decisions

- **D1** [gap] INTEGRATION-SPEC §9.7 / release-gate plan D9: setup and reset restore classic protection with strict on, because init turns it on and the spec wants it for the base branch. Why: the earlier strict:false undid it on every restore.
- **D2** [gap] release-gate plan: a failed reset command's error carries the last 40 lines of its output, redacted, capped at 4000 bytes. Why: the issue asks for a kept tail; the size matches `Scrub`.

## Verification

_Anything beyond the repository's standard checks._

## Risks and open questions

_If a question needs the owner, block the issue instead of guessing._

## Outcome

Done as planned. No follow-up issues. Review round 1: the tail is now redacted before it is cut (R1); D2's cap and the checkout and pull paths are tested (R2, R3).
