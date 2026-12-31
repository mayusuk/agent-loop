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
| The same patterns with `--disallowedTools` | What Claude Code itself reads follows them, also when the owner allows `Read`, and the sandbox's list stays as it was |
| The owner's own settings, loaded as a run loads them, with `allowRead` for the work area or a path in it | Other projects' files are readable (review R2) |
| The same with `allowRead` for `/` or a directory above the work area | The work area stays closed, and so does the run's own tree: every command fails |
| The same with `filesystem.disabled` | Everything is readable |
| The run's `allowRead` list also as `--managed-settings`, with `allowManagedReadPathsOnly`, and `disabled: false` in `--settings` | Other projects' files are refused and the run's own work with each of these owner settings, and the owner's hook still runs |
| `permissions.blockReadsOutsideWorkingDirectories`, with `allowRead` for the home directories | Commands in the run's own tree fail |

Ways to use only some of the repository's own Claude Code files in a run (2.1.358):

| Candidate | Result |
|---|---|
| `--setting-sources user` | The repository's CLAUDE.md, rules, skills, agents, commands and deny rules are gone too |
| `--bare` | The same, and the owner's CLAUDE.md, hooks and sign-in are gone |
| `disableAllHooks`, `allowManagedHooksOnly`, `strictPluginOnlyCustomization` | The owner's hooks stop too |
| Changing the files in the tree before the run | Everything else keeps working (D8) |

## Approach

- `SandboxPaths` gets `WorkArea` and `Reads`. `Settings` adds the work area to `denyRead` and writes `allowRead`: the run's writable paths and `Reads` that are in the work area. A path that holds the work area is an error.
- `Local` gets `WorkArea`, which `NewLocal` requires. `writeSettings` passes the run's input files, and the clone that the tree's `objects/info/alternates` names, read before the handler starts.
- `agent-loop-claude` passes the settings' `allowRead` list to `claude` a second time, as managed settings that allow no other (`ReadLock`). The settings say `disabled: false`.
- Before it starts Claude in the sandbox, `agent-loop-claude` leaves only the repository's Claude Code files that a run uses (`ProjectFiles`), and it passes `Read` deny rules for the rest of the work area (`HiddenPaths`). Its git ignores the tree's own config for monitors and hooks. The docker runner puts the tree's git config back after a run (`keepGitDir`).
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
- **D3** [gap] TECHNICAL-SPEC §7.2: The rule covers the commands that Claude runs in the sandbox, whatever reads the owner's own Claude Code settings allow to commands (D6, D7), and what Claude Code itself reads, such as its file tools and CLAUDE.md files (D10). It doesn't cover what the owner's settings run outside the sandbox: commands that they exclude from it and allow, hooks and MCP servers. For an owner who allows the Skill tool, every excluded command counts as allowed. On Linux it doesn't hold either when the owner's settings let commands write the work area itself, or a directory in it: the sandbox mounts that over the denied directory. Why: those run with the owner's access because the owner set them up.
- **D4** [gap] TECHNICAL-SPEC §7.2: A tree whose borrowed clone can't be found fails the run before the handler starts, and so does a run path that holds the work area. Why: git wouldn't work in such a tree, and such a path would open every project's files.
- **D5** [open] TECHNICAL-SPEC §7.2: The per-run directories in the system's temp directory (`al-*`, with a run's tool caches) and Claude Code's own temp directory aren't in the work area, so another project's run can still read them while they exist. The issue covers the work area only.
- **D6** [gap] TECHNICAL-SPEC §7.2: `agent-loop-claude` passes the run's `allowRead` list as managed settings with `allowManagedReadPathsOnly`, so the owner's own `allowRead` entries have no effect in a local run. Their `denyRead` entries and every other setting still apply. It needs Claude Code 2.1.126 or later; an older one that doesn't know the flag fails the run. Where an administrator deploys managed settings, Claude Code ignores these ones unless told to merge them, and the owner's entries count again. Why: those entries can open other projects' files or close the run's own tree, and the alternative, not loading the owner's settings, would take away their sign-in helper, model and hooks. `--managed-settings` isn't in Claude Code's CLI reference; it is what the Agent SDK's documented `managedSettings` option uses.
- **D7** [gap] TECHNICAL-SPEC §7.2: The settings write out `sandbox.filesystem.disabled: false`. Why: an owner who turned file isolation off in their own settings would turn off the run's read and write rules, which §7.2 requires.
- **D8** [gap] TECHNICAL-SPEC §7.2: A sandboxed run uses only these of the repository's own Claude Code files: CLAUDE.md, rules, agents, the skills and commands without hooks, and the listed keys of its settings files. Hooks, helper commands, `env`, plugins, `.mcp.json` and links out of the repository are left out. `agent-loop-claude` changes the files in the run's tree, hidden from git. Why: what runs with the owner's access is then the owner's choice alone, in their own settings. The cost: a project's own hooks, `env`, helpers, plugins and MCP servers don't work in a local run; the owner accepted it (2026-12-30). The settings keys that stay are listed, so a new key is out until someone has looked at it. Git can't merge a base branch that changed a settings file which still has other keys; the sandbox refused that write before, too.
- **D9** [gap] TECHNICAL-SPEC §7.2: Git outside the sandbox ignores the tree's own config. The handler's git uses no file system monitors and hooks and doesn't look into submodules, and the docker runner puts the tree's git config back before the worker uses the tree. A docker run that replaced its `.git` fails. Why: agent-loop's own git then works the same in every tree.
- **D10** [gap] TECHNICAL-SPEC §7.2: What Claude Code itself reads is denied the rest of the work area by name, with `--disallowedTools`. Why: the rule is then the same for commands and for Claude's own reads, whatever the owner's settings allow. This replaces the default refusal that D3 relied on.

## Verification

- Needs `claude` on PATH, and for the second test a signed-in one: `AGENT_LOOP_LIVE=1 go test -count=1 -v -run 'TestLive(SandboxHidesOtherProjects|RunUsesOnlySomeRepositoryFiles|GhVerifiesTLSInTheSandbox)|TestIssue689_LiveDocker' ./internal/runners`
- The same tests with the rule taken out, to see them fail.

## Risks and open questions

- On Linux a command that Claude runs can't create the result file. That was so before: the sandbox mounts only paths that exist. The handler writes the result, outside the sandbox. Before, the write was refused; now it seems to work, but the file is lost when the command ends.

## Outcome

Done as planned. The live test runs the real `agent-loop-claude` and Claude Code (2.1.358, macOS) with temporary owner settings and a scripted API, so it needs no account. It passes, and it fails, as do the unit tests, when the rule is taken out. On Linux the same rule was first tried with `@anthropic-ai/sandbox-runtime` in a container, and later with Claude Code itself. `docs/GETTING-STARTED.md` "Several projects" and TECHNICAL-SPEC §3, §7.2 and §7.3 describe the rule. The changelog has no 0.7.0 section yet, so the release adds the entry. The spec follow-up issue is #690, with D1 to D10; D5 is open for the owner. Review round 1: R1 corrected this line, which said that no follow-up issue was filed. Nothing was pushed back. Round 2: R2 was real, and broader settings also broke the run (Context). It led to D6, D7, a corrected D3 and the new live test. The managed settings weren't tried on a machine with an administrator's settings, which the documentation describes. After round 2, D8 to D10 and a new D3 were added on the owner's decision (2026-12-30), with the live test `TestLiveRunUsesOnlySomeRepositoryFiles`, which fails when D8, the handler's part of D9 or D10 is taken out, and a live Docker test. The work area tests also ran on Linux, with Claude Code 2.1.358 in a container: they pass, but for the two owner settings that D3 names.
