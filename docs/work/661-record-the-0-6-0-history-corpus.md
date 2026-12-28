# Work plan: Record the 0.6.0 history corpus

**Issue:** [#661](https://github.com/mayusuk/agent-loop/issues/661) (feature)
**Branch:** `issue/661-record-the-0-6-0-history-corpus`
**Base:** `origin/main @ ecbee7d` (checked before branching)
**Status:** Done

## Summary

`docs/RELEASING.md` step 5 for v0.6.0: adds the 0.6.0 workflow history corpus, 21 histories plus `corpus.json`, so the next release replays it. No code changes.

## Context

TECHNICAL-SPEC §14 "Upgrade compatibility": each release replays the previous releases' histories. `scripts/release-notes.sh` fails the next release if this corpus is missing.

## Approach

Run `scripts/record-histories.sh v0.6.0`, which records with the tag's own code and recorder, and commit its output unedited.

## Steps

- [x] Record `internal/workflows/testdata/histories/0.6.0/` from the tag.
- [x] Replay it with this branch's code.

## Acceptance criteria

- `scripts/record-histories.sh v0.6.0` recorded the corpus with the tag's own code.
- The replay tests pass on `main`'s code with the new corpus.

## Decisions

None.

## Verification

`TestFR12AC5_ReplayPreviousReleaseCorpus` picks up the new directory and passes on its 21 histories.

## Risks and open questions

None.

## Outcome

Recorded as planned. The v0.6.0 recorder worked unchanged, unlike v0.5.0's (#564). The corpus has the same file names as 0.5.0's.
