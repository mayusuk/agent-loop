# Work plan: server start prints a stack trace above each message about stuck work

**Issue:** [#720](https://github.com/mayusuk/agent-loop/issues/720) (bug)
**Branch:** `issue/720-server-start-prints-a-stack-trace-above`
**Base:** `origin/main @ 0ea58cf` (checked before branching)
**Status:** Done

## Summary

When a new version can't take over an item, mint or plan, `agent-loop server start` printed the Temporal SDK's `ERROR Workflow panic` line, mostly with a long Go stack trace, above its own `can't move ...` message. The replay check now gives the SDK a logger, so what the SDK says about a failed replay is a debug message, and the terminal shows only the message that names the command to run. The SDK's other warnings and errors still show.

**Merge this only after `v0.7.0` is tagged.** The guide (§8) and the 0.7.0 changelog name #720 as a known issue, which is true for 0.7.0. So neither changes here, and a 0.7.0 tagged after this merge would have the fix and a changelog that denies it. The next release's docs take the trace out of the guide and add the changelog entry. The exact changes are recorded in #725 (D3).

## Context

- TECHNICAL-SPEC §6.3 "Upgrades", "The refusal": `server start` replays each pinned workflow's history on its own build, and prints a refusal on stdout on every start while it lasts.
- **Root cause.** `ReplayCheck` (`internal/workflows/upgrade.go`) called the SDK's `ReplayWorkflowHistoryWithOptions` with a nil logger. For nil, the SDK (v1.45.0, `internal_worker.go`) makes its default logger, which writes every level to `os.Stdout`. When a replay fails, `applyWorkflowPanicPolicy` (`internal_task_handlers.go`) logs `Workflow panic` as an error, and then returns the same error. So the failure was reported twice: by the SDK on the terminal, and by `MovePinned` in the refusal.
- Nothing in the process crashes: the SDK recovers the panic of its own state machine. When the history and the code disagree, the stack trace shows only the SDK's code and `ReplayCheck`'s callers, and nothing of the workflow.
- The SDK logs the same message, `Workflow panic`, when agent-loop's own workflow code panics during the replay, for example on a nil map. The error it returns is then only the panic's text. Replaying `item_claim_to_merge.json` on an `ItemWorkflow` that writes to a nil map gives `assignment to entry in nil map` as the refusal's event. The function and line are only in the stack trace.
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

- **D1** [gap] TECHNICAL-SPEC §6.3 "The refusal": what the SDK logs during a replay check goes to agent-loop's own log (`slog`, on stderr). A failed replay (`Workflow panic`, with its stack trace) and the SDK's info messages are debug there, and its other errors and warnings keep their level. Why: the refusal names the command that helps the owner, whatever made the replay fail. When the history and the code disagree, it also names the event that diverged, and the trace would add only SDK code. That isn't so when agent-loop's own workflow code panics during the replay: the refusal then has only the panic's text, such as `assignment to entry in nil map`, and the function that panicked is only in the trace, so only in the debug message.
- **D2** [open] TECHNICAL-SPEC §11: agent-loop has no debug log: no command, setting or variable shows messages at debug level. What the owner loses today: when agent-loop's own workflow code panics during a replay, nothing that the owner can see says where. They get the panic's text and the command that gets the work going, but can't put the faulty function in a bug report, which 0.7.0 still prints. To find it, someone has to replay the workflow's history in a Go test, and the history is in Temporal only until the namespace's retention ends after a restart. For the owner to decide: accept that, name the panicking function in the refusal, or add a way to see debug messages. Why it is left open: #720 asks for the trace to leave the terminal, and the other two change what users see or set.
- **D3** [open] docs/GETTING-STARTED.md §8 and `CHANGELOG.md`: both describe the trace as a known issue of 0.7.0, and change only with the next release. In the guide, take out from "Above each message, the server can also print `ERROR Workflow panic`" to "The message below it is the one that counts:", and end the sentence before it with a colon. In the next release's changelog, add under "Fixed": "**`server start` no longer prints a stack trace above a `can't move ...` message** (#720). When it finds work that the new version can't take over, only the message that names the command to run is on the terminal." Leave the 0.7.0 section as it is. Why: 0.7.0 has the problem. The spec follow-up issue stays open until this is done.

## Verification

- `TestFR12AC5_AMovePrintsOnlyItsOwnMessage` replays five histories through `MovePinned` and the Temporal mover: an item where the replay starts another command, an item with an event that no command matches, a mint and a plan that don't replay, and an item that does. Without the fix all five fail: the SDK's lines are on `os.Stdout`, with the stack trace when no command matches the event. With it, each prints one line, its own.
- `TestFR12AC5_AReplayChecksOtherErrorsAreLogged`: a warning and another error keep their level.
- `TestLiveFR12AC5_RestartOfWorkThatCantMove` (`AGENT_LOOP_LIVE=1`, its own Temporal dev server) passes before and after. It runs the real `serveProjects` with two items and a plan that the new build can't replay. Before, its output had three `Workflow panic` lines with stack traces. After, it has none, and the server's three messages are the same.

## Risks and open questions

- The logger knows the SDK's line by its message, `Workflow panic`. If a later SDK version changes the text, the line comes back on stderr and the new test fails.

## Outcome

Done as planned, with one sentence added to TECHNICAL-SPEC §6.3. The issue's guess was right about the source, the SDK's logger during the replay check. The cause is that the check gave the SDK no logger, and its default one writes everything to stdout. The SDK's two other lines per check (`INFO No DataConverter ...` and a `DEBUG` line) are gone from the terminal too. No follow-up issue besides the spec one, which also holds the guide and changelog changes for the next release (D3).

Review round 1: all four findings led to changes, and none was pushed back. R1: D1 said that the trace shows only SDK code, which is wrong when agent-loop's own workflow code panics. D1 and D2 now say what is lost then. The code stays as it is, because what to do about it is the owner's choice (D2). R2: D3 records the guide and changelog changes, and the summary says that this merges only after the tag. R3: the printed-output test also has a mint and a plan. R4: the tests' log helper puts the `log` package back as it was.
