# agent-loop base image (TECHNICAL-SPEC T10, v0.2 plan D9).
#
# A stage with runner = "docker" runs in a project image that extends this
# one: FROM ghcr.io/mayusuk/agent-loop-base:<version>, then the project's
# toolchain. It holds git, Node, Claude Code and the starter handler
# agent-loop-claude (work plan #163 D1, D3), and runs as the non-root user
# "agent" (D4).
#
# It holds no credentials. agent-loop delivers a run's credentials when it
# starts the container (TECHNICAL-SPEC §7.3); never add a token, key or
# login to this file or to an image built from it.
#
# Build: docker build images/base
#        docker build --build-arg AGENT_LOOP_VERSION=v0.2.0 images/base
# .github/workflows/base-image.yml publishes it for each v* tag.

# The agent-loop release whose agent-loop-claude the image carries: a tag
# such as v0.2.0, or a branch for a local build.
ARG AGENT_LOOP_VERSION=main

FROM golang:1.25-bookworm AS handlers
ARG AGENT_LOOP_VERSION
ENV CGO_ENABLED=0
RUN go install -trimpath -ldflags "-s -w" \
      "github.com/mayusuk/agent-loop/handlers/cmd/agent-loop-claude@${AGENT_LOOP_VERSION}"

FROM node:22-bookworm-slim

# Claude Code, pinned so a rebuild doesn't change the agent (D3).
ARG CLAUDE_CODE_VERSION=2.1.332

RUN apt-get update \
 && apt-get install -y --no-install-recommends ca-certificates git ripgrep \
 && rm -rf /var/lib/apt/lists/*

RUN npm install -g "@anthropic-ai/claude-code@${CLAUDE_CODE_VERSION}" \
 && npm cache clean --force

COPY --from=handlers /go/bin/agent-loop-claude /usr/local/bin/agent-loop-claude

RUN groupadd --gid 10001 agent \
 && useradd --uid 10001 --gid agent --create-home --home-dir /home/agent --shell /bin/bash agent \
 && mkdir -p /workspace \
 && chown agent:agent /workspace

# The image never updates its own agent at run time (D3).
ENV DISABLE_AUTOUPDATER=1

USER agent
WORKDIR /workspace
