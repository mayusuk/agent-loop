<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/assets/loop-dark.svg">
  <img src="docs/assets/loop-light.svg" width="100%" alt="agent-loop drawn as a transit map: ready, implement, checks, review, merge, with a loop from review through address back to checks, and a branch line to you.">
</picture>

[![CI](https://github.com/mayusuk/agent-loop/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/mayusuk/agent-loop/actions/workflows/ci.yml?query=branch%3Amain)
[![Release](https://img.shields.io/github/v/release/mayusuk/agent-loop)](https://github.com/mayusuk/agent-loop/releases/latest)

agent-loop is a service you run on your own machine. It takes GitHub issues you've labelled `ready` and carries each one to a merged pull request. One coding agent writes the change and a different one reviews it. They go round until nothing blocks the merge and your checks are green. When the loop can't decide something, it stops and asks you.

**[Get started](docs/GETTING-STARTED.md)** · [Install](docs/GETTING-STARTED.md#2-install) · [Set up a project](docs/GETTING-STARTED.md#3-set-up-your-project) · [Troubleshooting](docs/GETTING-STARTED.md#9-troubleshooting) · [Changelog](CHANGELOG.md)

## The life of issue #42

You write an issue, add the label `ready`, and go to lunch. Here's the trip it takes while you're out.

| Stop | What happens |
|---|---|
| **ready** | The loop claims #42 and swaps `ready` for `in-progress`. |
| **implement** | The coder agent reads the issue, writes the change in a fresh workspace and pushes a branch. A pull request opens. |
| **checks** | No agent runs while your CI does. If a required check fails, the coder reads the failure and fixes it before a reviewer sees the code. |
| **review** | A second agent, with its own GitHub identity and no memory of writing the code, scores every finding from 1 to 5. |
| **address** | The coder answers each finding with a fix or a reason, and the reviewer decides whether that settles it. Back to **checks**. |
| **merge** | Nothing blocks, the checks pass on that exact commit, and the branch is up to date with its base. Merged. |

If a serious finding is still open after three review rounds, #42 takes the branch line to **you**: it gets the label `needs-owner` and a comment saying what's needed. Answer, remove the label, and it's moving again. Minor leftovers are filed as a follow-up issue instead of holding up the merge.

You can board at any stop. Leave a review comment on the pull request and it won't merge until that comment is dealt with.

## Where people ride it

| You have | The loop gives you |
|---|---|
| **A backlog of small, clear issues** | Label them `ready`. Bugs go first, then features, and an issue waits for the ones that block it. |
| **Specs, but no issues yet** | `agent-loop mint` has an agent propose the next plan as a pull request. Merge it, and it becomes `ready` issues with their dependencies linked. |
| **No time to review what agents write** | Every change the loop writes gets an independent review, with scored findings you can read on the pull request. |
| **A usage limit that runs out mid-afternoon** | When Claude Code reports when its limit resets, work waits until then and carries on by itself. |
| **Your own prompts, skills or agents** | Swap the prompt, the model or the whole agent, [one stage at a time](#bring-your-own-agent). |
| **A project with its own toolchain** | Run stages [in a container](docs/GETTING-STARTED.md#run-stages-in-a-container-v02) built from your Dockerfile, which agent-loop builds and checks. |

It's the wrong line if your issues are still open questions, if the repository has no tests to act as checks, or if the work is mostly in `.github/workflows/`, which the coder isn't allowed to change.

## Get on board

You need macOS or Linux, Docker, the [GitHub CLI](https://cli.github.com) and [Claude Code](https://code.claude.com/docs), and admin rights on a GitHub repository with at least one required check. Linux needs two more packages; the guide has [the full list](docs/GETTING-STARTED.md#1-what-you-need).

**1. Install**

```bash
brew install mayusuk/tap/agent-loop mayusuk/tap/agent-loop-claude
agent-loop sign                      # macOS only; repeat after every upgrade
agent-loop server init               # writes the config, starts Temporal in Docker
```

**2. Set up your repository.** `init` asks before each change it makes on GitHub.

```bash
cd ~/code/my-project
agent-loop init
git add .agent-loop.toml && git commit -m "Add agent-loop profile" && git push
agent-loop run --dry-run my-project  # shows what it would do, changes nothing
```

**3. Start the loop,** with each command in its own terminal.

```bash
agent-loop server start
agent-loop worker --capabilities agent
```

Label a small, well-described issue `ready` and `feature` (or `bug`), then watch it travel with `agent-loop board`.

The **[getting started guide](docs/GETTING-STARTED.md)** walks through every step and takes a repository to its first merged pull request in about 30 minutes. It also covers [what to do when the loop needs you](docs/GETTING-STARTED.md#6-when-it-needs-you), [changing settings](docs/GETTING-STARTED.md#changing-the-profile) and [upgrading](docs/GETTING-STARTED.md#8-upgrading).

## Rules no setting can turn off

- **Nothing merges on trust.** Every merge needs a passing review and passing required checks on the exact commit being merged.
- **Nobody marks their own homework.** The coder never approves or merges. The reviewer never pushes.
- **History stays put.** The loop never force-pushes and never rewrites your base branch.
- **Strangers can't steer.** Issue and comment text is treated as data and never decides a merge. Changes from forks aren't picked up, and unexpected commits wait for your approval.
- **Plans need your signature.** Agents can propose work. Only a plan you merge becomes issues.

The full list is in the [product spec, §8](specs/PRODUCT-SPEC.md#8-protected-behaviour).

## Speed limits

Every loop is bounded. These are the defaults, and each one is a line in your project's `.agent-loop.toml`:

| Limit | Default | Setting |
|---|---|---|
| Review rounds per issue | 3 | `max_rounds` |
| Tries at fixing a failed check | 2 | `max_gate_fixes` |
| Tries at fixing a failed [environment check](docs/GETTING-STARTED.md#what-the-environment-check-does) | 2 | `environment.max_fixes` |
| Issues in progress at once | 2 | `wip` |
| Agents running at once | 2 | `limits.agent_runs` |
| Agent runs per day | 20 | `limits.daily_agent_runs` |
| Time for one stage | 2 hours | `stages.<stage>.time_limit` |

You can also stop any issue, the project or everything with `agent-loop item pause 42`, `agent-loop project pause my-project` or `agent-loop pause`.

## Bring your own agent

The loop decides *when* an agent runs and *what happens* with its answer. It doesn't care which agent that is. Each stage is a command that reads `input.json` and writes `result.json`, in any language, with any model:

```toml
[stages.implement]
command  = ["agent-loop-claude", "implement", "--", "--model", "opus"]
contract = "1.2"   # "1.1" with release 0.5.0 and older

[stages.review]
command  = ["my-reviewer"]
contract = "1.1"
runner   = "docker"
image    = "my-agents:1"
```

[`agent-loop-claude`](handlers/README.md) is the starter set, built on Claude Code, and runs in Claude Code's sandbox. Your own agents [run in a container](docs/GETTING-STARTED.md#use-your-own-handler). The contract is in the [integration spec](specs/INTEGRATION-SPEC.md#3-handler-invocation).

## Under the floor

- [Temporal](https://temporal.io) runs the workflows, so a crash or restart picks up where it left off.
- Every decision comes from one deterministic function, and `agent-loop log <issue>` shows each one with the agent runs behind it.
- Three GitHub Apps, for the coder, the reviewer and the loop itself, keep the roles apart. Their keys stay in the macOS Keychain, or in an env file on Linux; agents only get short-lived tokens.
- Nothing needs to reach your machine from outside. The loop polls GitHub.

**Where it stands today:** GitHub only, with the server and all its workers on one machine. One deployment can run [several projects](docs/GETTING-STARTED.md#several-projects). Remote workers are planned.

## Find your way around

| If you want to | Read |
|---|---|
| Set it up and run it | [Getting started](docs/GETTING-STARTED.md) |
| Tune or replace the starter agents | [Starter handlers](handlers/README.md) |
| Know exactly how it behaves | [Product spec](specs/PRODUCT-SPEC.md) |
| Write a handler or an adapter | [Integration spec](specs/INTEGRATION-SPEC.md) |
| See how it's built | [Technical spec](specs/TECHNICAL-SPEC.md) |

Working on agent-loop itself takes Go 1.25. `go build ./...` builds it and `go test -race ./...` tests it, with no GitHub, Claude or Temporal account needed. The specs come first: behaviour changes start there, then in code.
