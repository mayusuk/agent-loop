# Work plan: tart-runner.sh: on a full disk the template check still says the template is missing

**Issue:** [#600](https://github.com/mayusuk/agent-loop/issues/600) (bug)
**Branch:** `pr-#600`
**Base:** `origin/main @ 7398624`
**Status:** Done

## Summary

`tart-runner.sh run` no longer says its template VM is missing when bash can't write a temporary file.

## Context

- Left open as R8 (score 1) in the review of #597, which fixed #585.
- Root cause: `grep ... <<<"$vms" || die "no template VM"`. macOS's bash 3.2 writes a here-string to a temporary file. When it can't, `grep` never runs, and the failed redirection counts as "no match".
- `release-gate-bootstrap.sh`, `step_actions`, has the same pattern for the `main` policy. It is outside this issue and unchanged.

## Approach

Compare inside bash, which needs no file and no other process. The name is quoted in the pattern, so it still matches literally and as a whole line.

The check then has no error of its own on a full disk. The loop goes on, and if `tart clone` runs out of space it stops the loop with its own error in the log. `tart run` doesn't: its output is discarded, so the log says only `VM did not come up; recreating`. That is older than this issue and unchanged.

## Steps

- [x] A test that fails on the current script: file writes are denied with `ulimit -f 0`
- [x] Fix the check

## Acceptance criteria

- With file writes denied, `run` finds a template that exists and starts its loop.
- When `tart clone` then fails, `run` exits non-zero and shows tart's error.
- A missing template and a failed `tart list` are still reported as before (`TestI585_*`).

## Decisions

None.

## Verification

`TestI600_*`, `TestI585_*` and `TestI582_*` in `tools/release-gate`, then the full check suite. The script runs only through its tests, with stubs.

## Risks and open questions

The installed copy on the owner's Mac keeps the old check until `install` is run again.

## Outcome

Done as in Approach. Before the fix the new test failed with `cannot create temp file for here document` followed by `no template VM`.
