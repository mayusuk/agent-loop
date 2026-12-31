# agent-loop-claude: the starter handlers

Official starter handlers for [agent-loop](https://github.com/mayusuk/agent-loop)
(agent-loop PRODUCT-SPEC D38, INTEGRATION-SPEC §12.4).

agent-loop's core ships no stage handlers (D34). `handlers/` provides one program,
`agent-loop-claude`, with one subcommand per stage. Each subcommand runs Claude Code headless
in the run's workspace with a stage prompt, and turns the agent's output into a `result.json`
that meets the handler contract (INTEGRATION-SPEC §3–§5). A project can use, fork or ignore
these handlers: they meet the stage contracts like any other handler.

```toml
[stages.implement]
command  = ["agent-loop-claude", "implement"]
contract = "1.2"

[stages.review]
command  = ["agent-loop-claude", "review"]
contract = "1.2"
```

Release: **0.6.0** (see [CHANGELOG.md](CHANGELOG.md)), which speaks contract
version 1.2. It ships with agent-loop 0.6.0 and covers every stage: `implement`, `review`, `address`
and `mint`. This page is for contract version **1.2**. With 0.5.0 of either program, write `contract = "1.1"` in the profiles on this page.

## Install

You need Claude Code (`claude`) installed and logged in. Install `agent-loop-claude` with Homebrew,
on macOS or Linux:

```sh
brew install mayusuk/tap/agent-loop-claude
agent-loop-claude version
```

Homebrew puts it on your `PATH`. It must be on the `PATH` of the agent-loop worker, since
`agent-loop project validate` and the runner look the command up there. `brew upgrade
agent-loop-claude` installs a newer release. `version` prints:

```text
agent-loop-claude 0.6.0
contract versions: 1.2
```

`agent-loop-claude version --json` prints `{"version":"0.6.0","contracts":["1.2"]}`.

To build from source instead, with Go 1.25:

```sh
git clone https://github.com/mayusuk/agent-loop.git
cd agent-loop
go install ./handlers/cmd/agent-loop-claude
```

`go install` puts the binary in `$(go env GOPATH)/bin`, usually `~/go/bin`, which must then be on
the worker's `PATH`. A build from a commit between releases reports the last release.

## Profile

Point each stage of your agent-loop profile (`agent-loop.toml`) at a subcommand. agent-loop
requires `implement`, `review` and `address`; `mint` is optional, for `agent-loop mint`:

```toml
[stages.implement]
command      = ["agent-loop-claude", "implement"]
contract     = "1.2"
capabilities = ["agent"]
runner       = "local"
time_limit   = "2h"

[stages.review]
command      = ["agent-loop-claude", "review"]
contract     = "1.2"
capabilities = ["agent"]
runner       = "local"
time_limit   = "2h"

[stages.address]
command      = ["agent-loop-claude", "address"]
contract     = "1.2"
capabilities = ["agent"]
runner       = "local"
time_limit   = "2h"

[stages.mint]
command      = ["agent-loop-claude", "mint"]
contract     = "1.2"
capabilities = ["agent"]
runner       = "local"
time_limit   = "2h"
```

Only `command` and `contract` are required (INTEGRATION-SPEC §12.4). `capabilities`, `runner` and
`time_limit` show agent-loop's defaults (TECHNICAL-SPEC §7.1); leave them out to get the same.
Declare `contract = "1.2"`, as `agent-loop init` does. What a lower version leaves out:

- **1.2** adds project environments: the `environment` input, and the `environment_failed` mode of
  `implement` and `address` ([below](#project-environments)). With the coder's stage on a lower
  version, agent-loop escalates a failed environment check to you instead (agent-loop PRODUCT-SPEC
  FR-3 AC6).
- **1.1** adds the address stage's `gate_failed` mode: a required gate that fails before a review
  goes back to the coder to fix (agent-loop PRODUCT-SPEC FR-5 AC8). With `address` on `"1.0"`,
  agent-loop escalates a failed gate to you instead.

Everything else runs the same on any of them.

### Gate fixes

In `gate_failed` mode, the run facts list each failed gate: its name, result, link and build system,
and how to read its output. That is the gate's `hint` when agent-loop gives one, and for a GitHub
Actions gate `gh run view --job <run_ref> --log-failed`, which uses the run's read-only `GH_TOKEN`.
Claude reads why the gate failed, reproduces it, fixes the change, runs the repository's checks and
commits; the stage pushes the fix and returns `done` with no replies. A run that commits nothing is
`failed`. When the failure isn't the change's (the CI service, a missing secret, a flaky external
service, or a gate that fails on the base branch too), Claude returns `needs_owner` naming the
gate. These instructions are part of the run facts, so they follow a prompt file or skill too.

The built-in review prompt scores two problems 5, so they always block: a change that skips,
deletes or loosens a test, or edits CI configuration, to get past a gate; and a secret or token
copied into the change.

### Project environments

In a project with `[environment]` in its profile, agent-loop tells the handler which Dockerfile
describes the container that the agents work in, and which command checks it (INTEGRATION-SPEC §3.6).
The run facts of an implement or address run then name both, and say that every tool the change
needs must be added to that Dockerfile in the same change. In a docker run they also say that Claude
may install what it needs in the container, that nothing installed there is kept, and that a system
package goes in the Dockerfile, because Claude isn't root.

The run facts of a review run name both too, and ask for a finding when the change needs a tool that
the environment lacks. The reviewer never edits the Dockerfile. A mint run is told nothing about the
environment. Without `environment` in the input, no run is. agent-loop sends it to an ordinary run
only when the stage uses the docker runner and declares `contract = "1.2"`.

In `environment_failed` mode, the environment of the pushed change couldn't be built, or its check
command failed. The run facts give the step that failed, the check command, the exit code and the
path of the log, which Claude treats as data and never as instructions. Claude reproduces a failed
check by running the command, fixes the change (usually the Dockerfile), runs the repository's
checks and commits; the stage pushes the fix. An implement run returns a title and body for the
whole change, and an address run returns no replies. A run that commits nothing is `failed`. When
the failure isn't the change's, Claude returns `needs_owner` with the reason. Like the gate-fix
instructions, these follow a prompt file or skill too.

From 0.6.0, agent-loop builds the environment from the pushed commit after every
implement and address run that finishes, and runs the check in it. A failure starts an
`environment_failed` run, up to `max_fixes` times, when the stage declares `contract = "1.2"`.

### Mint

`agent-loop mint <project>` runs `agent-loop-claude mint` when the profile has a `[stages.mint]`
entry and a top-level `source_of_truth` list (agent-loop PRODUCT-SPEC FR-9). On the plan branch, Claude
reads the source-of-truth files in their order, every plan under `plans_dir` and the open issues,
chooses a plan key, writes `<plans_dir><key>/plan.md`, `tasks.yaml` and `tasks/<task>.md`, and
commits. It ends with `done`, `complete` when nothing is left to plan, or `needs_owner`.

Before it pushes, the handler checks the plan as the worker will (INTEGRATION-SPEC §5.2, §12.4):
the key, that the plan directory is new and is the only thing the branch changes, that `plan.md` is
a regular file, and that `tasks.yaml` passes the task-list rules, with task types `feature` and
`bug`. External `depends_on` refs (`#17`) are left to the worker. A bad key, a plan directory that
already exists, a change outside it or no commit is `failed` at once. A problem in the plan files gets one fix pass: Claude runs once
more in the same workspace with the list of problems. If the plan is still invalid, the run is
`failed` with the first problem, and nothing is pushed. Otherwise the handler pushes the plan branch
and returns `done`, and agent-loop opens the plan proposal.

`agent-loop init` runs each handler program's optional setup hook, `<program> init --check` and,
after asking, `<program> init` (INTEGRATION-SPEC §3.5). This release has no repository setup yet:
`agent-loop-claude init` and `init --check` print `agent-loop-claude: no repository setup in this
release` and exit 64, which `agent-loop init` reports as "no setup".

### Sandbox

With `runner = "local"`, agent-loop writes Claude Code sandbox settings for each run and passes
their path in `AGENT_LOOP_CLAUDE_SETTINGS`. `agent-loop-claude` hands them to `claude` with
`--settings`, runs it with `--permission-mode acceptEdits`, and never with
`--dangerously-skip-permissions` (plan D12, TECHNICAL-SPEC §7.2). It refuses to start, with a `failed`
result, when the settings are missing (`no sandbox settings: AGENT_LOOP_CLAUDE_SETTINGS is not
set`), don't set both `sandbox.enabled` and `sandbox.failIfUnavailable` to true (`sandbox
settings <path>: sandbox.enabled is not true`, or the same for `sandbox.failIfUnavailable`), or
don't set `sandbox.allowUnsandboxedCommands` to false (`sandbox settings <path>:
sandbox.allowUnsandboxedCommands is not false`), so Claude can't run a command outside the sandbox.

Your own Claude Code settings are loaded too, so your sign-in, model and hooks work. Only your
`sandbox.filesystem.allowRead` entries are left out: when the run's settings have such a list,
`agent-loop-claude` also passes it to `claude` with `--managed-settings` and
`allowManagedReadPathsOnly`, so that yours can't open the files of agent-loop's other projects. This
needs Claude Code 2.1.126 or later. It also passes `--disallowedTools` with `Read` rules for the other
directories in agent-loop's work area, because what Claude Code itself reads follows permission rules,
not the sandbox. TECHNICAL-SPEC §7.2 "The work area" says what this doesn't cover.

A sandboxed run uses only some of the repository's own Claude Code files. Before it starts `claude`,
`agent-loop-claude` changes them in the run's tree:

- `.claude/settings.json` and `.claude/settings.local.json` keep their `deny` and `ask` permission
  rules, the model and a few other keys (TECHNICAL-SPEC §7.2 lists them). Hooks, `env`, helper commands, plugins and everything else
  are left out.
- `.mcp.json`, skills and commands that declare hooks, and links in `.claude` that lead out of the
  repository are removed.
- A linked skill or command becomes a copy.

CLAUDE.md, rules, agents and the other skills work as before. The run log has a line for each file that
was changed (`".claude/settings.json": these settings are not used: "hooks"`). Git doesn't show or commit
the changes. With `--unsandboxed`, and in the docker runner's container, the files are used as they are.

To run without the sandbox, set `runner = "local-unsandboxed"` and add `--unsandboxed` to the
command. Claude then has your full user access: your files, any network address and agent-loop's
local API socket. `agent-loop project validate` warns about it.

With `runner = "docker"`, the run's container is the sandbox: it has no network but loopback and
reaches only the egress allowlist, through a proxy. agent-loop then passes no settings and sets
`AGENT_LOOP_SANDBOX=docker` instead (INTEGRATION-SPEC §3.1), and `agent-loop-claude` runs `claude`
with `--dangerously-skip-permissions` and no `--settings`, which TECHNICAL-SPEC §7.2 allows only
there. It logs `running claude with --dangerously-skip-permissions: the docker runner's container is
the sandbox (AGENT_LOOP_SANDBOX=docker)`, and `--unsandboxed` changes nothing. Since the variable
could be set by hand, it first checks, as far as it can, that it really runs in the docker runner's
container: on Linux, with Docker's `/.dockerenv`, and with no network interface but loopback up or
with an address. Otherwise the run is `failed` (`AGENT_LOOP_SANDBOX=docker, but this is not the
docker runner's container: <reason>`). It is also `failed` when `AGENT_LOOP_CLAUDE_SETTINGS` is set
too, or for any other value of `AGENT_LOOP_SANDBOX`.

### Flags

Every stage subcommand takes the same flags, after the subcommand name in `command`:

| Flag | Meaning |
|---|---|
| `--skill <name>` | Run the named Claude Code skill instead of the stage prompt (see below) |
| `--claude <path>` | The `claude` binary to run |
| `--deadline-margin <duration>` | Stop `claude` this long before the run's deadline, so a result is still written. A Go duration; default `2m` |
| `--unsandboxed` | Allow running `claude` when `AGENT_LOOP_CLAUDE_SETTINGS` is not set. If it is set, the settings are still checked and passed. Only for `runner = "local-unsandboxed"` |

### Agent flags

To choose a stage's model, effort and similar `claude` options, add them to its `command` after
`--`. They go to `claude` in order, before the handler's own arguments and the prompt, under the
local and docker runners alike (agent-loop TECHNICAL-SPEC §7.2):

```toml
[stages.implement]
command  = ["agent-loop-claude", "implement", "--", "--model", "opus", "--effort", "high"]
contract = "1.2"

[stages.address]
command  = ["agent-loop-claude", "address", "--skill", "address-pr", "--", "--model", "sonnet"]
contract = "1.2"
```

Only these flags are allowed, each with a value, as `--flag value` or `--flag=value`, and each at
most once: `--model`, `--fallback-model`, `--effort` and `--append-system-prompt`. Write a value
that starts with `-` as `--flag=value`. Any other argument after `--`, including every flag that
sets permissions, settings, tools, directories, MCP servers, plugins, sessions or the output
format, fails the run before `claude` starts, naming it, so a profile edit can't weaken the
sandbox. The run log records the flags used (`agent flags: ["--model" "opus" ...]`). There is no
profile-wide default: each stage's command carries its own flags.

`agent-loop project validate` (and so `agent-loop init`) checks each stage's arguments before any
run with `agent-loop-claude check-args <stage> <args...>`, which parses them as the run would and
exits 1 with the reason on stderr for one it would refuse (agent-loop INTEGRATION-SPEC §3.5). It
checks the handler's own flags too, such as a `--skill` name or a `--deadline-margin` that isn't a
duration. A refusal is the error `stage_args_refused`; a check that can't start or runs past its
time limit is only the warning `stage_args_unchecked`.

`check-args` runs only for a stage that passes arguments after the handler's own subcommand: its
command is `<program> <stage> <args...>`, where `<stage>` is that stage's own name. So
`["agent-loop-claude", "implement", "--", "--model", "opus"]` is checked (as
`agent-loop-claude check-args implement -- --model opus`), and
`["agent-loop-claude", "implement"]` is not, nor is a program of your own such as
`["sh", "-c", "..."]` or `["python3", "handler.py"]`, which isn't asked about a subcommand it may
not have. Stages with `runner = "docker"` aren't checked either, because their program is in the
image. In every case the run itself still refuses a flag outside the allow list.

## Prompts

Each stage has a built-in prompt (`internal/prompt/builtin/`). A project can replace it in two
ways (INTEGRATION-SPEC §12.4):

- **A prompt file.** Add `.agent-loop/prompts/<stage>.md` (`implement.md`, `review.md`,
  `address.md` or `mint.md`) to your repository. It is read from the base branch (`origin/<base>`) at the start
  of the run, never from the working branch, so a change under review cannot rewrite its own
  prompt. It must be a regular file of at most 64 KiB.
- **A skill.** Add `--skill <name>` to the command, for example
  `command = ["agent-loop-claude", "implement", "--skill", "work-issue"]`. The agent is told to run
  that skill in result-only mode: it writes the draft and never posts to GitHub or pushes itself.
  `--skill` wins over a prompt file, and the run log says so.

Whatever the source, every prompt is followed by the same rules, the run's facts and the draft
format for the stage. The run log names the prompt used (`prompt: built-in implement prompt`, `prompt:
.agent-loop/prompts/implement.md from origin/main`, `prompt: skill work-issue`).

The agent ends by writing a **draft**, one JSON file that the handler turns into `result.json`.
Its format is in [docs/agent-draft.md](docs/agent-draft.md). A prompt file or skill must write
that format.

## Environment

agent-loop's worker sets these for each run (INTEGRATION-SPEC §3.1): `AGENT_LOOP_INPUT`,
`AGENT_LOOP_RESULT`, `AGENT_LOOP_OUT` and `AGENT_LOOP_CONTRACT`. `agent-loop-claude` also reads:

| Variable | Meaning |
|---|---|
| `AGENT_LOOP_CLAUDE_SETTINGS` | Path of the Claude Code settings file for the run. Set by agent-loop's `local` runner. Required unless `--unsandboxed` is given |
| `AGENT_LOOP_CLAUDE_BIN` | The `claude` binary to run when `--claude` is not given. Otherwise `claude` on `PATH` (plan D13) |
| `AGENT_LOOP_CLAUDE_ACCOUNT` | The Claude account's name, for the scope of a usage limit: `claude:<account>`. Otherwise `claude:default` |

When Claude Code stops at its usage or rate limit and says when the limit resets, the stage writes
`failed` with `retry_at` (the reset time) and `scope`, and agent-loop waits until then without using
an attempt (INTEGRATION-SPEC §5.1). A limit with no reset time is a plain `failed`.

## Contract versions

The handlers support contract **1.2** (INTEGRATION-SPEC §2), as `version` reports. They
run when the worker's `AGENT_LOOP_CONTRACT` is any 1.x, since they ignore the fields a later minor
adds, and write `failed` for any other major. A result names contract 1.2, or the worker's own version
when that is 1.0 or 1.1, because a worker rejects a result for a later minor than its own.
Releases follow the contract's major version: a contract 2.x needs a new major release of `agent-loop-claude`.

## Releasing

`agent-loop-claude` is released with agent-loop: one `vX.Y.Z` tag on this repository releases both
programs at the same version (agent-loop TECHNICAL-SPEC §15, work plan #179 D1). The owner cuts
a release; nothing here pushes tags. For a release `X.Y.Z`:

1. Set `Release` in `handlers/cmd/agent-loop-claude/main.go` to `X.Y.Z`, and add its `## X.Y.Z`
   section to `handlers/CHANGELOG.md` as well as to the root `CHANGELOG.md`, in a PR.
   `TestI12_4_` tests check that the CHANGELOG and this README name the same release and contract
   versions.
2. After the PR merges, tag the merge commit and push the tag, as agent-loop's release does.

Pushing the tag runs `.github/workflows/release.yml`. It runs the tests, then
`scripts/release-notes.sh vX.Y.Z`, which prints both CHANGELOG sections and fails if `Release`
isn't `X.Y.Z` or either section is missing or empty, so a mismatched tag publishes nothing. Then
GoReleaser (`.goreleaser.yaml`, v2.20.3) builds both programs for macOS and Linux (arm64 and
amd64) with `main.version` set to `X.Y.Z`, publishes one GitHub release with both programs'
archives, and commits `Formula/agent-loop.rb` and `Formula/agent-loop-claude.rb` to
[mayusuk/homebrew-tap](https://github.com/mayusuk/homebrew-tap).

Check the release config locally, from the repository root, without publishing:

```sh
go run github.com/goreleaser/goreleaser/v2@v2.20.3 check   # reports the deprecated brews section
go run github.com/goreleaser/goreleaser/v2@v2.20.3 release --snapshot --clean
./dist/agent-loop-claude_darwin_arm64_v8.0/agent-loop-claude version
```

`check` exits non-zero only because GoReleaser marks the `brews` (formula) section deprecated, as
in agent-loop (work plan #58 D5).

## Specs

agent-loop's specs, in `specs/` at the repository root, are the source of truth, and they win
over anything in `handlers/`. The sections these handlers implement are INTEGRATION-SPEC §2–§5,
§12.1, §12.4 and §13, PRODUCT-SPEC FR-18, and TECHNICAL-SPEC T7 and §7.1–§7.3.

## Development

The handlers were the `mayusuk/agent-loop-handlers` repository until they moved here, with their
history, as `handlers/` (agent-loop #179); that repository is archived. They are packages of the
agent-loop module, `github.com/mayusuk/agent-loop/handlers/...`, and import only
`github.com/mayusuk/agent-loop/contract` from it, for the contract types, schemas and
`ValidateResult`. Nothing else in the module imports them. `handlers/imports_test.go` enforces
both (D34). The repository's checks cover them; from the root:

```sh
go test -race -count=1 ./handlers/...
```

Tests use a fake `claude` binary, so they need no API key and no network.
Work is planned and tracked in agent-loop with the plan-work / work-issue workflow (the root
`.wf.toml`).

### Live smoke test

`e2e/live_test.go` runs `implement`, then `review` on the pushed head, then `address` on the
findings, with the real Claude Code. It builds `agent-loop-claude`, seeds a small Go module in a
bare local remote, and plays the worker: a fresh clone per stage, `input.json` written as the
worker writes it, and each `result.json` checked with `contract.ValidateResult`. Every stage must
end `done`, and each pushed head must be on the bare remote. It never calls GitHub: a fake `gh` on
`PATH` serves the item and the change, and refuses every other call. The agent gets none of your
GitHub credentials: no `GH_*`/`GITHUB_*` tokens, no real `gh` on its `PATH`, a fresh `HOME` that
links only `~/.claude`, `~/.claude.json` and (on macOS) `~/Library/Keychains` for claude's login,
no ssh agent, and a git that speaks only to local paths.

It is skipped unless `AGENT_LOOP_LIVE=1`, so CI and the normal checks never run it. To run it, have
`claude` installed and logged in, then:

```sh
AGENT_LOOP_LIVE=1 go test -count=1 -timeout 90m -run TestPlanT9_LiveSmoke -v ./e2e/
```

It spends real Claude usage (three headless sessions). Each stage gets a 20-minute deadline.

- `AGENT_LOOP_CLAUDE_BIN`: the `claude` binary to use; otherwise `claude` on `PATH`.
- By default claude runs in Claude Code's sandbox, with the settings TECHNICAL-SPEC §7.2 gives the
  `local` runner, written for each stage to `run-<stage>/claude-settings.json`: the sandbox on and
  required, no command outside it, writes only to the stage's workspace, out directory, result and
  temp directory, reads of `~/.netrc`, `~/.ssh`, `~/.config/gh`, `~/Library/Keychains` and the
  other credential stores denied, and network access only to the Anthropic API and the package
  registries (no GitHub host, no loopback). `AGENT_LOOP_CLAUDE_SETTINGS=<file>` uses your own
  settings file instead; it then is your job to make it as strict.
  The settings generator in `e2e/sandbox_test.go` is a copy of agent-loop's
  `internal/runners/sandbox.go`; `TestT7_2_SandboxCopyInStep` fails when an agent-loop bump changes
  that file, so update the copy and its pinned checksum together.
- `AGENT_LOOP_LIVE_UNSANDBOXED=1` passes `--unsandboxed` instead, for a machine without the
  sandbox. Claude then has your full user access.

With `-v` the test logs each stage's time and, at the end, the `gh` calls the agent made (the fake
`gh` logs them to `run-<stage>/tmp/gh-calls.log`, inside the stage's sandbox). A failing
stage prints the end of its run log.

`TestPlanT9_HarnessDryRun` runs the same flow with the fake `claude` in every `go test`, so the
harness itself stays tested.

`TestPlanT5_LiveMint` is the mint case, with the same switches: a bare remote holding two tiny specs
and an empty `plans/`, one `agent-loop-claude mint` run (one headless session, two if the plan
needs the fix pass), and checks that the result is `done`, its head is on the remote, and the plan
branch holds exactly one plan directory whose `tasks.yaml` passes `tasklist.ValidateTasks`. The fake
`gh` answers `gh issue list` with no issues. `TestPlanT5_MintDryRun` is its dry run.

```sh
AGENT_LOOP_LIVE=1 go test -count=1 -timeout 30m -run TestPlanT5_LiveMint -v ./e2e/
```
