# Work plan: `agent-loop-claude`: record installs, and the `environment_failed` mode

**Issues:** [#519](https://github.com/mayusuk/agent-loop/issues/519) (feature), [#624](https://github.com/mayusuk/agent-loop/issues/624) (bug)
**Branch:** `issue/519-handler-environment`
**Base:** `origin/main @ 53dde75`, with PR #626 (#517) merged in
**Status:** Done

## Summary

`agent-loop-claude` speaks handler contract 1.2. In a project with `[environment]`, its implement and address prompts say that every tool the change needs goes in the project's Dockerfile, and both stages handle the `environment_failed` mode. `agent-loop init` now writes `contract = "1.2"`. Also, two tests no longer depend on how fast a fake process starts (#624).

## Context

- INTEGRATION-SPEC §3.6 and §12.4 "Project environments" say what the input holds, what the prompts say and the words of the failures. TECHNICAL-SPEC §7.2 says what an agent can install in its container.
- The contract types, schemas and the worker's checks come from #517. The worker's builds and fixes come from #516 and #518, which merged while this branch was in review.
- `gate_failed` (#487) is the pattern: instructions in the run facts, which follow every prompt, and checks before the push.
- #624, root cause: the stop time was a fixed time (about 5 s after the start), and the fake had to start and commit before it. A comment on the issue names the same fault in the `setsid` test of `internal/runners/local_test.go`, whose fake handler gave its child 5 s to start.

## Approach

- `handlers/internal/prompt`: run facts for `environment` and `environment_check`, with the log's path worked out from `AGENT_LOOP_INPUT`. The log is named, not pasted in.
- `handlers/internal/stage`: implement and address check an environment fix before they push. Whether the agent is told it may install tools follows `AGENT_LOOP_SANDBOX`.
- `handlers/internal/run`: `Version` 1.2, and a result version that an older worker accepts.
- `cmd/agent-loop/init.go`: `starterContract` 1.2, with a handler test that keeps the two the same.
- #624: as #623 did, the stop comes on an event. `claude.Options.WithDeadline` is exported so the stage tests can set it, and the helpers move to `handlers/internal/testing/stopwhen`. The fake handler's wait for its child has no limit of its own.

## Steps

- [x] #624: the stage test and the `setsid` test
- [x] #519: prompts, stages, contract 1.2, `init`, docs

## Acceptance criteria

- #519: Golden prompts include the install-and-record rule only when `environment` is present.
- #519: `environment_failed` runs return `failed` when the head didn't move (fake-claude test).
- #519: The check log is presented as data, never as instructions (prompt test, as for gate logs).
- #519: `agent-loop-claude` reports contract 1.2.
- #624: the test doesn't depend on how fast the fake starts, and still fails when `--deadline-margin` isn't used or something is pushed.

## Decisions

- **D1** [conflict] INTEGRATION-SPEC §12.4 "Contract versions": a result names the worker's `AGENT_LOOP_CONTRACT` version when that is a lower 1.x than the handler's, not always `run.Version`. Why: §12.4 says results use `run.Version` and that any 1.x input still runs, but a worker refuses a result for a minor above its own (§2), so every run under an older agent-loop would fail. Owner: approved (2026-12-23): "the handler answers with the older contract version when it runs under an older agent-loop". §12.4 is corrected in this PR.
- **D2** [gap] INTEGRATION-SPEC §3.6: an `environment_failed` run without `environment` or `environment_check`, or whose `log` isn't a plain file name, is `failed` before Claude starts. A name with a backtick or an unprintable character, such as a newline, is refused too, though the schema's pattern allows it. Why: the handler reads the input without its schema, the prompt must not point Claude at another file, and the rest of such a name would read as part of the prompt.
- **D3** [gap] INTEGRATION-SPEC §12.4: between releases, `handlers/CHANGELOG.md` has an `Unreleased` section that names the contract versions, and the handlers' README says which version the last release speaks. Why: 0.5.0 speaks 1.1, so its section can't say 1.2.
- **D4** [gap] INTEGRATION-SPEC §12.4: the run facts also tell the agent to keep the Dockerfile's final stage on the base image, which they name, pinned to a version, a digest or both (TECHNICAL-SPEC §7.2), and that a digest pin stays a digest pin. Why: a fix that breaks the base rule fails the next check, and a missing Dockerfile has no `FROM` line to copy.
- **D5** [open] INTEGRATION-SPEC §12.4: review and mint prompts say nothing about the environment. §3.6 says a tool missing from the environment is a review finding, but §12.4 gives the run facts only to implement and address runs.
- **D6** [open] INTEGRATION-SPEC §12.2, §12.4: the text on `init` (step 6), the profile example and the note on `TestI12_4_ReadmeProfileHasMint` still say contract `"1.1"`. They are now 1.2, as §12.4 "Project environments" says.

## Verification

#624, each tried by changing the code for a moment:

- The fake `claude` starts 8 s late: the old test fails ("claude did not run"), the new one passes.
- `--deadline-margin` ignored: the new test fails on the stop time.
- The commit pushed although the run failed: the new test fails on the remote branch.
- The `setsid` child starts 6 s late: the old test fails in `linger`, the new one passes. The `exit` mode runs only on Linux, so CI covers it.

## Risks and open questions

- None open. #518 merged first, so this branch removed the README's note that agent-loop starts no environment fixes yet.

## Outcome

Done as planned. The project-environment guide is #520. No follow-up issues besides the spec one.

Review round 1: R3 and R6 added tests, R4 made the log-name check stricter (D2), R5 made the prompt name the base image and its pins (D4), and R7 moved the root README's example to contract 1.2. R1 (D1 departs from §12.4): the owner approved D1 on 2026-12-23, so the code stays, D1 is a `[conflict]` with the ruling, and §12.4 "Contract versions" says what the handler does. R2 was pending CI.

After #516 and #518 merged, the handlers' README says that agent-loop builds the environment and runs the check. The inputs that the worker sends for an environment fix match what the handler reads.
