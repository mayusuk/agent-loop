#!/bin/sh
# Fails unless a tag may be released (release-gate plan T6, D2, D5, D11):
# a patch tag vX.Y.Z (Z > 0), or a tag whose commit has the release-gate
# status = success created by $AGENT_LOOP_GATE_OWNER, whose description lists
# every tier the tag needs (0 to 4 for vX.0.0 with X >= 1, else 0, 1, 2 and
# 4; #392), or a version whose
# CHANGELOG.md section has "release-gate-waived: <reason>" (checked first, no
# API call needed). The status is read for $GITHUB_SHA, which the tag must
# still point at. release.yml runs
# it before GoReleaser, with GITHUB_TOKEN (statuses: read), GITHUB_REPOSITORY
# and AGENT_LOOP_GATE_OWNER set.
#
# Usage: scripts/check-release-gate.sh <tag>   (from the repository root)
set -eu

if [ $# -ne 1 ] || [ -z "$1" ]; then
	echo "usage: $0 <tag>" >&2
	exit 2
fi
exec go run ./tools/release-gate status --check "$1"
