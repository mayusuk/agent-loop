# Work plan: Add the seed e2e project

**Issue:** [#271](https://github.com/mayusuk/agent-loop/issues/271) (feature)
**Branch:** `issue/271-add-the-seed-e2e-project`
**Base:** `origin/main @ 8a12959` (checked before branching)
**Status:** Done

## Summary

Adds the seed project of the release gate's tier 4 under `testdata/e2e-project/` (own module, a `wordcount` bug, a `ci` workflow, a profile template, three issues) and `internal/releasegate`, which loads and validates the issues.

## Context

Release-gate plan T2, decisions D3 and D12. A directory with its own `go.mod` is skipped by `./...`, so the root checks never run the failing seed test.

## Approach

- `testdata/e2e-project/`: `main.go` (`wordcount` command, off-by-one in `WordCount`), `main_test.go` (fails on the seed), `.github/workflows/ci.yml` (job and status `ci`, actions pinned to SHAs as in `release.yml`), `.agent-loop.toml`, `issues.yaml`.
- `internal/releasegate/seed.go`: embeds a copy of `issues.yaml`, `ParseIssues` validates it.

## Steps

- [x] Seed project files.
- [x] Loader and tests.

## Acceptance criteria

- Root `go build ./...` and `go test ./...` skip the seed; a test builds it in its own directory.
- A test shows the seeded `wordcount` test fails.
- `issues.yaml` loads: three issues with title, body, check; a malformed-file test.
- The profile template passes `internal/profile`.

## Decisions

- **D1** [gap] release-gate plan D12: `go:embed` cannot reach `testdata/e2e-project/issues.yaml` (outside the package, and a nested module), so `internal/releasegate/issues.yaml` is an embedded copy and a test fails if the two differ. Why: no generator or symlink, and the file stays in the seed directory as D12 says.
- **D2** [gap] release-gate plan T2: `issues.yaml` is `issues:` a list of `{title, body, check}`; unknown keys and any count other than three are errors. Why: the plan names the fields but not the file shape.
- **D3** [gap] release-gate plan T2: the profile template's owner is `mayusuk` (id 18241114) and its repository `mayusuk/agent-loop-e2e-project`; setup may rewrite them. Why: the owner is the only account that runs the gate.
- **D4** [gap] release-gate plan T2: the seed's `ci` workflow has one job named `ci` on ubuntu, running gofmt, vet, build and test. Why: tier 4 needs one status named `ci`; macOS adds nothing for a toy CLI.

## Verification

`$WF verify --plan` plus `GOOS=linux go build ./...`.

## Risks and open questions

The seed tests need a `go` binary on PATH, which the repository's tests already assume.

## Outcome

Done as planned. No follow-up issues.

Review round 1: R1 removed the committed binary, TestT2_SeedBuilds builds to t.TempDir(), seed .gitignore guards it; R2 malformed-issue tests assert the specific error; R3 ParseIssues checks fields in a fixed order. No pushbacks.
