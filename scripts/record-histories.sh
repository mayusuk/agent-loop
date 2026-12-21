#!/bin/sh
# Records a release's workflow history corpus (TECHNICAL-SPEC §14 "Upgrade
# compatibility", work plan #531): runs the recorder test
# (internal/workflows/record_corpus_test.go, build tag recordhistories) with
# the code of <tag>, on a Temporal dev server the test starts, and writes the
# histories and corpus.json to internal/workflows/testdata/histories/<version>/
# of this checkout, replacing what was there.
#
# Usage: scripts/record-histories.sh <tag>      (from anywhere in the repository)
#   scripts/record-histories.sh v0.5.0
#
# The tag is checked out in a temporary worktree, which is removed at the end.
# A tag without the recorder (0.4.0) gets this checkout's copy of it. Nothing
# is written when the recording fails. Needs the tag, Go, and network access
# for the dev server's first download.
#
# v0.5.0's own recorder fails its merging scene on 0.5.0's code (#564), so
# this script fails for v0.5.0. Its corpus was recorded with these steps by
# hand, with the fixed recorder copied into the tag's worktree (#533 work
# plan D7, PR #575).
set -eu

if [ $# -ne 1 ] || [ -z "$1" ]; then
	echo "usage: $0 <tag>" >&2
	exit 2
fi
tag=$1
version=${tag#v}
root=$(git rev-parse --show-toplevel)
if ! git -C "$root" rev-parse -q --verify "refs/tags/$tag^{commit}" >/dev/null; then
	echo "record-histories: no tag $tag (fetch the tags first)" >&2
	exit 1
fi
rec=internal/workflows/record_corpus_test.go
out=$root/internal/workflows/testdata/histories/$version

tmp=$(mktemp -d)
cleanup() {
	git -C "$root" worktree remove --force "$tmp/wt" >/dev/null 2>&1 || true
	rm -rf "$tmp"
}
trap cleanup EXIT INT TERM
git -C "$root" worktree add -q --detach "$tmp/wt" "$tag"
if [ ! -f "$tmp/wt/$rec" ]; then
	echo "record-histories: $tag has no recorder; using this checkout's $rec"
	cp "$root/$rec" "$tmp/wt/$rec"
fi
mkdir "$tmp/corpus"
(
	cd "$tmp/wt"
	AGENT_LOOP_LIVE=1 AGENT_LOOP_CORPUS_VERSION=$version AGENT_LOOP_CORPUS_DIR=$tmp/corpus \
		go test -tags recordhistories -run '^TestFR12AC5_RecordHistoryCorpus$' -count=1 -timeout 30m ./internal/workflows
)
rm -rf "$out"
mkdir -p "$(dirname "$out")"
cp -R "$tmp/corpus" "$out"
echo "record-histories: wrote $(ls "$out" | wc -l | tr -d ' ') files to ${out#"$root"/}"
