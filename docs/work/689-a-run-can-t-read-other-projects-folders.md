# Work plan: A run can't read other projects' folders in the work area

**Issue:** [#689](https://github.com/mayusuk/agent-loop/issues/689) (feature)
**Branch:** `issue/689-a-run-can-t-read-other-projects-folders`
**Base:** `origin/main @ 1c20795` (checked before branching)
**Status:** Done

## Summary

One worker runs several projects, and a sandboxed run could read every project's clones, trees and run logs in the worker's work area. Now the sandbox settings of a local run deny the whole work area and open only the run's own paths in it.

## Context

- Owner decision on D6 of #686 (2026-12-30): block this in 0.7.0.
- TECHNICAL-SPEC §7.2 ("Reads denied") and §7.3. `internal/runners/sandbox.go` writes the settings and `internal/runners/local.go` calls it. `handlers/e2e/sandbox_test.go` has a copy of the generator, tied to it by a hash.
- The work area is `workspace.DefaultRoot()`: `repos/<key>.git`, `runs/<slug>-<id>` and `results/<run id>`, for all projects side by side. A run's tree is a `git clone --shared`, so it needs its project's clone.
- Claude Code's documentation (settings reference, `sandbox.filesystem.allowRead`): it re-opens reading for specific paths inside a region that `denyRead` blocks.

What the real sandbox does (Claude Code 2.1.358 on macOS; `@anthropic-ai/sandbox-runtime` 0.0.84 in a Linux container):

| Tried | Result |
|---|---|
| `denyRead` the work area, `allowRead` the run's own paths | Other projects' files are refused on both, also those made while the command runs. On macOS `git`, `go test`, `node`, `npm run` and Python path resolution work in the tree, on Linux `git` |
| `allowRead` the run directory, the parent of the writable `out/` | Works on macOS. On Linux `out/` becomes read-only |
| Claude's Read tool on another project's file | Refused by default ("you haven't granted it yet"). It reads the file when a `Read` rule allows it, whatever `denyRead` says |
| A `Read` deny rule for the work area, with a `!` rule for the own tree | The own tree is refused too |
| `Read` deny patterns that match every name but the run's own | The Read tool obeys them, but they join the sandbox's list, and on macOS every command then fails ("the sandbox's lists of paths are probably too long") |
| `permissions.blockReadsOutsideWorkingDirectories`, with `allowRead` for the home directories | Commands in the run's own tree fail |

## Approach

- `SandboxPaths` gets `WorkArea` and `Reads`. `Settings` adds the work area to `denyRead` and writes `allowRead`: the run's writable paths and `Reads` that are in the work area. A path that holds the work area is an error.
- `Local` gets `WorkArea`, which `NewLocal` requires. `writeSettings` passes the run's input files, and the clone that the tree's `objects/info/alternates` names, read before the handler starts.
- The worker passes `workspace.DefaultRoot()`, the root that every project's workspace uses. Nothing else changes in `cmd/agent-loop`.
- agent-loop runs no check of a project itself in the sandbox: a project's checks run as commands of the agent, under the run's settings, and the environment check runs in Docker. So the settings are the one place for the rule.
- No layout per project: the sandbox can express the rule, so nothing has to move, and work areas from 0.6.0 are covered.

## Steps

- [x] The settings and the runner, with their tests, the golden file and the handlers' copy
- [x] The live test with the real sandbox
- [x] TECHNICAL-SPEC and the guide

## Acceptance criteria

- With two projects on one worker, a sandboxed run of project A can't read B's clone, B's trees or B's run logs. Each has a test.
- The same holds for a project whose directories appear after A's run has started.
- A's run still reads and writes its own tree, its result path and its temp directory, and `git` works in its tree (status, log, diff, commit).
- The checks that agent-loop runs itself, such as `[[verify]]` commands, follow the same rule where they run in the sandbox.
- A live test, skipped unless `AGENT_LOOP_LIVE=1`, shows with the real sandbox that the read is refused.
- With one project, nothing that works today stops working.

## Decisions

- **D1** [gap] TECHNICAL-SPEC §7.2: The settings deny the whole work area and open the run's own paths in it, instead of a directory per project. Why: it covers projects that are added later, the sandbox supports it on macOS and Linux, and no existing work area has to move.
- **D2** [ambiguity] #689 "can read only its own project's files": A run can read only its own run's files and its project's clone, not its project's other trees and run logs, nor its own `run.log`. Why: nothing hands those paths to a handler, and `runs/` and `results/` don't say which project a directory belongs to.
- **D3** [gap] TECHNICAL-SPEC §7.2: The rule covers the commands that Claude runs. For Claude's own file tools agent-loop relies on Claude Code's default, which refuses them paths outside the run's directories. An owner whose own Claude Code settings allow `Read` everywhere opens other projects' files to those tools. Why: a deny rule can't have an exception, and the other ways that were tried break commands in the run's own tree (Context).
- **D4** [gap] TECHNICAL-SPEC §7.2: A tree whose borrowed clone can't be found fails the run before the handler starts, and so does a run path that holds the work area. Why: git wouldn't work in such a tree, and such a path would open every project's files.
- **D5** [open] TECHNICAL-SPEC §7.2: The per-run directories in the system's temp directory (`al-*`, with a run's tool caches) and Claude Code's own temp directory aren't in the work area, so another project's run can still read them while they exist. The issue covers the work area only.

## Verification

- `AGENT_LOOP_LIVE=1 go test -count=1 -v -run 'TestLive(SandboxHidesOtherProjects|GhVerifiesTLSInTheSandbox)' ./internal/runners`
- The same tests with the rule taken out, to see them fail.

## Risks and open questions

- On Linux a command that Claude runs can't create the result file. That was so before: the sandbox mounts only paths that exist. The handler writes the result, outside the sandbox. Before, the write was refused; now it seems to work, but the file is lost when the command ends.

## Outcome

Done as planned. The live test passes on macOS with Claude Code 2.1.358, and it fails, as do the unit tests, when the rule is taken out. On Linux the same rule was tried with `@anthropic-ai/sandbox-runtime` in a container, not with Claude Code itself. `docs/GETTING-STARTED.md` "Several projects" and TECHNICAL-SPEC §3, §7.2 and §7.3 describe the rule. The changelog has no 0.7.0 section yet, so the release adds the entry. The spec follow-up issue is #690, with D1 to D5; D5 is open for the owner. Review round 1: R1 corrected this line, which said that no follow-up issue was filed. Nothing was pushed back.
