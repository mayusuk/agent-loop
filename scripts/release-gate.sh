#!/bin/sh
# Run the release gate's tiers (TECHNICAL-SPEC §14, docs/LIVE-SCENARIO.md).
# Usage: scripts/release-gate.sh [--release major|minor|<tag>] [--tiers 0,1] [--secrets keychain|env-file] [release-gate run flags]
# --release (default minor) picks the tiers: 0-4 for major, 0,1,2,4 for minor (#392).
# Reads AGENT_LOOP_GATE_OWNER, AGENT_LOOP_GATE_HUMAN and AGENT_LOOP_GATE_BOT.
# Writes release-gate-report.md and release-gate-result.json to --out (default .).
set -eu
cd "$(dirname "$0")/.."
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
go build -o "$tmp/release-gate" ./tools/release-gate
"$tmp/release-gate" run "$@"
