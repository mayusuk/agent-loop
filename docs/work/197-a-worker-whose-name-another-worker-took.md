# Work plan: A worker whose name another worker took keeps polling with the wrong capabilities (follow-up from #185 R9)

**Issue:** [#197](https://github.com/mayusuk/agent-loop/issues/197) (bug)
**Branch:** `issue/197-a-worker-whose-name-another-worker-took`
**Base:** `main @ 485c2d9` (checked before branching)
**Status:** Done

## Summary

When a worker's heartbeat finds that another healthy worker has taken its name with other capabilities, the worker now stops polling and exits 1 with a message naming that host's capabilities, as it already does when a Temporal worker stops with a fatal error. Before, it logged the refusal and kept polling its queues, so two processes answered to one name while the board showed the other one's capabilities.

## Context

- FR-14 AC1, FR-11 AC4, TECHNICAL-SPEC §6.4; work plan #162 D2 (the heartbeat stands for polling), D7 (one name is one host; `ClaimHost` on start and on every heartbeat), D9 (owner ruling: v0.2 workers all share the server's machine and its projection file, so the claim is seen by every worker).
- Root cause: `heartbeat` in `cmd/agent-loop/worker.go` calls `recordHost`, and on any error, including a refused claim, only prints to stderr. `heartbeatLoop` has no way to learn that the beat failed for good, so the worker's queues keep polling. Scenario: `h1` (agent) misses heartbeats for over a minute, a new worker claims `h1` with `agent,x`, the first recovers and its claims are refused, but it keeps polling.

## Approach

- `recordHost` returns a typed `nameTakenError` when `ClaimHost` refuses (the message is unchanged).
- `heartbeat` returns that error (and nil otherwise; Temporal health-check failures and SQLite errors still only log, as they may pass).
- `heartbeatLoop`'s `beat` returns an error; a non-nil one ends the loop with exit 1 and a message saying another worker took the name. The deferred `w.Stop()` calls then stop every queue's worker, as on a fatal poller error (#185 R4).

## Steps

- [x] Test: a refused heartbeat claim stops the worker with exit 1 and names the other host's capabilities (before the fix the loop kept beating), and a passing heartbeat failure doesn't stop it; with the fix to `recordHost`, `heartbeat` and `heartbeatLoop` in the same commit, since the test needs the new signatures to compile.

## Acceptance criteria

- When a heartbeat's `ClaimHost` is refused, the worker stops polling and exits 1 with a message naming the other host (issue #197).
- A test covers it.

## Decisions

- **D1** [gap] FR-14 AC1, TECHNICAL-SPEC §6.4, work plan #162 D7: a worker whose heartbeat claim is refused, because another healthy worker now holds its name with other capabilities, stops all its queues and exits 1 with `another worker took this host's name, so this one stops polling: host <name> is already running with capabilities <caps>: give this worker another --name, ...`. Other heartbeat failures (Temporal not answering, a failed SQLite write) are still only logged and the worker keeps polling, since they can pass. Why: #162 D7 covered only the refusal at start; a worker that kept polling under a name the board shows with other capabilities would answer for a host it no longer is.

## Verification

Standard checks (`wf verify --plan`).

## Risks and open questions

None.

## Outcome

Done as planned in `cmd/agent-loop/worker.go`, with tests in `cmd/agent-loop/hosts_test.go`. The two planned steps became one commit because the test needs the new `heartbeat`/`heartbeatLoop` signatures. The issue was claimed by hand (labels and assignee) because the sandbox blocks `wf start`'s worktree under `.worktrees/`. No follow-up issues.
