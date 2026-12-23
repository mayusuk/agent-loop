# agent-loop base image (TECHNICAL-SPEC T10, v0.2 plan D9).
#
# A stage with runner = "docker" runs in a project image that extends this
# one: FROM ghcr.io/mayusuk/agent-loop-base:<version>, then the project's
# toolchain. It holds git, the GitHub CLI, Node, Claude Code and the starter
# handler agent-loop-claude (work plan #163 D1, D3), and runs as the non-root
# user "agent" (D4).
#
# It holds no credentials. agent-loop delivers a run's credentials when it
# starts the container (TECHNICAL-SPEC §7.3); never add a token, key or
# login to this file or to an image built from it.
#
# The build context is the repository root, so agent-loop-claude is built
# from the checked-out tree (D1); Dockerfile.dockerignore limits the context
# to the files that build needs.
#
# Build: docker build -f images/base/Dockerfile .
# .github/workflows/base-image.yml publishes it for each v* tag whose release
# succeeded (D6). base-image-check.yml builds it, without publishing, on pull
# requests that touch images/base and every week (#455).
#
# Base images are pinned by digest, with the tag in the comment (D3).

# golang:1.25-bookworm. The builder runs on the build platform and
# cross-compiles, so a multi-platform build doesn't emulate the Go build.
FROM --platform=$BUILDPLATFORM golang@sha256:3b4a11519ad929d1e1d261a12cff056f0c85b735253d7d861346b9c6f8b36437 AS handlers
ARG TARGETOS
ARG TARGETARCH
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY contract ./contract
COPY handlers ./handlers
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags "-s -w" -o /out/agent-loop-claude ./handlers/cmd/agent-loop-claude

# node:22-bookworm-slim
FROM node@sha256:be979e5523c76fa4d5ca4ebd3099078f220aa47ec39c48ad5b5df9314debd6eb

# Claude Code, pinned to its stable channel's release so a rebuild doesn't
# change the agent (D3).
ARG CLAUDE_CODE_VERSION=2.1.326
# The GitHub CLI, pinned (D3). The starter handlers' prompts read the item
# and the change with gh. It comes from the cli/cli release tarball for
# GH_VERSION, checked against the SHA-256 in that release's
# gh_<version>_checksums.txt, not from GitHub's apt repository, which keeps
# only the latest release (#451 D1). Bumping GH_VERSION means updating both
# checksums.
ARG GH_VERSION=2.106.0
ARG GH_SHA256_AMD64=a476449fa9625413c54a3734eded62e9e480e49f421ff08e7f3b3879c059a033
ARG GH_SHA256_ARM64=5e8a0c51e1a8345f36bd0b8bb88604b6a5388df16f3ab3e3b9b6d794fa223a67

RUN apt-get update \
 && apt-get install -y --no-install-recommends ca-certificates curl git ripgrep \
 && arch="$(dpkg --print-architecture)" \
 && case "$arch" in amd64) sum="$GH_SHA256_AMD64" ;; arm64) sum="$GH_SHA256_ARM64" ;; *) echo "no pinned gh checksum for $arch" >&2; exit 1 ;; esac \
 && curl -fsSL -o /tmp/gh.tar.gz "https://github.com/cli/cli/releases/download/v${GH_VERSION}/gh_${GH_VERSION}_linux_${arch}.tar.gz" \
 && echo "${sum}  /tmp/gh.tar.gz" | sha256sum -c - \
 && tar -xzf /tmp/gh.tar.gz -C /usr/local/bin --no-same-owner --strip-components=2 "gh_${GH_VERSION}_linux_${arch}/bin/gh" \
 && rm /tmp/gh.tar.gz \
 && apt-get purge -y curl && apt-get autoremove -y \
 && rm -rf /var/lib/apt/lists/*

# npm's cache goes in a directory this layer removes: npm cache clean needs
# --force, which logs a warning on every build (#579).
RUN npm install -g --cache /tmp/npm-cache "@anthropic-ai/claude-code@${CLAUDE_CODE_VERSION}" \
 && rm -rf /tmp/npm-cache

COPY --from=handlers /out/agent-loop-claude /usr/local/bin/agent-loop-claude

RUN groupadd --gid 10001 agent \
 && useradd --uid 10001 --gid agent --create-home --home-dir /home/agent --shell /bin/bash agent \
 && mkdir -p /workspace \
 && chown agent:agent /workspace

LABEL org.opencontainers.image.source="https://github.com/mayusuk/agent-loop"

# The released version, which base-image.yml passes. Images that extend this
# one inherit the label, which shows what they are built on. A local build
# without the argument is labelled "dev". It comes after the installs, so a
# new version keeps their cached layers (#514).
ARG AGENT_LOOP_VERSION=dev
LABEL dev.agent-loop.base=$AGENT_LOOP_VERSION

# The image never updates its own agent at run time (D3).
ENV DISABLE_AUTOUPDATER=1

USER agent
WORKDIR /workspace
