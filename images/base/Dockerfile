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
# succeeded (D6).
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
# The GitHub CLI, from GitHub's apt repository, pinned (D3). The starter
# handlers' prompts read the item and the change with gh.
ARG GH_VERSION=2.106.0

RUN apt-get update \
 && apt-get install -y --no-install-recommends ca-certificates curl git ripgrep \
 && install -d -m 0755 /etc/apt/keyrings \
 && curl -fsSL -o /etc/apt/keyrings/githubcli-archive-keyring.gpg https://cli.github.com/packages/githubcli-archive-keyring.gpg \
 && chmod go+r /etc/apt/keyrings/githubcli-archive-keyring.gpg \
 && echo "deb [arch=$(dpkg --print-architecture) signed-by=/etc/apt/keyrings/githubcli-archive-keyring.gpg] https://cli.github.com/packages stable main" > /etc/apt/sources.list.d/github-cli.list \
 && apt-get update \
 && apt-get install -y --no-install-recommends "gh=${GH_VERSION}" \
 && apt-get purge -y curl && apt-get autoremove -y \
 && rm -rf /var/lib/apt/lists/*

RUN npm install -g "@anthropic-ai/claude-code@${CLAUDE_CODE_VERSION}" \
 && npm cache clean --force

COPY --from=handlers /out/agent-loop-claude /usr/local/bin/agent-loop-claude

RUN groupadd --gid 10001 agent \
 && useradd --uid 10001 --gid agent --create-home --home-dir /home/agent --shell /bin/bash agent \
 && mkdir -p /workspace \
 && chown agent:agent /workspace

LABEL org.opencontainers.image.source="https://github.com/mayusuk/agent-loop"

# The image never updates its own agent at run time (D3).
ENV DISABLE_AUTOUPDATER=1

USER agent
WORKDIR /workspace
