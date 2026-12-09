#!/bin/sh
# Create or check the release gate's two repositories (docs/LIVE-SCENARIO.md).
# Usage: scripts/release-gate-setup.sh [release-gate setup flags]
# Reads AGENT_LOOP_GATE_OWNER, AGENT_LOOP_GATE_HUMAN and AGENT_LOOP_GATE_BOT.
set -eu
cd "$(dirname "$0")/.."
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
go build -o "$tmp/release-gate" ./tools/release-gate
go build -o "$tmp/agent-loop" ./cmd/agent-loop
# agent-loop init validates the default profile, which runs agent-loop-claude
# from PATH: put this checkout's build first (issue #307).
go build -o "$tmp/agent-loop-claude" ./handlers/cmd/agent-loop-claude
PATH="$tmp:$PATH"
export PATH
"$tmp/release-gate" setup --agent-loop "$tmp/agent-loop" "$@"
