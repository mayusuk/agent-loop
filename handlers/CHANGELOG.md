# Changelog

All notable changes to `agent-loop-claude`. Versions follow semantic versioning; each release's
git tag is the version with a leading `v`.

## 0.2.1

Released with agent-loop 0.2.1. No changes to the handlers beyond the version: the release
publishes the base image `ghcr.io/mayusuk/agent-loop-base:0.2.1`, which ships `agent-loop-claude`
for Docker stages (0.2.0's image was not published, agent-loop #451).

Contract versions: 1.0

## 0.2.0

For agent-loop v0.2, released with it from the agent-loop repository (one `v*` tag releases both,
PRODUCT-SPEC D34). The handlers moved here from `mayusuk/agent-loop-handlers`, which is archived.

Contract versions: 1.0

### Added

- Docker stages: `agent-loop-claude` runs in a container from the base image
  `ghcr.io/mayusuk/agent-loop-base:<version>`, which ships it with Claude Code, git and the GitHub
  CLI. In a docker stage it runs without `AGENT_LOOP_CLAUDE_SETTINGS`, since the container is the
  sandbox.
- AI provider limits: when Claude Code reports a rate or usage limit, the stage returns `failed`
  with `retry_at`, so agent-loop waits for the limit to reset instead of retrying at once.
- `agent-loop-claude init [--check]`: the repository setup hook that `agent-loop init` runs. It
  has no setup to do in this release.
- Release-gate coverage: every release's minor or major tag is checked by real delivery of three
  issues with real Claude, under the local and Docker runners.

### Not in this release

- `agent-loop-claude mint` still returns `failed` ("mint is not supported in this release").

## 0.1.0

The first release, for agent-loop v0.1 (INTEGRATION-SPEC §12.4, PRODUCT-SPEC D38).

Contract versions: 1.0

### Added

- `agent-loop-claude implement`: implements a work item with Claude Code headless, pushes the
  branch and returns the change's title and body.
- `agent-loop-claude review`: reviews a change and returns findings and rulings, without pushing.
- `agent-loop-claude address`: answers review findings and owner comments and pushes fixes
  (`findings` and `manual` modes), or merges the base into the branch (`base_update` mode).
- `agent-loop-claude mint`: a stub that always returns `failed`; minting comes with agent-loop v0.2.
- `agent-loop-claude version [--json]`: prints the release and the supported contract versions.
- Built-in stage prompts, project overrides in `.agent-loop/prompts/<stage>.md` read from the base
  branch, and `--skill <name>` to run a Claude Code skill in result-only mode.
- The agent draft format (`docs/agent-draft.md`), turned into a valid `result.json`; every problem
  becomes a `failed` result.
- Claude Code runs in its sandbox with the settings in `AGENT_LOOP_CLAUDE_SETTINGS`;
  `--unsandboxed` only for `runner = "local-unsandboxed"`.
- A live smoke test (`AGENT_LOOP_LIVE=1`) against a local bare repository.

### Known issues

- [#43](https://github.com/mayusuk/agent-loop-handlers/issues/43): in the live smoke test
  (`AGENT_LOOP_LIVE=1`) the fake `gh` writes its `calls.log` outside the sandbox's allowed write
  paths. The write is denied but the fake `gh` still serves the item and the change, so the log of
  gh calls is empty until #43 is fixed. This affects only the test, not the handler.
