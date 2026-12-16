# Work plan: Release gate tier 4 DockerRunner: no main reset between variants, no Go in the image, implement runs fail fast with no visible cause

**Issue:** [#404](https://github.com/mayusuk/agent-loop/issues/404) (bug)
**Branch:** `issue/404-release-gate-tier-4-dockerrunner-no`
**Base:** `origin/main @ 0bc58d8` (checked before branching)
**Status:** Done

## Summary

Tier 4's docker run started on the `main` the local run had just changed, so every issue was already done: implement found nothing to commit and failed with `no new commit since <main>`, which nothing the gate kept showed. The gate now resets the repositories before every tier-4 run after the first, keeps each non-`done` handler run's `result.json` and `run.log` (redacted) in `release-gate-logs`, and runs the docker variant in a project image that the gate builds from the seed's `Dockerfile.agent-loop` (the base image plus Go).

## Context

Evidence from gate run `20261216-122843-6452eeb` (tier4-1) and the worker's run directories (`~/Library/Caches/agent-loop/workspaces/results/item_agent-loop-e2e-project_3{0..5}_*`):

1. **No reset between the variants.** `Runner.Execute` resets once per live tier (#330, #380), and tier 4 holds two runs (local, docker) in one tier, so the docker run started on `main` at `d9ae555` (LocalRunner's PRs #25, #27, #29 merged). The report's `main reset false` is the reset before the run, when `main` was still at `seed`; it is correct.
2. **No Go in the image.** The docker stages ran `--docker-image` (the base image) directly. TECHNICAL-SPEC T10: "Each project extends it with its toolchain and names the image in the profile"; the e2e project had no such image. Every handler result says "Go isn't installed in this environment".
3. **Fast implement failures.** Not a Docker fault: each `result.json` of #30, #31, #34, #35 is `{"result":"failed","failed":{"reason":"no new commit since d9ae555..."}}`; Claude ran 6 turns in ~12 s, found the feature already on `main`, made no commit, and the handler reported failed, twice per item, so `retries_exhausted`. #32/#33 answered `needs_owner` for the same reason. So the cause is problem 1. It was invisible because the worker's run directories (`result.json`, `run.log`) are under the user cache dir, which the gate never kept, and neither the worker nor the server logs a failed result's reason.

## Approach

- `internal/releasegate/run.go` `runTier`: before every tier-4 (delivery) run after the first that runs in the tier, call `Reset` and record its lines as `before tier 4 (<run>): ...`; a failed reset fails the tier.
- `Runner.RunsDir` (the worker's results directory, `workspace.DefaultRoot()/results`, set by `tools/release-gate`): after a run with a server, `keepRunOutputs` copies, for each run directory of that run's project modified since the run started whose `result.json` is missing or not `done`, its `result.json` and `run.log` into `release-gate-logs/<run>/runs/<dir>/`, redacted and capped like the other kept logs, and lists them in the tier's logs.
- `testdata/e2e-project/Dockerfile.agent-loop`: `FROM ${BASE}` plus Go from the pinned `golang:1.25-bookworm`, `GOTOOLCHAIN=local`. `Runner.ProjectImage` hook: called once before the first docker delivery run with `DockerImage` as the base; the profile's docker stages name the image it returns. `tools/release-gate` builds it with `docker build -f <seed>/Dockerfile.agent-loop --build-arg BASE=<--docker-image> -t agent-loop-e2e-project:gate <seed>`.
- Docs: `docs/LIVE-SCENARIO.md` tier 4 paragraph.

## Steps

- [x] Test (fails on main): tier 4 resets before its docker run; fix `runTier`.
- [x] Test: a failed handler run's `result.json`/`run.log` is kept redacted, a `done` run, an older run and another project's run are not; implement `keepRunOutputs` and wire `RunsDir`.
- [x] Test: the docker run's profile names the project image built from the base, a failed build fails the run; add `Dockerfile.agent-loop`, `ProjectImage`, and the `docker build` in `tools/release-gate`; docs.

## Acceptance criteria

- Tests (no live services) for the variant reset and for keeping failed-run output.
- The Docker failure's cause fixed (the reset; and Go in the project image).
- Decisions recorded.

## Decisions

- **D1** [gap] TECHNICAL-SPEC §14 (tier 4, reset): the gate resets every gate repository before each tier-4 run after the first in a tier (so before the docker run when both runners run), and records the lines as `before tier 4 (<run name>): ...`; a failed reset fails tier 4 without running the docker run. Why: §14 says `reset` returns `main` to the seed and the release-gate plan D9 says later runs must start from the same code, but resets were only per tier (#330, #380) and tier 4 holds both runners.
- **D2** [gap] TECHNICAL-SPEC §14 (kept logs, #359, #365): after each live run with a server, the gate keeps the `result.json` and `run.log` of every handler run whose directory under the worker's results directory (`<default workspace root>/results`) carries the run's project name, changed since the run started, and whose `result.json` is missing or not `done` (so failed, `needs_owner`, timed out or crashed runs), as `release-gate-logs/<run>/runs/<run directory>/{result.json,run.log}`, redacted and capped as the other kept logs, and lists them in the report. `done` runs are not kept. Why: the issue asks for failed runs' handler output; §14 does not say which files or where.
- **D3** [gap] TECHNICAL-SPEC T10, §14 (tier 4): the e2e project's image for the docker runner is `testdata/e2e-project/Dockerfile.agent-loop` (`ARG BASE`, `FROM ${BASE}`, Go copied from the same digest-pinned `golang:1.25-bookworm` the base image builds with, `GOTOOLCHAIN=local`). It is part of the seed, so setup and reset push it to the e2e project. Before the first docker run the gate builds it with `docker build -f <seed>/Dockerfile.agent-loop --build-arg BASE=<--docker-image> -t agent-loop-e2e-project:gate <seed>` and the docker stages name `agent-loop-e2e-project:gate`; `--docker-image` is now the base image. A failed build fails the docker run without starting its test. Why: T10 says each project extends the base image with its toolchain and names it in the profile, and the gate passed the bare base image; the file name, tag and build step are not specified.
- **D4** [open] TECHNICAL-SPEC §14 / work plan #274 D10: the default `--docker-image` is `ghcr.io/mayusuk/agent-loop-base:latest`, while T10 says the base image is never tagged `latest`. Not changed here (the Actions job passes a locally built `agent-loop-base:dev`).
- **D5** [conflict] TECHNICAL-SPEC §14 and release-gate plan D9 ("`reset` returns its `main` to the seed tag by a force push of the owner account"; "only admins may bypass"): that cannot work. The live gate on this PR's head got `422 Repository rule violations found — Cannot force-push to this branch` for the owner (an admin, `enforce_admins` off), because the base-branch protection refuses force pushes to everyone. Reset (and setup) now restore `main` by a forward commit instead: when `main`'s tree differs from the `seed` tag's, the owner creates a commit with the seed's tree whose parent is `main`'s head (`POST /git/commits`), moves `main` to it without force, then moves the `seed` tag to `main`; when only the commit differs (same tree), just the tag moves. No ruleset or protection is lifted or changed. The owner may make that update because the base-branch ruleset lists the admin role as an always-bypass actor and classic protection exempts admins from required checks. `githubtest` now refuses a force move of a protected default branch to admins too, as GitHub did, and serves `GET`/`POST /git/commits`. Why: the coordinator's options were a forward commit or lifting the protection around the move; the forward commit needs no permission change. TECHNICAL-SPEC §14, release-gate plan D9 and its reset list, and `docs/LIVE-SCENARIO.md` now say so. Owner: the release gate's reset moves the dummy repo's `main` forward with a commit that restores the seed's files and moves the `seed` tag to it; no force push, rulesets untouched; this affects only the gate's test repos (https://github.com/mayusuk/agent-loop/issues/405#issuecomment-7786348774, 2026-12-16).
- **D6** [gap] release-gate plan T2 ("a test for it marked to be fixed"; "its test fails on the seed"), TECHNICAL-SPEC §14 (tier 4): the seed's `main` passes its own CI. `testdata/e2e-project/main_test.go` no longer has the failing `TestWordCount`; it tests the command's usage and unknown-command paths and `WordCount` on empty input, which the off-by-one does not touch. The bug stays in `WordCount`, and issue 2 now asks for the fix and a `TestWordCount` regression test (check: it exists, covers one and several words, and `go test ./...` passes on the merged head). `TestIssue404_TheSeedsOwnCIPasses` runs `go vet`, `go test` and `gofmt -l` on the seed; `TestIssue404_TheSeedStillHasTheWordcountBug` runs `wordcount` on three words and expects 2. Why: the live gate on `5beca9f` failed the docker run's first issue, `Add a --version flag`, with `gate_failed` twice, because its pull request's CI ran the seed's failing `TestWordCount` (`WordCount("one") = 0, want 1`); the local run passed only because Claude fixed the unrelated bug too. A real project's `main` is green, and issue 1 must not depend on issue 2. The plan's T2 text is updated.

## Verification

Built the project image locally from `agent-loop-base:dev` and ran `go version`, `go vet ./...`, `go test ./...` (it then failed only on the seed's `TestWordCount`, which D6 removes) and `gofmt -l .` inside it with `--network none`.

## Risks and open questions

- The live gate is not run here; the next gate run confirms tier 4's docker variant.

## Outcome

All three steps done as planned. Problem 3 needed no Docker fix: its cause was problem 1 (the handler's `failed: no new commit since d9ae555`), and the kept handler output now shows such a reason in `release-gate-logs`. After the first push the live gate failed at its first reset (the force move of `main`, D5); `restoreMain` now moves `main` forward instead. Otherwise no deviations; no follow-up issues beyond the spec follow-up for the Decisions. The live gate was not run (out of scope for this session); the next tier-4 run confirms it.

Review round 1 (#406): R1 led to D5's owner ruling (#405) and the TECHNICAL-SPEC §14, release-gate plan D9 and `docs/LIVE-SCENARIO.md` wording; R2, R3 and R4 added tests (tag-only reset, the kept run.log cap, a kept `needs_owner` run). No pushbacks. The live gate on `5beca9f` then passed the forward-commit reset and LocalRunner (3/3) but failed DockerRunner's first issue on the seed's red `main`, fixed by D6.
