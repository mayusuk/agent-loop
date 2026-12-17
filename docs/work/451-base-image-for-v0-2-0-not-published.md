# Work plan: Base image for v0.2.0 not published: images/base/Dockerfile pins gh 2.106.0 from an apt repo that keeps only the latest version

**Issue:** [#451](https://github.com/mayusuk/agent-loop/issues/451) (bug)
**Branch:** `issue/451-base-image-for-v0-2-0-not-published`
**Base:** `origin/main @ 4578ccf` (checked before branching)
**Status:** Done

## Summary

The base image installs the GitHub CLI from the release tarball of the pinned `GH_VERSION`, checked against a pinned SHA-256 per architecture, instead of `apt-get install gh=<version>` from GitHub's apt repository, which keeps only the latest release. The release gate's tier 4 image builds no longer use the layer cache, so the gate proves what the publish build does, and a test keeps `docs/GETTING-STARTED.md`'s base image tag on the current release.

## Context

- TECHNICAL-SPEC T10 and the v0.2 plan's D9 promise `ghcr.io/mayusuk/agent-loop-base:<version>` for each release, built from the tagged tree (`.github/workflows/base-image.yml`). Work plan #163 D3 pins `gh` to an exact version.
- Root cause: `images/base/Dockerfile` ran `apt-get install "gh=${GH_VERSION}"` against `https://cli.github.com/packages stable main`. That repository serves only the newest `gh` (2.108.0 when the v0.2.0 publish ran), so the pinned 2.106.0 was not found and run 49973322448 failed: `E: Version '2.106.0' for 'gh' was not found`. Every pin breaks as soon as a newer `gh` ships.
- The gate didn't catch it: `scripts/release-gate-bootstrap.sh` `step_run` builds the base image with a plain `docker build`, which reused the cached apt layer from when 2.106.0 was still current. The `release-gate.yml` job builds on a fresh Actions runner, so it has no cache to reuse.
- `cli/cli` keeps every release's assets: `gh_<v>_linux_{amd64,arm64}.tar.gz` and `gh_<v>_checksums.txt`. `dpkg --print-architecture` prints `amd64` / `arm64`, the same names the tarballs use.
- The other pinned installs: Claude Code from npm (npm keeps every published version) and both `FROM` images by digest. git, ripgrep, ca-certificates and curl come from Debian unpinned. Nothing else depends on a repository that drops old versions.

## Approach

- `images/base/Dockerfile`: `ARG GH_SHA256_AMD64` and `ARG GH_SHA256_ARM64` next to `GH_VERSION`. The apt `RUN` installs ca-certificates, curl, git and ripgrep, then picks the checksum for `dpkg --print-architecture` (fails on any other architecture), downloads `https://github.com/cli/cli/releases/download/v${GH_VERSION}/gh_${GH_VERSION}_linux_${arch}.tar.gz`, checks it with `sha256sum -c`, extracts `bin/gh` to `/usr/local/bin`, and purges curl as before. No apt repository or keyring for `gh`.
- `images/images_test.go`: a `ghInstallProblems` check that the Dockerfile installs `gh` from the versioned release URL with a pinned per-architecture checksum and never with `apt-get install gh=`; update `TestT10_BaseImageContents`.
- `scripts/release-gate-bootstrap.sh`: build the base image with `--pull --no-cache`. `tools/release-gate/runcmd.go`: build the e2e project image with `--no-cache`.
- `cmd/agent-loop/release_test.go`: the `FROM ghcr.io/mayusuk/agent-loop-base:<v>` in `docs/GETTING-STARTED.md` is the newest `## <version>` in `CHANGELOG.md`.

## Steps

- [x] Test that fails on the apt install: `TestIssue451_...` in `images/images_test.go`.
- [x] Install `gh` from the release tarball with pinned checksums; build the image locally with `--no-cache` for linux/amd64 and linux/arm64.
- [x] Gate builds without the layer cache (bootstrap script, project image), with tests.
- [x] Test that the guide names the current release's base image.

## Acceptance criteria

- `docker build --no-cache -f images/base/Dockerfile .` succeeds for linux/amd64 and linux/arm64 with the pinned versions.
- A test checks that the Dockerfile installs `gh` from a versioned release URL with a checksum, not from `apt-get install gh=<version>`.
- The gate's tier 4 image build doesn't use the layer cache.

## Decisions

- **D1** [conflict] TECHNICAL-SPEC T10, work plan #163 D3: T10 says `gh` comes "from GitHub's signed apt repository" pinned to `GH_VERSION`, but that repository keeps only the latest release, so a pinned install can't build later. The image now installs `gh` from the `cli/cli` release tarball `gh_${GH_VERSION}_linux_${arch}.tar.gz`, checked against a SHA-256 per architecture pinned in the Dockerfile (`GH_SHA256_AMD64`, `GH_SHA256_ARM64`, from the release's `gh_<v>_checksums.txt`), with only `bin/gh` extracted to `/usr/local/bin`. Owner: issue #451 asks for the release tarball with a pinned checksum; T10's wording needs the update.
- **D2** [gap] TECHNICAL-SPEC T10: `GH_VERSION` stays 2.106.0, the version the v0.2.0 gate passed with; bumping `gh` is a separate change. A build for any architecture other than amd64 or arm64 fails with a message rather than installing an unchecked binary. Why: the issue asks for a reproducible build of the pinned versions, not newer ones.
- **D3** [gap] release-gate plan, tier 4: the bootstrap script's `run` step builds the base image with `--pull --no-cache`, and the gate builds the e2e project image with `--no-cache` (no `--pull`: its `FROM` is the local base image). The `release-gate.yml` job is unchanged: it builds on a fresh runner with no layer cache. Why: the issue's third criterion; both builds feed tier 4's docker runner.
- **D4** [gap] T10, GETTING-STARTED §"Run stages in a container": a test in the release tests requires the guide's `FROM ghcr.io/mayusuk/agent-loop-base:<v>` to be the newest `## <version>` in `CHANGELOG.md`, so a release that adds a CHANGELOG section must move the guide too. Why: the issue offers "follow the release, or check it in the release-script tests"; the CHANGELOG section is what a release needs first.
- **D5** [gap] T10, v0.2 plan D9: `ghcr.io/mayusuk/agent-loop-base:0.2.0` was never published, and re-running the base-image workflow for v0.2.0 builds the v0.2.0 tree with the broken Dockerfile. Owner (2026-12-16): v0.2.1 is released with this fix and publishes `agent-loop-base:0.2.1`; no manual 0.2.0 image is made, and the v0.2.0 release notes carry a known issue pointing at 0.2.1. The guide moves to 0.2.1 with that release (D4 requires it).

## Verification

- `docker build --no-cache -f images/base/Dockerfile .` for linux/amd64 and linux/arm64 (buildx), tagged `agent-loop-base:issue451*`, never pushed; then `gh --version`, `id -u` in the image.
- Checksums compared with `gh_2.106.0_checksums.txt` from the cli/cli v2.106.0 release and with `shasum -a 256` of the downloaded tarballs.

## Risks and open questions

- The arm64 build runs the Node stage under QEMU on an amd64 host; on this Apple silicon host amd64 is the emulated one.

## Outcome

- `images/base/Dockerfile` installs `gh` 2.106.0 from the cli/cli release tarball, checked against the SHA-256s in `gh_2.106.0_checksums.txt` (amd64 `a476449f…a033`, arm64 `5e8a0c51…3a67`, which also match `shasum -a 256` of the downloaded tarballs). `TestIssue451_GhInstalledFromAVersionedReleaseWithChecksum` failed on main and passes now.
- `docker build --pull --no-cache -f images/base/Dockerfile .` passed natively and with buildx for `linux/arm64` and `linux/amd64` (`--load`, tags `agent-loop-base:issue451*`, not pushed). In both images `sha256sum -c` printed OK, `gh --version` is 2.106.0, uid is 10001, curl is gone, and git, node, claude 2.1.326 and agent-loop-claude 0.2.0 run.
- The gate's tier 4 builds (bootstrap script, project image) skip the layer cache; the release tests keep the guide's base image on the newest CHANGELOG release.
- No deviation from the approach. `.github/workflows/release-gate.yml` and `base-image.yml` are unchanged: both build on a fresh runner. Publishing an image for the release the guide names is D5: the owner ruled that v0.2.1 ships it.
- Review round 1: R1 recorded the owner's D5 ruling (v0.2.1, no manual 0.2.0 image). R2 made the gate base-image build test require `--pull` as well as `--no-cache`. R3 (nothing on a PR builds the image) is the follow-up feature #455, which changes CI workflows and waits for the owner. No pushbacks.
