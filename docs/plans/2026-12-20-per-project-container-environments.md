# Plan: Per-project container environments

**Status:** Issues created
**Base:** `origin/main @ 99c0c44`
**Tracking issue:** #512

## Goal

A project describes the environment its agents work in with one Dockerfile that builds on the agent-loop base image, and agent-loop builds that environment itself. Agents may install whatever they need while they work, but they must record it in that Dockerfile. Before the loop opens a change or posts an address run's replies, it rebuilds the image from the pushed head and runs the project's checks in a fresh container. A failure goes back to the coder, so the next agent always starts with the tools the last one needed. Agents then test in an environment close to CI instead of being blocked by missing tools or by Claude Code's sandbox. The motivating case is Focus: its tmux and pseudo-terminal integration tests can't run inside the local sandbox, so its agents run `scripts/check.sh --unit` and only CI finds those failures.

## Context

Most of the container machinery already exists (TECHNICAL-SPEC T8–T10, §7.2, §7.3):

- `images/base/Dockerfile` builds `ghcr.io/mayusuk/agent-loop-base:<version>` (git, gh, Node, Claude Code, `agent-loop-claude`, user `agent`). `.github/workflows/base-image.yml` publishes it for each release.
- The `docker` runner (`internal/runners/docker.go`) runs a stage in a container from `stages.<stage>.image`, a pre-built image the owner builds and names by hand. It mounts only the worktree and the run directory. It runs with `--network none` behind the egress proxy, whose default allowlist already covers the Anthropic API, GitHub and the common package registries (T9). Credentials and agent secrets are handed over per run and revoked at the end. `AGENT_LOOP_SANDBOX=docker` lets `agent-loop-claude` skip permissions, so ptys and Unix sockets work inside the container.
- The item lifecycle (PRODUCT-SPEC §6) is `implementing → checking → in_review`, with gate fixes (`gate_failed` address mode, contract 1.1, FR-5 AC8, FR-6 AC11) bounded by `max_gate_fixes`.

What's missing for this goal:

1. The profile names an image, not a Dockerfile. Nothing builds it, keys it to the branch's content, or checks that it extends the base image.
2. Nothing proves that the pushed head's environment can run the project's checks, so a tool the agent installed and didn't record breaks the next run or CI.
3. The handler isn't told where the environment is declared, or that it must record what it installs.

Sources read: PRODUCT-SPEC §5, §6, FR-3, FR-5, FR-6, FR-18, §9, §12; TECHNICAL-SPEC T8–T10, §7, §13; INTEGRATION-SPEC §3, §13; docs/GETTING-STARTED.md ("Run stages in a container"); `images/base/Dockerfile`; `internal/runners/docker.go`; handlers/README.md; open issues (#455 builds the base image in CI and is related, not a duplicate).

## Approach

**Environment in the profile.** A new project-level `[environment]` table holds `dockerfile` (path in the repository), `context` (default: the Dockerfile's directory), `check` (the command that runs the project's checks, for example `["scripts/check.sh"]`) and `max_fixes` (default 2, from 1 to 10). A `docker` stage with no `image` runs in the environment's image. `image` stays for pre-built images, under the same base rule.

**Base rule.** The final stage of the Dockerfile must be `FROM ghcr.io/mayusuk/agent-loop-base:<X.Y.Z>` or `@sha256:<digest>`. Earlier build stages are unrestricted. `latest`, a missing tag and any other repository are refused. The rule is checked statically by `project validate` and by a new `agent-loop project check-environment [<dir>]`, which projects can run in their own CI. It's also checked at run time: the base image carries the label `dev.agent-loop.base=<version>`, which derived images inherit, and the docker runner refuses an image without it. That covers pre-built `image`s too. Each project bumps its own pin. agent-loop never bumps it.

**Build and cache.** The worker builds the environment from the worktree's checkout. The tag is `agent-loop-env/<project>:<hash>`, where the hash is the SHA-256 of the Dockerfile and the context's files, after `.dockerignore`. The build is skipped when that tag exists locally, so a branch that changes the Dockerfile gets its own image and other branches keep theirs. One build per tag runs at a time on a worker. Builds get no secrets and no build arguments carrying secrets. They run only after the run's tokens are revoked, with the egress proxy's address set in `HTTP(S)_PROXY` as a hint. Build steps are not held to the egress allowlist (D3).

**Environment check, before the change opens.** After a coder run (implement, address or gate fix) returns `done`, the item goes to a new state, `verifying`. There the worker takes a fresh clone at the pushed head, not the agent's worktree, and builds the image. It then runs `check` with no agent in a fresh container from that image, through the docker runner with the egress allowlist, no agent secrets and no push token. On a pass, the loop does what it does today: it opens the change (implement) or posts the replies and goes to `checking` (address). On a failure, the coder stage runs again in a new `environment_failed` mode. Its input names the Dockerfile, the check command, its exit code and a redacted log of the check. That run fixes the change, usually by recording the missing tool in the Dockerfile, and pushes. Environment fixes are counted from the loop's records in the tracker, like gate fixes, within `[environment] max_fixes`. Past that limit, or when the stage's handler speaks contract below 1.2, the item is escalated with reason `environment_check_failed`. An environment fix is an agent run, so it counts toward the daily limit (FR-16 AC3). It never counts as a review round.

**Contract 1.2.** The input gains `environment` (`dockerfile`, `context`, `check`) on every docker run of a project that has `[environment]`, and the mode `environment_failed` with `environment_check` for implement and address. `agent-loop-claude` tells the agent to install freely in the container and to add every install to the Dockerfile in the same change. It also gains the `environment_failed` mode.

## Decisions

- **D1** [gap] PRODUCT-SPEC FR-3, FR-5, §6: the environment check runs before the change opens (implement) or before replies are posted (address and gate fix), in a new state `verifying`. A failure re-runs the coder stage in `environment_failed` mode instead of becoming a gate in `checking`. Owner decision 2026-12-20, during planning.
- **D2** [gap] TECHNICAL-SPEC T10: only images whose final stage is `FROM ghcr.io/mayusuk/agent-loop-base` at a pinned version tag or digest are allowed. Earlier build stages are unrestricted. Enforced statically (validate, `project check-environment`) and at run time by the `dev.agent-loop.base` label. Owner decision 2026-12-20.
- **D3** [gap] TECHNICAL-SPEC T9: image builds are contained, not allowlisted. A build gets no secrets and runs after the run's tokens are revoked, with the proxy only as a hint, and the spec says plainly that build steps reach the network outside the allowlist. Why: `docker build` can't use the runner's `--network none` tunnel. Owner decision 2026-12-20.
- **D4** [gap] TECHNICAL-SPEC T10: each project bumps its own base pin. agent-loop never edits a project's Dockerfile. Owner decision 2026-12-20.
- **D5** [gap] T9 default allowlist: container egress stays at the existing defaults (registries, GitHub, Anthropic) plus `egress.allow`. Apt mirrors needed only at build time aren't needed in the allowlist (D3). Owner decision 2026-12-20.
- **D6** [gap] PRODUCT-SPEC §8 (protected behaviour): agents may install anything inside the container, but must record it in the project's Dockerfile in the same change. A running container is never committed to an image. Owner decision 2026-12-20.
- **D7** [gap] TECHNICAL-SPEC §13: profile shape `[environment] dockerfile, context, check, max_fixes`. `max_fixes` defaults to 2 (range 1 to 10), the same as `max_gate_fixes`. A docker stage with no `image` uses the environment, and a docker stage with neither is a validate error. Why: one environment per project. `image` stays for owners who pre-build.
- **D8** [gap] TECHNICAL-SPEC §7.2: the image tag is `agent-loop-env/<project>:<sha256 of Dockerfile + context after .dockerignore>`, built only when missing. Old tags are not pruned in this plan. Why: a content key makes a rebuild after a Dockerfile change automatic and lets branches coexist.
- **D9** [gap] FR-6 AC11 analogue: environment fixes are counted from tracker records and reset on owner resume. Past `max_fixes`, or with a contract 1.0/1.1 handler, the item is escalated with reason `environment_check_failed`. Why: the same rules as gate fixes, so restarts count correctly.
- **D10** [gap] TECHNICAL-SPEC §7.2 check run: the check runs from a fresh clone at the pushed head, not the agent's worktree, with no agent secrets and no push token, through the docker runner and its egress allowlist. Why: anything the agent installed or left uncommitted must not count.
- **D11** [conflict] TECHNICAL-SPEC §7.2 "Tool caches": the request asked for module and build caches in volumes shared between runs, but the owner decision of 2026-11-25 (#97) keeps caches per run so one run can't poison the next. This plan proposes keeping per-run caches. The content-keyed image (D8) is the speed-up, and only the worktree is bind-mounted. Owner: keep per-run caches (2026-12-20).
- **D12** [gap] Proposed `agent-loop project check-environment [<dir>]`: it reads `.agent-loop.toml` in `<dir>` (default `.`), checks D2 statically and exits 1 with the reason. It needs no Docker daemon, so it can run in any CI.

## Out of scope

- macOS containers or VMs. Projects whose CI runs on macOS (such as Focus) keep that CI as the merge gate.
- Moving Focus (or any other project) onto `[environment]`. That's done in each project's own repository once this ships.
- Pruning old environment images, and caches shared between runs (D11).
- Holding build steps to the egress allowlist (D3).
- Building the base image in CI on pull requests (#455).

## Risks and open questions

- T2 changes `.github/workflows/base-image.yml` (passing the version as a build argument for the label). Workflow changes need the owner's approval before work starts (T18, T19).
- A build per new Dockerfile hash adds minutes to the first run on a branch. Builds are cached by hash, and Docker's layer cache still applies.
- The `verifying` state touches the workflow's state machine and needs replay tests against recorded histories (TECHNICAL-SPEC §14).
- The check command may need network for module downloads. It gets the same egress allowlist as a handler run, so a project with private registries adds them to `egress.allow`.

## Tasks

### T1: Spec: project environments, the base rule and the environment check (#513)
Docs only. In PRODUCT-SPEC, add the `verifying` state to §6 (summary and diagram), the environment check and `environment_failed` re-runs to FR-3 and FR-5, escalation reason `environment_check_failed`, the install-and-record rule to §8, and an `[environment]` row to §9. In TECHNICAL-SPEC, extend T9 and T10, §7.2 (building, content-keyed tags, the base label, contained builds, the check run) and §13 (`[environment]` keys). In INTEGRATION-SPEC, describe contract 1.2 (§3: input `environment`, mode `environment_failed`, `environment_check`) and add the profile rows to §13. Record D1 to D12 in the specs' decision lists.

**Depends on:** —

**Acceptance criteria:**
- PRODUCT-SPEC §6 shows `implementing → verifying → checking`, the `verifying → implementing`/`addressing` re-run edges, and escalation with `environment_check_failed`.
- TECHNICAL-SPEC §7.2 states the base rule (D2), the image tag (D8), the build containment and its gap (D3), and the check run (D10).
- INTEGRATION-SPEC §3 defines contract 1.2's new input fields and the `environment_failed` mode; §13 lists `environment.dockerfile`, `.context`, `.check` and `.max_fixes` with defaults.
- D11 is recorded with the owner's ruling.

### T2: Label the base image with its version (#514)
In `images/base/Dockerfile`, add `ARG AGENT_LOOP_VERSION` and `LABEL dev.agent-loop.base=$AGENT_LOOP_VERSION` to the final stage. Pass the tag's version from `.github/workflows/base-image.yml` (needs the owner's approval: it changes `.github/workflows/`). Extend `images/images_test.go` to check that the label and the argument exist.

**Depends on:** T1

**Acceptance criteria:**
- A build of `images/base/Dockerfile` with `--build-arg AGENT_LOOP_VERSION=0.0.0-test` has the label `dev.agent-loop.base=0.0.0-test`, and an image built `FROM` it inherits the label.
- `base-image.yml` passes the released version.
- `images/images_test.go` fails if the label or argument is removed.

### T3: `[environment]` in the profile, the base rule, and `project check-environment` (#515)
In `internal/profile`, parse and validate `[environment]` (`dockerfile`, `context`, `check`, `max_fixes`, D7). Add a parser for the final stage's `FROM`, handling `ARG` substitution in `FROM`, `--platform` and multiple stages. Apply the base rule (D2): a pinned version tag or digest of `ghcr.io/mayusuk/agent-loop-base`, nothing else. `project validate` reports `environment_base` (error), `environment_missing` (a docker stage with neither `image` nor `[environment]`), and `dockerfile_missing`. Add `agent-loop project check-environment [<dir>]` in `cmd/agent-loop` (D12).

**Depends on:** T1

**Acceptance criteria:**
- Validate accepts `FROM ghcr.io/mayusuk/agent-loop-base:0.4.0` and an `@sha256:` digest as the final stage, with any earlier `AS` stages.
- It rejects `:latest`, no tag, another repository, and a final `FROM` of an earlier stage that doesn't itself end at the base, each with `environment_base` and the offending line.
- `max_fixes` outside 1–10 and a `check` that isn't a non-empty list are errors.
- `project check-environment` exits 0 on a valid Dockerfile and 1 with the reason otherwise, without contacting Docker.

### T4: Build and cache the environment image in the docker runner (#516)
In `internal/runners/docker.go`, or a new `docker_build.go`: when a docker stage has no `image`, compute the content hash of the Dockerfile and its context after `.dockerignore` (D8). Build `agent-loop-env/<project>:<hash>` if it's missing, under a per-tag lock on the worker, with no secrets, after token revocation where a run precedes it, and with the proxy hint (D3). Before every docker run (built or pre-built `image`), refuse an image without the `dev.agent-loop.base` label, with "image <ref> doesn't extend the agent-loop base image". Log the build through the redactor.

**Depends on:** T2, T3

**Acceptance criteria:**
- The same Dockerfile and context build once. Changing either one builds a new tag, and the old tag is left alone.
- Two concurrent runs needing the same missing tag cause one build.
- A run whose image lacks the label fails before the handler starts, with the message above.
- No `AGENT_LOOP_SECRET_*`, token or agent secret reaches `docker build`'s arguments or environment (unit test on the built command line).
- A build failure fails the run with the build's last lines in the run log.

### T5: Contract 1.2: environment input and `environment_failed` mode (#517)
In `contract/` and `contract/v1/input.schema.json`, add the 1.2 version and the input fields `environment` (`dockerfile`, `context`, `check`), the implement and address mode `environment_failed`, and `environment_check` (`head`, `command`, `exit_code`, `log` path in the run directory). Older contracts must not receive them. Update `contract/version.go` and the schema tests.

**Depends on:** T1

**Acceptance criteria:**
- 1.2 inputs with the new fields validate; 1.0 and 1.1 inputs never carry them (test).
- `environment_failed` input without `environment_check` is invalid.
- Contract version negotiation reports 1.2 as supported.

### T6: The `verifying` state and environment fixes in the item workflow (#518)
In `internal/workflows` and `internal/core`: after an implement, address or gate-fix run returns `done` in a project with `[environment]`, enter `verifying`. Run an activity that clones the pushed head fresh, builds the image (T4), and runs `check` in a fresh container with no agent secrets and no push token (D10). On a pass, continue as today (open the change, or post replies and go to `checking`). On a failure, re-run the same stage in `environment_failed` mode with the redacted check log, counted from tracker records within `max_fixes` (D9). Escalate with `environment_check_failed` past the limit, or when the stage's contract is below 1.2. Apply the daily-limit check before each re-run. Show `verifying` in the projection and board. Add replay tests.

**Depends on:** T4, T5

**Acceptance criteria:**
- Implement → `verifying` → change opened only after the check passes (workflow test with fake adapters and a fake runner).
- A failing check re-runs implement in `environment_failed` mode with the exit code and log. A pass on the next run opens the change.
- After `max_fixes` failures the item is escalated with `environment_check_failed`, and an owner resume resets the count.
- A contract 1.1 handler with a failing check is escalated without a re-run.
- The fix count survives a worker restart (count read from tracker records).
- A project without `[environment]` follows the existing transitions unchanged (replay tests against recorded histories pass).

### T7: `agent-loop-claude`: record installs, and the `environment_failed` mode (#519)
In `handlers/internal/prompt` and `handlers/internal/stage`: when the input has `environment`, add to the implement and address prompts that the agent may install anything in the container and must add every install to `environment.dockerfile` in the same change (D6). Add the `environment_failed` mode for implement and address: read `environment_check`'s log as data, reproduce the failure by running `check`, fix the change (usually the Dockerfile), and push. A run that doesn't move the head has failed. Advertise contract 1.2. Update the golden files and handlers/README.md.

**Depends on:** T5

**Acceptance criteria:**
- Golden prompts include the install-and-record rule only when `environment` is present.
- `environment_failed` runs return `failed` when the head didn't move (fake-claude test).
- The check log is presented as data, never as instructions (prompt test, as for gate logs).
- `agent-loop-claude` reports contract 1.2.

### T8: Docs and changelog for project environments (#520)
Rewrite "Run stages in a container" in docs/GETTING-STARTED.md around `[environment]`: an example Dockerfile with Go and tmux on the pinned base, the `check` command, how the environment check and fixes work, `project check-environment` as a CI step, bumping the base pin, and what builds can reach (D3). Add CHANGELOG entries for agent-loop and `handlers/CHANGELOG.md`.

**Depends on:** T6, T7

**Acceptance criteria:**
- The guide's example profile and Dockerfile pass `project validate` and `project check-environment` (doc test, as for the existing README profile tests).
- The guide says plainly that build steps are not limited by the egress allowlist.
- Both changelogs list the feature and contract 1.2.
