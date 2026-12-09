# Work plan: Run the gate in GitHub Actions

**Issue:** [#276](https://github.com/mayusuk/agent-loop/issues/276) (feature)
**Branch:** `issue/276-run-the-gate-in-github-actions`
**Base:** `origin/main @ 7756005` (checked before branching)
**Status:** Done

## Summary

Adds `.github/workflows/release-gate.yml`, which runs the release gate's tiers as ordered jobs on GitHub Actions, and `release-gate merge`, which combines the per-tier results so one final job can post the `release-gate` status. Also settles the leftover `Result.Subs` field (#294 R11).

## Context

Release-gate plan T7, D1, D7, D10, D11, D13; TECHNICAL-SPEC §14/§15. `release-gate run --tiers N|4local|4docker` writes one result per job; `status --post` needs one complete result and its report. `images/images_test.go` is the model for a workflow test.

## Approach

- `internal/releasegate/merge.go`: `Merge([]Result) (Result, error)`; `tools/release-gate` gets `merge --out DIR <file|dir>...`.
- `Result.Subs` is set by `Execute` with a json tag so the merge can require both tier-4 runners.
- `scripts/release-gate-actions-secrets.sh`: writes the env file and logs `gh` in from step-level `env:` only.
- `.github/workflows/release-gate.yml`: `resolve`, `tier0`..`tier3`, `tier4local`, `tier4docker`, `post`.
- `tools/release-gate/workflow_test.go` checks the workflow file.
- Docs: LIVE-SCENARIO.md, RELEASING.md.

## Steps

- [x] Merge, `Result.Subs`, `merge` command, tests
- [x] Partial passing run exits 0
- [x] Secrets script and workflow
- [x] Workflow test
- [x] Docs

## Acceptance criteria

- A Go test checks tier jobs in order, SHA-pinned actions, secrets only reaching the env file, and the final job posting only when every tier job succeeded.
- `release-gate` merges per-tier results with a unit test; a missing tier fails the merge.
- The guide lists the repository secrets and the variable the workflow needs.

## Decisions

- **D1** [gap] TECHNICAL-SPEC §14: `Result.Subs` is kept and set by `Execute` (json `subs,omitempty`), not removed. Why: the merge must tell a tier-4 file that ran both runners from one that ran only `4local`; a bare tier 4 (empty Subs) covers both.
- **D2** [gap] release-gate plan T7: a `resolve` job turns the `ref` input into a commit SHA once, and every job checks out that SHA. Why: a branch could move between the hours-long jobs, and the merge rejects results for different commits.
- **D3** [gap] release-gate plan T7: the jobs run in the order tier0, tier1, tier2, tier3, tier4local, tier4docker, each `needs:` the one before, with the first failure skipping the rest. Tier 4's runners are serial too: both use the e2e project repository. A `concurrency` group allows one gate run at a time.
- **D4** [gap] release-gate plan T7: secrets reach a job only through the `env:` of one step that runs `scripts/release-gate-actions-secrets.sh`, which writes the env file (mode 600, in `RUNNER_TEMP`) and logs `gh` in as the owner. No `run:` or `with:` mentions a secret. The `post` job gets only the owner token, for `gh`.
- **D5** [gap] release-gate plan T7: each tier job runs `scripts/release-gate-setup.sh` first, because a fresh runner has no clones of the two gate repositories and tier 0 needs them (it is idempotent: it checks, and only changes what is missing).
- **D6** [gap] release-gate plan T7: `4docker` builds `images/base/Dockerfile` from the checked-out commit and passes `--docker-image agent-loop-base:dev`, because release builds push no `latest` tag and the image must hold this commit's `agent-loop-claude`. `4local` installs `@anthropic-ai/claude-code@2.1.326` (the image's version) and bubblewrap and socat for its sandbox. The `temporal` CLI v1.10.1 is installed from its release tarball, checked against a pinned SHA-256.
- **D7** [gap] TECHNICAL-SPEC §14: `release-gate run` with a subset that passes now exits 0 and says it is partial (it exited 1 before). Why: a per-tier job must succeed on a passing tier; a subset still is never a pass for `status --post`, and the merge requires every tier.
- **D8** [gap] release-gate plan T7: `release-gate merge` fails (writes nothing) on a missing tier, a missing tier-4 runner, a duplicated tier or runner, or results for different commits. A failed tier is merged, written, and exits 1. The merged report is regenerated from the merged result; durations are summed and `started` is the earliest.
- **D9** [gap] amends D1 and D4 (review R4): every job that reads the gate secrets (the tier jobs and `post`) runs in the GitHub Environment `release-gate`; the secrets are environment secrets, not repository secrets; the owner creates the environment with deployment branches limited to `main` and themselves as a required reviewer. Why: a collaborator with write access could otherwise dispatch the gate or read the owner token. `resolve` reads no secret and has none. `workflow_test.go` requires `environment: release-gate` on those jobs.

## Verification

Local checks plus `GOOS=linux go build ./...` and `CGO_ENABLED=0 GOOS=darwin go build ./...`. The workflow itself cannot run before it is merged; the Go test checks its structure and the secrets script is run against the env-file reader.

## Risks and open questions

The workflow has never run on Actions: the `setup` step on a fresh runner, the Linux sandbox packages and the Docker image build are unverified until the first dispatch.

## Outcome

Done as planned. `Result.Subs` kept and set (D1). Added `release-gate merge`, the secrets script, the workflow, its test and docs. `run` of a passing subset now exits 0 (D7). No follow-up issues.

Review round 1 (R1 to R5): added tests for D7's exit codes, the merge paths and the workflow (environment, resolved SHA, docker image, timeouts); the secret jobs now run in the `release-gate` environment (D9); removed a no-op sort in Merge. No pushbacks.
