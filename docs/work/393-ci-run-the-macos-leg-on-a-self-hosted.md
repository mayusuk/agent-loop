# Work plan: CI: run the macOS leg on a self-hosted runner on the owner's Mac, fork PRs stay on GitHub-hosted macos-latest

**Issue:** [#393](https://github.com/mayusuk/agent-loop/issues/393) (feature)
**Branch:** `issue/393-ci-run-the-macos-leg-on-a-self-hosted`
**Base:** `origin/main @ e866b18` (checked before branching)
**Status:** Done

## Summary

GitHub-hosted macOS runners keep cancelling CI jobs before any step runs. The macOS leg of CI now runs on a self-hosted runner on the owner's Mac (labels `self-hosted, macOS, ARM64, agent-loop-ci`) for pushes to `main` and same-repository pull requests; fork pull requests stay on GitHub's `macos-latest`. The spec and a new runner guide say where it runs and how to set it up.

## Context

- Owner ruling in #393 (2026-12-16); the owner approved editing `.github/workflows/ci.yml` for this issue only (CLAUDE.md normally forbids it). `.wf.toml` and `release.yml` are untouched.
- TECHNICAL-SPEC §14 "Platform" row: the suites on macOS and Linux runners (NFR-3 AC1), in CI.
- CLAUDE.md "Test locally before every push" says CI runs on Ubuntu and macOS.

## Approach

- `ci.yml`: keep `matrix.os: [ubuntu-latest, macos-latest]` so job names stay `test (ubuntu-latest)` and `test (macos-latest)`. `runs-on` becomes an expression: for `macos-latest`, when the event is not `pull_request` (the workflow only triggers on `push` to `main` besides PRs) or the PR head repo equals `github.repository`, use `fromJSON('["self-hosted","macOS","ARM64","agent-loop-ci"]')`; otherwise `matrix.os`. Add workflow-level `permissions: contents: read` and a comment pointing at TECHNICAL-SPEC §14 and `docs/CI-RUNNER.md`.
- TECHNICAL-SPEC §14 "Platform" row only (another agent edits the tier rows and §15 for #392).
- New `docs/CI-RUNNER.md`, linked from CLAUDE.md where it says CI runs on Ubuntu and macOS.

## Steps

- [x] Change `ci.yml` and the §14 Platform row; check the YAML parses and the expression evaluates as intended.
- [x] Add `docs/CI-RUNNER.md` and link it from CLAUDE.md.

## Acceptance criteria

- `actionlint` (if available locally) or a YAML parse of ci.yml passes; the `runs-on` expression evaluates to the self-hosted labels for a push and a same-repo PR, and to `macos-latest` for a fork PR (explained in the PR body).
- Job names unchanged.

## Decisions

- **D1** [gap] TECHNICAL-SPEC §14 Platform: the self-hosted condition is written as "event is not `pull_request`, or the PR head repo is this repository", so any non-PR trigger (today only a push to `main`) uses the self-hosted runner. Why: the workflow has only those two triggers; a future trigger such as `workflow_dispatch` is owner-initiated and equally trusted.
- **D2** [gap] TECHNICAL-SPEC §14 Platform: the runner guide is `docs/CI-RUNNER.md`, linked from CLAUDE.md's "CI runs on Ubuntu and macOS" line. Why: the issue suggested this name and CLAUDE.md is where CI is described.
- **D3** [gap] TECHNICAL-SPEC §14 Platform: while the Mac is asleep or off, macOS jobs queue; there is no automatic fallback to a hosted runner (the fallback is reverting `runs-on`). Why: a GitHub Actions job cannot change runner after it is queued, and the issue asks for a manual revert as the fallback.

## Verification

- YAML parse of `ci.yml` (no `actionlint` installed locally) and a hand evaluation of the `runs-on` expression for the three cases, recorded in the PR body.
- `wf.py verify --plan`, `GOOS=linux go build ./...`, `CGO_ENABLED=0 GOOS=darwin go build ./...`.

## Risks and open questions

- The PR's own `test (macos-latest)` job queues until the owner registers the runner. Expected; not worked around.

## Outcome

`ci.yml` now picks the self-hosted Mac for the macOS leg on pushes and same-repository PRs and `macos-latest` for fork PRs, with a workflow-level read-only token; job names are unchanged. TECHNICAL-SPEC §14 "Platform" row records the rule, `docs/CI-RUNNER.md` the setup, and CLAUDE.md links it. No deviation from the approach. `actionlint` is not installed locally (running it via `go run` was not permitted here), so the check was a YAML parse plus a hand evaluation of the expression, in the PR body. No follow-up issues.
