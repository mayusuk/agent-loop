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

- `images/base/Dockerfile`: a Go builder stage that builds `./handlers/cmd/agent-loop-claude` from the checked-out tree, then a `node:22-bookworm-slim` stage with git, ca-certificates, ripgrep, Claude Code from npm at a pinned version, the handler binary, and a non-root user `agent` (uid 10001). `USER agent`, `WORKDIR /workspace`. No secrets in ENV, ARG or files.
- `.github/workflows/base-image.yml`: on `v*` tags, checkout, QEMU, Buildx, ghcr login with `GITHUB_TOKEN`, build-push for both platforms. Actions pinned to SHAs.
- `images/images_test.go` (package `images`): reads the Dockerfile (non-root final `USER`, no credential-like ENV/ARG/COPY), reads the workflow (tag trigger, platforms, image name, pinned SHAs), and, under `AGENT_LOOP_LIVE=1`, runs `docker build -f images/base/Dockerfile .` and checks the image's uid and tools.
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

- **D1** [gap] TECHNICAL-SPEC T10, PRODUCT-SPEC D34, D38, v0.2 plan D14: the base image includes the starter handler `agent-loop-claude`, built from the checked-out tree (the build context is the repository root; `images/base/Dockerfile.dockerignore` sends only `go.mod`, `go.sum`, `contract/` and `handlers/`). CI builds the tagged commit, so the image carries that release's handler; a local build uses the working tree, never `@main` from the module proxy. Why: a docker stage runs its command inside the container, so the default stage commands (`agent-loop-claude implement`, ...) must be on the image's `PATH`. This is consistent with D34 ("the core ships no stage handlers") and plan D14: the base image is a distribution channel like the Homebrew tap, not the core. The `agent-loop` binary still ships no handlers, and `agent-loop-claude` stays a separate program that a project can use, replace with its own command, or ignore (D38); a project image may drop it.
- **D2** [gap] TECHNICAL-SPEC T10, v0.2 plan D9: the image tag is the release version without the leading `v` (`v0.2.0` → `ghcr.io/mayusuk/agent-loop-base:0.2.0`), as GoReleaser names releases, and no `latest` tag is pushed. Why: projects extend a pinned version; a moving `latest` would change a project's image under it.
- **D3** [gap] TECHNICAL-SPEC T10: the image's contents are Debian bookworm with Node 22 (`node:22-bookworm-slim`), git, ca-certificates, ripgrep, the GitHub CLI `gh` from GitHub's signed apt repository pinned to an exact version (`GH_VERSION`), and Claude Code pinned to its npm `stable` channel's release (`CLAUDE_CODE_VERSION`), with its auto-updater off (`DISABLE_AUTOUPDATER=1`). Both `FROM` images (`golang:1.25-bookworm` builder and `node:22-bookworm-slim`) are pinned by digest, with the tag in a comment. The Go builder runs on the build platform and cross-compiles, so only the Node stage (apt and `npm install`) runs under QEMU for linux/arm64; that emulation makes the arm64 build slow, a known cost. Why: T10 names git, Node and the agent CLIs only; the starter handlers' prompts read the item and the change with `gh` (credentials arrive per TECHNICAL-SPEC §7.3, none are baked in); pinned tools and digests keep builds reproducible, as the SHA-pinned actions do; an updater must not change the image at run time.
- **D4** [gap] TECHNICAL-SPEC §7.2: the image runs as user `agent` (uid and gid 10001, home `/home/agent`) with working directory `/workspace`. Why: the specs require non-root only; a high uid avoids clashing with the `node` user (1000) and with host users.
- **D5** [gap] TECHNICAL-SPEC §13, INTEGRATION-SPEC §13: `stages.<stage>.image` is a non-empty string with no whitespace, required when `runner = "docker"` and rejected for any other runner (including the default `local`) and on `stages.merge`. agent-loop doesn't check that the image exists or extends the base image. Why: D9 names the key but not its format; image references are checked by Docker at run time (T11).
- **D6** [gap] v0.2 plan T10: the publish workflow is its own file, `.github/workflows/base-image.yml`, separate from `release.yml`, with only `contents: read` and `packages: write`. It runs on `workflow_run` when the `release` workflow completes, and its job runs only if that run succeeded and was a push of a `v*` tag; it checks out the released commit (`head_sha`) and tags the image from the released tag (`head_branch`). The image carries the `org.opencontainers.image.source` label (also version and revision), which links the GHCR package to the repository. GHCR creates the package private on the first publish; making it public is a one-time owner setting, not done by the workflow (GETTING-STARTED §7). Why: the release job holds the Homebrew tap token, and keeping the image job apart keeps that token away from it; `workflow_run` with a success check means a tag whose release fails never gets an image. Chosen over a job in `release.yml` that `needs` the release, which would put the image job in a workflow that holds the tap token.
- **D7** [gap] v0.2 plan T10 acceptance criteria: the image is built from the repository root, `docker build -f images/base/Dockerfile .`, not `docker build images/base`, because D1 builds `agent-loop-claude` from the checked-out `handlers/` tree, which must be in the build context. The live check (`TestT10_LiveBaseImageBuilds`) and `base-image.yml` use the root context, and the plan's T10 criterion is updated to match (review R8 on #196). Why: building the handler from the tree at the tag (review R5) needs the module root and `handlers/` in the context.

## Verification

- `AGENT_LOOP_LIVE=1 go test -run TestT10_ ./images/` builds the image with the local Docker (`docker build -f images/base/Dockerfile .`) and checks uid, `git`, `gh`, `node`, `claude` and `agent-loop-claude`.

## Risks and open questions

- The live build needs network access (base images, Go modules, apt, npm).
- Digest pins don't pick up upstream security fixes on their own; bump them with the tool versions.
- The linux/arm64 Node stage runs under QEMU in CI, which is slow (D3).

## Outcome

- `stages.<stage>.image` in the profile schema, `profile.Stage.Image`, and the docker/non-docker checks; rows in TECHNICAL-SPEC §13 and INTEGRATION-SPEC §13. `TestFR1AC2_ValidateRejectsDockerRunner` now gives its docker stage an image, so it still proves `runner_unsupported` until T11 (#164) adds the runner.
- `images/base/Dockerfile`, `.github/workflows/base-image.yml`, and `images/images_test.go` (Dockerfile and workflow checks, and the live build). The live build passed locally with Docker 29.5.2.
- GETTING-STARTED §7 says how a project extends the image and names it.
- Deviation: `actionlint` was not run (not installed, and fetching it was not allowed here); the AC's alternative, a test that checks the pinned SHAs and the tag trigger, covers it.
- No follow-up issues.
- Review round 1 (PR #196): R2 `gh` in the image (D3, live test); R3 `FROM` pinned by digest (D3); R4 publish only after a successful release via `workflow_run`, OCI source label, GHCR visibility note in GETTING-STARTED §7 (D6); R5 D1 reasoning against D34/D14, handler built from the tree (D1); R6 Claude Code on the stable channel, Go cross-compiled, QEMU cost noted (D3); R7 GETTING-STARTED example and the T11 note. No pushbacks. Live build passed with Docker 29.5.2.
