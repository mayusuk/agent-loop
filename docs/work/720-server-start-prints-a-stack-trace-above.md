# Work plan: server start prints a stack trace above each message about stuck work

**Issue:** [#720](https://github.com/mayusuk/agent-loop/issues/720) (bug)
**Branch:** `issue/720-server-start-prints-a-stack-trace-above`
**Base:** `origin/main @ 0ea58cf` (checked before branching)
**Status:** Done

## Summary

When a new version can't take over an item, mint or plan, `agent-loop server start` printed the Temporal SDK's `ERROR Workflow panic` line, mostly with a long Go stack trace, above its own `can't move ...` message. The replay check now gives the SDK a logger, so what the SDK says about a failed replay is a debug message, and the terminal shows only the message that names the command to run. The SDK's other warnings and errors still show.

The guide (§8) and the 0.7.0 changelog name #720 as a known issue. That stays true for 0.7.0, which this isn't part of, so neither changes here: the next release's docs take the two sentences about the trace out of the guide and add the changelog entry.

## Context

- TECHNICAL-SPEC §6.3 "Upgrades", "The refusal": `server start` replays each pinned workflow's history on its own build, and prints a refusal on stdout on every start while it lasts.
- **Root cause.** `ReplayCheck` (`internal/workflows/upgrade.go`) called the SDK's `ReplayWorkflowHistoryWithOptions` with a nil logger. For nil, the SDK (v1.45.0, `internal_worker.go`) makes its default logger, which writes every level to `os.Stdout`. When a replay fails, `applyWorkflowPanicPolicy` (`internal_task_handlers.go`) logs `Workflow panic` as an error, and then returns the same error. So the failure was reported twice: by the SDK on the terminal, and by `MovePinned` in the refusal.
- Nothing in the process crashes: the SDK recovers the panic of its own state machine. The stack trace shows SDK code only, down to `ReplayCheck`, and nothing of the workflow.
- Proved in two ways on `0ea58cf`. The trace that `TestLiveFR12AC5_RestartOfWorkThatCantMove` prints with a real Temporal server goes from `serveProjects` (`serverstart.go:189`) through `MovePinned`, `TemporalMover.Check` and `ReplayCheck` to the SDK's replayer, once for each of its three stuck workflows. And the new test, which fails without the fix, has the same lines on `os.Stdout`.
- The line comes in two forms. When the replay starts another command than the history has, it is one long line with the attributes of both and no trace. When the history has an event that the replay has no command for, the stack trace follows.
- The same logger also printed `INFO No DataConverter configured for temporal worker. Use default one.` for every workflow that was checked, also for one that moved, and sometimes a `DEBUG` line about the SDK's cache.
- The SDK's other loggers in the server (its client and workers) aren't part of this.

## Approach

`internal/workflows/upgrade.go` only: `ReplayCheck` passes a logger that writes to `slog.Default()`, as the rest of agent-loop does. It lowers the SDK's `Workflow panic` error and its info messages to debug, and passes warnings and all other errors on at their own level. `ReplayError` still holds the SDK's whole error.

## Steps

- [x] A test that a refused move prints only the refusal: it fails because of the bug
- [x] `ReplayCheck` gives the SDK a logger, with a test that other warnings and errors keep their level
- [x] TECHNICAL-SPEC §6.3: one sentence in "The refusal"

## Acceptance criteria

- When a new version can't take over an item, mint or plan, only the `can't move ...` message about it is on the terminal.
- The trace is still logged, at debug level.
- Other errors and warnings that the SDK logs during the replay check aren't hidden.

## Decisions

- **D1** [gap] TECHNICAL-SPEC §6.3 "The refusal": what the SDK logs during a replay check goes to agent-loop's own log (`slog`, on stderr). A failed replay (`Workflow panic`, with its stack trace) and the SDK's info messages are debug there, and its other errors and warnings keep their level. Why: the refusal already names the event that diverged, and the trace shows only SDK code.
- **D2** [open] TECHNICAL-SPEC §11: agent-loop has no debug log: no command, setting or variable shows messages at debug level. So the trace can be seen only from Go code that lowers the level of `slog`, such as a test that replays the history. Why: a debug log is a new setting, and nothing in this issue needs it. The history stays in Temporal while the workflow is stuck, so the failed replay can be repeated.

## Verification

- `TestFR12AC5_AMovePrintsOnlyItsOwnMessage` replays three histories through `MovePinned` and the Temporal mover: one where the replay starts another command, one with an event that no command matches, and one that replays. Without the fix all three fail: the SDK's lines, with the stack trace in the second, are on `os.Stdout`. With it, each prints one line, its own.
- `TestFR12AC5_AReplayChecksOtherErrorsAreLogged`: a warning and another error keep their level.
- `TestLiveFR12AC5_RestartOfWorkThatCantMove` (`AGENT_LOOP_LIVE=1`, its own Temporal dev server) passes before and after. It runs the real `serveProjects` with two items and a plan that the new build can't replay. Before, its output had three `Workflow panic` lines with stack traces. After, it has none, and the server's three messages are the same.

## Risks and open questions

- The logger knows the SDK's line by its message, `Workflow panic`. If a later SDK version changes the text, the line comes back on stderr and the new test fails.

## Outcome

Done as planned, with one sentence added to TECHNICAL-SPEC §6.3. The issue's guess was right about the source, the SDK's logger during the replay check. The cause is that the check gave the SDK no logger, and its default one writes everything to stdout. The SDK's two other lines per check (`INFO No DataConverter ...` and a `DEBUG` line) are gone from the terminal too. No follow-up issues besides the spec one.
