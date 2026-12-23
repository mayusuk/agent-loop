# Work plan: CI: build the base image on PRs that touch images/base and weekly, so a broken Dockerfile shows up before a release

**Issues:** [#455](https://github.com/mayusuk/agent-loop/issues/455) (feature), [#579](https://github.com/mayusuk/agent-loop/issues/579) (enhancement), [#514](https://github.com/mayusuk/agent-loop/issues/514) (feature)
**Branch:** `issue/455-ci-build-the-base-image-on-prs-that`
**Base:** `origin/main @ 4a6a54a` (checked before branching)
**Status:** Done

## Summary

A new `base-image-check` workflow builds the base image from scratch, without publishing it, on pull requests that touch `images/base/` and every week (#455). The Claude Code install no longer runs `npm cache clean --force`, so builds stop logging npm's warning (#579). The image carries its release version in the label `dev.agent-loop.base` (#514).

## Context

- TECHNICAL-SPEC T10 (the base image), §15 (`base-image.yml` publishes it after a successful release). Nothing builds `images/base/Dockerfile` on a pull request, so #451 (an upstream pin that vanished) showed up only after the v0.2.0 release.
- `docs/plans/2026-12-20-per-project-container-environments.md` D2 and T2 fix the label's name and the build argument. The spec text is #513's, so this work doesn't edit `specs/`.
- The owner approved the `.github/workflows/` changes for #455 and #514 on 2026-12-22.
- The last publish run (50880653484) took four minutes for both platforms, arm64 under QEMU, so building both on a pull request is affordable.
- PR #608 moves actions to Node 24 releases. The new workflow uses its SHAs; the pins in `base-image.yml` are left alone.

## Approach

- `.github/workflows/base-image-check.yml`: `pull_request` (paths) and a weekly `schedule`; `contents: read` only, no secret, no registry login; the publish job's build with `pull`, `no-cache` and no push. Separate from `base-image.yml`, so pull request code never runs in a workflow that has `packages: write`.
- `images/base/Dockerfile`: npm's cache in `/tmp/npm-cache`, removed in the same `RUN`; `ARG AGENT_LOOP_VERSION` and `LABEL dev.agent-loop.base` after the installs, so a new version keeps their cached layers.
- `.github/workflows/base-image.yml`: pass `AGENT_LOOP_VERSION` as a build argument.
- `images/images_test.go`: a check for each, with cases that prove the check fails.
- `docs/RELEASING.md` and `CHANGELOG.md`.

## Steps

- [x] #579: npm cache out of the layer without `--force`.
- [x] #514: the version label and its build argument.
- [x] #455: the check workflow.

## Acceptance criteria

- #455: a CI job builds the base image with `--pull --no-cache` for linux/amd64 and linux/arm64, without pushing, on PRs that touch `images/base/**` and weekly.
- #579: the warning is gone and the image's size is unchanged.
- #514: a build with `--build-arg AGENT_LOOP_VERSION=0.0.0-test` has the label `dev.agent-loop.base=0.0.0-test`, and an image built `FROM` it inherits it.
- #514: `base-image.yml` passes the released version.
- #514: `images/images_test.go` fails if the label or argument is removed.

## Decisions

- **D1** [gap] plan 2026-12-20 T2, TECHNICAL-SPEC T10: a build that passes no `AGENT_LOOP_VERSION` is labelled `dev.agent-loop.base=dev`, not with an empty value. Why: the plan gives the argument no default, and an empty label looks the same as a missing one to `docker image inspect`, so the planned run-time check could refuse the release gate's and developers' local `agent-loop-base:dev` images.
- **D2** [gap] TECHNICAL-SPEC §15, T10: the check is its own workflow, `base-image-check.yml`, with `contents: read` only, no secret and no registry login. It builds linux/amd64 and linux/arm64 as the publish does. Why: the issue names no file and leaves arm64 to the build time; a separate file keeps pull request code away from `packages: write`, and both platforms take about four minutes.
- **D3** [gap] TECHNICAL-SPEC §15: it runs on pull requests that change `images/base/**` or the check workflow itself, on Mondays at 06:17 UTC, and when the owner starts it by hand. A pull request that changes only `contract/`, `handlers/` or `go.mod` does not run it. Why: the issue says weekly with no day; the `ci` job already builds those sources, and the weekly run covers the rest.
- **D4** [gap] TECHNICAL-SPEC §15: before a release the owner checks that the latest `base-image-check` run on `main` passed, and starts one by hand if it failed, is missing or is older than the last change to `images/base`. `release.yml` doesn't enforce it. Why: nothing in the sources says how the check's result reaches a release; a hard gate would let a broken upstream mirror block a release that doesn't need a new image.

## Verification

Local builds with Docker (linux/arm64, `--no-cache`) before and after the change; the pull request's own `base-image-check` run for both platforms.

## Risks and open questions

- GitHub notifies only the last editor of the schedule when a scheduled run fails, and disables schedules in a public repository after 60 days without activity.

## Outcome

Done as planned, for all three issues. Local builds of `images/base/Dockerfile` on linux/arm64 with `--no-cache`:

| | Before | After |
|---|---|---|
| Image size (bytes) | 306,096,543 | 306,101,392 (+4,849, under 0.002%) |
| `npm warn using --force` | logged | gone |
| `/root/.npm` | logs left behind | absent |

Built with `--build-arg AGENT_LOOP_VERSION=0.0.0-test`, the image and one built `FROM` it both have `dev.agent-loop.base=0.0.0-test`; without the argument the label is `dev`. The live test `TestT10_LiveBaseImageBuilds` now checks the label and that it is inherited. linux/amd64 is built by the pull request's `base-image-check` run, not locally. `actionlint` is not installed, so the workflow's syntax is checked by the Go test's YAML parse and by that run.

No change to `docs/GETTING-STARTED.md` or `README.md`: nothing an owner runs or sets changes.
