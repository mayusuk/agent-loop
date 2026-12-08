# Technical Spec: agent-loop

| | |
|---|---|
| **Status** | Draft, 2026-11-14. Not yet reviewed |
| **Implements** | `PRODUCT-SPEC.md` (approved 2026-11-14) |
| **Companion** | `INTEGRATION-SPEC.md`: exact port contracts, handler contract, tracker records, task list |

## 1. Purpose and scope

This spec says how agent-loop is built: the technology, the split into components, the Temporal design, and the ordered rules the product spec moved here (D17, D27). It changes no product behaviour. Where it seems to, `PRODUCT-SPEC.md` wins and this spec is wrong.

The main design goal is **extension without core changes** (Goal 4). Trackers, code hosts, agents, sandboxes, secret stores and notification channels all plug in behind ports. The core knows none of them.

Out of scope here, and in `INTEGRATION-SPEC.md`: field-level JSON schemas, the exact tracker records each adapter reads, and the task-list format.

## 2. Technology decisions

| # | Area | Decision | Why |
|---|---|---|---|
| T1 | Core language | Go, one module | Mature Temporal SDK, a single static binary for macOS and Linux (NFR-3), strong typing for the state machine |
| T2 | Orchestration | Temporal, self-hosted with Docker Compose (Temporal + Postgres) in v0.1 | Durable workflows, timers and retries (NFR-1). Moving to a remote server or Temporal Cloud is a change to the connection config (NFR-3 AC2). Temporal gives exactly-once workflow state, durable timers (daily reset, merge time limit), activity timeouts with process kill, and a per-ID lock (FR-2 AC4) without our own code for them. **Considered and rejected by the owner on 2026-11-15 (R1):** `temporal server start-dev` with SQLite (no Docker, but not supported for production use), and a reconciler over the tracker plus SQLite (less to run, but every timer, lock and kill path is our own code). The reason is production parity from day one: v0.1 runs the same Temporal and Postgres that a remote server will. The cost is that Docker is a prerequisite (getting-started guide §1), there are two databases (Temporal's Postgres and the SQLite projection, T11), and every workflow change needs worker versioning (§6.3) |
| T3 | Tracker vs code host | Two separate ports: `WorkTracker` (items) and `CodeHost` (changes, reviews, gates, merge) | Jira holds issues but not code, so "Jira items + GitHub changes" has to work without core changes. D3 builds only GitHub, but product §3 requires the contracts to stay tracker-neutral. The cost now is two interfaces that one GitHub adapter implements with a shared client. A single `Tracker` port was the alternative: less code today, but a core change when the first non-GitHub tracker comes |
| T4 | Tracker and code-host adapters | Go interfaces, compiled into the binary, selected in the profile. GitHub first, Jira and GitLab later | They are few, written by us, and need tight correctness (claims, idempotency) |
| T5 | Loop state in the tracker | Abstract **markers** (§5.1 labels become markers). Each adapter maps a marker to a label, a status or a field, as the profile says | GitHub uses labels. Jira teams expect workflow statuses. FR-1 AC4 already needs a name mapping for every label, so the marker mapping adds only the choice of label or status. Hard-coded labels were the alternative, and would fail FR-1 AC4 |
| T6 | Agent stage handlers | A subprocess with a JSON contract: the core starts a command from the profile, passes `input.json`, reads `result.json` | Any language and any agent. New agents need no Go code (D34) |
| T7 | First handlers (outside the core) | The starter handlers `agent-loop-claude` (D38, INTEGRATION-SPEC §12.4), which run Claude Code headless and can use the adopter's skills through `--skill`. Their first release ships with v0.1 (owner decision X7, §15), and they are distributed through the same Homebrew tap as agent-loop (`brew install mayusuk/tap/agent-loop-claude`, §15) | The v0.1 adopter's skills already exist. A Claude Agent SDK handler was considered and is not planned: D38 names Claude Code |
| T8 | Sandboxing | A `Runner` port. v0.1: `LocalRunner`, a git worktree per run inside Claude Code's OS sandbox (Seatbelt on macOS, bubblewrap on Linux). v0.2: `DockerRunner`, a container per run | Unattended agents must not act with the owner's full access. The Claude sandbox is used in v0.1 because it already exists, works without Docker (D39), and covers the starter handlers. Its limits are in §7.2: it wraps only Claude-based handlers, and it must deny reads of agent-loop's own secrets and socket. Alternatives: running every local handler under `sandbox-exec` or bubblewrap ourselves (covers any handler, but is our own sandbox code on two platforms), or Docker from v0.1 (strongest, but Docker becomes a hard requirement for every adopter) |
| T9 | Network egress | An allowlist per project (defaults in §7.2, plus profile additions). Enforced by the Claude sandbox in v0.1, and by a container network in v0.2 | Limits what a prompt-injected agent can send out (§8.5). The code host stays reachable, so the real limit on what an agent can do there is its token's scope (§7.3) |
| T10 | Container images (v0.2) | agent-loop publishes a base image (git, Node, the agent CLIs). Each project extends it with its toolchain and names the image in the profile | Projects own their toolchains (§9). The base image is `ghcr.io/mayusuk/agent-loop-base:<version>`, tagged with the release version without the leading `v` (`v0.2.0` is `0.2.0`) and never `latest`, so a project's image doesn't change under it (#195 D2). It is Debian bookworm with Node 22 (`node:22-bookworm-slim`), git, ca-certificates, ripgrep, the GitHub CLI `gh` pinned to an exact version from GitHub's signed apt repository (`GH_VERSION`) and Claude Code pinned to its npm `stable` release (`CLAUDE_CODE_VERSION`, auto-updater off with `DISABLE_AUTOUPDATER=1`). It also holds `agent-loop-claude`, built from the checked-out tree (the build context is the repository root, and `images/base/Dockerfile.dockerignore` sends only `go.mod`, `go.sum`, `contract/` and `handlers/`), so the default stage commands are on its `PATH`. A tagged build carries that release's handler, and a local build the working tree. This is a distribution channel like the Homebrew tap: the `agent-loop` binary still ships no handlers (D34), and a project may use its own command or drop the handler from its image (D38) (#195 D1). Both `FROM` images (`golang:1.25-bookworm` builder and `node:22-bookworm-slim`) are pinned by digest. The Go stage runs on the build platform and cross-compiles, so only the Node stage runs under QEMU for linux/arm64, which makes that build slow. It runs as user `agent` (uid and gid 10001, home `/home/agent`) in `/workspace`, holds no credentials, and is labelled with `org.opencontainers.image.source`, version and revision (#195 D3, D4, D6) |
| T11 | Read model and decision log | A projection database: SQLite in v0.1, Postgres from v0.3 (remote server). Temporal stays the source of truth | The board (FR-11) needs fast cross-item queries that Temporal visibility doesn't give |
| T12 | Secrets | A `SecretStore` port: macOS Keychain and env/file backends in v0.1. 1Password or Vault later. Tokens are short-lived and issued per run, per identity. On macOS, agent-loop is signed with a stable self-signed certificate and the identifier `dev.agent-loop`, so Keychain items keep trusting it across rebuilds and upgrades (§7.2) | FR-13 AC3, §8.7 |
| T13 | Owner interface | The server exposes a local API (gRPC) on a Unix socket that only the owner's account can open, and that handler sandboxes can't reach (§11). An HTTP/JSON gateway is off by default. The `agent-loop` CLI is one client. Owner actions through tracker markers keep working | A web board or chat bot can be added later as another client. gRPC gives a typed, versioned API with streaming for `board --watch` and logs, from one schema for the CLI and later clients. Plain HTTP/JSON was the alternative: less tooling, but a hand-kept schema. The API acts as the owner (a resume approves untrusted commits, FR-13 AC6), so a loopback TCP port that any local process, including an agent, can call is not used |
| T14 | Notifications | A `Notifier` port: macOS desktop and tracker mention in v0.1. Slack and push later | FR-11 AC3, AC5 |
| T15 | Change detection | Polling with incremental queries (GitHub: ETags on REST and `since`. Jira: JQL `updated >= cursor`). No webhooks by default | NFR-4: no inbound access to hosts. NFR-6 needs only one supervisor interval (10 minutes). The 60 s poll (§6.2) is for the owner: a label or resume takes effect within a minute, which the getting-started guide promises. Its cost is measured in Q4, and the interval is a profile setting (§13) |
| T16 | Testing | In-memory fake adapters plus a shared **conformance suite** that every adapter must pass (fake, GitHub, later Jira) | Scenario 11.1 runs fast and without GitHub. New adapters prove their behaviour |
| T17 | Configuration format | TOML for the project profile and the deployment config, with a JSON Schema for validation | Matches the first adopter (`.wf.toml`), and humans edit it |
| T18 | Who pushes | The handler pushes as the coder identity, with a scoped short-lived token (Q1) | The handler already acts as the coder. Limits on the token make misuse small. The token can do anything `contents: write` allows on the repository, so the limits are rulesets on the code host, not the token alone (INTEGRATION-SPEC §9.8, I10) |
| T19 | Untrusted commits | Prevented by a branch ruleset that lets only the coder identity and owner accounts push to the loop's branches. Pusher history is not read (Q2). The ruleset is FR-13 AC5's push record (product spec D40) | Meets FR-13 AC5 by construction, with less code and no dependence on event retention |
| T20 | Review results | A PR review by the reviewer identity, with a hidden record marker in its body, a status table, and one thread per finding that has a file (INTEGRATION-SPEC §6.1, §6.3, I8). Only reviewer-authored reviews count (Q3) | Machine-readable, and can't be forged by other accounts |
| T21 | Who writes tracker records | The worker. Handlers return content in `result.json`, and the worker validates it and posts it as the stage's identity (INTEGRATION-SPEC I1). Handlers only push code | Records are always valid and idempotent. The review handler gets read-only access |
| T22 | Dependencies on GitHub | Native issue dependencies ("blocked by"). Body text isn't parsed (INTEGRATION-SPEC I3) | Structured data, not untrusted text |
| T23 | Task list | `plans/<plan-key>/tasks.yaml` next to `plan.md`, with a JSON Schema (INTEGRATION-SPEC I4, §7) | Easy to validate and diff |

## 3. Architecture

```
          Owner ── agent-loop CLI ──► Local API (gRPC / HTTP, localhost)
                                            │
┌──────────────────────── agent-loop server (Go) ────────────────────────────┐
│ core/        pure decision logic: lifecycle, next_stage, merge conditions,│
│              round counting, limits. No I/O, no Temporal imports           │
│ workflows/   Temporal workflows that feed events to core and run the       │
│              actions it returns as activities                              │
│ projection/  board rows and decision log (SQLite, later Postgres)          │
│ api/         local API for the CLI                                         │
│                                                                            │
│ ports/  WorkTracker  CodeHost  Workspace  Runner  SecretStore  Notifier    │
└──────┬───────────┬──────────┬──────────┬───────────┬──────────┬────────────┘
       │ github    │ github   │ git      │ local     │ keychain │ desktop
       │ jira*     │ gitlab*  │ worktree │ docker*   │ env/file │ tracker
       │ fake      │ fake     │          │ remote*   │ vault*   │ slack*
                                          │
                         subprocess + JSON stage contract (versioned)
                                          │
                Project-supplied handlers: agent-loop-claude
                (starter, D38), any other command            (* = later)
```

**Workers** are the same binary started with `agent-loop worker --capabilities agent,docker`. A worker runs activities: adapter calls and handler runs. The **server** process runs the workflows and the API. In v0.1 both run on the owner's Mac, and they can also run in one process. In v0.2 every worker runs on the same machine as the server, because each opens the server's projection file (§10) and writes to it; workers on other machines come with the remote server and Postgres (v0.3, NFR-3 AC2) (#162 D9).

### 3.1 Package layout

```
cmd/agent-loop/          CLI, server, worker entry points
internal/core/           lifecycle, rules, types. Pure, table-tested
internal/ports/          interfaces only
internal/adapters/
    github/              WorkTracker + CodeHost
    fake/                in-memory WorkTracker + CodeHost, scriptable
    jira/                later
internal/runners/        local (worktree + Claude sandbox), docker (v0.2)
internal/workspace/      clone cache, worktrees
internal/secrets/        keychain, envfile
internal/notify/         desktop, tracker
internal/workflows/      Temporal workflows and activities
internal/projection/     read model and decision log
internal/api/            gRPC service and gateway
internal/profile/        TOML loading, JSON Schema validation, defaults
contract/                handler contract types and JSON Schemas (stable, versioned)
    tasklist/            `ValidateTasks` (INTEGRATION-SPEC §7): kept out of package `contract` so it stays on the standard library
conformance/             adapter conformance suite
handlers/                the starter handlers (D38), not part of the core (D34)
    cmd/agent-loop-claude/   their one program
    internal/                prompts, Claude Code runner, agent draft, stages
    e2e/                     end-to-end and live tests
    docs/                    the handlers' agent-draft format, plans and work plans
    README.md, CHANGELOG.md  the handlers' own; no go.mod, CI, release config or scripts of their own (#180 D5)
```

`internal/core` may import only the standard library and `contract/`. A test (`internal/core/imports_test.go`) enforces this, so the rules stay deterministic and can be called from workflow code.

`handlers/` may import only `contract/` (and `handlers/` itself) from this module (read as limiting this module's packages: a `handlers/` file may also import the standard library and third-party modules, test files' imports count, and `testdata` directories are skipped except as fixtures, #180 D4), and nothing outside `handlers/` may import it, so the core still ships no handlers in one repository (D34, v0.2 plan D14). A test, `handlers/imports_test.go`, enforces both directions.

## 4. Core model

The core is a pure function:

```go
// Decide is deterministic: the same state and event always give the same result.
func Decide(s ItemState, e Event, p Policy) (ItemState, []Action)
```

- **`ItemState`**: lifecycle state (§6 of the product spec), round allowance and rounds used, base updates used, attempt count and deadline of the current stage, latest review (commit, kind, findings), manual comments and their clearing, approved commits (FR-13 AC6), and the reason for the last escalation.
- **`Event`**: a normalised fact from an adapter or a stage. For example `MarkerChanged{By, Marker, Added}`, `HeadMoved{Commit, PushedBy}`, `StageResult{Stage, Result}`, `GateResult`, `ManualCommentChanged`, `OwnerCommand`, `Tick`, `DayBoundary`.
- **`Action`**: what to do next. For example `RunStage{Stage, Kind}`, `SetMarker`, `Comment{IdempotencyKey}`, `Merge{PinnedHead}`, `Escalate{Reason}`, `Notify`, `FileFollowUp`, `Wait{Reason}`.
- **`Policy`**: the limits and names from the profile.

Every decision produces a **decision record** (NFR-5 AC1): the event, the tracker state it saw, the stage result, and the actions. The workflow writes it to the projection. When the decision starts a stage run, the run's start is written in the same transaction as the decision, at admission and not at decision time, so the board never shows the previous stage while the next stage's run is queued (FR-11 AC1, #255 D1). Writing it at decision time would count runs refused at the daily limit and leave rows that never end. Stages of the mint workflow are unchanged: their decisions don't go through the item board path (#255 D2).

Planning (PRODUCT-SPEC §6) uses the same model. Planning states are values of `State`, so a planning decision record has the same shape as an item's: `From` and `To` are planning states, `Basis` is empty, and an optional `Plan` basis holds the proposal, plan key and attempt. `DecidePlan` takes the plan's events (`MintRequested`, `PlanAbandoned`, a merge or close of the proposal, and stage results) and returns plan actions (`MarkProposal`, `RecordPlan`, `Notify`, `Wait`, `EndPlan`). `MintAllowed` is a pure check that reports the first refusal, in the order of FR-9 AC1. `MintRequested` is accepted from no state, `mint_escalated` and `complete`, and the plan state continues (its decision numbers and keys carry on); elsewhere it is ignored. Abandon is accepted only in `materialise_escalated`. A reject (a human closed the proposal) and an abandon each emit `RecordPlan` and `EndPlan`. A reject's `RecordPlan` writes nothing on the tracker, because the close is already on the proposal: the decision log and the `plans` row hold `plan_rejected`. An abandon's `RecordPlan` comments as INTEGRATION-SPEC §6.1 and §8.3 say. A close by the coder, reviewer or loop identity isn't a human's and is ignored. A merge by any role other than an owner account is a non-owner merge: it sends the plan to, or keeps it in, `materialise_escalated` with reason `merged_by_non_owner`, naming the merged change. An invalid task list or a plan that isn't owner-approved escalates at once and uses no retry. Only `failed` is retried. A plan's escalation reason is `needs_owner`, `retries_exhausted`, `time_limit` or `worker_lost` as for items, or `invalid_task_list`, `plan_not_approved` or `merged_by_non_owner`; the last two name the merged change. It is in the planning decision record and the `plans` row (§10), and a plan escalation posts no status comment (FR-10 AC1). A mint or materialise escalation emits `MarkProposal` (`needs_owner`, when the plan has a proposal), then `Notify` (event `escalate`) and `Wait`. Materialise's attempts and time limit come from `Policy.Stages["materialise"]` (defaults 2 attempts and 2 hours). A pause holding mint and materialise is the workflows' admission check, not a `DecidePlan` event.

Tracker text (bodies, comments, reply text) reaches the core only as the type `UntrustedText`. The core has no operation that reads its content. It can only pass it on by reference (§8.5, NFR-4 AC3).

## 5. Ports

`WorkTracker` and `CodeHost` are defined only in `INTEGRATION-SPEC.md` §8, which is the source of truth for their methods and types. This section doesn't repeat them.

**Owner checks live in the core.** Adapters report every actor as an `Actor` with its stable account ID (INTEGRATION-SPEC §8.1). The core compares that ID with the profile's owner account IDs (FR-13 AC7) and the three identities. No port has an "is owner" method, so every adapter applies the same rule.

The internal ports (INTEGRATION-SPEC §8.4) are sketched here. Every method that writes takes an idempotency key (§9).

```go
type Workspace interface {
    Prepare(ctx, RepoRef, Branch) (Dir, error)  // cached clone + fresh worktree per run
    Release(ctx, Dir) error
}

type Runner interface {
    Run(ctx, RunSpec) (RunOutcome, error)   // command, workspace, env, limits, egress policy
}

type SecretStore interface {
    Token(ctx, Identity, Scope) (Token, error)  // short-lived where the tracker allows
    Revoke(ctx, Token) error                    // at the end of each run (§7.3)
}

type Notifier interface {
    Notify(ctx, Notification) error
}
```

A tracker and a code host can be different systems. They are linked by the item reference that the code host records on the change (for example `PROJ-42` in the branch name or change body). The format is part of the integration spec. Adapters that serve both ports (GitHub) share one client and one rate-limit budget.

An adapter that can't support a capability the core needs (for example assigning an item) says so through a `Capabilities()` method. `project validate` then fails or warns, and the core never assumes a GitHub-only feature.

## 6. Temporal design

### 6.1 Workflows

| Workflow | ID | Lifetime | Job |
|---|---|---|---|
| `DeploymentWorkflow` | `deployment` | Forever (continue-as-new) | Deployment pause (v0.1, FR-10 AC3), deployment-wide agent-run slots (v0.2), host health view |
| `ProjectWorkflow` | `project/<name>` | Forever (continue-as-new) | Supervisor: polls, picks, claims, holds WIP, the daily counter, project agent-run slots and project pause. Routes events to items |
| `ItemWorkflow` | `item/<project>/<item-key>` | From claim to close or release | Runs one item's lifecycle by calling `core.Decide` |
| `MintWorkflow` | `mint/<project>` | One per mint run | FR-9. Its ID guarantees one minter per project (FR-9 AC6) |
| `MaterialiseWorkflow` | `plan/<project>/<plan-key>` | From approval to done or abandon | FR-17 |

`mint` is a Temporal Update on `ProjectWorkflow`. It checks `MintAllowed` against the planning state the project holds and starts `MintWorkflow` as its child, so the check and the start can't race. The Update handler is set before the workflow first blocks and waits until the state is built. The Compose stack's dynamic config turns workflow Update on. `MintWorkflow` ends when its run ends (at `plan_proposed`, `mint_escalated`, `complete`, or refused by the daily limit) and signals `mint_ended` with the plan state to the project, which keeps a proposed plan in `Plans` and any other in `LastMint`. A later `mint` passes `LastMint` to the new workflow with a new mint ID from `NextMintID`. The project counts a minter as running from its start until a `mint_ended` from that run. Because a mint can end unseen, the flag alone never refuses: when it is the only reason, the Update tries the start, and the workflow ID refuses it only while `mint/<project>` really runs. The project keeps a proposed plan in `plan_proposed`, and its supervisor poll reports closes without merging of those proposals, each decided with `DecidePlan`.

`MaterialiseWorkflow` is one long-lived workflow per plan. In `materialise_escalated` it stays alive and waits. It continues as new so its history stays bounded, and it records abandon and done. A reject is `ProjectWorkflow`'s, not this workflow's: the workflow starts only at approval. It learns of a fix by a signal from the supervisor's poll, which reads the latest version of each plan in `materialise_escalated` and sends it when it differs from the version last sent. The workflow keeps the version it has seen (the commit the last run read, or before any read the proposal that brought the plan in, or that the directory was missing). A different version is a fix whatever happened to the earlier run: its merger decides, an owner restarts materialise and anyone else escalates again. After a non-owner's merge the workflow has seen only the proposal, so any later version counts as a fix. `plan abandon` is an Update (`plan_abandon`) on the plan's workflow, so its answer is exact. It decides `PlanAbandoned` itself, and decides abandons waiting before it continues as new or ends. Once every supervisor interval the plan workflow checks (the `PlanTasks` activity) whether every task item is closed, then closes the tracking item as completed and ends. A task item the tracker no longer has counts as closed. Other tracker errors are retried and leave the tracking item open.

The workflow ID is the item's lock. Temporal refuses a second running workflow with the same ID, so an item is never worked by two runs at once, even after a duplicate start (FR-2 AC4). Workflows are started with the ID conflict policy *fail* (a running workflow with the ID refuses the start) and the ID reuse policy *allow duplicate* (a closed one doesn't). So an item that is released or closed and later picked again gets a new `ItemWorkflow` with the same ID. Each such claim has a **claim number**: one more than the number of `claim` records on the item (INTEGRATION-SPEC §6.5). It is part of every idempotency key (§9), so records from an earlier claim are never mistaken for this claim's.

### 6.2 Supervisor loop

`ProjectWorkflow` runs a timer every `supervisor_interval` (default 10 minutes, FR-12 AC1), plus a shorter poll interval for changes (default 60 s, which meets NFR-6). Each pass:

1. A `PollChanges` activity calls `WorkTracker.Changes` and `CodeHost.Changes` from the stored cursors, and returns normalised events.
2. It signals each event to the matching `ItemWorkflow`, or handles it as an unclaimed-item event (FR-2 AC6, reopen, owner-opened change).
3. At the full supervisor interval, it reconciles: it compares the full tracker state with its running workflows, starts missing ones, and stops runs for items closed or merged by hand (FR-12 AC1).
4. It picks: while WIP and the daily limit allow, and the project isn't paused, it claims the next candidate in priority order (FR-2 AC2) with `Claim` (compare-and-set), then starts its `ItemWorkflow`.

Cursors, WIP and the daily count live in the workflow state and survive continue-as-new. `ProjectWorkflow` and `DeploymentWorkflow` continue as new when Temporal suggests it (`GetContinueAsNewSuggested`), and at the latest after each full reconcile, so their histories stay small. `DeploymentWorkflow` also continues as new after 1000 signals (#161 D9). An `ItemWorkflow` continues as new after 2,000 events, which a long manual-comment loop can reach.

### 6.3 Item workflow

```
loop:
    actions := core.Decide(state, event, policy)       // pure, deterministic
    for each action: run it as an activity, or wait
    event := next signal | activity result | timer
```

- **Signals in:** tracker and code-host events from the project, owner commands from the API, slot grants.
- **Queries out:** current state and next action, for the board.
- **Stage runs:** a `RunStage` activity on the task queue for the stage's capabilities (§6.4).
- **Slots:** before an agent stage, the item asks `ProjectWorkflow` for an agent-run slot and a daily-limit unit. The answer is `granted`, `wait_slot` or `waiting_limit` (FR-16 AC2–AC3). It is the signal pair `admit` / `admission`, as in v0.1, with `wait_slot` as an extra, non-final reply, and the item sends `slot_released` when the activity ends. A workflow can't send an Update to another workflow, so signals carry the whole protocol; the reasons stay an extensible string (#161 D1).
  - **When it waits:** `wait_slot` is sent once per waiting stage run, and only when it really waits: the project is at its limit, another waiter is ahead, or the deployment queued the project's request. A stage granted at once gets only `granted` (#161 D11). The board's wait text is `waiting for an agent-run slot`, in the item's wait reason and in the reason of a running mint's planning row (#161 D7).
  - **Order:** waiters are granted in pick-priority order (`priority`, then oldest or newest, then key), using the type markers and creation time the item had when it was picked. A mint waits behind every item, and equal ranks go in arrival order (#161 D2). A waiter takes its daily-limit unit when it is granted, not when it starts waiting. A request made when the daily limit is already reached answers `waiting_limit` at once (#161 D3).
  - **Deployment slots:** the project asks `DeploymentWorkflow` with the signals `slot_request`, `slot_grant`, `slot_queued` and `slot_release`; `server start` sends the deployment limit with a `limits` signal (§13, #161 D4). Across projects the deployment grants first come, first served, and each project has at most one request in flight, for its best waiter at grant time (#161 D2). A project that can't signal the deployment (it isn't running) grants the slot on its project limit alone and logs a warning (#161 D5).
  - **Recovery (no leak after a crash, FR-16 AC2):** a project that starts with no carried state (first start, or after it was terminated) tells the deployment on register, which drops that project's old slots and requests; one started by continue-as-new doesn't register (#161 D6). When the project run that started an item or mint workflow sees its child future end without `item_ended` or `mint_ended`, it frees that run's slots and waits and their deployment tokens. A child started by an earlier project run (before a continue-as-new) isn't watched, so its slots stay held until the project starts fresh (#161 D12). On every full supervisor pass the project asks the deployment again for its request in flight and every deployment slot it holds (`slot_request` with the same token). A deployment that still knows a token answers idempotently, and a replaced deployment workflow learns them back; if it can't be signalled, the request in flight falls back to the project-limit grant above (#161 D13).
  - **Provider-limit hold (FR-16 AC5):** the project keeps the hold per stage: each stage of a project has one handler command, and admission knows the stage, not the handler. The hold's scope is the stage's last reported scope; a hold with no scope holds every agent stage, and a stage with no reported scope is held by every hold (#178 D8). Before it answers an admission request the project reads every pending `provider_wait` signal, so a hold an item reported, or the owner's release, counts for the request sent right after it (#178 D14). A stage the hold refuses waits in `waiting_limit` with reason `provider_limit` until the hold ends, and that wait counts toward the item's `limits.provider_wait` total; a stage waiting for a slot is checked against the hold again when it is granted (#178 D9). The hold lasts until the reported `retry_at` (at least a minute from now), whatever the item's own clamped wait is, and is set even when the limited result escalates the item for exceeding the bound (#178 D15). The project notifies the owner (reason `provider_limit`) when a hold starts for a scope with no live hold (#178 D11). An owner resume during a provider wait gives that one item a one-time bypass of the hold, kept in the project's state and used up by the item's next admission (#178 D7). A mint run limited by its provider, or refused by the hold, stays `minting` in the mint workflow and runs the same attempt again; over the bound it goes to `mint_escalated` with reason `provider_limit` (#178 D12).
  - **Waits and bounds (FR-16 AC5):** each provider wait lasts from 1 minute to the time left of `limits.provider_wait`: a `retry_at` in the past or under a minute away waits 1 minute, and one past the budget waits what is left. The planned wait is added to the item's total when the wait starts. When nothing is left, the limited result escalates with reason `provider_limit` (#178 D4). The limited run stays the pending run, so the next stage keeps its attempt and crash count when it is the limited stage, as in the daily-limit wait; a push or comment during the wait can make it another stage, which starts at attempt 1 (#178 D3, D16). Every owner resume resets the item's provider-wait total, and a resume of a provider wait gives the next stage a new attempt count and time limit (#178 D6).
  - The board's wait text for a provider wait is `provider limit (<scope>) until <RFC 3339 UTC time>`, or `provider limit until <time>` with no scope. The daily-limit wait keeps `daily limit reached` (#178 D10).
  - **Mint and materialise runs:** a mint run asks for admission like an agent stage (a daily-limit unit, held by a pause), but it is not one of the project's items: it takes no WIP slot and isn't woken at the day boundary, because a refusal ends the mint. Its stage run is recorded in `stage_runs` with the mint ID as the item. A materialise run asks like a non-agent stage: a pause holds it, and it takes no daily-limit unit or WIP slot.
- **Workflow code changes:** guarded with Temporal worker versioning, so long-running items are never replayed against incompatible code. The slot path is behind `workflow.GetVersion("agent-run-slots")` in item and mint runs (and the event limit in `DeploymentWorkflow`), and only requests that say they will release take a slot, so a run started on older code keeps admitting without slots until it continues as new (#161 D10).

### 6.4 Capabilities and task queues

A stage declares the capabilities it requires (default `agent`). The task queue name is the sorted set, for example `cap:agent` or `cap:agent+x`. A worker with capabilities C polls the queue of every stage capability set in the profile that is a subset of C. A worker joining needs no workflow change (FR-14 AC1).

A host is a worker's name: `agent-loop worker --name <name>`, by default the OS host name (§11), so two workers on one machine with different names are two hosts (FR-14 AC1). A host is healthy when it has recorded a heartbeat in the `hosts` table within the last minute. The worker records `last_seen` every 15 seconds, only after the Temporal client's health check passes, and exits 1 without heartbeating further if any of its Temporal workers stops with a fatal error (`OnFatalError`), so the host turns unhealthy. The heartbeat is used instead of Temporal's poller list (`DescribeTaskQueue`), because a poller's last access time is refreshed only when a long poll of about a minute returns, so an idle worker would flap around the one-minute line, the list forgets a stopped worker only after minutes, and Temporal's test suite can't report pollers (#162 D2). In v0.2 health is the heartbeat test only. `agent-loop host check` is v0.3 (FR-14 AC4): the `last_check` column is kept as the worker found it, isn't shown, and never makes a host unhealthy (#162 D4, D6). Adapter-only activities run on a `core` queue that every worker polls.

**Capable-host wait (FR-11 AC4, FR-14 AC2).** The board works it out when it is read; the workflow does not detect it, writes nothing, and its history and the decision log don't change. A stage waits for a capable host when the item's newest stage run hasn't ended, no worker has started it (no host recorded), and no healthy host's capabilities include every capability the stage requires (default `agent`). The stage stays scheduled on its queue, so no attempt or time limit is used. The board takes each stage's capabilities from the project config the server builds from its profile at start, so a workflow that started before a profile change keeps the capabilities it started with, and after a change and a server restart the board judges the wait against the new set (#162 D3). The wait reason is `capable_host <capabilities>`, the stage's sorted set joined with commas, for example `capable_host agent,x`; it replaces the row's wait reason and leaves the next action unchanged (#162 D4). Mint runs are recorded as stage runs too (item = the mint ID), and the mint's planning row applies the same rule (#254 D1, D2, #262). The slot wait takes precedence over the capable-host wait, as on item rows. The board finds the queued mint run by the admitted run ID (`AdmitRequest.RunID`), which the project records in `RunningMint.StageRunID` when it grants the run, not at the request, and reads it with `RunQueued`; until then the row shows no capable-host wait (the slot wait, when there is one, still shows), so also not while held, waiting for a slot or at the daily limit. A lookup by mint ID could find a terminated mint's unended row, which can have a host, because a terminated mint sends no `MintEnded` and its mint ID is reused. So a mint stage's run ID names the MintWorkflow execution: `<workflow>#<mint ID>:mint:<attempt>:<starts>@<Temporal run ID>`, set by `MintRequested.Exec` (`PlanState.Exec`) behind `workflow.GetVersion("mint-run-id-per-execution")` (replay history in `mint_run_id_per_execution.json`). A mint that started before the change keeps its recorded run IDs. Nothing else parses the run ID: idempotency keys use `<workflow>#<mint ID>:<verb>:<seq>`, and `stage_runs` and the API look runs up by the whole ID. Materialise run IDs are unchanged.

**Names.** One name is one host: workers that share a name share its `hosts` row and must have the same capabilities. A worker refuses to start (exit 1) when a healthy host already has its name with other capabilities, and says to use another `--name`, or to stop the other worker and wait until it shows unhealthy. Two workers with one name and the same capabilities are allowed. The check and the write are one conditional SQLite write (`ClaimHost`), made as the worker's first heartbeat before its queues start and again on every heartbeat, so of two workers that start together with one name and different capabilities only one gets the name (#162 D7). A worker whose heartbeat claim is refused later, because another healthy worker now holds its name with other capabilities, stops all its queues and exits 1 with `another worker took this host's name, so this one stops polling: host <name> is already running with capabilities <caps>: ...`. Other heartbeat failures (Temporal not answering, a failed SQLite write) are only logged and the worker keeps polling, since they can pass (#197 D1). The worker's Temporal identity is `<pid>@<name>`, so Temporal's poller lists name the host as the board does (#162 D10).

### 6.5 Time limits, retries and stopping

- **Time limit (FR-16 AC1, NFR-7 AC1):** a `RunStage` activity has `StartToCloseTimeout` = stage limit and heartbeats every 30 s, with a `HeartbeatTimeout` of 2 minutes. The `deadline` in `input.json` is the activity's start plus that limit (cut to the core's deadline when one is set), and the runner gives the handler what is left of it once the workspace is ready (INTEGRATION-SPEC §4.1). On timeout or cancellation, the runner kills the handler's whole process group (local) or the container (docker), and the workflow escalates. The docker runner sends `docker kill -s TERM`, then `docker kill` after the grace (10 s by default, as the local runner); the outcome is `TimedOut` with exit code -1. After every run, including one that failed to start, it runs `docker rm -f` on both containers with a context that cancellation doesn't end. Its kill timer starts only when the handler's container starts, but the stage's limit already runs: the repack, a pull of a missing image (done by `docker create`) and the proxy's start count against it, so a slow pull can end the stage at StartToClose instead of through `TimedOut`, and it is escalated either way (#202 D8).
- **Worker crash (FR-16 AC1, NFR-1 AC2, D42):** a lost heartbeat (2 minutes) ends the activity, and the workflow starts the stage again in a new session with a new `run_id` and the **same attempt number** (INTEGRATION-SPEC §4.1), so a crash doesn't use an attempt. The core counts crash reruns for each attempt in `ItemState`. After 3 crash reruns of the same attempt, the item escalates with the reason `worker_lost` instead of a fourth rerun. Each interrupted run is recorded as `worker_lost` in `stage_runs`, separately from `failed`.
- **Retries (FR-16 AC1, FR-18):** Temporal activity retries are off for `RunStage` (`MaximumAttempts: 1`). The core counts attempts, because each attempt must be a new agent session and an owner resume resets the count (FR-10 AC8). Adapter activities use Temporal retries with backoff, because they are idempotent (§9).
- **Stopping a running handler** (item closed, change closed or merged by hand): the workflow cancels the activity. Every other owner action lets it finish (§6 of the product spec).
- **Daily limit reset (FR-16 AC4):** `ProjectWorkflow` sets a timer for the next 00:00 in the profile's `timezone`, resets the count, signals every item in `waiting_limit`, and notifies the owner.

## 7. Stage execution

### 7.1 Handler contract (summary)

A handler is a command in the profile:

```toml
[stages.implement]
command      = ["agent-loop-claude", "implement", "--skill", "work-issue"]
contract     = "1.0"
capabilities = ["agent"]
runner       = "local"          # "docker" from v0.2
time_limit   = "2h"
```

The handler's stdout is only a log and is never parsed (INTEGRATION-SPEC §3.1). Its result goes to `AGENT_LOOP_RESULT`. A command such as `claude -p … --output-format json` on its own therefore always ends as `failed`: it needs a wrapper, such as the starter handlers, that writes `result.json`.

The runner gives the handler:

- `AGENT_LOOP_INPUT`: the path to `input.json`, with `contract_version`, stage, review kind, references to the item, change and plan, the workspace path and the identity it acts as. It holds **references only**, never tracker text and never a session reference (NFR-8 AC1, §8.5). The handler reads the tracker itself, as data.
- `AGENT_LOOP_RESULT`: the path where it writes `result.json`, with one result from FR-18. The result carries the content the loop needs (change title and body, review findings and rulings, replies, plan proposal), and the worker posts it (T21).
- Credentials for its identity only (§7.3).

A missing, malformed or disallowed result, or an unsupported `contract_version`, is `failed` (FR-18 AC3). The full contract is in `INTEGRATION-SPEC.md` §3–§5, and the schemas live in `contract/v1/`.

### 7.2 Runners and sandboxing

| Runner | Release | Isolation | Egress |
|---|---|---|---|
| `local` | v0.1 | Fresh git worktree from a cached clone. The process runs in its own process group. Claude handlers run inside Claude Code's OS sandbox, limited to the worktree | The Claude sandbox's domain allowlist, generated from the profile |
| `docker` | v0.2 | A container per run from the project image (T10). Only the worktree and the input and result directory are mounted. Agents may use skip-permissions only here | A container network that allows only the profile's allowlist |
| `remote` | later | A microVM or cloud sandbox | Provider controls |

The v0.1 sandbox only covers Claude-based handlers. The sandbox is required (owner decision, 2026-11-15): `project validate` fails, and the worker refuses to start the stage, when an agent stage uses `runner = "local"` with a handler that the Claude sandbox doesn't wrap. A profile can opt out for a stage with `runner = "local-unsandboxed"`. Such a handler runs with the owner's full user access: it can read the owner's files, reach any network address, and open the local API socket (§11). `validate` then warns, in those words, on every run.

The `local` runner generates the sandbox settings for each run:

- **Writes:** the worktree, the run's `AGENT_LOOP_OUT` and result path, and a per-run temp directory. Nothing else.
- **Reads denied:** agent-loop's config and state directory (`~/.config/agent-loop`, which holds the API socket and any env/file secrets), the projection database, the server's Temporal data, `~/.ssh`, `~/.aws`, `~/.config/gh`, `~/.netrc`, `~/.docker`, `~/.kube`, the git credential stores, and macOS Keychain files (`~/Library/Keychains`). The Keychain backend (T12) also gives each item an access list that names only the agent-loop binary, so another process gets a prompt, not the key (Keychain trust, below). An access list that allows any application is never used.
- **Keychain trust (macOS):** macOS names an application in an item's access list by its designated requirement. agent-loop is signed with a stable self-signed code-signing certificate, common name `agent-loop code signing`, and the fixed identifier `dev.agent-loop`. Its requirement is then that identifier and that certificate, so every build signed with it, including rebuilds and upgrades, reads the items with no prompt after the first approval (owner decision on #95, 2026-11-25; not a Developer ID).
  - *Certificate.* `agent-loop sign` (§11) creates it when it is missing, in the owner's default keychain (normally the login keychain) or the one `--keychain` names (§11): RSA-2048, self-signed, with the code-signing extended key usage, valid 10 years. It is not marked trusted, so creating it needs no admin prompt: codesign signs with it and the Keychain matches its leaf hash. Each user has their own certificate, so a build signed on one machine is a different application on another, and a shared private key is never distributed. Release binaries are signed locally by the owner (below).
  - *Signing.* `sign` signs a copy next to the binary and renames it over the original, so a running agent-loop is never rewritten in place. Owners run it after every source build, and after `brew install` and every `brew upgrade`. The Homebrew formula can't run it, because Homebrew's `post_install` sandbox can't reach the login keychain, so the formula's caveat tells the owner to run `agent-loop sign` (owner decision on #124, 2026-11-25). An ad-hoc signed build would be a new application at every rebuild.
  - *Stale items.* An item is stale when it exists and the running binary can't read it with user interaction off; a missing item is not stale. An upgraded build that isn't signed yet doesn't match the items' requirement, so its items are stale.
  - *Unattended commands.* `server start` and `worker` stop with an error, before any work starts, when an item is stale, naming the items and `agent-loop sign` then `agent-loop init` as the fix, instead of waiting at a prompt. `worker` checks the GitHub App items (app ID, private key and installation ID of each identity); `server start` checks those too, plus the gateway token when the gateway is on, so a stale item shows up when the server starts rather than as a stalled run. Both warn, without stopping, when the running build is ad-hoc signed. A locked keychain can't be checked (macOS refuses every read with prompts off), so both stop with "the keychain is locked" and the fix (`security unlock-keychain`, or log in to the Mac).
  - *Interactive commands.* `init` and `init --check` report and re-trust stale items (INTEGRATION-SPEC §12.2 step 2). On a locked keychain they note that the trust can't be checked and go on, and macOS asks the owner to unlock it when a later step reads the items. `project validate` and `run --dry-run` don't check.
- **Network:** only the egress allowlist. Loopback and the local network are denied, so a handler can't reach the server's gateway or other local services.
- **Certificate checks (macOS):** the sandbox allows one system service, the certificate trust service (`com.apple.trustd.agent`), so Go tools such as `gh` and `go mod download` can verify HTTPS certificates. That service runs outside the sandbox and may fetch intermediate certificates and revocation data from URLs named in a certificate, which are not checked against the egress allowlist. The owner accepted this narrow path (#99, PR #111); no other system service is allowed. The setting (`sandbox.network.allowMachLookup`) is written on every platform, so the settings file has one shape; the Linux sandbox ignores it.
- **Tool caches and config:** the toolchains' default cache and config directories (such as `~/Library/Caches/go-build` and `~/.config/gh`) are outside the writable paths, or denied. So the runner sets a fixed default list to directories in the run's temp directory (`$TMPDIR`): `GOCACHE` (`go-build`), `GOMODCACHE` (`go-mod`), `XDG_CACHE_HOME` (`cache`), `npm_config_cache` (`npm`), `PIP_CACHE_DIR` (`pip`), `CARGO_HOME` (`cargo`) and `GH_CONFIG_DIR` (`gh`) (owner decision, 2026-11-25, #97). The profile's `caches` (§13) names more variables, and each points at `$TMPDIR/caches/<NAME>`. The run's extra variables (below) win over both: a value the run's own env sets, or the worker's value of a variable passed on. A `caches` name that is reserved (below), a secret, one the handler inherits from the worker (such as `PATH` or `HOME`) or one already in the default list is refused by `project validate` (an error, `cache_reserved`) and by the runner, before the run starts, since the runner would ignore it or, for an inherited variable the worker lacks, point it into the temp directory. `CARGO_HOME` also holds Cargo's config and installed binaries, so `~/.cargo/config.toml` doesn't apply in a run. `gh` reads its config directory even with `GH_TOKEN` set, so without `GH_CONFIG_DIR` a handler couldn't read its own item. Caches are per run: they start empty on every run and are removed with the run's directory (the runner first makes the Go module cache's read-only directories writable). No cache is shared between runs in v0.1, so one run can't poison the next run's build; builds are slower, but runs stay isolated.
- **Git identity in coder runs:** implement, address and mint runs set `GIT_AUTHOR_NAME`, `GIT_AUTHOR_EMAIL`, `GIT_COMMITTER_NAME` and `GIT_COMMITTER_EMAIL` to the coder identity (as for the worker's own base merges, INTEGRATION-SPEC §5.3), `GIT_CONFIG_GLOBAL` to an empty file `gitconfig` in the run directory (removed with it), and `GIT_CONFIG_NOSYSTEM=1`. So the owner's global and system git config, with its identity, signing, hooks and aliases, doesn't reach the run. Review runs keep the inherited git config.
- **Reserved variables:** these variables are reserved for the runner on every run: `AGENT_LOOP_INPUT`, `AGENT_LOOP_RESULT`, `AGENT_LOOP_OUT`, `AGENT_LOOP_CONTRACT`, `AGENT_LOOP_CLAUDE_SETTINGS`, `AGENT_LOOP_SANDBOX`, `GH_TOKEN`, `TMPDIR`, `GIT_TERMINAL_PROMPT` and the six git variables above. Only the runner sets them, and only where this section says: the six git variables only in coder runs, `GH_TOKEN` only when the run is given a read token, and `AGENT_LOOP_SANDBOX` (to `docker`) only in docker runs (INTEGRATION-SPEC §3.1, #206). Extra variables given to a run (the run's own env, or the runner's list of worker variables to pass on) may not name one of them, nor an env/file secret (`AGENT_LOOP_SECRET_*`): the run is refused. So no setting can make agent commits look like someone else's.
- **Default egress allowlist (T9):** the Anthropic API (`api.anthropic.com`), the code host (on GitHub: `github.com`, `api.github.com`, `codeload.github.com`, `objects.githubusercontent.com`), and common package registries (`registry.npmjs.org`, `proxy.golang.org`, `sum.golang.org`, `pypi.org`, `files.pythonhosted.org`, `crates.io`, `static.crates.io`). The profile's `egress.allow` adds to it. `egress.replace = true` replaces it.

A host with Docker advertises the capability `docker`. A stage with `runner = "docker"` requires it automatically. `agent-loop worker` adds `docker` to its `--capabilities` when `docker version` answers within 10 seconds. When `--capabilities` names `docker` and the daemon doesn't answer, the worker stops with an error before it polls, so a docker queue is polled only by a host that can run containers (FR-14 AC2) (#202 D9).

**The docker runner** (#202, #206, #207, #227):

- **Containers.** A run uses two containers, named `al-<run id>` (characters other than letters, digits, `_`, `.` and `-` become `-`) for the handler and `al-<run id>-egress` for the egress proxy. Both run with `--init`, `--cap-drop ALL`, `--security-opt no-new-privileges`, and the labels `dev.agent-loop.run=<run id>`, `dev.agent-loop.worker=<worker name>` and `dev.agent-loop.instance=<id>` (below). The handler's container uses `--log-driver none`, so Docker keeps no copy of its output; the run log goes through the redactor as in the local runner. `AGENT_LOOP_CLAUDE_SETTINGS` is not set: the container is the sandbox (#164 D7).
- **Mounts.** The worktree, and a fresh per-run directory in the runner's temp root, mounted at its own path. That directory holds a read-only copy of `input.json`, the `out/` directory and the result path, which `AGENT_LOOP_INPUT`, `AGENT_LOOP_OUT` and `AGENT_LOOP_RESULT` name. After the run the runner copies the result file and `out/` (regular files and directories only; links and other files are skipped) to the paths of the run's spec. The worker's own run directory (with `run.log`) is not mounted. Before the run the clone is made self-contained (`git repack -a -d`, then `objects/info/alternates` is removed), because the cache it shares objects with isn't mounted, and its local `credential.helper` is set to the in-container client (#164 D3, D4).
- **User, home and caches.** The container runs as the worker's uid and gid (`--user`), not the image's `agent` user, with `HOME=/tmp/agent-loop/home` and `TMPDIR=/tmp/agent-loop/tmp` in the container's own filesystem, and the caches in that `TMPDIR`. Coder runs set the six git variables with `GIT_CONFIG_GLOBAL=/tmp/agent-loop/gitconfig` (empty). The worker's `PATH`, `HOME` and other inherited variables are not passed: the image provides them. A worker running as root (uid 0) is refused a docker run ("the docker runner won't run a handler as root"), since `--user 0:0` would override the image's non-root user (#164 D6).
- **Network and egress.** The handler's container runs with `--network none`: no interface but loopback, no route and no DNS, so no gateway, Docker host address, Docker Desktop VM service or LAN address is reachable from it, on any Docker version. Its only way out is a tunnel: `tunnel.js listen` in its container listens on `127.0.0.1:3128` and passes each connection, as frames, over its `docker exec -i` stdin and stdout, which the worker joins to those of `tunnel.js dial` in the egress proxy's container. A frame carries a connection ID and data, with no destination: the dial side connects only to `127.0.0.1:3128` in the proxy's container, so anything a handler writes into the tunnel reaches the proxy and nothing else. A frame over 64 KiB or of an unknown type, or an open frame sent to the listen side, ends the tunnel. Both sides end when the handler's container stops, when the worker cancels them at the end of the run, or when the proxy's container is removed. No Docker network is created. The egress proxy is a `node` script from the stage's image, run with `--network bridge`, the only container of the run with a network, listening on its own loopback only. It allows `CONNECT` and plain HTTP only to a host the allowlist names (an exact name, or a subdomain for a `*.<domain>` entry, as in the Claude sandbox's allowlist; `LoopbackDomains` are refused even when listed), and answers 403 to every other request. It resolves an allowed name itself and refuses the request (403, "leads to a local address") when any address it resolves to, or an address literal, is loopback, private (RFC 1918), CGNAT, link-local (including 169.254.169.254), unique-local, unspecified, multicast or reserved, then connects to the address it checked, so a DNS-rebinding name can't lead it to the Docker host or the LAN. An allowlist entry for a LAN host therefore never works under docker. A plain-HTTP request goes upstream with the allowed URL's host as its `Host` header, whatever the client sent. A `CONNECT` tunnel can't be checked inside TLS, so a handler could still name another site on the same CDN in its TLS SNI or inner `Host`: the proxy doesn't intercept TLS. The handler gets `HTTPS_PROXY`, `HTTP_PROXY`, `https_proxy` and `http_proxy` set to `http://127.0.0.1:3128` and `NO_PROXY`, `no_proxy` set to `localhost,127.0.0.1,::1`, which the runner sets over any value the run's env gives (#164 D5, D13; owner ruling on review R11 and R12, 2026-11-30, replacing a per-run `--internal` network).
- **Limits and refusals.** The handler's entry script waits up to 30 s for the credential relay's socket and the egress tunnel, then exits 125 with "the run's credential helper or egress tunnel didn't start". The proxy must listen within 15 s (`ProxyStartLimit`) or the run fails with "the egress proxy didn't start". Git's credential client retries the socket for 30 s, each relay connection times out after 30 s, and a credential request is capped at 64 KiB. A run whose env, pass-on or cache values contain a newline or NUL is refused ("variable X has a newline"), which the local runner accepts, because the values reach the container through `--env` arguments and a shell-sourced file. The image must have `sh` and `node` on its `PATH`; its own `ENTRYPOINT` is ignored (the runner passes `--entrypoint sh` for the handler and `--entrypoint node` for the proxy) and its `CMD` is replaced (#164 D12). After a `CLOSE` frame, a socket that hasn't flushed within 30 s (`flushMs`) is destroyed and any data it still queued is dropped. `AGENT_LOOP_TUNNEL_FLUSH_MS` overrides the value, for tests: a non-number or 0 falls back to 30000 and a negative value fires after about 1 ms. Both sides read it, and the listen side runs through `docker exec` in the handler's container, so a run environment that sets it changes the listen side's limit. The worker never sets it (#260 D1).
- **Skip-permissions.** The runner sets the reserved variable `AGENT_LOOP_SANDBOX=docker` (INTEGRATION-SPEC §3.1). It is refused in a run's env or pass-on list, never passed by the local runner and not given to the setup hook. `agent-loop-claude` reads it as Claude Code's `--dangerously-skip-permissions`, passed instead of `--permission-mode acceptEdits` and with no `--settings`, and logs `running claude with --dangerously-skip-permissions: the docker runner's container is the sandbox (AGENT_LOOP_SANDBOX=docker)`. Because the variable could be set by hand, it trusts it only when it appears to be in the docker runner's container: it runs on Linux, `/.dockerenv` exists, and no interface but loopback is up or has an address. Otherwise the run is `failed` with `AGENT_LOOP_SANDBOX=docker, but this is not the docker runner's container: <reason>`. It also fails when `AGENT_LOOP_CLAUDE_SETTINGS` is set too (`AGENT_LOOP_SANDBOX and AGENT_LOOP_CLAUDE_SETTINGS are both set; only one runner sets each`) and on any other value (`AGENT_LOOP_SANDBOX="<v>" is not a sandbox this handler knows`). These checks can't prove it, but a process that can fake all three is already isolated. `--unsandboxed` changes nothing in a docker run: the container mode wins and no unsandboxed warning is logged (#206 D1 to D4, #202 D10).
- **Sweep.** A worker that advertises docker removes containers (and networks, for a runner that adds one; none today) left by a worker that died, when it starts and every 5 minutes (`SweepInterval`). A failure is logged to stderr and doesn't stop the worker. A container is removable when its run ID isn't one this process's runner is running now (tracked in memory from the start of `Run` to its return; Temporal isn't asked) and its owner is gone. Ownership is per worker process, not per name, because two workers may share a name (§6.4): at start the process makes a random instance ID, labels every container it creates with `dev.agent-loop.instance=<id>`, and holds an exclusive `flock` on `<id>.lock` in `$XDG_STATE_HOME/agent-loop/instances` (default `~/.local/state/agent-loop/instances`) for its lifetime. Among the containers with its worker name, a sweep removes one only if its instance's lock file exists and can be locked (that process is gone), or the instance is its own and the run isn't active here. A container with no instance label, a missing lock file or a lock held by a live process is left alone. A listing line that isn't exactly `id<TAB>run<TAB>instance` with all three set is skipped, never removed (#207 D1 to D6).
  - A worker takes its lock once at start (`Docker.Open`, called from `agent-loop worker` when it advertises docker). If it can't be taken (unwritable state directory, no `flock`), the worker fails to start with `instance lock: ...`. `Run` and `Sweep` return an error if `Open` didn't succeed, so no container is made without the instance label (#207 D7).
  - A starting worker creates its file as `<id>.starting`, takes the flock, then renames it to `<id>.lock`; sweeps look only at `*.lock`, so they never probe an unlocked file. A `.starting` file left by a crash between the two is harmless and isn't cleaned up (#227 D2).
  - After a sweep removes a dead instance's containers and networks, and every listing and removal succeeded, it deletes that instance's lock file (#207 D5). Any other lock file it can lock is deleted only after listing containers and networks by `dev.agent-loop.instance=<id>` alone (any worker label) and finding none (#227 D1). If a listing or removal fails, the file is kept and the sweep reports the error, because a crashed worker with another name leaves containers this sweep can't see by worker label, and the file lets that worker's restarted sweep remove them. After locking, the path must still name the locked file (`os.SameFile`).
  - `Close` releases the lock and deletes its file only when listing by its instance label finds no container or network (30 s limit). If any remain or the check fails, the file stays, and a later sweep by a worker of the same name removes the leftovers, then the file (#227 D3).

### 7.3 Credentials in a run

- The worker gets a short-lived token from `SecretStore` for the stage's identity only: coder for implement, address and mint, and reviewer for review. Handlers get a narrowed token: read access for every stage, plus push for the coder stages. The review handler gets no push token at all (FR-13 AC2). Write access to issues and pull requests stays with the worker (T21, INTEGRATION-SPEC §3.4, §9.1).
- The loop identity's credentials never reach a runner (§8.8). Only adapter activities in the worker use them.
- Git gets the token through a credential helper served by the worker over a per-run socket in the run's temp directory (the only agent-loop socket the sandbox allows; in a docker run the socket is in the container's temp directory, `/tmp/agent-loop/git.sock`, not a bind-mounted host socket, which Docker Desktop on macOS refuses with `ENOTSUP`: a relay (`node`, from the image) listens on it, the worker answers each request over the relay's `docker exec -i` stdin and stdout, and git's helper is a `node` client script in the container, #202 D1), not an environment variable, so it doesn't show in process listings, the environment, or handler output. This is not a secret from the handler: any process in the run can ask the helper (`git credential fill`) and use the token directly. The helper keeps the token out of logs and lets the worker issue a fresh token when the old one is near its one-hour expiry. What the token can do is limited by its scope and by the code host's rulesets, not by the helper.
- The coder handler token is limited to the project's repository with `contents: write`, `metadata: read` and read access to issues and pull requests (INTEGRATION-SPEC §9.1). It can't open changes or reply: the worker does that with a separate token (T21, I2). Because `contents: write` on GitHub also allows pushing to any branch, creating tags and releases, and merging pull requests, rulesets limit it: the loop's branch prefix accepts pushes only from the coder and owners, and the base branch and tags refuse it (INTEGRATION-SPEC §9.8, I10). It has no `workflows` permission, so it can't change `.github/workflows/` (T18, T19).
- The **coder worker token** (never given to a handler) has `pull requests: write`, `issues: read` and `contents: write`. It opens changes, posts replies, and pushes the worker's own conflict-free base merges (§8.1 cause 3, D41, INTEGRATION-SPEC §5.3, §9.1). It is issued for each of those activities and revoked when the activity ends. The loop identity is never used to push, even for a base merge (§8.8).
- At the end of every run, the worker revokes every token it issued for that run (`SecretStore.Revoke`). So a process the handler left behind can't keep pushing, and a head move seen after the run can't come from that run's token (INTEGRATION-SPEC §9.8, I11).
- In a docker run, the read token (`GH_TOKEN`) and the values of passed-on worker variables reach the handler through a 0600 file copied into the container by `docker cp` from stdin. The entry script sources and deletes it, then runs the handler, so the handler's environment has `GH_TOKEN` (INTEGRATION-SPEC §3.1) but the container's configured env (`docker inspect`), the `docker` arguments and the image don't (NFR-4, #202 D2).
- Every log line and stored handler output passes through a redactor that knows the run's tokens (§8.7, FR-13 AC3).

## 8. Ordered rules

These are the rule orders that D17 and D27 moved here from the product spec. Each rule's outcome is in the product spec. Only the order is defined here.

### 8.1 Merge-condition failures (FR-7 AC6, D17)

The merger checks the conditions right before merging. When one fails, it acts on the **first** cause in this list that holds. Each run handles one cause, then the conditions are checked again from the top. It never force-pushes.

1. **Untrusted commit** (FR-13 AC5): escalate.
2. **Head moved after the review** (FR-7 AC1, AC5): back to `in_review`. The kind follows FR-6 AC6 (`owner_push` after an owner push, otherwise `round`). Not escalated.
3. **Head lacks the base tip**, with or without conflicts (FR-7 AC4, AC8): go to `addressing` for a base update only (FR-5 AC6, D41), then a `base_update` review. Without conflicts, the worker merges the base itself as the coder identity, in a deterministic activity with no agent run (INTEGRATION-SPEC §5.3). With conflicts, an address run in `base_update` mode resolves them. Open manual comments wait for the next check. If `max_base_updates` is used up, escalate instead (FR-6 AC7). The daily-limit check (§8.2) runs before the address run and before the review, but not before a conflict-free merge, which is not an agent run.

   **Agent-run budget.** A conflict-free base update costs one agent run (the `base_update` review), and one with conflicts costs two. A typical item uses implement (1), one to three counted reviews (1–3), up to two address runs (0–2) and one conflict-free base update (1): about 3 to 7 agent runs. So the default daily limit of 20 (D35) covers about 3 to 6 items a day, against about 2 to 5 when every base update was an agent run.
4. **A manual review comment isn't cleared** (FR-7 AC9): go to `addressing` to answer it, then a `manual_reply` review (FR-7 AC10). If the only manual comments that aren't cleared are empty "changes requested" reviews, which only a human's dismissal clears, escalate naming them instead (D43, INTEGRATION-SPEC §9.6).
5. **A gate failed, branch protection refused, or the merge call failed**: escalate. A merge call refused as not mergeable is first re-checked from the top: the merger reads the change again, and escalates for cause 5 only if causes 1 to 4 still don't hold (INTEGRATION-SPEC §8.3 `MergeOutcome`). So a base that moved between the check and the call goes to cause 3, not to an escalation.
6. **A required gate has no result yet**: stay in `merging` and check again each poll interval, until the merge stage's time limit escalates the item (FR-16 AC1). The poll interval (default 60 s) is shorter than the supervisor interval, so this meets FR-7 AC6's "each supervisor interval" with room to spare.

Why this order. It is the order the owner confirmed as product behaviour (D17), carried over from the product spec. Trust comes first because nothing else may run on an untrusted change. A moved head comes before everything that depends on the reviewed head. The base update comes before manual comments so that the coder answers them on code that already contains the base, and the reviewer's `manual_reply` ruling covers the head that will merge. The other order costs the same number of runs but would rule on replies made against out-of-date code.

### 8.2 Next stage after a wait (FR-10 AC2, D27)

Whenever an item leaves `blocked`, `escalated`, `paused` or `waiting_limit`, the next stage is the **first** rule that holds:

1. Resumed after a round-limit escalation with a blocking finding (FR-6 AC3): an address run (FR-10 AC5), even if the head moved.
2. The item has no change: implement.
3. An address run replied to manual review comments and no review has ruled on those replies yet: a review of kind `manual_reply` (FR-4 AC8, FR-6 AC6).
4. The change's head has no review yet: a review. Its kind follows FR-6 AC6.
5. The latest review left a blocking finding: an address run.
6. Otherwise: merge, which checks §8.1 from the top.

The chosen stage then passes two checks, in this order:

- If it is a counted round (kind `round`) and the round allowance is used up, the item is escalated naming the cause (FR-6 AC8). Resuming it is a round-limit resume (FR-10 AC5). Open manual comments don't suspend this (D31 as amended).
- If it is an agent stage and the daily limit is reached, the item goes to `waiting_limit` (FR-16 AC3).

The same two checks run before every agent stage, not only after a wait.

### 8.3 Pre-stage trust check

Pushes by anyone other than the coder identity and the owner accounts are refused by the code host's branch ruleset (T19), which `project validate` checks. Before implement, address or merge, the loop still checks the change (FR-13 AC5, AC6):

1. A change from a fork is untrusted.
2. The push rule must still be in force and unchanged since the branch was created. Otherwise the commits since the last trusted head are untrusted, unless they are in the item's approved commits.

`CodeHost.Trust` makes these checks (INTEGRATION-SPEC §9.8). An untrusted change escalates the item, naming the cause and the commits. The verified author isn't used on GitHub, because agent commits made with local git aren't signed. A code host without an equivalent push rule must check pushers or verified authors in its adapter instead, and declares which it uses through `Capabilities()`. On GitHub the push rule is the push record (product spec D40).

Who pushed a head (coder or owner) decides the review kind (FR-6 AC6) and is part of trust. On GitHub it is worked out from the loop's own run records, as INTEGRATION-SPEC §9.8 (I11) says.

## 9. Idempotency and durability

- **Every write has an idempotency key** derived from the workflow ID, the claim number (§6.1) and the decision that made it, for example `item/p/42#1:escalate:7`. Adapters check before writing:
  - Comments and created items carry a hidden record marker that holds the key (INTEGRATION-SPEC §6.1: on GitHub, `<!-- agent-loop:v1 {json} -->`). A retry looks for the marker in the fixed place for that record type (INTEGRATION-SPEC §6.1) and returns the existing object.
  - Markers are set-to-value, so applying one twice is a no-op.
  - Merge is pinned to a commit (FR-7 AC5). A retry finds the change already merged at that commit and succeeds.
- **Materialise** records the plan key and task key in each created item (FR-17 AC3). It validates the whole task list before the first write (FR-17 AC6). Its keys are `plan/<project>/<plan-key>:task:<task-key>`, `…:dep:<task-key>:<blocking item>`, `…:ready:<task-key>` and `…:tracking`. They carry no run or attempt, so every run and every restart after a fix finds the items an earlier one created. A planning run's idempotency key is `<workflow id>#<mint id>:<verb>:<seq>`, with the mint ID in the claim number's place. A mint's verbs are `open_proposal:<branch>` and `label_proposal:<proposal>`. An abandon's comment keys are the decision's key (`<workflow id>#<mint id>:record:abandoned:<decision number>`, the planning key format above) with `:proposal` or `:tracking` added, for example `mint/<project>#mint-1:record:abandoned:3:proposal` (INTEGRATION-SPEC §8.3). The comment carries the key in its record, so a repeat finds it. `CommentPlan` finds the plan's tracking item with `WorkTracker.FindItem` and the key `…:tracking`, comments on it if there is one, and leaves it open. A tracking item or proposal the tracker no longer has (`ErrNotFound`) counts as done for the abandon comment.
- **Follow-ups** use the key `followup:<change>` (FR-8 AC3).
- **Stage results** are recorded in workflow history the moment the activity returns. A crash after that never reruns the stage (NFR-1). A crash during a run reruns it in a new session (§6.5), and the implement stage first adopts an existing change (FR-3 AC3).
- **Review rounds** are counted from the structured review results in the code host (FR-6 AC5), and checked against the workflow's own count on reconcile. On a mismatch, the code host wins and the decision log records it.

## 10. Read model and decision log

The projection is written by a `RecordDecision` activity after each `Decide` call.

**Who owns which state.** Each piece of state has one owner. The others hold copies.

| State | Owner (source of truth) | Copies | If the owner's copy is lost |
|---|---|---|---|
| Claim, labels (markers), item and change open or closed, dependencies | Tracker and code host | Workflow state | Never lost: the tracker is durable |
| Rounds used, findings and their statuses, manual rulings | Review records in the code host (FR-6 AC5, INTEGRATION-SPEC §6.3) | Workflow state | Never lost. On a mismatch the code host wins (§9) |
| Approved commits (FR-13 AC6), escalation reason, claim number | `approved_commits` and `status` records on the item | Workflow state | Never lost |
| Current lifecycle state, current stage, attempt count, stage deadline, pending timers, round allowance added by resumes | Running workflow (Temporal) | Projection `items` | Rebuilt by the full reconcile from the tracker records above. Attempt counts and deadlines restart, as after an owner resume (FR-10 AC8) |
| Cursors, WIP, daily count | `ProjectWorkflow` (Temporal) | none | Cursors: a full reconcile replaces them. Daily count: rebuilt from the day's `stage_runs` rows |
| Decision log, stage-run history, run logs | Projection database and log files | none | Lost. Temporal history isn't a backup: closed workflows are deleted after the namespace retention period, and continue-as-new drops earlier history. The owner backs up the projection database like any other local data |

The round allowance added by resumes is also recorded in each `resume` status record (`rounds_added`), so a lost workflow can rebuild it from the tracker.

| Table | Contents |
|---|---|
| `items` | project, item key, state, round, rounds allowed, blocking count, host, entered-state time, next action, wait reason |
| `decisions` | item, time, event, tracker state seen, stage result reference, actions (NFR-5) |
| `stage_runs` | item, stage, kind, attempt, host, start, end, result, redacted log path (FR-11 AC2) |
| `hosts` | name, capabilities, last seen, last check result |
| `plans` | One row per mint, keyed by project and mint ID: plan key, state, proposal reference, created items (JSON), escalation or refusal reason, decision number, update time. A mint that continues an escalated plan writes a new row for its mint ID, and the old row keeps the state its mint ended in. A planning decision goes in `decisions` with workflow ID `mint/<project>`, the mint number as the claim and the mint ID as the item, so `agent-loop log mint-<n>` shows it |
| `rulesets` | project, ruleset ID, `updated_at`, bypass list (JSON): the owner's last read of the project's rulesets (INTEGRATION-SPEC §9.8 step 8). Each owner read replaces the project's rows |

The `rulesets` table was added without a schema version change (it is additive, so the version stays 1). If the projection is lost, every ruleset whose bypass list the loop app can't see is unverified until the owner reads them again. `project validate` opens the projection to read the record, and reports `projection_unavailable` when it can't.

The board shows a project's planning in its header line: `minting` while a mint runs, `mint_escalated (<reason>, mint-<n>)`, and `plan_proposed (<plan key>, mint-<n>, proposal <ref>)` for each open proposal. Each planning wait has a next action, printed after `->`: minting "the minter proposes a plan", `plan_proposed` "merge the proposal to approve it, or close it to reject it", `materialising` "materialise creates the task items", `materialise_escalated` "merge a fix to the plan, or run agent-loop plan abandon <key>", `mint_escalated` "run agent-loop mint again". Mint notifications name the mint (`Mint mint-<n>: …`) instead of an item, with the escalation reason text when there is one, and a fixed sentence for `mint_refused` and `complete`. A plan escalation's notification names the plan and the reason and, for an invalid task list, the first problems, and says to merge a fix or abandon the plan (FR-10 AC1).

The board's HOST (FR-11 AC1) is the worker's `--name`, by default the OS host name, the name the `hosts` table uses. The worker records it on the stage run when the `RunStage` activity starts; a failure to record it doesn't fail the run. The board shows the host of the item's stage run that hasn't ended, and `-` when no stage runs.

SQLite in v0.1 (the path is the deployment config's `[projection] path`, §13). The same SQL runs on Postgres from v0.3.

## 11. Local API and CLI

The server serves gRPC on a Unix socket, `~/.config/agent-loop/api.sock`, in a directory with mode `0700`, and the socket itself is `0600`. Handler sandboxes deny the socket's directory (§7.2), so a sandboxed agent can't open it, even though it runs as the same user. With no home directory, `server init` writes the socket as an absolute path to `api.sock` beside the config file instead (§13). It refuses that socket path, naming it and writing no config, when it doesn't fit a Unix socket address with its terminating NUL: at most 103 bytes on macOS, 107 on Linux (#139). Only that path is checked: `server init` doesn't check the `~` default it writes when there is a home directory, or the socket of a config it keeps, and `server start` fails to listen on a socket path that is too long (#139 D2). `api.Listen` and `api.Dial` refuse a socket path of `sun_path` bytes or more, before touching the file system or the network, with `api: the API socket path <path> is <n> bytes, too long for a Unix socket (at most <limit> here)`, so the server and the client say the same as `server init` (#174 D1). The secrets path gets the same treatment, without the length limit (§13). The HTTP/JSON gateway is off by default. When the owner turns it on, it listens on `127.0.0.1` and needs a bearer token from the deployment config. The CLI is a thin client.

Some commands don't need the server. `init`, `project validate`, `plan validate` and `run --dry-run` run in the CLI process with the deployment config, the profile and the `SecretStore`, so they work before `agent-loop server start` (getting-started guide §3–§4).

| Command | API call | Effect |
|---|---|---|
| `agent-loop board [project]` | `Board` | Reads the projection and live workflow queries (FR-11 AC1, AC4). While a project workflow runs but hasn't registered its state query yet, the project line reads "state unknown: project X is starting: try again in a moment". After the projects it prints a `Hosts` section, also when the board is limited to one project (hosts are deployment-wide): NAME, CAPABILITIES (comma-separated), HEALTH (`healthy` or `unhealthy`) and LAST SEEN (time since, in whole seconds, for example `40s ago`); with no hosts it prints `no workers have started`. `BoardReply.hosts` carries name, capabilities, healthy and `last_seen_seconds_ago` (#162 D5) |
| `agent-loop item pause\|resume\|abort <item>` | `ItemCommand` | Signal to the `ItemWorkflow` |
| `agent-loop project pause\|resume <project>` | `ProjectCommand` | Signal to the `ProjectWorkflow` |
| `agent-loop pause\|resume` | `DeploymentCommand` | Signal to the `DeploymentWorkflow` |
| `agent-loop mint <project>` | `Mint` | Starts the `MintWorkflow`, or says why it can't (FR-9 AC1). A refusal exits 1 and prints `agent-loop mint: mint refused (<reason>): <explanation>`, and the API answers `FailedPrecondition`. A start prints `Started mint/<project>` and exits 0 |
| `agent-loop plan abandon [--project <name>] <plan>` | `PlanAbandon` | FR-17 AC9. The plan is named by its key. `--project` may be left out when exactly one project is registered. Success prints `Abandoned <workflow id>` (for example `Abandoned plan/p/003-auth`) and exits 0. A refusal exits 1 and prints `agent-loop plan abandon: <message>`: "plan X is in S: only a plan in materialise_escalated can be abandoned" for another state, "plan X of project P isn't waiting for the owner: ..." when the plan has no running workflow, "name the plan's project with --project: registered projects are p, q" (InvalidArgument) when several are registered, and "no projects are registered, so there is no plan to abandon" (FailedPrecondition) when none is |
| `agent-loop plan validate [--profile <path> \| --project <name> [--config <path>]] <dir>` | local | FR-17 AC6 (plan D11). Checks the plan directory's `tasks.yaml` against every INTEGRATION-SPEC §7 rule, with the types of the profile (`--profile`, default `.agent-loop.toml` in the current directory) or of a registered project (`--project`). The plan key is the directory's name. External `depends_on` refs are checked on the project's tracker only with `--project` (`#17` is item `17`); otherwise the output says how many weren't checked. It prints one `error   <rule>: <location>: <message>` line per problem and exits 1, then a summary line `<dir>: <n> problem(s)`, or prints `<dir>: valid, <n> task(s)` and exits 0. A usage error exits 2. A missing or symlinked `tasks.yaml`, an unusable profile, or a tracker it can't read also exits 1 (#166 D1–D5) |
| `agent-loop server init` | local | Writes the deployment config and starts Temporal (T2). Doesn't start the server. It creates the projection database's directory (mode `0700`), checks that it can create a file there (a temporary `.probe-*` file, removed at once), and prints `Projection database: <path>`. For a new config it picks the path as §13 says. With an existing config whose projection directory fails the check, it exits 1 and names `[projection] path` in that file; it never rewrites an existing config. A value it would write that isn't valid UTF-8 (in practice a projection path from `XDG_STATE_HOME` or `--config`) is refused with an error naming it, and no config is written, since a TOML file must be valid UTF-8. With no home directory it writes `[api] socket` as an absolute path (§13) |
| `agent-loop server start` | local | Starts the server, which loads every project registered in the deployment config |
| `agent-loop worker --capabilities <list> [--name <name>]` | local | Starts a worker (§3, §6.4). `--name` is trimmed and defaults to the OS host name. An empty name, or no `--name` when the OS host name can't be read, is a usage error (exit 2) naming `--name` (#162 D1). Its start line reads `agent-loop worker <name>: project ..., capabilities ..., queues ...` (#162 D10) |
| `agent-loop init` | local | FR-1 AC5. Runs on the owner's machine with the owner's login, asking before each tracker change (INTEGRATION-SPEC §12.2). Registers the project in the deployment config, then runs `project validate` locally |
| `agent-loop run --dry-run <project>` | local, plus `Board` if the server runs | FR-1 AC6. One supervisor pass through write-recording adapters: nothing is written and no handler starts. Claimed items' states come from the server. When it isn't running, the output says so and lists only the candidates. The candidates are the open items with the ready marker (`WorkTracker.Candidates`), with or without the server, and the heading says so: "Candidates (open items with the ready marker), in pick order:". When the board reports that the project is starting or not running, the Server line gives that reason on its own ("Server: project X is starting: try again in a moment, so ..."); a failed dial or call reads "the server isn't running ..." |
| `agent-loop project validate [--owner-login [--oauth-client-id <id>]] <project>` | local | FR-1 AC2 (applies to docker stages too: validate doesn't look up a docker stage's command on the host, since it lives in the image. It checks that the Docker daemon answers (`docker version`), else `docker_unreachable`, and that the stage's image is local (`docker image inspect`), else the warning `image_not_local`, saying the first run pulls it), FR-13 AC1, AC4, NFR-4 AC1. `--owner-login` also reads and records the rulesets' bypass lists with the owner's login (INTEGRATION-SPEC §9.8 step 8) |
| `agent-loop host check` | local | FR-14 AC4 (v0.3). `help` marks it "(v0.3, FR-14 AC4)", as it marks `mint` and `plan` with their release |
| `agent-loop sign [--binary <path>] [--identity <name>] [--keychain <path>]` | local | macOS only; elsewhere it exits 1. Signs the binary (default: the running one) with the self-signed certificate (`--identity`, default `agent-loop code signing`, in the default keychain or `--keychain`, which must be on the keychain search list) and the identifier `dev.agent-loop`, creating the certificate if needed (§7.2). Symlinks are resolved, for the default and for `--binary`, so the file a link points to is signed beside itself and the link is kept: after `brew install` or `brew upgrade` it signs the Cellar binary |
| `agent-loop log <item>` | `ItemLog` | FR-11 AC2 |

API commands act as the owner. In v0.1 the API is reachable only through the Unix socket, or the token-protected gateway if the owner turns it on. Remote access (v0.3) needs authentication, and is an open question (Q5).

## 12. Notifications

`Notify` actions go through the `Notifier` port to every channel in the deployment config. In v0.1: macOS desktop (through `osascript` or `terminal-notifier`), and a mention of the owner in the escalation comment.

For a remote server (v0.3, FR-11 AC5), the owner's machine runs `agent-loop notify-agent`, which polls the API over an outbound connection and shows desktop notifications. No inbound access is needed.

## 13. Configuration

- **Deployment config** (`~/.config/agent-loop/deployment.toml`): Temporal address and namespace, projection DB, API socket and optional gateway, notifiers, secret-store backend, deployment limits, and the registered projects (`[projects.<name>] profile = "<path to .agent-loop.toml>"`). `agent-loop init` adds the entry (FR-1 AC1, AC5). The server reads each profile from that path when it starts.
- **Deployment limits** (`[limits] agent_runs`): the deployment-wide agent-run slots, default `4`, from 1 to 32 (FR-16 AC2, v0.2 plan D7). A profile's `limits.agent_runs` can't exceed it. `server start` sends it to `DeploymentWorkflow` with signal-with-start, so a change applies to a running deployment at the next server start. Lowering it stops no running stage (#161 D4).
- **Projection path** (`[projection] path`): the default is `~/.local/state/agent-loop/projection.db`. When `server init` writes a new config it starts from `$XDG_STATE_HOME/agent-loop/projection.db` instead if `XDG_STATE_HOME` is set to an absolute path (an empty or relative value is ignored), and writes that path to the config in full; it doesn't also try `~/.local/state` then. When that directory can't be created or written to, it uses `~/Library/Application Support/agent-loop/projection.db` on macOS, then `projection.db` in the deployment config's directory (`~/.config/agent-loop` by default, which server init has just created and the sandbox already denies, §7.2) on any platform, and says which places it skipped (§11). With no home directory it skips each `~/` candidate with one line, `Can't find the home directory (<error>); skipping <candidate> for the projection database` (#139 D3).
- **API socket** (`[api] socket`): the default is `~/.config/agent-loop/api.sock` (§11). When `server init` writes a new config and there is no home directory to expand `~` with, it writes `[api] socket` as an absolute path to `api.sock` in the directory that holds the config file (`--config`), as it writes the projection path in full. That directory is agent-loop's config directory, which the handler sandbox already denies (§7.2). `server init` creates that directory with mode `0700` when it is missing; an existing directory keeps its mode until the server opens the socket, which narrows the socket's directory to `0700` (§11) (#134 D2, implemented in #139).
- **Secrets path** (`[secrets] path`, env-file backend only): the default is `~/.config/agent-loop/secrets.env`. When `server init` writes a new config with the env-file backend and there is no home directory to expand `~` with, it writes `[secrets] path` as an absolute path to `secrets.env` in the directory that holds the config file, as it does the API socket, and says so. With a home directory it leaves the path to the default, and the Keychain backend gets none. The projection path, API socket and secrets path are the only `~` defaults a new config names (#139 D4).
- **Project profile** (`.agent-loop.toml` in the repository): the tracker and code-host adapters and their settings, the marker mapping, identities and owner accounts, the base branch, merge method, limits, stages (command, capabilities, runner, time limit), egress additions, cache variables, image (v0.2), source of truth (v0.2) and timezone. The full key list is below. INTEGRATION-SPEC §13 repeats the contract-relevant keys.

```toml
[tracker]
adapter = "github"            # later: "jira"
repo    = "owner/agentMaster"

[code_host]
adapter = "github"
repo    = "owner/agentMaster"

[markers]                     # marker → tracker representation
ready       = { label = "ready" }
in_progress = { label = "in-progress" }
needs_owner = { label = "needs-owner" }
# jira example: ready = { status = "Selected for Development" }

[identities]
coder    = "secret://github-app/coder"
reviewer = "secret://github-app/reviewer"
loop     = "secret://github-app/loop"
owners   = [{ login = "mayur-github-login", id = 1234567 }]   # matched by id (INTEGRATION-SPEC §13)
```

**Profile keys.** Every key the product spec makes configurable, with its default. `project validate` rejects unknown keys and values outside the range. Defaults and ranges come from the product spec where it gives them (the Product column). The other ranges are proposals of this spec.

| Key | Default | Range or values | Product |
|---|---|---|---|
| `base_branch` | the repository's default branch | | FR-1 AC4 |
| `branch_prefix`, `plans_dir` | `agent/`, `plans/` | | INTEGRATION-SPEC §3.3, §7 |
| `types` | `["feature", "bug"]` | type markers that exist | FR-2 AC1 |
| `priority` | `["type:bug", "type:feature", "oldest"]` | an ordered list of type markers, then `oldest` or `newest` | FR-2 AC2 |
| `wip` | `2` | 1 to 20 | FR-2 AC3 |
| `max_rounds` | `3` | 1 to 10 | FR-6 AC1 |
| `blocking_threshold` | `4` | 1 to 5 | §5, FR-6 AC2 |
| `resume_rounds` | `1` | 1 to 5 | FR-10 AC5 |
| `max_base_updates` | `3` | 1 to 10 | FR-6 AC7 |
| `merge_method` | `squash` | `squash`, `merge`, `rebase` | FR-7 AC7 |
| `follow_up.type` | `feature` | a configured type | FR-8 AC5 |
| `follow_up.ready` | `false` | `true`, `false` | FR-8 AC2 |
| `limits.daily_agent_runs` | `20` | 1 to 1000. `0` and `off` are rejected | FR-16 AC3, D35 |
| `limits.daily_spend` | none | an amount in the currency handlers report (INTEGRATION-SPEC §5.1 `usage`) | FR-16 AC3 |
| `limits.provider_wait` | `7d` | `1h` to `30d`, a Go duration or whole days (`3d`) | PRODUCT-SPEC FR-16 AC5 (v0.2) |
| `limits.agent_runs` | `2` | 1 to the deployment limit (default 4) | FR-16 AC2 (v0.2) |
| `timezone` | the server's local time zone | an IANA name | FR-16 AC4 |
| `intervals.supervisor`, `intervals.poll` | `10m`, `60s` | `1m`–`60m`, `15s`–`10m`, poll not longer than supervisor | FR-12 AC1, §6.2 |
| `stages.<stage>.*` | INTEGRATION-SPEC §13 | | FR-16 AC1 |
| `stages.<stage>.image` | none | a container image reference with no whitespace. Required when `runner = "docker"`, rejected for any other runner and on `stages.merge`. The project's image extends the base image `ghcr.io/mayusuk/agent-loop-base:<version>` (T10, v0.2 plan D9, #163 D5) | FR-1 AC2 (v0.2) |
| `source_of_truth` | none (minter disabled) | an ordered list of paths. With none, or with no `mint` stage command, `mint` is refused with `minter_disabled` | FR-9 AC1, AC2 (v0.2) |
| `caches` | `[]` | a list of unique environment variable names (`^[A-Za-z_][A-Za-z0-9_]*$`), not one the runner sets itself, a secret, an inherited variable (`PATH`, `HOME`, ...) or a default cache | §7.2 |
| `markers`, `identities`, `gates`, `manual_comment_bots`, `egress` | INTEGRATION-SPEC §13 | | |

Both files are checked against JSON Schemas in `internal/profile`. `project validate` also calls each adapter's `Validate` and `Capabilities` methods, so adapter-specific settings are checked by the adapter that owns them.

## 14. Testing

CI and `.wf.toml` both run `sh scripts/validate-plans.sh` after `build` and before `tests`. It builds `agent-loop` once and runs `plan validate --profile .agent-loop.toml` on each `plans/*/`, reports every invalid plan and then exits 1, and prints `no plans under plans/` and exits 0 when there are none. A Go test makes the same check. The repository's sample plan is `plans/example/`, a two-task plan that documents the layout: a plan added by an ordinary PR is never materialised, since materialise runs only on a merged plan proposal (FR-17 AC1).

| Level | What | Where it runs |
|---|---|---|
| Core unit tests | Table tests over `core.Decide` for every lifecycle edge, the §8 orders, and every FR-12 AC4 row | Every commit, fast |
| Workflow tests | Temporal test environment with fake adapters and a fake runner. Includes replay tests against recorded histories | Every commit |
| Scenario tests | Sections 11.1–11.3 scripted against the fake adapters, including worker kills (NFR-1 AC1) and blocked inbound network (NFR-4 AC2) | Every commit |
| Conformance suite | One suite of behaviours every `WorkTracker` and `CodeHost` must show: compare-and-set claim, idempotent writes, trust checks (INTEGRATION-SPEC §11), manual-comment clearing, pinned merge. Runs against `fake`, and against `github` on a sandbox repository | Fake: every commit. GitHub: nightly (not yet scheduled, release-gate plan D6) and before a release (tier 2 below) |
| Platform | The suites on macOS and Linux runners (NFR-3 AC1) | CI |
| Live tier 0: preflight | Credentials present, GitHub Apps installed, `agent-loop init --check` and `project validate` on both sandbox repositories, Docker and Temporal answer | Before every `vX.Y.0` release (the release gate) |
| Live tier 1: Temporal | `TestLiveTemporal_*` | The release gate |
| Live tier 2: GitHub adapter | `TestLiveConformance` (C1 to C23) on the sandbox repository | The release gate |
| Live tier 3: scenario | `TestScenario11_1_Live`, `TestScenario11_1_Live_Step9` and `TestScenario11_2_Live`, with scripted handlers | The release gate |
| Live tier 4: real delivery | `TestRealDelivery_Live` (`cmd/agent-loop`): the real loop with `agent-loop-claude` on every stage, on the seed project, once with the local runner and once with the Docker runner. It checks outcomes, not text: every issue merges within a deadline with the project's `ci` green, each was reviewed and every blocking finding answered, the board showed a state and a next action or wait throughout, and the step-8 credential check passes | The release gate |

The release gate runs tiers 0 to 4 in order and stops at the first failed tier. Every tier is required, including the real Claude run (release-gate plan D3). A skipped test fails its tier, except §11.2 step 10, whose mint skip is allowed until a starter `mint` handler exists. Tier 4 resets and retries a failed issue once before the tier fails. The tiers use two sandbox repositories: `agent-loop-sandbox` for tiers 2 and 3, and `agent-loop-e2e-project` for tier 4. The latter is seeded from `testdata/e2e-project/` in this repository, which has its own `go.mod` (release-gate plan D12). `reset` returns its `main` to the seed tag by a force push of the owner account; setup protects the base branch so that only admins may bypass, and only the gate uses that repository (release-gate plan D9). Locally one process runs the tiers in order; in GitHub Actions each tier is its own job, because a job lasts at most 6 hours, and a final job reads every tier's result (release-gate plan D10). `docs/LIVE-SCENARIO.md` is the setup guide.

The fake adapters are scriptable: a test can make "the owner" or "another human" push, label, comment, resolve and merge, so every manual-action row can be tested.

## 15. Release mapping

| Release | Technical scope |
|---|---|
| v0.1 | Core, `ItemWorkflow`, `ProjectWorkflow` (single project), `DeploymentWorkflow` (deployment pause only, FR-10 AC3), GitHub and fake adapters, the GitHub `init` steps, `LocalRunner` with the Claude sandbox, SQLite projection, Keychain and env secrets, desktop and tracker notifiers, CLI (including `init` and `run --dry-run`, D39) and local API, conformance suite. The first release of the starter handlers, `agent-loop-claude` 0.1.0 (D38), ships with v0.1 (owner decision X7, 2026-11-15): §11.1 and the getting-started guide use them. It was released from the then-separate `agent-loop-handlers` repository to the same Homebrew tap as agent-loop, `mayusuk/homebrew-tap` (`brew install mayusuk/tap/agent-loop-claude`; owner decision, 2026-11-25); building it with `go install` stays the alternative |
| v0.2 | The starter handlers merged into this repository as `handlers/` and released with agent-loop (T0, v0.2 plan D14), `MintWorkflow` and `agent-loop mint`, `MaterialiseWorkflow` as a long-lived plan workflow per proposal (restarts on a merged fix, `agent-loop plan abandon`, tracking item closing), `agent-loop plan validate`, capability task queues across several hosts on one machine (`worker --name` and `--capabilities`, the hosts table and board, capable-host waits), agent-run slots (including deployment-wide slots in `DeploymentWorkflow`), provider-limit waits (`waiting_limit` with reason `provider_limit`), `DockerRunner` and the base image (`ghcr.io/mayusuk/agent-loop-base`). The starter handlers have no `mint` handler yet, so §11.2 step 10 mints with a scripted handler: `TestScenario11_2_Step10_...` and `Step11_...` in `internal/workflows` run it on the fakes, and `TestScenario11_2_Live` (`cmd/agent-loop`) runs step 11 live and skips step 10's mint |
| v0.3 | Several projects on one deployment, Postgres projection, remote server, `notify-agent`, host bootstrap, API authentication |
| Later | Jira and GitLab adapters (when asked for, D3), Slack and push notifiers, remote runner, Vault or 1Password secrets |

**Release builds** (#124):

- **Targets:** macOS arm64 and amd64, built with cgo (the Keychain backend needs it), and Linux amd64 and arm64, built without cgo. No Windows (NFR-3 covers macOS and Linux).
- **Mechanics:** GoReleaser v2.20.3 (pinned in the release workflow, `.goreleaser.yaml`), run on `macos-latest` only when a `v*` tag is pushed. It publishes the GitHub release with archives `agent-loop_<version>_<os>_<arch>.tar.gz`, each carrying `CHANGELOG.md` and `docs/GETTING-STARTED.md`, and `checksums.txt`.
- **Version string:** a release build prints the tag without the `v` (`agent-loop 0.1.0`, set with `-X main.version`). Otherwise `agent-loop version` prints the module version Go records: `v0.1.0` for `go install ...@v0.1.0`, and for a plain `go build` in a git checkout the pseudo-version Go stamps from VCS (for example `v0.0.0-20261126034210-5aef6f120701`, with `+dirty` if modified), which names the commit. Only a build with no version information (`-buildvcs=false`, `(devel)`) prints `dev` (#141 D5).
- **CHANGELOG:** `CHANGELOG.md` has one `## <version>` heading per release (no `v`, no date), then a `Contract versions:` line and `###` subsections such as `### Added`, `### Known issues` and `### Not in this release` (scope that waits for a later release), as `handlers/CHANGELOG.md` does (#141 D2).
- **Release notes:** a tag `vX.Y.Z` release's notes are the body of the `## X.Y.Z` section of `CHANGELOG.md` (heading excluded), printed by `scripts/release-notes.sh` and passed to GoReleaser with `--release-notes`, plus a footer linking to the full CHANGELOG; GoReleaser's commit list is used only for local snapshots. The workflow fails before publishing anything if the section is missing or empty (#141 D1). A line is a `## ` heading only outside a fenced code block, so a `## ` line in an example neither ends a section nor starts one. Fences follow CommonMark §4.5 at the top level: an opener is a run of three or more `` ` `` or `~` indented at most three spaces (a backtick opener's info string has no backtick); only a run of the same character, at least as long and indented at most three spaces, with nothing but spaces or tabs after it, closes it. A line indented four or more spaces, or by a tab, is not a fence, including fences in list items, whose content indent the script doesn't track. An unclosed fence runs to the end of the file, as Markdown renders it (#141 D6, #150 D1).
- **Homebrew:** the tap is `mayusuk/homebrew-tap` (`brew install mayusuk/tap/agent-loop`). The release workflow writes `Formula/agent-loop.rb` there with the repository secret `HOMEBREW_TAP_GITHUB_TOKEN`, a token with `contents: write` on the tap only, since `GITHUB_TOKEN` can't write to another repository. The formula is made with GoReleaser's `brews` section, although GoReleaser v2.10 and later mark it deprecated in favour of `homebrew_casks`, so `goreleaser check` reports deprecated properties and exits non-zero. A formula is what §7.2 names and it covers Linux, and the pinned version means the deprecation can't break a release; moving to a cask would be a spec change. The formula doesn't sign agent-loop; its caveat tells the owner to run `agent-loop sign` (§7.2).
- **Starter handlers:** `agent-loop-claude` is built from `handlers/` in this repository and released with agent-loop, to the same tap (`brew install mayusuk/tap/agent-loop-claude`) (owner decisions 2026-11-25, X7, and 2026-11-26, v0.2 plan D14). Its first release, 0.1.0, came from the `mayusuk/agent-loop-handlers` repository, which was then merged here as `handlers/` with its history and archived (#179). Since then (work plan #179 D1 to D3):
  - One `vX.Y.Z` tag releases both programs at the same version: one `.goreleaser.yaml` and one release workflow make one GitHub release with both programs' archives, and write both `Formula/agent-loop.rb` and `Formula/agent-loop-claude.rb`. `Release` in `handlers/cmd/agent-loop-claude/main.go` must equal the version.
  - `agent-loop-claude` is built with `CGO_ENABLED=0` for all four targets, on the same `macos-latest` runner. Its archives are `agent-loop-claude_<version>_<os>_<arch>.tar.gz`, with `handlers/README.md` and `handlers/CHANGELOG.md` at the archive root.
  - `handlers/CHANGELOG.md` keeps its own `## <version>` sections in the format above. With only a tag, `scripts/release-notes.sh` prints the `CHANGELOG.md` section body, then `## agent-loop-claude <version>` and the `handlers/CHANGELOG.md` section body, with the fence rules above, except that a fence still open at the end of either section is closed there, so the heading and footer after it are not code (#179 D9); it fails before publishing when either section is missing or empty, or the version isn't `Release`. With a changelog argument it prints only that file's section.
  - The formula, also from GoReleaser's deprecated `brews` section, has no dependencies and a caveat that Claude Code (`claude`) must be installed and logged in, since it isn't a formula it can depend on. Its homepage is `https://github.com/mayusuk/agent-loop/tree/main/handlers`. The GitHub release keeps GoReleaser's default title (the tag, not `agent-loop-claude vX.Y.Z`) and the core's CHANGELOG footer, and the caveat links to that same `/tree/main/handlers` URL (#180 D3).
  - The getting-started guide (§2) installs it with that command and checks the install with `agent-loop-claude version`, after saying Claude Code must be installed and logged in, as the caveat does (#140 D1, D2). Building it with `go install ./handlers/cmd/agent-loop-claude` in a checkout stays the alternative.
- **Base image:** `.github/workflows/base-image.yml` is its own workflow, apart from `release.yml` (whose job holds the Homebrew tap token), with only `contents: read` and `packages: write`. It runs on `workflow_run` when the `release` workflow completes, and its job runs only if that run succeeded and was a push of a `v*` tag, so a tag whose release fails never gets an image. It checks out the released commit (`head_sha`), tags the image from the released tag (`head_branch`) and builds linux/amd64 and linux/arm64. The `org.opencontainers.image.source` label links the GHCR package to the repository. GHCR creates the package private on the first publish; making it public is a one-time owner setting the workflow doesn't do (GETTING-STARTED §7) (#195 D6, D2).
- **Release tags:** agent-loop has a `release tags` ruleset on `refs/tags/v*` that restricts creations, updates and deletions, with only the Repository admin role allowed to bypass it, as the I10 tags ruleset does for adopter repositories (INTEGRATION-SPEC §9.8 step 1). So only the owner can start a release, and a published tag can't be moved (owner decision, applied 2026-11-25). The archived `agent-loop-handlers` repository kept its own ruleset; it takes no new tags.
- **Release gate:** a tag `vX.Y.0` (a minor or major release while the version is 0.x) is blocked unless the tested commit passed the live tiers of §14. Patch tags `vX.Y.Z` with Z > 0 are not checked, though the gate can still run on them (release-gate plan D5). A run that passes posts the commit status `release-gate` as the owner account (`success`, the description giving the tiers passed and the SHA-256 of `release-gate-report.md`). `release.yml` runs a step before GoReleaser that needs `release-gate` = `success` on the tag's commit, and counts it only if the owner account created it, checked against `AGENT_LOOP_GATE_OWNER`, so a collaborator with `statuses: write` can't fake it (release-gate plan D2, D11). Otherwise the step fails the release, unless the version's `CHANGELOG.md` section has a line `release-gate-waived: <reason>`, which the release notes then show. The gate runs in two places with one program and two secret sources: on the owner's Mac with the Keychain and the logged-in `claude`, and in GitHub Actions (`release-gate.yml`, dispatched with the commit) with the env-file backend filled from repository secrets and `ANTHROPIC_API_KEY` passed to the handler by `pass_env` (release-gate plan D1, D7).

## 16. Open questions

Resolved (2026-11-14, owner):

- **Q1 Who pushes code → the handler (T18).** The handler pushes as the coder identity. The worker, not the handler, opens the change and posts replies, also as the coder identity (T21, INTEGRATION-SPEC I1, I2). Option B (the worker pushes) was dropped. The risk is a prompt-injected agent misusing its push credential, so the credential is limited: a short-lived token for one repository with `contents: write`, given through the credential helper (§7.3) and revoked at the end of the run. A branch ruleset lets only the coder identity and owners push to the loop's branch prefix (default `agent/`), and base-branch and tag rulesets refuse the coder identity (INTEGRATION-SPEC I10), so it never pushes to or merges into the base branch.
- **Q2 Untrusted commits → prevented by a branch ruleset, not detected (T19).** The check exists because implement and address run the branch's code (builds, tests) on the host before any review, and because an outside commit could carry text aimed at the LLM reviewer. FR-13 AC5 is met by construction: a GitHub ruleset on the loop's branch prefix lets only the coder identity and the owner accounts push, so no one else can add a commit. `project validate` fails if the ruleset is missing or allows other actors. The pre-stage check (§8.3) still rejects changes from forks, and checks that the ruleset is still in force. Pusher history is not read. (Amended by INTEGRATION-SPEC I6: the verified-author fallback was dropped on GitHub, because local agent commits aren't signed.) To confirm: rulesets on private repositories need a GitHub plan that supports them. If the plan doesn't, `project validate` fails and names the gap.
- **Q3 Structured review results → a PR review by the reviewer identity (T20).** The worker posts, as the reviewer identity, a PR review whose body holds the handler's summary, a status table, and a hidden record marker (the reviewed commit, the kind, and each finding with its ID, score and status). Findings with a file get an inline or file-level thread, and findings with no file are sections of the review text (INTEGRATION-SPEC §6.3, I8). The loop reads reviews through the normal API, and counts only reviews authored by the reviewer identity, so text anyone else posts can never act as a review result. Rounds are counted from these after a restart (FR-6 AC5). The JSON schema is in `INTEGRATION-SPEC.md`.

Still open:

- **Q4 Polling budget.** GitHub's rate limit is per app installation. Several items and a 60 s poll may need GraphQL batching. Conditional requests (`If-None-Match`) save REST calls only: GraphQL has no conditional requests and is charged in points per query, so the pull-request detail and gate queries (INTEGRATION-SPEC §9.4) are the cost to measure. To be measured in v0.1.
- **Q5 API authentication** for the remote server (v0.3): mTLS, or a token in the deployment config.
- **Q6 Jira item ↔ change link.** A branch naming rule, a change body field, or Jira's development panel. Needed before the Jira adapter.
- **Q7 Owner decisions from the 2026-11-15 review → all applied.** R1 (T2 kept), X7 (§15), the sandbox requirement (§7.2), and the product decisions D40 (X1, T19, §8.3), D41 (R5, §7.3, §8.1), D42 (X6, §6.5), D43 (X8, §8.1 cause 4) and D44 (N8, INTEGRATION-SPEC §3.3).
