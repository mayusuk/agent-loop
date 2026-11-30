# Work plan: Build and publish the base image

**Issue:** [#163](https://github.com/mayusuk/agent-loop/issues/163) (feature)
**Branch:** `issue/163-build-and-publish-the-base-image`
**Base:** `origin/main @ 18bb135` (checked before branching)
**Status:** Done

## Summary

Adds the base container image for `runner = "docker"` (TECHNICAL-SPEC T10, v0.2 plan D9): `images/base/Dockerfile` with git, Node, Claude Code and the starter handler `agent-loop-claude`, running as a non-root user and holding no credentials, plus a tag-triggered workflow that publishes it to `ghcr.io/mayusuk/agent-loop-base:<version>` for linux/amd64 and linux/arm64. Adds the profile key `stages.<stage>.image`, required for docker stages and rejected for the others.

## Context

- TECHNICAL-SPEC T10, §7.2 (`docker` runner: a container per run from the project image), §13 (profile keys), §15 (v0.2 row: base image).
- v0.2 plan: Approach "Docker", T10, D9 (registry name, `image` key), risk "Docker in CI" (macOS runners have no Docker, so real builds are gated on `AGENT_LOOP_LIVE=1`).
- `internal/profile/profile.go` `stages()` already adds the `docker` capability to docker stages; the JSON Schema `handlerStage` def lists the stage keys.
- `.github/workflows/release.yml` pins actions to SHAs and `cmd/agent-loop/release_test.go` checks that; the new workflow follows the same rule.
- The starter handlers now live in `handlers/` and release with agent-loop at the same `v*` tag (T0, #179).

## Approach

- `images/base/Dockerfile`: a Go builder stage that runs `go install github.com/mayusuk/agent-loop/handlers/cmd/agent-loop-claude@${AGENT_LOOP_VERSION}`, then a `node:22-bookworm-slim` stage with git, ca-certificates, ripgrep, Claude Code from npm at a pinned version, the handler binary, and a non-root user `agent` (uid 10001). `USER agent`, `WORKDIR /workspace`. No secrets in ENV, ARG or files.
- `.github/workflows/base-image.yml`: on `v*` tags, checkout, QEMU, Buildx, ghcr login with `GITHUB_TOKEN`, build-push for both platforms. Actions pinned to SHAs.
- `images/images_test.go` (package `images`): reads the Dockerfile (non-root final `USER`, no credential-like ENV/ARG/COPY), reads the workflow (tag trigger, platforms, image name, pinned SHAs), and, under `AGENT_LOOP_LIVE=1`, runs `docker build images/base` and checks the image's uid and tools.
- `internal/profile`: `Stage.Image`, schema key `image`, and checks in `stages()`. TECHNICAL-SPEC §13 and INTEGRATION-SPEC §13 tables gain the key. GETTING-STARTED §7 says how a project extends the image.

## Steps

- [x] Profile key `image`: schema, `Stage.Image`, validation, tests, spec rows.
- [x] Base image Dockerfile and its tests (static and live).
- [x] Publish workflow and its test.
- [x] GETTING-STARTED: extending the base image.

## Acceptance criteria

- T10: `docker build images/base` succeeds in a live check (`AGENT_LOOP_LIVE=1`). The workflow file passes `actionlint`, or a test that checks pinned SHAs and the tag trigger.
- FR-1 AC2: `project validate` rejects a docker stage with no `image`, and an `image` on a local stage.
- The image runs as a non-root user and holds no credentials (a test reads the Dockerfile).

## Decisions

- **D1** [gap] TECHNICAL-SPEC T10: the base image includes the starter handler `agent-loop-claude`, built with `go install ...@<tag>` so its release matches the image's version. Why: a docker stage runs its command inside the container, so the default stage commands (`agent-loop-claude implement`, ...) must be on the image's `PATH`; the handlers release at the same tag (#179 D1). A local `docker build images/base` without a build argument uses `main`.
- **D2** [gap] TECHNICAL-SPEC T10, v0.2 plan D9: the image tag is the release version without the leading `v` (`v0.2.0` → `ghcr.io/mayusuk/agent-loop-base:0.2.0`), as GoReleaser names releases, and no `latest` tag is pushed. Why: projects extend a pinned version; a moving `latest` would change a project's image under it.
- **D3** [gap] TECHNICAL-SPEC T10: the image's contents are Debian bookworm with Node 22 (`node:22-bookworm-slim`), git, ca-certificates, ripgrep, and Claude Code pinned to a version in the Dockerfile (`CLAUDE_CODE_VERSION`), with its auto-updater off (`DISABLE_AUTOUPDATER=1`). Why: T10 names git, Node and the agent CLIs only; a pinned CLI keeps builds reproducible, and an updater must not change the image at run time.
- **D4** [gap] TECHNICAL-SPEC §7.2: the image runs as user `agent` (uid and gid 10001, home `/home/agent`) with working directory `/workspace`. Why: the specs require non-root only; a high uid avoids clashing with the `node` user (1000) and with host users.
- **D5** [gap] TECHNICAL-SPEC §13, INTEGRATION-SPEC §13: `stages.<stage>.image` is a non-empty string with no whitespace, required when `runner = "docker"` and rejected for any other runner (including the default `local`) and on `stages.merge`. agent-loop doesn't check that the image exists or extends the base image. Why: D9 names the key but not its format; image references are checked by Docker at run time (T11).
- **D6** [gap] v0.2 plan T10: the publish workflow is its own file, `.github/workflows/base-image.yml`, separate from `release.yml`, with only `contents: read` and `packages: write`. Why: the release job holds the Homebrew tap token; keeping the image job apart keeps that token away from it. The image can therefore publish for a tag whose release job failed.

## Verification

- `AGENT_LOOP_LIVE=1 go test -run TestT10_ ./images/` builds the image with the local Docker and checks uid, `git`, `node`, `claude` and `agent-loop-claude`.

## Risks and open questions

- The live build fetches `agent-loop-claude` from the Go module proxy, so it needs network access and a pushed ref.
- Base images are pinned by tag, not digest; a rebuilt upstream tag changes the image between releases.

## Outcome

- `stages.<stage>.image` in the profile schema, `profile.Stage.Image`, and the docker/non-docker checks; rows in TECHNICAL-SPEC §13 and INTEGRATION-SPEC §13. `TestFR1AC2_ValidateRejectsDockerRunner` now gives its docker stage an image, so it still proves `runner_unsupported` until T11 (#164) adds the runner.
- `images/base/Dockerfile`, `.github/workflows/base-image.yml`, and `images/images_test.go` (Dockerfile and workflow checks, and the live build). The live build passed locally with Docker 29.5.2.
- GETTING-STARTED §7 says how a project extends the image and names it.
- Deviation: `actionlint` was not run (not installed, and fetching it was not allowed here); the AC's alternative, a test that checks the pinned SHAs and the tag trigger, covers it.
- No follow-up issues.
