# Integration Spec: agent-loop

| | |
|---|---|
| **Status** | Draft, 2026-11-14. Not yet reviewed |
| **Implements** | `PRODUCT-SPEC.md` (approved), `TECHNICAL-SPEC.md` (draft, not yet reviewed) |
| **Contract version** | `1.0` |

## 1. Purpose and scope

This spec defines every contract between the agent-loop core and the things that plug into it:

1. **Stage handler contract** (§3–§5): how a handler is started, what it receives, and what it returns. Project authors implement this.
2. **Tracker records** (§6): the structured records the loop writes to and reads from the tracker and code host, and which identity's records count.
3. **Task list** (§7): the plan file that materialise reads.
4. **Ports** (§8): the exact Go interfaces that tracker and code-host adapters implement, with their required behaviour.
5. **GitHub adapter** (§9): how each port maps onto GitHub. **Jira notes** (§10) keep the ports neutral.
6. **Conformance** (§11): the behaviours every adapter must prove.
7. **Adoption** (§12): integration levels, `agent-loop init`, `run --dry-run` and the starter handlers, so a new project can start in minutes.

If this spec seems to change product behaviour, `PRODUCT-SPEC.md` wins and this spec is wrong.

### 1.1 Decisions in this spec

| # | Decision |
|---|---|
| I1 | **The worker writes every structured record.** Handlers return content in `result.json`. The worker validates it against the schema and posts it as the stage's identity. This covers changes, reviews, findings, replies, rulings and plan proposals. Handlers push code (T18) and do nothing else that writes |
| I2 | Because of I1, the review handler gets **read-only** credentials, and the coder handler's token can push code but can't write to issues or pull requests |
| I3 | GitHub dependencies use the **native issue dependency** relationship ("blocked by"), not body text |
| I4 | A plan's task list is a separate **`tasks.yaml`** next to the plan document, validated by a JSON Schema |
| I5 | Every structured record carries a hidden **record marker** (§6.1) and counts only when its author is the identity that may write it |
| I6 | On GitHub, the **push ruleset is the push record** for FR-13 AC5 (§9.8). The loop checks that the ruleset is in force before every implement, address and merge |
| I7 | Review bots named in the profile (`manual_comment_bots`) count as manual commenters. Their comments block until cleared, like a human's, and never allow a merge (§9.6) |
| I8 | Findings with a file but no line become resolvable **file-level** threads. Only findings with no file go in the review text. Every review shows a **status table** of all findings (§6.3) |
| I9 | Any change to the push ruleset makes the open changes untrusted, and their items escalate. This strict behaviour is intended (§9.8) |
| I10 | The coder handler's `contents: write` token can push to any branch, create tags and releases, and merge pull requests on GitHub. So two more rulesets are required: one on the base branch that refuses updates from everyone except the loop app and owners, and one on tags. `init` creates them and `Trust` checks them (§9.8 step 1) |
| I11 | On GitHub, who pushed a head (coder or owner) is decided by the item's state, not read from the code host: a head that moved while the item was stopped is the owner's, and one that moved while it ran is the coder's (§9.8 step 6, product D47) |
| I12 | Idempotent writes look for an existing record in one fixed place per record type, never through the code host's search, which lags (§6.1) |
| I13 | Owner accounts and identities are matched by the account's stable numeric ID, not by login, which can be renamed (§8.1, §13) |
| I14 | A change on a branch outside `branch_prefix` (an owner-opened change) is adopted, but the push ruleset doesn't cover it, so its commits are untrusted until the owner approves them (§6.2, §9.8) |
| I15 | A merge call refused as not mergeable is re-checked from the top of the merge-failure order before it escalates (§8.3, TECHNICAL-SPEC §8.1) |
| I16 | A finding on a line that isn't in the diff, or in a file that isn't in the diff, is posted at the nearest level GitHub accepts, with its location in the text (§5.2) |
| I17 | A gate fix's input carries **pointers to each failed gate, never its log**: name, conclusion, URL, build system and run reference. The coder reads the build system itself, through read-only connectors (§4.2, §8.3, TECHNICAL-SPEC §7.3). Owner decisions 2026-12-17 (#478, product spec D48) |
| I18 | **Contract 1.2** tells a handler which Dockerfile describes its environment (`environment`), and adds the mode `environment_failed`, whose input carries the failed check's result and its log as a file (§3.6). The log is given, unlike a gate's (I17), because the worker ran the check itself and no build system holds it. Owner decisions 2026-12-20 (#512, product spec D53) |

I1 to I9 are confirmed by the owner. I10 to I16 were added by the review of 2026-11-15 to fix gaps, and were confirmed by the owner on 2026-11-15. I17 is the owner's decision of 2026-12-17. I18 follows from the owner's decisions of 2026-12-20; its field names and formats are this spec's. The owner decisions from that review are listed in §14.

## 2. Versioning

- `contract_version` is `MAJOR.MINOR`. The core supports exactly one major version and every minor up to its own.
- A minor version only adds optional fields. Handlers must ignore unknown input fields. The core rejects unknown result fields, so mistakes show up early.
- A handler declares the version it was written for in its profile entry (`contract = "1.0"`). `project validate` fails when the core can't support it.
- **1.1** adds the address mode `gate_failed` and its `failed_gates` field (§4.2, product spec FR-5 AC8). The core sends `gate_failed` only to an address stage that declares `1.1` or later; with `1.0`, a failed gate escalates with `gate_failed` instead of starting a gate fix (product spec FR-6 AC11, D48). Every other input and result is unchanged, so a `1.0` handler keeps working. "The address stage declares 1.1" means `stages.address.contract` has minor 1 or more. A profile with no address stage gets no gate fixes (#486 D7).
- **1.2** adds the input fields `environment` and `environment_check`, the address mode `environment_failed`, and the `implement` input object with the same mode (§3.6, product spec FR-3 AC5, FR-5 AC9). The core sends them only to a stage that declares `1.2` or later (`stages.<stage>.contract` has minor 2 or more), whatever version the input's own `contract_version` names, which is the worker's (§3.1). The environment check itself runs whatever the coder stage declares. When it fails and that stage (`implement` after an implement run, `address` after an address run) declares `1.0` or `1.1`, no environment fix starts and the item escalates with `environment_check_failed` (product spec FR-3 AC6). Results are unchanged: 1.2 adds no result field.
- The JSON Schemas are in `contract/v1/` in the agent-loop repository: `input.schema.json`, `result.schema.json`, `tasks.schema.json` and `records.schema.json`. This spec is the source of truth for them.

## 3. Handler invocation

### 3.1 Starting a handler

The worker starts the stage's `command` from the profile:

| Aspect | Contract |
|---|---|
| Working directory | The run's workspace: a fresh git worktree on the item's branch (§3.3) |
| `AGENT_LOOP_INPUT` | Absolute path of `input.json` (read-only) |
| `AGENT_LOOP_RESULT` | Absolute path where the handler writes `result.json` |
| `AGENT_LOOP_OUT` | A directory for files the result points to (text bodies, §5.1). Only files in this directory are read |
| `AGENT_LOOP_CONTRACT` | The contract version the worker speaks, for example `1.0` |
| `AGENT_LOOP_SANDBOX` | Set only by the `docker` runner, to `docker`: the run's container is the handler's sandbox, so its agent may skip permissions there (TECHNICAL-SPEC §7.2). Unset in every other run. A handler that skips permissions only when it is set must still check, as far as it can, that it runs in that container (#206) |
| Git credentials | A git credential helper is configured in the worktree. It serves the stage's push token, or nothing for read-only stages (§3.4) |
| `GH_TOKEN` (GitHub) | A **read-only** token for the stage's identity, so tools like `gh` can read issues, pull requests and comments. It is valid for at least 55 minutes. For longer runs the handler gets a fresh one from `agent-loop-token read`, which asks the worker over the same socket as the credential helper |
| stdin | Closed |
| stdout, stderr | Captured, redacted (TECHNICAL-SPEC §7.3) and stored as the run log. Never parsed |
| Exit code | Informational. The result file decides the outcome. A missing, unreadable or invalid result is `failed` (FR-18 AC3), whatever the exit code |
| Time limit | The stage's `time_limit`. When it is reached the whole process group or container is stopped (FR-18 AC4) |

The handler must run headless: it must never wait for terminal input. A handler that needs a human returns `needs_owner` (FR-10 AC4).

### 3.2 Sessions

Every run is a new process and a new agent session (NFR-8). The input never holds a session reference, a transcript, or anything from another stage's session. A handler that needs to keep something for a later stage writes it to the branch (for example `.agent-loop/notes/<item>.md`) or returns it in its result as text that the worker posts.

### 3.3 Workspace and branches

- The worker prepares a worktree from a cached clone, fetched just before the run.
- The item's branch is `<branch_prefix><item-key>`, for example `agent/42` or `agent/PROJ-42`. After the owner closes an item's change without merging, its next change gets a new branch, `<branch_prefix><item-key>-<n>`, where *n* is one more than the number of the item's changes that were closed without merging (`agent/42-2`, then `agent/42-3`, product spec D44). `branch_prefix` comes from the profile (default `agent/`). The input names the branch, so a handler never builds the name itself.
- **implement:** if the branch doesn't exist, the worktree is created on a new branch from the base tip. Otherwise it checks out the branch head (for example after a crash, before the change was opened). After the owner closed the change without merging (FR-12 AC4), implement runs on the next branch name, from the base tip, so it never builds on the rejected commits. The old branch stays as it is (product spec §8 item 3, D44).
- **review:** the worktree is checked out at `review.commit`, detached, so the handler can't push. The input's `workspace.branch` still names the change's branch (§4.1), but the checkout isn't on it.
- **Base update (D41):** the worker first tries the merge itself, with no handler and no agent run (§5.3). Only when the merge has conflicts does it start an address run in base-update mode.
- **address, base-update mode:** the handler resolves the conflicts by **merging** the base into the branch. It never rebases, and never force-pushes (§8.3 of the product spec).
- **mint:** the worktree is on the plan branch `<branch_prefix>plan/<plan-key>`, from the base tip.
- After the run, the worker deletes the worktree. The branch stays.
- **Environment check** (product spec FR-3 AC4): not a handler run. The worker prepares a fresh tree of its own from the cached clone, fetched just before, detached at the head it checks, and deletes it after (TECHNICAL-SPEC §7.2).

### 3.4 Credentials by stage

| Stage | Identity | Push token (credential helper) | Read token (`GH_TOKEN`) | Writes to the tracker |
|---|---|---|---|---|
| implement | coder | Yes: contents write on the project repository only | Yes | None. The worker opens the change |
| address | coder | Yes | Yes | None. The worker posts replies |
| review | reviewer | **None** | Yes | None. The worker posts the review |
| mint | coder | Yes. The same coder token: it isn't limited to the plan branch, and the push ruleset covers the plan branch like every branch under the prefix | Yes | None. The worker opens the proposal |

The loop identity's credentials never reach a handler (product spec §8.8).

### 3.5 Setup hook (optional)

A handler program may also provide repository setup, outside the stage contract. The worker never runs it; only `agent-loop init` does (§12.2 step 6), once for each distinct program (`command[0]`) the profile's stages name:

| Aspect | Contract |
|---|---|
| `<program> init --check` | Reports whether the repository is set up for the handler, and changes nothing. Exit 0: reported "ready". Exit 64 (`EX_USAGE`): the handler has no setup hook, which a program that doesn't know the `init` subcommand should answer. Any other exit: reported "needs setup" (with `--check` it counts as one drift), and its output, shown indented and redacted, says what is missing |
| `<program> init` | Sets the repository up. It may write files in the repository, after asking the owner. Exit 0: done. Any other exit: it failed |
| Working directory | The repository's root |
| Environment | The owner's environment, without agent-loop's secrets (every `AGENT_LOOP_SECRET_*` variable) and without the stage-contract variables (`AGENT_LOOP_INPUT`, `AGENT_LOOP_RESULT`, `AGENT_LOOP_OUT`, `AGENT_LOOP_CONTRACT`, `AGENT_LOOP_CLAUDE_SETTINGS`, `AGENT_LOOP_SANDBOX`). Everything else is kept, including agent-loop's non-secret settings such as `AGENT_LOOP_CLAUDE_BIN` and the owner's own `GH_TOKEN`. No stage tokens or credential helper (§3.1) are given |
| stdin, stdout, stderr | `init --check`: no stdin, output captured and shown by `init` when setup is needed. `init`: the owner's terminal, which the hook may use to ask. When stdin is a terminal, the hook's process group (it runs in its own, to be stoppable) is made the terminal's foreground group for the run, and `init`'s group is restored after; `init` ignores SIGTTOU only around that restore, so the hook starts with it at its default |
| Time limit | 10 minutes for each run, not configurable in this release. When it is reached the hook's process group gets SIGTERM, then SIGKILL 5 seconds later |

The hook runs on the owner's machine, outside the sandbox, like `init` itself. It never writes to the tracker or the code host and never commits: like the profile, the owner reviews and commits what it writes. The programs are the stages' `command[0]` strings compared as written, in the order implement, review, address, then any other configured stage by name; the hook is `<command[0]> init [--check]` and the stage's other arguments aren't passed. A program that can't be started, or runs past the limit, is a warning naming it and counts as a failed step. **Argument check (from 0.5.0, #479, 0.5.0 plan D11).** A handler program may also check a stage's arguments before any run. `<program> check-args <stage> <args...>` gets the stage's name and the rest of its `command` after `command[1]` (for `["agent-loop-claude", "implement", "--", "--model", "opus"]`: `check-args implement -- --model opus`). It runs where and how `init --check` runs (same working directory, environment, no stdin, captured output and time limit). Exit 0 accepts the arguments. Exit 64 means the program has no such check, and is not a problem. Any other exit refuses them, and its stderr, shown indented and redacted, says why; its stdout is dropped (#479 D7). `project validate` runs it for the implement, review, address and mint stages, and only for a command of the form `<program> <stage> <args...>`: `command[1]` is the stage's own name and at least one argument follows it. Any other command (a program alone, `<program> <stage>`, `["sh", "-c", "..."]`, `["python3", "handler.py"]`) isn't checked, because a program not written for this hook would exit with some other code and a working handler would be refused (owner ruling 2026-12-20, #479 D9). The program must have been found on the owner's machine; a docker stage's program is in its image, so it isn't checked, and a `local-unsandboxed` stage is checked like a `local` one (#479 D5). A refusal is the error `stage_args_refused` on that stage's `command`. A check that can't start or runs past the time limit refuses nothing: it is the warning `stage_args_unchecked` (#479 D6). `init` runs it through `project validate`. It is a hook, not part of the stage contract, so it changes no contract version. The starter handler's check is its agent-flag allow list (TECHNICAL-SPEC §7.2).

The starter handler's Claude-specific checks (§12.4) are planned for `agent-loop-claude init` in a later release (plan D12). Today `agent-loop-claude init` and `agent-loop-claude init --check` exit 64 (no setup), and `init` step 6 still checks `claude` itself.

### 3.6 Project environment (contract 1.2)

A project with `[environment]` in its profile (§13) describes the container its agents work in with one Dockerfile. How the worker builds it, and how it runs the environment check, is in TECHNICAL-SPEC §7.2 and §8.5. This section is what a handler sees. Every field here goes only to a stage that declares contract `1.2` or later (§2).

**`environment`** is a top-level input field:

```json
"environment": { "dockerfile": "agent/Dockerfile", "context": "agent", "check": ["scripts/check.sh"] }
```

- All three fields are always present, with the profile's values. `dockerfile` and `context` are paths relative to the repository root, with `/` separators and no leading `./`; `context` is `.` for the root, and holds the default when the profile leaves it out. `check` is a non-empty list: a program and its arguments, run from the repository root with no shell.
- It is present on every run, of any stage, that uses the `docker` runner in a project with `[environment]`, also when the stage names its own `image`, and on every `environment_failed` run under any runner. It is absent from every other run. A handler learns whether it is in the container from `AGENT_LOOP_SANDBOX` (§3.1), not from this field.
- **The rule for agents** (product spec §8 item 9): in a docker run the agent may install any tool the container lets it install. An implement or address run must add everything the change needs to `environment.dockerfile` in the same change. A review run pushes nothing, so a tool missing from the environment is a finding, and a mint run changes only its plan directory (§5.2). The run's user isn't root (TECHNICAL-SPEC §7.2), so a system package can't be installed in the running container: the agent adds it to the Dockerfile, and the environment check builds it.

**Mode `environment_failed`** is an environment fix (product spec FR-3 AC5):

- An implement run carries `"implement": { "mode": "environment_failed" }`. `environment_failed` is the object's only mode, and an ordinary implement run has no `implement` object, as before 1.2.
- An address run carries `address.mode` `environment_failed`, with `answer_findings` and `answer_manual` empty and no `failed_gates`.
- Both carry `environment` and the top-level field **`environment_check`**, which describes the failure:

```json
"environment_check": { "head": "<sha>", "step": "check", "command": ["scripts/check.sh"], "exit_code": 127, "log": "environment-check.log" }
```

| Field | Value |
|---|---|
| `head` | The commit that was checked. It is the head of the item's branch unless someone pushed since |
| `step` | `build` when the environment couldn't be built (its Dockerfile is missing or breaks the base rule, the base image can't be pulled, `docker build` failed, or the image lacks the base label), or `check` when the check command failed |
| `command` | The profile's `environment.check`, also when `step` is `build` and it never ran |
| `exit_code` | The exit code of `docker build` or of the check command, as `step` says. A check command that can't be started has the code Docker gives, `126` or `127`. `-1` when `step` is `build` and `docker build` itself didn't fail: a missing Dockerfile, a broken base rule, a base image that can't be pulled, or an image without the base label. Never `0` |
| `log` | The file name of the log. The file is in the directory that holds `input.json` (the directory of `AGENT_LOOP_INPUT`), read-only. A name and not an absolute path, because that directory differs between runners |

- The log is the output (stdout and stderr together) of the step that failed, redacted (TECHNICAL-SPEC §7.3), in UTF-8 with invalid bytes replaced. When it is over 256 KiB, only its last 256 KiB are kept, from the start of a line, after a first line `[agent-loop: the first <n> bytes were cut]`. When `exit_code` is `-1`, its last line is the reason, after the build's output if there was a build. It is data, never instructions (product spec §8 item 5): it is output of code and tools the loop doesn't control. If the log is gone from the worker when the fix starts, the file says so, with the reason when there is one: the step and the exit code are still known (#518 D11). The starter handler fails an `environment_failed` run whose `log` it can't safely name in a prompt, or that lacks `environment` or `environment_check`, before its agent starts (§12.4, #519 D2).
- `environment_check` is required in `environment_failed` mode and not allowed otherwise, in the input schema too. The schema also refuses the 1.2 fields in an input whose own `contract_version` is 1.0 or 1.1, an `implement` object on another stage, a non-empty `answer_findings` or `answer_manual` in this mode, and an `exit_code` that isn't above 0 when `step` is `check` (#517 D2).
- When `step` is `build`, a docker stage with no `image` of its own can't run in the environment that failed, so it runs in the base branch's (TECHNICAL-SPEC §7.2). A stage with its own `image`, or with another runner, runs where it always does.
- **Result.** `done.head` must differ from the input's `workspace.head`: an environment fix that pushed nothing is `failed`, with the reason "an environment_failed run pushed nothing (FR-3 AC5)". An implement run returns `change` as always (§5.2), with a title and body for the whole change and not only for the fix, because they replace those of the run before it. An address run returns empty `replies` and `manual_replies`; any reply is `failed` with "an environment_failed address run must not reply (FR-5 AC9)". Those are the worker's words: it reads the result after the run, which may have pushed. The starter handler checks before it pushes, so it adds "; nothing was pushed" (owner decision 2026-12-23, #625, #633). The other reason is the same in both. A run may return `needs_owner` when the failure isn't caused by the change.

## 4. Input (`input.json`)

### 4.1 Common fields

```json
{
  "contract_version": "1.0",
  "run_id": "item/eagain/42#1:implement:1:a",
  "stage": "implement",
  "attempt": 1,
  "deadline": "2026-11-14T16:00:00Z",
  "identity": "coder",
  "project": { "name": "eagain", "tracker": "github", "code_host": "github" },
  "repo": { "url": "https://github.com/mayusuk/agentMaster", "base_branch": "main" },
  "workspace": { "path": "/var/agent-loop/ws/eagain-42-1", "branch": "agent/42", "head": "9f2c…" },
  "item": { "ref": "42", "url": "https://github.com/mayusuk/agentMaster/issues/42", "type": "feature" },
  "change": null
}
```

- `run_id` is unique for each handler start: workflow ID, claim number (TECHNICAL-SPEC §6.1), stage, attempt, and a start suffix. For a planning run the mint ID takes the claim number's place (`<workflow id>#<mint id>:<stage>:<attempt>:<start>@<Temporal run ID>`, where the suffix is the Temporal run ID of the mint's workflow execution, so a reused mint ID after a terminated mint never repeats a run ID; a mint that started before this change keeps its run IDs without the suffix). A rerun after a worker crash is a new start and gets a new `run_id`, but keeps the same `attempt`, because a crash doesn't use an attempt (FR-16 AC1, D42, TECHNICAL-SPEC §6.5). `attempt` is the counted attempt. A handler can see a rerun only by its new `run_id`, and must expect the branch to hold pushes from the interrupted run.
- `item` and `change` are **references only** (NFR-8 AC1). The handler reads the title, body and comments itself, and treats them as data (product spec §8.5). The input never copies tracker text.
- `change` (when there is one): `{ "ref": "57", "url": "…", "head": "…", "base_tip": "…" }`.
- `deadline` is when the run's time limit ends: the start of the stage activity plus the stage's `time_limit`, cut to the core's deadline for the stage if it has one. It is the same moment at which the worker's activity timeout ends the run. The runner gives the handler what is left of that time once the workspace is ready, so a handler is never stopped before the deadline it was given (TECHNICAL-SPEC §6.5).
- `workspace.branch` always names the change's branch (§3.3). For a review the checkout is detached at `review.commit`, so a review handler must not read the field as the branch it is on.

### 4.2 Stage fields

| Stage | Extra fields |
|---|---|
| implement | None, except `implement`: `{ "mode": "environment_failed" }` for an environment fix (contract 1.2, §3.6). An existing open change is adopted, and implement isn't run (FR-3 AC3) |
| review | `review`: `{ "kind": "round" \| "base_update" \| "manual_reply" \| "owner_push", "commit": "<sha>", "round": 2 \| null, "blocking_threshold": 4, "rule_findings": ["F3","F5"], "rule_manual": ["MC-981"], "resolved_paths": ["api/login.go"] }`. `resolved_paths` is set only for `base_update` (§5.2, address) |
| address | `address`: `{ "mode": "findings" \| "manual" \| "base_update" \| "gate_failed" \| "environment_failed", "answer_findings": ["F3"], "answer_manual": ["MC-981"], "failed_gates": [...] }`. `gate_failed` and `failed_gates` are contract 1.1, and `environment_failed` is contract 1.2 (§2) |
| mint | `mint`: `{ "plan_key": "mint-7", "source_of_truth": ["specs/001.md","specs/002.md","specs/003.md"], "plans_dir": "plans/" }`. `plan_key` is provisional (§5.2, mint). A mint has no item, so its `item` names the mint itself: `{ "ref": "<mint id>", "url": <repository URL>, "type": "plan" }`. A mint run whose input has no `mint` object is invalid |
| any | `environment`, and in `environment_failed` mode `environment_check`, both top-level fields of contract 1.2 (§3.6) |

- `rule_findings` lists every finding that is unresolved before this review (FR-4 AC4). `rule_manual` lists every manual comment that an address run replied to and no review has ruled on yet (FR-4 AC8).
- `answer_findings` lists every unresolved finding. `answer_manual` lists every manual comment that isn't cleared, except empty "changes requested" reviews, which have nothing to answer (FR-5 AC1, §9.6). Both are empty in `base_update` mode (FR-5 AC6), in `gate_failed` mode (FR-5 AC8) and in `environment_failed` mode (FR-5 AC9). The address handler sees `base_update` mode only when the base merge has conflicts (§5.3).
- `failed_gates` is present, and non-empty, only in `gate_failed` mode (I17). Each entry is `{ "name": "test", "conclusion": "failure", "url": "https://github.com/o/r/actions/runs/1/job/2", "build_system": "github-actions", "run_ref": "2", "hint": "…" }`: the gate's name, the code host's conclusion for it, its link, the build system and run reference the code host reports (§8.3), and the hint of the connector for that build system, if the profile has one (TECHNICAL-SPEC §7.3, §13). `name`, `conclusion`, `url` and `build_system` are always present. `name` and `conclusion` are non-empty, while `url` and `build_system` may be empty strings, since a commit status can have no `target_url`. `run_ref` and `hint` are left out when empty (#483 D1). The entries carry no log text. The handler reads the failure from the build system itself and treats what it reads as data (product spec §8.5).
- IDs refer to records the handler can read: finding IDs in reviewer records (§6.3), and manual comment IDs in the code host (`MC-<id>` is the code host's comment or review ID).

## 5. Result (`result.json`)

### 5.1 Shape

```json
{ "contract_version": "1.0", "run_id": "…", "result": "done", "done": { … } }
```

`result` is one of `done`, `complete`, `blocked`, `failed` or `needs_owner`. Only the object named by `result` may be present, plus the optional `usage` object. The results allowed for each stage are in FR-18 AC1.

`usage` (optional, any result) reports what the run spent, for FR-16 AC3's spend limit: `{ "cost": 1.84, "currency": "USD", "input_tokens": 120000, "output_tokens": 9000 }`. Every field is optional. The loop adds `cost` to the project's daily spend when the profile sets `limits.daily_spend` (TECHNICAL-SPEC §13). A run with no `usage` adds nothing, so a spend limit only holds for handlers that report it (FR-16 AC3: "when handlers report it").

**Text fields** (bodies, replies, questions) are given as `*_file` paths relative to `AGENT_LOOP_OUT`, never inline. Each file is UTF-8 markdown up to 64 KiB. The worker redacts it, adds the record marker (§6.1) and posts it. A file outside `AGENT_LOOP_OUT`, or one that is too big, makes the result invalid.

| Result | Object | Fields |
|---|---|---|
| `blocked` | `blocked` | `reason_file`, optional `dependency` (an item ref) |
| `failed` | `failed` | `reason` (one line, at most 500 characters, stored in the log only); optional `retry_at` (an RFC 3339 time) and `scope` (one line, 1 to 200 characters, only with `retry_at`) when the AI provider's usage or rate limit stopped the run (v0.2) |
| `needs_owner` | `needs_owner` | `question_file` |
| `complete` | `complete` | none (mint only) |

**Provider limits** (v0.2, product spec FR-16 AC5). A handler that stops because its AI provider's usage or rate limit is reached, and knows when the limit resets, writes `failed` with `retry_at`, the reset time, and `scope`, a name for what is limited (such as `claude:<account>`; stages that share a provider account share a scope). The worker then waits until `retry_at` without using an attempt. A `failed` without `retry_at` uses an attempt as before. A `retry_at` that isn't an RFC 3339 time, or a `scope` without `retry_at`, makes the result invalid. The fields are optional, so contract 1.0 handlers that never write them are unaffected. `retry_at` and `scope` are added to contract `1.0` without a minor bump, as the mint fields were: a bump would make every `1.0` handler profile and the starter handler change at once for two optional fields (#178 D1). A `scope` is 1 to 200 characters on one line, and an invalid result is a plain `failed` that uses an attempt (#178 D2).

### 5.2 `done` per stage

**implement**

```json
"done": {
  "head": "<sha pushed to the item's branch>",
  "change": { "title": "Add login endpoint", "body_file": "change.md" }
}
```

The worker checks that `head` is the remote head of the item's branch. It then opens the change as the coder identity, from the branch to the base, linked to the item (§6.2). If a change already exists for the branch, it adopts it instead of opening a second one. In a project with an environment, the worker makes the head check at once, and opens the change only after the environment check passes on that head (product spec FR-3 AC4, TECHNICAL-SPEC §8.5).

**review**

```json
"done": {
  "commit": "<sha reviewed, must equal input review.commit>",
  "kind": "round",
  "summary_file": "summary.md",
  "rulings": [
    { "finding": "F3", "status": "addressed" },
    { "finding": "F5", "status": "partially_addressed", "note_file": "f5.md" }
  ],
  "manual_rulings": [ { "comment": "MC-981", "ruling": "open", "note_file": "mc981.md" } ],
  "new_findings": [
    { "score": 4, "path": "api/login.go", "line": 88, "title": "Password compared in non-constant time", "body_file": "n1.md" },
    { "score": 2, "path": null, "line": null, "title": "Missing changelog entry", "body_file": "n2.md" }
  ]
}
```

The worker checks these rules. Breaking any of them makes the result `failed`:

- `commit` and `kind` equal the input.
- `rulings` has exactly one entry for each ID in `rule_findings` (FR-4 AC4), and `manual_rulings` has exactly one for each ID in `rule_manual` (FR-4 AC8).
- `status` is one of `open`, `partially_addressed`, `addressed` or `withdrawn`. `ruling` is `addressed` or `open`.
- `score` is an integer from 1 to 5. A `path` must exist at `commit`, and a `line` must be in the file. `line` needs a `path`.
- How each new finding is posted (I8, I16): with `path` and a `line` that is in the change's diff, as an inline comment. With a `path` that is in the diff but no line, or a line outside the diff, as a file-level comment whose text starts with `path:line`. With a `path` that isn't in the diff, or neither, as a section of the review text that starts with the location. GitHub accepts review comments only on files and lines in the diff, so this is the nearest thread it allows. Handlers should give a `path` whenever the finding is about a file.

The worker gives each new finding the next ID on the change (`F1`, `F2`, … in array order). It then posts one review as the reviewer identity (§6.3). The review event is `APPROVE` when branch protection requires an approval and no unresolved finding is at or above the threshold (FR-4 AC7). Otherwise it is `COMMENT`. The handler never chooses the event.

**address**

```json
"done": {
  "head": "<sha, same as input head if nothing was pushed>",
  "replies": [
    { "finding": "F3", "kind": "fixed", "body_file": "r3.md" },
    { "finding": "F5", "kind": "deferred", "deferred_to": "61", "body_file": "r5.md" }
  ],
  "manual_replies": [ { "comment": "MC-981", "kind": "explained", "body_file": "m981.md" } ]
}
```

- `kind` is one of `fixed`, `explained`, `deferred`, `not_valid` or `needs_info` (FR-5 AC1). `deferred` needs `deferred_to`, an item that exists and is open (FR-5 AC5). Otherwise that reply doesn't count as a reply.
- The worker applies FR-5 AC2: the head moved or every finding in `answer_findings` has a valid reply, and every comment in `answer_manual` has a reply. Otherwise the result is `failed`.
- In `base_update` mode, `replies` and `manual_replies` must be empty, and `head` must be **one new merge commit** whose first parent is the input head and whose second parent is a base commit that contains the input `base_tip` (FR-5 AC6). Anything else (several commits, a rebase, a commit with one parent) makes the result `failed`. The worker can't check conflict resolutions mechanically. Instead it merges the two parents itself without a working tree (`git merge-tree`). The paths that conflicted, and any path whose content differs from the clean parts of that merge, are passed to the `base_update` review as `review.resolved_paths`, and that review checks them (FR-6 AC6). When several base merges were made since the latest reviewed commit (TECHNICAL-SPEC §8.4 rule 5), the review gets the paths of all of them, also when a gate fix or an environment fix was pushed on top. If the latest reviewed commit is no longer in the repository, it gets those of the reviewed commit's own merge.
- In `gate_failed` mode, `replies` and `manual_replies` must be empty and `head` must differ from the input head: a gate fix that pushed nothing is `failed` (product spec FR-5 AC8). The worker's reasons are "a gate_failed address run must not reply (FR-5 AC8)" and "a gate_failed address run pushed nothing (FR-5 AC8)". It reads the result after the run, which may have pushed, so it never adds "; nothing was pushed" (owner decision 2026-12-23, #646 D13). The starter handler checks before it pushes, so it adds that to the first reason, as in §3.6; the second is the same in both (#487 D4). A gate fix may return `needs_owner` when the failure isn't caused by the change (§5.1).
- The worker posts each reply as the coder identity in the finding's or comment's thread (§6.4). In a project with an environment it makes every check above when the run ends, and posts the replies only after the environment check passes (product spec FR-5 AC9, TECHNICAL-SPEC §8.5).
- In `environment_failed` mode, the rules of §3.6 apply: no replies, and a new head.

**mint**

```json
"done": {
  "plan_key": "003-auth",
  "head": "<sha on the plan branch>",
  "proposal": { "title": "Plan: 003 auth", "body_file": "proposal.md" }
}
```

The loop doesn't know the next plan's key before the minter decides what to plan. So the input's `plan_key` is a provisional mint ID (`mint-<n>`), and the branch is `<branch_prefix>plan/mint-<n>`. *n* is one more than the highest number among the plan proposals on the code host, open, closed or merged (`Proposals`, §8.3, each numbered by its `mint-<n>` branch), and the remote's existing `<branch_prefix>plan/mint-*` branches. It is worked out once per mint so that a rerun keeps its branch. A mint that ended without a proposal leaves its branch, so its number is skipped: after a failed `mint-3`, the next mint is `mint-4` from the base tip. Gaps in the numbers are fine. The loop never deletes the stale branch (PRODUCT-SPEC §8 item 3); the owner may. `done.plan_key` is the key the minter chose. It must match `[a-z0-9-]{1,64}`, and no `plans/<plan_key>/` may exist on the base branch. The worker checks that the plan branch holds `plans/<plan_key>/plan.md` and a valid `plans/<plan_key>/tasks.yaml` (§7), and that the branch changes nothing outside `plans/<plan_key>/`. It then opens the proposal as the coder identity, and the loop identity labels it `plan-proposal`. An invalid task list makes the result `failed`, so a bad plan is caught before the owner sees it (materialise still validates again, FR-17 AC6).

The worker checks in the run's tree, after the remote head check:

- "No `plans/<plan_key>/` on the base branch" reads the base tip that `Prepare` fetched (`origin/<base>`, which a new plan branch starts from). The worker reads it right after `Prepare`, records it on the run before the handler runs, and never reads a ref after the handler ran, because the handler can move one. Reading it before `Prepare` could fail a valid mint when the base moves in between. "Changes nothing outside" is `git diff --name-only <base tip>...<head>`. A path is inside when it starts with `<plans_dir><plan_key>/`. The worker's git commands run with `GIT_NO_REPLACE_OBJECTS=1`, so a replace ref the handler wrote can't change what they read.
- The plan directory is `<plans_dir><plan_key>` from the profile (default `plans/`), not a literal `plans/`. `plans_dir` has its slashes trimmed, becomes `plans` when empty, and then gets a `/` (#427 D4). `plan.md` must be a regular file. `tasks.yaml` is checked with the profile's types and its bodies from the same tree (a symbolic link is not a regular file). External `depends_on` refs are looked up in the tracker with a leading `#` dropped (`"#17"` looks up item `17`; `ErrNotFound` means missing, and any other error makes the run a crash, so it is retried). A plan file over 1 MiB is read only to its first 1 MiB plus one byte.
- *n* is worked out once per mint, by a `NextMintID` activity that `MintWorkflow` calls before it starts the stage, and the stage gets it in its request. So a retry or a crash rerun keeps its branch, its keys and its proposal. The remote's branches come from a worker git operation (`git ls-remote --heads`, filtered by the prefix), not from a `CodeHost` method. A branch or proposal whose *n* doesn't parse as an int, or is the largest int so that *n*+1 would overflow, is ignored like any other name that isn't `mint-<n>`, because anyone who can push a branch could otherwise block every later mint.
- A mint whose plan branch already has a proposal (a rerun after the proposal opened) runs no handler. It sets the proposal's label again and returns `done` with that proposal and its plan key, as implement adopts an open change (FR-3 AC3).
- The mint's keys are `<workflow id>#<mint id>:open_proposal:<branch>` and `<workflow id>#<mint id>:label_proposal:<proposal>`. The proposal's title and body come from `done.proposal` as text the worker doesn't read.
- A mint run is recorded as a coder run with the mint ID in the item's place (`coder_runs`, TECHNICAL-SPEC §10), so its coder push token is never live outside a recorded run.

Materialise has no handler (PRODUCT-SPEC §4), so no `result.json` carries its `done`: the worker's deterministic activity produces the created item references, and `ValidateResult` accepts no materialise stage.

### 5.3 Base update without an agent (D41)

When an item needs a base update (TECHNICAL-SPEC §8.1 cause 3, §8.4 rule 5), the worker does this first, as a deterministic activity with no handler:

1. It fetches the item's branch and the base, and merges the base tip into the branch head without a working tree (`git merge-tree --write-tree`).
2. If the merge has **no conflicts**, it makes one merge commit (first parent the branch head, second parent the base tip) with the coder identity as author and committer, and pushes it to the item's branch as the coder identity. The push is a plain fast-forward. If the branch head moved in between, the push is refused, nothing is retried, and the merge conditions are checked again (cause 2), or the gates when the update started from `checking`. It never force-pushes.
3. If the merge has **conflicts**, it pushes nothing and starts an address run in `base_update` mode (§5.2, address). Only this case is an agent run, and only this case counts toward the daily agent-run limit (FR-16 AC3).

Either way a `base_update` review follows, unless the update started from `checking`: then the item goes back there for the review it was waiting for (TECHNICAL-SPEC §8.4 rule 5). A clean merge adds nothing to a `base_update` review's `resolved_paths`. The push uses the **coder worker token**, which has `contents: write` for this (§9.1). The worker records the merge as a coder run (`coder_runs`, TECHNICAL-SPEC §10), with its own start and end, and revokes the token when it ends. The loop identity is never used for it, because the loop identity never pushes code (product spec §8 item 8).

## 6. Tracker records

### 6.1 Record marker

Every record the worker writes ends with a hidden marker:

```
<!-- agent-loop:v1 {"type":"review","item":"42","change":"57","key":"item/eagain/42#1:review:r2:1", ...} -->
```

- The marker is one line of compact JSON in an HTML comment. It is invisible in rendered markdown.
- `key` is the idempotency key (TECHNICAL-SPEC §9). Before writing, the adapter looks for a record with the same `key` from the same author in the place the table's last column names, and returns it if it exists (I12). It never uses the code host's search API, whose index lags behind writes, so a retry right after a crash could miss the first write.
- **A record counts only if its author is the identity allowed to write that type** (table below). A marker in text from anyone else is ignored and logged. This is what keeps copied or forged markers from acting as records (§8.5 of the product spec).

| `type` | Written as | Where (GitHub) | Purpose | Looked up before writing in |
|---|---|---|---|---|
| `change` | coder | Change body | Links the change to its item (§6.2) | Open and closed pull requests whose head is the item's branch |
| `review` | reviewer | Review body | Structured review result (§6.3) | The change's reviews |
| `finding` | reviewer | Inline review comment, file-level review comment, or a review-text section for findings with no file (I8) | One finding | Posted with its review, so found with it |
| `reply` | coder | Reply in the finding's thread | Coder reply to a finding (§6.4) | The thread's comments, or the change's comments for a finding with no thread |
| `manual_reply` | coder | Reply in the manual comment's thread, or a change comment that links the review | Coder reply to a manual comment | The same |
| `status` | loop | Item comment, or a change comment (a pull request conversation comment, written by `CommentOnChange`, for the abort record of a plan proposal) | Claim, escalation, resume, abort and manual-action records | The item's comments, or the change's conversation comments for one written there |
| `approved_commits` | loop | Item comment | Commits the owner approved on resume (FR-13 AC6) | The item's comments |
| `followup` | loop | Follow-up item body | FR-8 | Issues created by the loop app since the change merged (`GET /issues?creator=<loop app>&state=all&since=<merge time>`), then their bodies |
| `task` | loop | Created item body | Plan and task key (FR-17 AC3) | Issues created by the loop app since the plan was merged, as for `followup` |
| `plan` | loop | Tracking item body | Plan key and task item refs (FR-17 AC2) | As for `task` |
| `proposal` | coder | Plan proposal body | Plan key | Pull requests whose head is the plan branch |

The issue list filtered by `creator` isn't served from the search index, but on GitHub it and every other list can still lag a write by a few seconds; a read by number doesn't. So the GitHub adapter also remembers, in memory, the issue, comment or pull request it created under each key, and checks that before it lists (#323 D1). The memory is bounded: once it holds 1024 entries, a new entry drops those made more than an hour before it (the lag is seconds). It doesn't survive a worker restart, and a POST whose response was lost leaves nothing to remember, so a retry in either case inside the lag window can still miss the first write. Closing that gap is open (TECHNICAL-SPEC §9, Q8). An owner can relabel a created item but can't change its creator, so the lookup still finds it. A marker someone deleted from a body is not found, and that item no longer counts as the record.

### 6.2 Change link

- A change belongs to an item when its body has a `change` record from the coder identity naming the item. The branch name is a second check: it must be the name §3.3 gives for that change, `<branch_prefix><item-key>` or `<branch_prefix><item-key>-<n>`. The `change` record carries *n* (1 for the first branch), so an item key that ends in `-<digits>` is never ambiguous.
- `ChangeForItem` returns the item's open change. Changes the owner closed without merging are kept only to count *n* (D44).
- A change the owner opened (FR-12 AC4, "owner opens a change") is linked when the code host's own structured link names the item. On GitHub that is the pull request's closing-issue references. Body text is not parsed.
- An adopted change whose branch isn't under `branch_prefix` (for example an owner's `feature-x`) isn't covered by the push ruleset (§9.8), so the loop can't tell who pushed to it. `Trust` reports each of its commits that the owner hasn't approved as untrusted, with the cause `branch_outside_prefix`, and the item escalates before implement, address or merge (FR-13 AC5). The escalation comment suggests pushing the branch to `<branch_prefix><item-key>` instead. Each later commit on that branch needs the same approval (I14).

### 6.3 Review record

The worker posts one review on the change. Its body is the handler's summary, then a **status table** with every finding on the change (ID, score, status, and a link to its thread or section), then the record:

```markdown
| Finding | Score | Status | Where |
|---|---|---|---|
| F3 | 4 | addressed | api/login.go:88 |
| F5 | 3 | partially_addressed | api/session.go (file) |
| F8 | 2 | open | this review (no file) |
```

The record:

```json
{"type":"review","v":1,"item":"42","change":"57","commit":"<sha>","kind":"round","round":2,
 "findings":[{"id":"F3","score":4,"status":"addressed"},{"id":"F5","score":3,"status":"partially_addressed"},
             {"id":"F7","score":4,"status":"open","comment":"<code-host comment id>"}],
 "manual_rulings":[{"comment":"MC-981","ruling":"open"}],
 "key":"item/eagain/42#1:review:r2:1"}
```

- `findings` lists **every** finding on the change, with its current status. The latest review record is therefore the complete state, and a restart never needs to replay earlier reviews.
- `round` is set only for kind `round`. It counts the earlier `round` review records on the change that weren't stale (FR-6 AC5). The worker sets it, not the handler.
- **Stale reviews** (FR-4 AC3): if the head moved before the worker posts, the review is still posted, and its marker carries `"stale": true`. Stale records are ignored for merges and for counting rounds.
- When a review record rules a finding `addressed` or `withdrawn`, the worker resolves its thread as the **loop identity** (§4.1 and D45 of the product spec). It does so after the review run, in an adapter activity of its own: up to 5 tries, each limited to 1 minute, with a backoff that starts at 1 second and doubles, at most 1 minute apart. A resolve that still fails is logged and dropped, and never fails the review run: the status is in the review record either way. The resolves run after the review run's end is recorded, so their retries don't count as run time (FR-16), and before the core's next decision, so the next stage (address or merge) sees the threads as the record rules them. A code host that hangs holds the item for at most about 6 minutes. The worker resolves only findings that the record newly rules so, not ones an earlier record already ruled. A finding's status comes only from review records. If anyone else resolves or unresolves a finding's thread, nothing changes: the status stays as the latest review record says, and the worker doesn't undo the change. A human's comment in a finding thread is a manual comment, and resolving the thread changes whether it is cleared (§9.6, D43). Inline and file-level findings have a thread. A finding with no file has none, so its status is shown only in the status table of each later review (I8). The coder replies to such a finding in a change comment that carries a `reply` record.
- On GitHub, the create-review endpoint takes no file-level comments. So a review with a file-level finding is created pending, each file-level thread is added to it with GraphQL `addPullRequestReviewThread` (`subjectType: FILE`), and it is then submitted with its event. It is still one review, and each thread stays tied to it, which `ReviewRecords` relies on (I8). GitHub allows one pending review per user on a pull request, so a pending review of the reviewer's that an interrupted run left on the change is deleted before the new one is made. A review with no file-level finding is one REST call (#407 D1).

### 6.4 Replies

A reply record from the coder identity carries `{"type":"reply","finding":"F3","kind":"fixed","deferred_to":null,"head":"<sha>"}`. A manual reply carries `{"type":"manual_reply","comment":"MC-981","kind":"explained"}`. Replies never change a status. Only the next review record does (FR-5 AC4).

### 6.5 Status comments

Loop status comments use plain language for the owner, followed by a `status` marker with `event` (`claim`, `escalate`, `resume`, `pause`, `abort`, `release`, `blocked`, `manual_action`, `gate_fix`, `environment_fix`), `reason` (a fixed code from `records.schema.json`, for example `round_limit`, `untrusted_commit`, `branch_outside_prefix`, `empty_review_needs_dismissal`, `worker_lost`, `gate_failed`, `base_gate_failed`, `gate_not_started`, `environment_check_failed`), the claim number (TECHNICAL-SPEC §6.1), and any finding, comment or commit IDs. A `resume` record also carries `rounds_added` (FR-10 AC5), so the round allowance can be rebuilt from the tracker (TECHNICAL-SPEC §10). An escalation comment mentions the owner accounts (TECHNICAL-SPEC T14) and says what they need to do (FR-10 AC1).

A `claim` record with the reason `taken_up` is posted when the loop takes up an item it had claimed and whose run was gone (TECHNICAL-SPEC §6.2, "Missing runs"). It has the next claim number and continues the earlier claim: a hold recorded before it still counts. A `claim` record without that reason starts a new claim. Its comment says what came of it: the item continues, stays in a hold (and which label to remove), or is finished, closed or released because of what happened meanwhile.

A `gate_fix` record is posted by the loop before each gate fix (product spec FR-6 AC11). It carries `attempt` (1, 2, …, counted since the item's last `resume` record) and the names of the failed gates in `gates`. The comment says which gates failed and that the coder is fixing them. The loop counts gate fixes from these records (TECHNICAL-SPEC §8.4, §10). A `base_update_limit` comment says that the change conflicts with its base or is behind it, since `checking` and `merging` escalate with the same reason (#581 D19). A `gate_failed` or `base_gate_failed` escalation names the gates in `gates` too, and a `gate_failed` one carries the `attempt` count it reached (0 for a contract 1.0 address stage, where no fix ran). `records.schema.json` requires `attempt` (1 or more) and a non-empty `gates` on a `gate_fix` record, and allows both on any other status record. Every entry in `gates` is a non-empty string (#483 D4, #486 D5). The comments' text: a `gate_fix` says the coder is fixing the gates before the review and gives the fix's number; a `gate_failed` escalation after fixes adds "Gate fixes tried: <n>"; a `base_gate_failed` one says the gate fails on the base branch too (#486 D8).

A `gate_not_started` escalation (TECHNICAL-SPEC §8.4 rule 4a) names the gates in `gates`, and carries in `attempt` the most reruns one of them had. Its comment links to each job, says that no agent ran, and gives each reason why the loop doesn't run the job again, whatever the number of reruns: they are used up, the code host refused (and which permission the loop may lack), the run was cancelled, or the time limit was reached (#581).

A `time_limit` escalation of a run that spent its limit waiting for a late code host (TECHNICAL-SPEC §6.5) adds to its comment that no handler ran, the pushed commit, the head the code host showed, and what to do: resume once the code host shows that commit, since a longer time limit doesn't help. The status record and the notification are those of any `time_limit` (FR-10 AC1, #637 D4).

An `environment_fix` record is posted by the loop before each environment fix (product spec FR-3 AC6), as a `gate_fix` record is. It carries `attempt` (1, 2, …, counted since the item's last `resume` record) and the checked head as the one entry of `commits`, and `records.schema.json` requires both. The loop counts environment fixes from these records (TECHNICAL-SPEC §8.5). Its comment says that the environment check failed at that commit, whether the build or the check command failed and with which exit code (or, when `exit_code` is `-1`, the reason in its place, §3.6), and that the coder is fixing it, and gives the fix's number. An `environment_check_failed` escalation carries the checked head in `commits` and the fixes tried in `attempt`, which is left out when no fix ran. Its comment names the step, the command and the exit code (or the reason, as above), adds "Environment fixes tried: <n>", or, for a stage below contract 1.2, that its handler doesn't support environment fixes, and says that resuming runs the check again on the branch's head. Neither comment quotes the log, which is output of the change's code: it points to `agent-loop log <item>`.

The `status` record of an untrusted escalation (reasons `untrusted_commit`, `branch_outside_prefix`, `fork_change`) also carries `trust_causes`: the code host's causes (§9.8) in the order its report gives them, from the fixed set `fork`, `branch_outside_prefix`, `ruleset_missing`, `ruleset_changed`, `admin_not_owner` and `pushed_before_ruleset`. It names every cause in the report, not only those whose commits are still unapproved, because the report doesn't say which commits each cause covers (§9.8 step 3, TECHNICAL-SPEC §8.3). It is left out when empty, so other records and older ones are unchanged and still valid (#401 D1, D2). The comment of such an escalation adds a list, "Trust checks that failed:", with one line per cause: the cause, what failed, and what to do (#401 D3):

| Cause | What to do |
|---|---|
| `fork` | Take the change over by hand, abort the item or close it. A fork is never approved (FR-13 AC6) |
| `branch_outside_prefix` | Push the branch to `<branch_prefix><item-key>` instead (§6.2), or check the commits and resume to approve them |
| `ruleset_missing` | Restore the ruleset (`agent-loop init`), check `agent-loop project validate`, then resume to approve |
| `ruleset_changed` | Run `agent-loop project validate --owner-login` (§9.8 step 8), then resume to approve |
| `admin_not_owner` | Remove the admin or make them an owner, check `project validate`, then resume to approve |
| `pushed_before_ruleset` | Check the commits and resume to approve them |

### 6.6 Follow-up item

The body lists one row per unresolved finding: `| F5 | 3 | partially_addressed | <link> |`. The link is the URL of the finding's thread, read from `ReviewRecords` (§8.3) when the follow-up is filed. A finding with no thread (posted in the review text), or one the code host gives no link for, links to the change. A thread's own ID is never shown (#498 D2, D3). The body copies no titles and no reviewer text (FR-8 AC1). It links the original item and change. The marker is `{"type":"followup","change":"57","key":"followup:57"}`.

## 7. Task list (`tasks.yaml`)

A plan is a directory on the base branch: `plans/<plan-key>/plan.md` (free text for the owner) and `plans/<plan-key>/tasks.yaml` (the contract). `plans_dir` can be overridden in the profile.

```yaml
version: 1
plan: 003-auth                 # must equal the directory name
tasks:
  - key: login-api             # unique in the plan, [a-z0-9-]{1,64}, never reused
    type: feature              # a configured type: feature | bug
    title: Add login endpoint  # at most 200 characters
    body: tasks/login-api.md   # path relative to the plan directory
    depends_on: []             # task keys in this plan, or existing item refs ("#17", "PROJ-12")
  - key: login-ui
    type: feature
    title: Login screen
    body: tasks/login-ui.md
    depends_on: [login-api]
```

Materialise validates the whole file before creating anything (FR-17 AC6). It is invalid when:

- it doesn't match `tasks.schema.json`, or `plan` doesn't match the directory;
- a key is duplicated, a type isn't configured, or a body file is missing or over 64 KiB;
- a `depends_on` entry names an unknown key or an item that doesn't exist;
- the dependencies have a cycle.

Each created item gets the title, the body file's contents, the type marker, the `ready` marker (FR-17 AC2), a `task` record with the plan and task key, and one native dependency for each `depends_on` entry. Items are created in dependency order, so each dependency exists before the item that needs it. The tracking item gets a `plan` record that lists every task item. A retry finds existing items by their `task` record and only creates the missing ones (FR-17 AC3).

Details of the checks and of materialise:

- `ValidateTasks` lives in the subpackage `contract/tasklist`, so package `contract` stays on the standard library. The file must be one YAML document (one empty trailing document, from a final `---`, is allowed). A mapping with a repeated key, a non-string key, a merge key (`<<`) or any anchor or alias doesn't match the schema, and is reported without the other checks. Timestamps and other tagged scalars are read as strings. `!!int`, `!!float`, `!!bool` and `!!null` keep their types.
- A `depends_on` entry that matches the key pattern `[a-z0-9-]{1,64}` is a task key, and is "unknown" when no task has it. Any other entry (`#17`, `PROJ-12`) is an external item ref, looked up as an `ItemRef` with one leading `#` removed (`#17` is item `17`). Without a reachable tracker the external check is skipped, and the output says how many refs weren't checked.
- Each dependency cycle is one problem per strongly connected component, naming its keys in task-list order. A task that depends on itself is a cycle.
- A body path is cleaned (`./tasks/a.md` is `tasks/a.md`) before it is looked up, and the task list holds the cleaned path. A path that names a directory, a symbolic link, or goes through one (a symlinked `tasks/`), is missing ("is not a regular file"), checked on each path element. The plan key is the directory's base name after cleaning, and `tasks.yaml` itself must be a regular file. A body file that isn't UTF-8, and a list with no tasks, are accepted. A key is "never reused", but reuse across plans can't be decided from one file: this isn't checked.
- A plan file `PlanAt` returns without content (over 1 MiB) counts as larger than 64 KiB when it is a task body, and makes the list invalid when it is `tasks.yaml`.
- A task item is created without `ready`, then its native dependencies are added, then `ready` is set. The tracking item's title is `Plan <plan-key>`. Its body names the plan directory and the proposal and lists each task key with its item, and its `plan` record lists the tasks of the list materialise read. Items an earlier run created for tasks a fix later removed are left as they are and not listed. `NewItem.Since` is the proposal's merge time.
- A rerun, or a restart after a fix, leaves a finished item as it is (FR-17 AC8). A fix reruns materialise only from `materialise_escalated`, where the plan state keeps `Labelled`, the items materialise finished (also in the `plans` table, for a project that is set up again). The activity reports them when it is done. When it stops part-way on an error it returns that error as an `ApplicationError` of type `MaterialiseStopped` whose details are the finished items, so the run is a crash, and the workflow merges them into `Labelled`. A run lost with no details (a worker lost or a time limit) reports nothing, so only the items in `Labelled` count as finished and an item that run labelled and the owner then unlabelled is labelled again. The GitHub adapter's `SetMarker` ignores its idempotency key (a marker is set-to-value), so materialise never relies on it to keep `ready` off a claimed or closed item: it checks the item.

## 8. Ports

These are the exact Go interfaces in `internal/ports`. Every method:

- takes a `context.Context` and returns errors classified as `ErrNotFound`, `ErrConflict` (a precondition failed), `ErrRateLimited` (carries a retry time), `ErrPermission` or `ErrTransient`. The core decides on the class, never on message text;
- that writes, takes an `IdemKey` and is safe to repeat with the same key (NFR-2);
- returns text from humans or agents only as `UntrustedText` (TECHNICAL-SPEC §4).

### 8.1 Common types

```go
type ItemRef string      // tracker-native key: "42", "PROJ-42"
type ChangeRef string    // code-host-native key: "57"
type Commit string       // full SHA
type Actor struct { ID, Login string; Kind ActorKind } // ActorKind: Human, Bot. ID is the stable account ID (I13)
type Marker string       // "ready", "in_progress", "blocked", "needs_owner", "paused", "aborted", "follow_up", "plan", "plan_proposal", "type:feature", "type:bug"
type Version string      // opaque concurrency token for an item (etag, updated-at, revision)
type Cursor string       // opaque position in an adapter's change feed
```

Adapters fill `Actor.ID` with the account's stable ID (on GitHub the numeric user or app ID, on Jira the `accountId`). The core decides whether an actor is an owner account or one of the three identities by comparing IDs with the profile (FR-13 AC7, I13). No port has an "is owner" method.

### 8.2 `WorkTracker`

```go
type WorkTracker interface {
    Capabilities() TrackerCaps
    Validate(ctx context.Context, p ProfileTracker) []Problem

    Item(ctx context.Context, ref ItemRef) (Item, error)               // markers, state, close reason, assignees, Version
    Candidates(ctx context.Context) ([]Item, error)                   // open items with the ready marker
    Claimed(ctx context.Context) ([]Item, error)                      // open items with the in_progress marker, whoever set it
    Changes(ctx context.Context, since Cursor) ([]ItemEvent, Cursor, error) // ErrCursorLost if the feed can't continue from since

    Claim(ctx context.Context, ref ItemRef, expect Version, key IdemKey) (Version, error) // ErrConflict if the item changed
    SetMarker(ctx context.Context, ref ItemRef, m Marker, on bool, key IdemKey) error
    Comment(ctx context.Context, ref ItemRef, rec Record, body UntrustedText, key IdemKey) (CommentRef, error)
    FindRecords(ctx context.Context, ref ItemRef, t RecordType) ([]Record, error) // author-checked (§6.1)
    CreateItem(ctx context.Context, n NewItem, key IdemKey) (ItemRef, error)
    FindItem(ctx context.Context, t RecordType, key IdemKey, since time.Time) (ItemRef, error) // the item CreateItem made with key, or ErrNotFound; creates nothing
    AddDependency(ctx context.Context, item, blockedBy ItemRef, key IdemKey) error
    Dependencies(ctx context.Context, ref ItemRef) ([]Dependency, error) // each with state and close reason
    Close(ctx context.Context, ref ItemRef, reason CloseReason, key IdemKey) error
}
```

- `Item.CloseReason` is `Completed`, `NotDone` or `Open`, and `Item.ClosedBy` is the `Actor` who closed it. `Dependency` carries the same two fields, plus `ChangeMerged` (its linked change was merged). The core decides "closed as done" (FR-2 AC6): the change merged, or `Completed` by an owner account. A `Completed` close by anyone else counts as closed but not done.
- `ItemEvent` is one of `MarkerChanged{Actor, Marker, On}`, `Closed{Actor, Reason}`, `Reopened`, `AssigneeChanged{Actor, Human bool}`, `Commented{Actor}` or `DependencyChanged`. Each carries the item ref, the time and the item's new `Version`.
- `Claim` sets `in_progress`, clears `ready` and, when `Capabilities().Assign` is true, assigns the coder identity, all only if the item's version still equals `expect`.
- `Claimed` lists the open items with the `in_progress` marker, oldest first. Anyone with write access can set that marker, so the list alone doesn't say which items the loop claimed: the loop reads its own claim records for that (TECHNICAL-SPEC §6.2 step 3). On GitHub: `GET /issues?state=open&labels=<in_progress>`.
- `CreateItem` finds an earlier item with the same key in the place §6.1 names for its record type. `NewItem.Since` gives the time from which to look (the change's merge time for a follow-up, the plan's merge time for task and tracking items).
- `FindItem` is the lookup `CreateItem` does before it writes, on its own: it returns the item an earlier `CreateItem` with the same record type and key made, looking from `since` (as `NewItem.Since`), or `ErrNotFound`, and creates nothing. The plan workflow uses it to find a tracking item a lost materialise run created (FR-17 AC9, work plan #160 D6).
- `TrackerCaps` has `Assign`, `NativeDependencies`, `StatusMarkers` (markers can map to workflow statuses) and `MaxBody`.

### 8.3 `CodeHost`

```go
type CodeHost interface {
    Capabilities() HostCaps
    Validate(ctx context.Context, p ProfileCodeHost) []Problem

    ChangeForItem(ctx context.Context, item ItemRef) (*Change, error)   // §6.2, nil if none
    LastChange(ctx context.Context, item ItemRef) (*Change, error)      // the newest change on the item's loop branches, in any state, nil if none
    Change(ctx context.Context, ref ChangeRef) (Change, error)          // state, head, base, fork?, merged by, labels
    Changes(ctx context.Context, since Cursor) ([]ChangeEvent, Cursor, error)
    OpenChange(ctx context.Context, n NewChange, as Identity, key IdemKey) (ChangeRef, error)
    SetLabel(ctx context.Context, ref ChangeRef, m Marker, on bool, key IdemKey) error

    Trust(ctx context.Context, ref ChangeRef) (TrustReport, error)     // §9.8
    TrustBranch(ctx context.Context, branch string, head Commit, since time.Time) (TrustReport, error) // §9.8 step 3a, no change yet
    ContainsBase(ctx context.Context, ref ChangeRef) (bool, error)
    Gates(ctx context.Context, ref ChangeRef, c Commit) ([]GateResult, error) // required gates only
    RerunGate(ctx context.Context, ref ChangeRef, gate string, key IdemKey) error // run a NotStarted gate's job again
    Conflicts(ctx context.Context, ref ChangeRef, c Commit) (ConflictState, error) // does head c conflict with the base

    ReviewRecords(ctx context.Context, ref ChangeRef) ([]ReviewRecord, error) // reviewer-authored only
    PostReview(ctx context.Context, ref ChangeRef, r ReviewPost, key IdemKey) (ReviewRef, error)
    ResolveFinding(ctx context.Context, ref ChangeRef, f FindingID, key IdemKey) error
    ManualComments(ctx context.Context, ref ChangeRef) ([]ManualComment, error)
    PostReply(ctx context.Context, ref ChangeRef, to ThreadRef, rec Record, body UntrustedText, key IdemKey) error
    CommentOnChange(ctx context.Context, ref ChangeRef, rec Record, body UntrustedText, key IdemKey) error // a loop comment on the change

    Merge(ctx context.Context, ref ChangeRef, pinned Commit, m MergeMethod, key IdemKey) (MergeOutcome, error)

    PlanAt(ctx context.Context, dir string) (PlanVersion, error) // latest base commit that changed dir, its change, merger and files
    Proposals(ctx context.Context) ([]Change, error)              // every plan proposal: open, closed or merged
    OpenProposals(ctx context.Context) ([]Change, error)          // the open plan proposals
}
```

- `Change` also carries `MergedBy`, `MergedAt` and `ClosedAt`. `ClosedAt` is when the change was closed, by a merge or without one, and is zero while it is open.
- `LastChange` returns the newest change that has a `change` record for the item and is on one of its loop branches (§3.3), whether it is open, closed or merged, or nil. The loop reads it when it takes up an item whose run is gone, to see a merge or a close that happened meanwhile (TECHNICAL-SPEC §6.2 step 3). On GitHub: `GET /pulls?state=all&head=<owner>:<branch>` for each branch, then the pull request by number, because the list leaves out `merged_by`.
- `Change` also carries `Plan`. On a plan proposal (a change whose branch is under `<branch_prefix>plan/` and that has the coder's `proposal` record, §6.1) it is the record's plan key. A proposal has no `Item`.
- `OpenChange` opens a plan proposal when `NewChange.Record` is a `proposal` record. Only the coder may open a proposal. The proposal has no `Item`, its branch must be under `<branch_prefix>plan/`, and the record must carry `plan`. Otherwise the call returns `ErrConflict`. A repeat with the same key finds the proposal as §6.1 says.
- `CommentOnChange` posts a comment on the change itself (on GitHub: a conversation comment on the pull request) as the loop identity, with `rec` as its record. The loop uses it to record on a plan proposal that the plan was abandoned (FR-17 AC9). Its idempotency key is the plan decision's key (TECHNICAL-SPEC §9) with `:proposal` added, for example `<workflow id>#mint-1:record:abandoned:3:proposal`: the decision's key is `<workflow id>#<mint id>:record:abandoned:<decision number>`. The loop's comment on the plan's tracking item, if it has one, uses the same decision key with `:tracking`. A repeat with the same key from the loop identity posts nothing more. An unknown change is `ErrNotFound`.
- `Proposals` returns every plan proposal on the code host, open, closed or merged, oldest first, each with `Plan` set. A change without the coder's `proposal` record, or off a plan branch, is not one. The mint ID `mint-<n>` is numbered past them and past the remote's `mint-*` plan branches (§5.2). On GitHub: `GET /pulls?state=all`, kept to plan branches whose body has the coder's `proposal` record. `OpenProposals` returns the open ones only, on GitHub from `GET /pulls?state=open`. The loop asks for them before a mint that follows one whose run was ended (TECHNICAL-SPEC §6.3 "Restart").

- `ChangeEvent` is one of `HeadMoved{Commit}`, `Merged{Actor}`, `Closed{Actor}`, `Reopened`, `Opened{Actor, Item}`, `ReviewSubmitted{Actor}`, `ThreadResolved{Actor}`, `ThreadUnresolved{Actor}`, `ReviewDismissed{Actor}` or `GateChanged{Commit}`.
- `HeadMoved` doesn't say who pushed. The core decides that from the item's state when it hears of the move (§9.8 step 6, I11), and the review kind after a head move (FR-6 AC6) follows from it.
- `ManualComment` has `ID`, `Author` (always a manual commenter: a human, or a bot listed in `manual_comment_bots`, §9.6), `Kind` (`Thread`, `ReviewBody` or `EmptyChangesRequested`), `Cleared` with `ClearedBy` (`HumanResolved`, `HumanDismissed`, or none), and `Body UntrustedText`. Ruling-based clearing (FR-7 AC9, first bullet) is worked out by the core from review records, not by the adapter.
- `ReviewRecord` has `Threads`, the thread of each finding that has one, and `Links`, the URL of each of those threads (its first comment), which a follow-up links to (§6.6, #498 D1).
- `MergeOutcome` is `Merged`, `HeadMoved`, `NotMergeable` or `Failed`. `Merged` ends the merge stage. `HeadMoved` is cause 2 of TECHNICAL-SPEC §8.1. `Failed` is cause 5 (the merge call failed). `NotMergeable` means the code host refused the merge, for a conflict, a base that moved, or a protection rule. The adapter can't always tell which, so the core never acts on `NotMergeable` directly: it reads the change again and runs the merge-failure order from the top. Only if no earlier cause holds is it cause 5, "branch protection refused" (I15).
- `TrustReport` has `Head`, the head the check was made on, `Causes` and `Commits` (§9.8 step 3). `Head` comes from the same read as the commits that were checked, and is set also when there is no cause; `TrustBranch` checks the commit it is given, so its `Head` is that commit. Whoever acts on one commit compares it with `Head`, because the change can move between two calls (TECHNICAL-SPEC §8.3).
- `GateResult` has `Name`, `State` (`Pass`, `Fail`, `Pending`, `Missing`, `NotStarted`), `Commit`, and, when the code host knows them, `Conclusion` (its own word for the result, such as `failure` or `timed_out`), `URL` (a link to the result), `BuildSystem` (the name of the system that ran it) and `RunRef` (that system's reference for the run). A gate fix's input is built from these (§4.2, I17). `Gates` can be called with any commit of the change's repository, the base tip included, which is how the core tells a gate that also fails on the base (TECHNICAL-SPEC §8.4).
- `NotStarted` means the gate's run ended without its job ever starting, so nothing was tested (TECHNICAL-SPEC §8.4 rule 4a). Such a result also has `RerunRef`, which `RerunGate` takes. An empty `RerunRef` says the loop must not run the job again, because its run was cancelled. A code host that can't tell reports `Fail`.
- `RerunGate` asks the code host to run that job again, as the loop identity. A job that has been run again since is a success with nothing sent, whoever ran it, so a repeat never starts it twice. A job of a commit that is no longer the change's head isn't run again: `ErrHeadMoved`, with nothing sent. `ErrPermission` (the loop may not rerun jobs), `ErrNotFound` and `ErrConflict` are refusals, which the core escalates.
- `Conflicts` reports whether merging the base branch into the change's head `c` has conflicts: `Yes`, `No` or `Unknown`. `Unknown` means the code host can't say yet, or `c` is not the head it knows (a push it hasn't caught up with). The adapter doesn't wait or retry on `Unknown`; the core reads again at the next poll (TECHNICAL-SPEC §8.4 rule 5). A change that is only behind its base is `No`. On GitHub: `GET /pulls/{n}`, where `mergeable: false` with `mergeable_state: dirty` is `Yes`, `mergeable: true` is `No`, and anything else is `Unknown` (`mergeable` is `null` while GitHub works it out, for a few seconds after a push to either branch).
- `PlanAt` reads a plan for materialise (FR-17 AC1, AC8). `dir` is the plan directory from the repository root, `<plans_dir><plan-key>` (§7). It returns a `PlanVersion`:
  - `Commit`: the latest commit on the base branch that changed `dir`. That is the first commit of the base branch's history filtered by `dir`, with the default history simplification of `git log -- <dir>`. So after a merge-commit merge it is the change's own commit, not the merge commit. On GitHub: `GET /commits?sha=<base>&path=<dir>`.
  - `Change`, `MergedBy` and `MergedAt`: the change merged into the base branch that brought `Commit` in. That is the change whose merge commit is `Commit`, or else the earliest merged change that contains it. On GitHub: `GET /commits/{sha}/pulls`, then the pull request for `merged_by`. That list is empty for a few seconds after a merge, so when it has no merged pull request, the adapter looks in the base branch's 30 most recently updated closed pull requests for one whose merge commit is `Commit` (#339 D4). A rebase merge, whose commits differ from its merge commit, still waits for GitHub's link. Open changes and changes closed without merging never count (FR-17 AC4). When no merged change contains `Commit` (a direct push, a commit that no merged change contains), `Change` is empty and `MergedBy` is nil, and the core treats it as not owner-merged. `MergedBy` is reported by stable ID, and the core decides whether it is an owner (FR-13 AC7).
  - `Files`: every regular file under `dir` at `Commit`, recursively and sorted by path. Each has its path relative to `dir`, its size, and its content as `UntrustedText`. On GitHub: the contents API pinned to `Commit`. A file over 1 MiB has an empty content, and materialise rejects it as too large. If `Commit` deleted `dir`, there are no files.

  `PlanAt` returns `ErrNotFound` when no commit on the base branch changed `dir`. An empty `dir`, one with a `..` segment, or one that names a file is `ErrConflict`; a leading or trailing `/` is ignored. A submodule or symbolic link is left out of `Files`: the adapter keeps an entry only when fetching it returns a file at that same path.

### 8.4 Other ports

`Workspace`, `Runner`, `SecretStore` and `Notifier` are internal to agent-loop and are defined in TECHNICAL-SPEC §5. Their contract for handlers is §3 of this spec.

## 9. GitHub adapter

**Errors (§8).** A GitHub error's text is GitHub's `message` followed by its `errors` detail: each entry's `message`, or else its `resource`, `field` and `code` (#407 D3). A REST 422 is `ErrConflict`, and so is a GraphQL error of type `UNPROCESSABLE` (GitHub refusing a mutation's input, such as `addPullRequestReviewThread` on a path it can't resolve), because a retry sends the same input and is refused the same way. Other unknown GraphQL error types are `ErrTransient` (#407 D4).

### 9.1 Identities and permissions

Each identity is a GitHub App installed on the project repository. Tokens are installation tokens, created for each run and **narrowed** with the `permissions` and `repositories` parameters, so each one only gets what its use needs (FR-13 AC3, AC4).

| Token | Used by | Permissions |
|---|---|---|
| Coder, handler | implement, address and mint handlers | contents: write, issues: read, pull requests: read, metadata: read |
| Coder, worker | Opening changes and proposals, posting replies, conflict-free base merges (§5.3, D41) | pull requests: write, issues: read, contents: write. Never given to a handler |
| Reviewer, handler | Review handler | contents: read, issues: read, pull requests: read |
| Reviewer, worker | Posting reviews, approving | pull requests: write, contents: write (GitHub counts an approval toward required approving reviews only from an account with write access; owner ruling on #343. The reviewer is in no bypass list and its pushes stay untrusted, I10) |
| Loop | Adapter activities only, including resolving finding threads (§6.3, product D45: GitHub refuses `resolveReviewThread` to an app installed without `contents: write`, whatever its token) | issues: write, pull requests: write, contents: write (needed to merge, §8.8 of the product spec), checks: read, statuses: read, administration: read (rulesets) |
| Loop, rerun | Only `RerunGate` (§8.3, §9.7): running a CI job that never got a runner again. Optional. Never given to a handler | actions: write |

The rerun token is separate, and the loop app gets it, because the loop identity is the only one no handler ever has a token of: the coder and reviewer apps issue handler tokens, and one narrowed wrongly could then rerun, cancel or dispatch workflows. The everyday loop token doesn't carry it either, since `actions: write` also cancels, deletes and dispatches runs. It is issued on the first rerun, not at start, so an installation without the permission works as before and one that gets it later needs no restart.

`project validate` checks each app's installed permissions against this table, and reports any extra permission (NFR-4 AC1). A loop app without `actions: write` is a warning (`app_permission_optional`), not an error: reruns are then refused and the item is escalated (TECHNICAL-SPEC §8.4 rule 4a). `init` creates new loop apps with it, and only notes it, not as drift, when an existing app lacks it. Leaving the permission out is the way to turn reruns off. The release gate's loop app manifest has it, and the gate's app check doesn't require it (#581 D7, D8).

`project validate` and `run --dry-run` (§12.3) read the three apps' bot users (`GET /users/<slug>[bot]`) for their stable IDs. That endpoint takes any token, and anonymous calls share GitHub's limit of 60 an hour per IP address, so they read all three with the loop identity's read-only installation token, which §12.3 already allows. No token is minted for the coder or reviewer app for it, so an uninstalled coder or reviewer app is reported by the permission check, not as an unreadable identity. If no loop token can be had (the loop app isn't installed on the repository), they report `identity_unreadable` naming the loop app to install, and read no bot user: there is no anonymous fallback (#310 D1, D2).

Each app's `app_id`, `private_key` and optional `installation_id` are read from the `SecretStore` once each time a process loads the project, and kept in memory for every later token, so the macOS Keychain asks at most once per secret (TECHNICAL-SPEC T12). For `installation_id` it also remembers that none is stored. A read that fails, or a value that is malformed, isn't kept: the next token reads again, so the owner can fix a missing or bad secret without a restart. A secret changed in the store takes effect only when the process loads the project again: after a restart, or when a worker or the server tries a project it skipped (TECHNICAL-SPEC §6.4, §11, #665 D13).

On GitHub, `contents: write` also allows pushing to any branch, creating tags and releases, and merging a pull request through the API. The coder handler token therefore needs the rulesets in §9.8 step 1 to keep it to the loop's branches (I10). Neither coder token has the `workflows` permission, so a push that changes `.github/workflows/` is refused. An item that needs such a change fails its push, and escalates when its attempts are used up.

### 9.2 Markers

Markers map to labels by default (`[markers]` in the profile, TECHNICAL-SPEC §13). Type markers map to the `feature` and `bug` labels. GitHub has no workflow statuses, so `StatusMarkers` is false.

### 9.3 Claim

GitHub has no compare-and-set on issues. Only the `ProjectWorkflow` claims items, so claims are already serialised. `Claim` therefore:

1. reads the issue, and compares `updated_at` and the labels with `expect`. On a mismatch it returns `ErrConflict`;
2. adds `in-progress` and removes `ready`;
3. reads the issue again, and fails with `ErrConflict` if a human changed it in between. In that case it rolls back its own label changes;
4. only then posts the `claim` status record. A claim that was rolled back leaves no claim comment. If the worker crashes between steps 3 and 4, the next reconcile sees `in-progress` with no `claim` record for the current claim and posts it with the same key.

GitHub Apps can't be assigned to issues, so `Assign` is false. A human assignee is still read for FR-2 AC1.

### 9.4 Change feed and polling

When the issue events feed no longer reaches back to the cursor's event, or the cursor can't be read, the tracker's `Changes` returns `ErrCursorLost`, a kind of `ErrConflict`: events may have been missed. When the first page doesn't reach the cursor's event, the adapter reads the feed's last page next, so it finds a lost cursor in two reads instead of walking the whole feed, which can be 300 pages of 100 events: reading them all took 224 s when measured, close to the poll's 5-minute limit (#550 D6). An empty cursor gives the feed's current end. TECHNICAL-SPEC §6.2 says how a poll recovers (#550). The code host's cursor is a time window, so it can't fall out of its feed. The only cursor its `Changes` refuses is one it can't read, for example after a change of the cursor's format, which no release has made. That is a plain `ErrConflict`: the poll fails and keeps the cursor (#550 D5).

`Changes` uses these endpoints, each with its own cursor in `Cursor`:

| Source | Endpoint | Gives |
|---|---|---|
| Issue events | `GET /repos/{o}/{r}/issues/events` (newest first, read until the last seen ID) | Label changes with actor, closes with `state_reason`, reopens, assignments |
| Issues and pulls updated | `GET /repos/{o}/{r}/issues?state=all&since=<t>&sort=updated` | Catch-all for anything the events feed missed |
| Pull request detail | GraphQL `pullRequest { headRefOid, merged, mergedBy, closed, reviewThreads, reviews, timelineItems }` for each changed PR | Head moves, reviews, thread resolves, dismissals, merges |
| Gates | GraphQL `commit.statusCheckRollup` for the head | Gate changes |

REST requests use conditional `If-None-Match`, so unchanged results don't count against the rate limit. GraphQL has no conditional requests and is charged in points, so the GraphQL rows are read only for pull requests that the REST feeds show as changed, and batched (TECHNICAL-SPEC Q4). The full reconcile (TECHNICAL-SPEC §6.2) reads every open item that carries a marker. The budget is measured in v0.1 (TECHNICAL-SPEC Q4).

### 9.5 Dependencies (I3)

- Read with `GET /repos/{o}/{r}/issues/{n}/dependencies/blocked_by`, and written with `POST …/dependencies/blocked_by`.
- A dependency is done when its linked change was merged, or when the blocking issue is closed with `state_reason: completed` by an owner account (the `closed` event's actor, FR-2 AC6). `not_planned` and `duplicate`, and `completed` by anyone else, count as closed but not done. Its linked change is the one §6.2 links to the issue, or the pull request GitHub names as the issue's closer (`ClosedEvent.closer`). An issue the loop closed after its change merged is done through its merged change.
- Body text such as "Blocked by #n" is not read. `project validate` warns if open ready issues contain such lines with no native dependency, so a repository that used the text convention notices. The warning's fix gives, for each distinct blocker number on the "Blocked by" lines, the command `gh api -X POST repos/<repo>/issues/<n>/dependencies/blocked_by -F issue_id=$(gh api repos/<repo>/issues/<m> --jq .id)` (the call takes the blocker's ID, not its number), and the GitHub page path: the issue's Relationships, "Mark as blocked by".

### 9.6 Manual review comments

- A **manual commenter** is a `User` (not a `Bot`) who isn't one of the three identities, or a bot listed in the profile's `manual_comment_bots` (I7, product spec D37, for example a security scanner). A **manual comment** is each review comment by a manual commenter, in any thread: one the manual commenter started, a reviewer finding thread, or another commenter's thread (product spec §5, D43). A non-empty review body from a manual commenter is one too, and so is a `CHANGES_REQUESTED` review with an empty body. An empty `COMMENTED` or `APPROVED` review body is not. Comments from other bots (for example dependabot) are not manual comments, and are ignored. A listed bot's comment blocks and is cleared exactly like a human's. Its approval never allows a merge (FR-7 AC9).
- A comment in a thread is **cleared by a human** when the thread's `isResolved` is true and the `resolvedBy` user isn't one of the three identities. Resolving a thread clears every manual comment in it. A resolve by a listed bot doesn't clear anything. Only a human's resolve, or an `addressed` ruling, clears a bot's comment. A human's reply in a reviewer finding thread is not cleared when the worker resolves that thread as the loop identity for its finding (§6.3): `resolvedBy` is then the loop identity. It stays a manual comment that blocks until a human resolves the thread again (unresolve, then resolve) or an `addressed` ruling clears it. A comment added to a thread after a human resolved it blocks until the thread is resolved again. A review body is cleared when the review is `DISMISSED` and the timeline's `ReviewDismissedEvent.actor` is a human. Unresolving the thread makes it block again (FR-7 AC9).
- Plain conversation comments on the pull request are not review comments. They are data only (FR-12 AC4).
- An **empty `CHANGES_REQUESTED` review** is cleared only when a human dismisses it (D43). It is never in `answer_manual` or `rule_manual` (§4.2). At the merge check, if the only manual comments that aren't cleared are empty `CHANGES_REQUESTED` reviews, cause 4 (TECHNICAL-SPEC §8.1) doesn't send the item to `addressing`, because an address run can't clear them. Instead the item escalates with the reason `empty_review_needs_dismissal`, naming each review. If other manual comments aren't cleared too, the item goes to `addressing` for those first.

### 9.7 Gates and merge

- The required gates are the required status checks of the rules that apply to the base branch (`GET /repos/{o}/{r}/rules/branches/{base}`), plus classic branch protection if set. A profile `gates = [...]` list replaces them.
- Every required gate must run on push to the change (for example a workflow on `pull_request`), because gates must pass before the review (product spec FR-6 AC10, D48). A gate that runs only after an approval, in a merge queue (`merge_group`), on a label or behind an environment's required reviewers never reports in `checking`, and the item escalates with `time_limit`, naming it (TECHNICAL-SPEC §8.4).
- For a check run, `Conclusion` is its `conclusion`, `URL` its `details_url` (or `html_url`), `BuildSystem` the slug of the app that created it (`github-actions` for GitHub Actions) and `RunRef` its ID (for GitHub Actions, the job ID, which `gh run view --job <id> --log-failed` reads). For a commit status, `Conclusion` is its `state`, `URL` its `target_url`, `BuildSystem` `status:<context>` and `RunRef` empty (plan D7). For a check run that isn't completed, `Conclusion` is its status (`queued`, `in_progress`), lower-cased. For a `Missing` gate every detail field is empty (#484 D1).
- A gate passes when its check run's conclusion is `success`, `neutral` or `skipped`, or its commit status is `success`. That is the same rule GitHub uses for required checks. `Pending` covers queued and in-progress runs, and a gate with no run at all is `Missing`. Both keep the item in `merging` (FR-7 AC6, cause 6).
- **A job that never started.** When a required check run by `github-actions` has completed and doesn't pass, `Gates` also reads its `steps` count and its check suite's status and conclusion (one GraphQL call, `node(id)`; `checks: read`). A job that got a runner always has a step ("Set up job"), so any step means `Fail`, also for a job cancelled after it started. With no steps, the check suite, which is the workflow run, decides. The annotation text is never read:

  | Check suite | Meaning | Result |
  |---|---|---|
  | not completed | other jobs still run; GitHub reruns no job of an unfinished run | `Pending` |
  | `cancelled` | a person or a concurrency group cancelled the run. The loop doesn't work against it | `NotStarted`, no `RerunRef` |
  | anything else (`failure` when no runner took the job, or a spending limit, a rejected environment or a bad `runs-on` stopped it) | the job never got a runner | `NotStarted`, `RerunRef` = the job ID |

  A cancelled run in which another job failed has the conclusion `failure`, so its never-started job is run again, within `max_gate_reruns` (#581 D3). If GitHub refuses that read, the gate stays `Fail` and the worker logs a warning (IQ7). Measured on mayusuk/Focus runs 50885432403 (no runner: the job is `cancelled`, the run `failure`) and 50940801214 (cancelled while queued: both `cancelled`), #581.
- `RerunGate` uses the rerun token (§9.1). It reads the job (`GET /actions/jobs/{id}`) and its run (`GET /actions/runs/{run_id}`). If the run's `run_attempt` is higher than the job's, or the run isn't completed, the job was already run again, and nothing is sent. Then it compares the job's `head_sha` with the tip of the change's branch, as the pull request can still show the old head for a moment after a push. If they differ, it returns `ErrHeadMoved`: the old head's rerun could join the new head's concurrency group and cancel its run. Otherwise it calls `POST /actions/jobs/{id}/rerun`. GitHub also answers 403 for a run that is under way, so after a 403 it reads the run once more before it returns `ErrPermission`.
- **What a rerun does on GitHub.** The run keeps its ID and check suite and gets a new attempt. The job and the jobs that depend on it run again. The others don't, but every job of the new attempt gets a new ID, and so a new check run with the same name. The newest check run of a name counts, so the gate reads the old job until the new attempt shows, then `Pending`. GitHub reruns a run for up to 30 days and at most 50 times; after that it refuses.
- **Limits of the rerun** (#581 D10, D15, D21):
  - A required gate that only collects other jobs' results (`needs` with `if: always()`) starts and fails when one of those jobs never got a runner, so it is a failed gate.
  - If a person reruns another job of the same run while the read still shows the old attempt, the loop takes its own job as run again, which costs one rerun of the count.
  - GitHub's rerun has no "only if the head is" condition. A push between the head check and the request still gets the old job run again, and in a repository whose concurrency group cancels older runs that can cancel the new head's run: a failed gate if it had started, otherwise `gate_not_started`.
- `ContainsBase` uses `GET /repos/{o}/{r}/compare/{base}...{head}`, and is true when `behind_by == 0`. `{head}` is the pull request's head branch (`<owner>:<branch>` for a fork), not the SHA in the pull request, which trails the branch for about 2 s after a push (#339 D2).
- `Merge` first reads the pull request. A pin that isn't its current head is `HeadMoved`, and no merge call is made: under strict protection GitHub answers 405 "Base branch was modified" before 409, which would hide the moved head (#383 D2). Otherwise it calls `PUT /repos/{o}/{r}/pulls/{n}/merge` with `sha = pinned` and `merge_method` from the profile (FR-7 AC5, AC7). The responses map as follows:
  - 200 is `Merged`;
  - 409 is `HeadMoved`, whatever its message. That includes 409 "Head branch was modified" and the 409 GitHub sends when a ruleset's check timed out ("rule did not run because of a timeout"), so the core checks again from the top and calls `Merge` again, instead of escalating at once as for `Failed` (work plan #16 D15, #383 D1). Whether the adapter should tell a ruleset timeout from a moved head is open (IQ6);
  - 405 with the bare message "Pull Request is not mergeable" is GitHub still working out mergeability (it shows for about 2 s after a push or a status, whatever the refusal), so `Merge` calls again for up to 20 s before it takes the answer (#339 D1);
  - 405 is otherwise `NotMergeable` while the head is still the pin, which the core re-checks from the top of the merge-failure order (§8.3, I15). After a 405 the adapter reads the head's tip: `GET /branches/{head.ref}` for a head in the same repository, the pull request again for a fork's. A tip that isn't the pin is `HeadMoved`, because GitHub can answer 405 before it checks `sha`, and the pull request's `head.sha` lags a push. A deleted head branch (404) keeps `NotMergeable`, and any other failed read is returned as an error, which the activity retries (#434 D1, D2);
  - anything else is `Failed`.

  GitHub's message for a refused merge is written to the worker's log at info level, since the port returns only the outcome (#339 D6).
- A repeat finds the pull request already merged at `pinned` and returns `Merged`.
- **Base moving during the call.** `sha` pins the head, not the base. If the base moves between the merger's check and the call, GitHub merges anyway unless the base branch's rules require branches to be up to date before merging. Then the merged head wouldn't contain the current base tip (FR-7 AC8). When the branch has required checks, `init` offers to turn on "require branches to be up to date" where they are defined: the repository ruleset that requires them, or classic branch protection (for an organisation ruleset it only says to turn it on there), and `project validate` warns when it is off. With it on, the race returns 405 and goes to cause 3. The warning depends on the branch's required checks (#542 D1 to D3):
  - `up_to_date_not_required`: the branch has at least one required check, and no rule that has checks turns "up to date" on.
  - `required_checks_missing`: the branch has no required check, so there is nothing to turn "up to date" on in. The fix says to require the profile's `gates`, or "the checks a merge should wait for" when it lists none, with "up to date" on, in classic branch protection or a ruleset other than `agent-loop: base branch`. The loop app bypasses that one, so a check added there wouldn't apply to its merges. When the profile lists `gates`, the fix also says that `init` offers to create that ruleset.
  - "Up to date" set on a rule with an empty list of checks counts as off, also when another rule has checks, because GitHub ignores the setting until its rule requires a check. `init` reads it the same way.
- **Requiring the gates** (owner ruling 2026-12-23, #612 D1). When the base branch has no required check and the profile lists `gates`, `init` offers to create a repository ruleset named `agent-loop: required checks`:
  - It targets the base branch and holds one rule, *require status checks to pass*, with every gate by name from any source, and "up to date" on. Only the Repository admin role bypasses it. The loop app must never bypass it, so the checks bind the loop's merges (#612 D2). That is why it is apart from `agent-loop: base branch` (§9.8 step 1).
  - There is no offer when `gates` is missing or empty, or when the base branch has any required check, from a ruleset or classic protection, even if it isn't one of the gates (#612 D3, D6).
  - GitHub accepts a check name that nothing has ever reported, and such a check then blocks every merge. So `init` first names each gate that `gate_unknown` below would call unseen. It still makes the offer, because the gate's check may just not have run yet (#612 D4).
  - `init` only creates this ruleset, and never changes its checks. It offers to turn "up to date" back on there, as for any ruleset that requires checks. If one of that name exists but requires nothing on the base branch (it was turned off or edited), `init` says so and offers nothing. A later change to `gates` isn't copied into it (#612 D6), but it is reported, as below.
- **Warnings about `gates`.** When the profile lists `gates`, `project validate`, and so `init`'s step 8, warns about:
  - `gate_unknown`: the gate has no check run or status on the base branch's tip, nor on the heads of the 5 pull requests into it that were updated last. It may be misspelt, and an item waits for a gate that never reports. That GitHub requires the check doesn't make it known, because `init` copies the names from the profile. The one exception is a repository where none of those commits has any check: its CI may not have run yet, so a gate that the branch requires isn't warned about until something reports (#612 D9).
  - `required_check_not_in_gates`: the base branch requires a check, from a ruleset or classic protection, that isn't in `gates`. The loop doesn't wait for it, and GitHub refuses the loop's merges until it passes. A check in a ruleset that the loop app bypasses isn't counted, since that bypass is an error of its own (§9.8 step 1) (#612 D10).
  - `gate_not_required`: `agent-loop: required checks` requires checks on the base branch, and nothing there requires this gate. With only the owner's own rules there is no such warning, because `gates` may ask for more than GitHub does (#612 D10).
- **Base-branch rules the loop can't meet.** Some rules make every merge by the loop fail with 405, and the item escalate for cause 5 every time. `project validate` reports each one:
  - *Require conversation resolution* refuses a merge while any review thread is unresolved. FR-8 lets an item merge with unresolved findings below the threshold, and FR-7 AC9 lets a manual comment be cleared by an `addressed` ruling without a resolved thread. With this rule on, those merges are refused, so `validate` fails when the rule is on (owner decision N4a, 2026-11-15).
  - *Required approving reviews* count only approvals from accounts with write access to the repository, and GitHub does not count an app's approval unless the app has write access, so the reviewer app is installed with `contents: write` (product D46, owner ruling on #343). `validate` reports a reviewer app installed without it as a missing permission (error), and warns when approvals are required as a reminder that the approval depends on it (conformance C14).
  - *Require review from code owners* can't be met by the reviewer app unless it is a code owner. `validate` warns when the rule is on.

### 9.8 Trust (I6, I10, I11, FR-13 AC5)

GitHub's pull-request API records no pusher for each commit, so the push ruleset acts as the push record. Product spec D40 makes the ruleset FR-13 AC5's push record. The push activity API is not used.

1. **Rulesets.** Three active repository rulesets are required. `init` creates them (§12.2 step 5):
   - **Loop branches:** targets `refs/heads/<branch_prefix>**/*`, with the rules *restrict creations*, *restrict updates*, *restrict deletions* and *block force pushes*. Its bypass list may contain only the coder app and the **Repository admin** role. Only the people who can bypass the rules can then push to the loop's branches.
   - **Base branch (I10):** targets the base branch, with *restrict updates*, *restrict deletions* and *block force pushes*. Its bypass list may contain only the loop app and the Repository admin role. So the coder app can neither push to the base nor merge a pull request into it, even though `contents: write` allows both. The loop app bypasses only this ruleset: the project's own rules for the base branch (required checks, pull requests) still apply to its merges. Humans who aren't owners can't merge either. That is a side effect of the rule, and FR-12 AC4 still handles a human merge if one happens.
   - **Tags (I10):** targets `refs/tags/**/*`, with *restrict creations*, *restrict updates* and *restrict deletions*, and only the Repository admin role (plus any release app the profile names) in the bypass list. This also stops the coder app from creating a release with a new tag.

   Ruleset ref patterns are matched as GitHub matches them: `*`, and a `**` not followed by `/`, match within one path segment, and `**/` matches zero or more whole segments (#329 D3, which corrects #71 D2). So a trailing `**` misses nested branches such as `<branch_prefix>plan/<key>`, and the loop-branch and tag rulesets end in `**/*` so that they cover every loop branch and tag (owner ruling 2026-12-13, #329 D1). A loop-branch or tag ruleset that still includes `refs/heads/<branch_prefix>**` or `refs/tags/**` and not the new pattern has drifted: `project validate` reports it as not in place, and `init` repairs it in place (PUT) without creating a duplicate (#329 D2).

   Other branches are not covered: the coder app can push to them, and the loop never adopts them without the owner's approval (§6.2, I14). `init` offers an optional fourth ruleset for them, `agent-loop: other branches`, which excludes `refs/heads/<branch_prefix>**/*` and the base branch. A ruleset covers other branches when it includes `~ALL` or `refs/heads/**/*` (#329 D4). `project validate` warns when no ruleset covers them (`ruleset_other_branches_missing`). An other-branches ruleset whose bypass list is hidden and not recorded (step 8) doesn't count as keeping the coder app off other branches, so the warning stays. Nor does one that still excludes `refs/heads/<branch_prefix>**` and not `refs/heads/<branch_prefix>**/*`, since that exclude keeps the coder app off `<branch_prefix>plan/<key>` (#329 D5). When another ruleset covers other branches but `agent-loop: other branches` still has the old exclude, `project validate` warns `ruleset_other_branches_stale` instead (hint: run `agent-loop init`), so the same drift isn't reported twice (#336 D1). Either way `init` repairs `agent-loop: other branches` in place (PUT), without a duplicate. Only the ruleset of that name is reported as stale and repaired: an owner's own ruleset with the old exclude is left alone, because `init` never edits the owner's rulesets (#24 D18).

   A loop-branch or tag ruleset doesn't fit when the loop app's `current_user_can_bypass` for it is `always`, `pull_requests_only` or `exempt`: all three count as the loop app bypassing it.
2. **Admins.** Every user with admin permission on the repository must be an owner account, so "Repository admin" bypass means owners only. On an organisation repository this includes the organisation's owners, who are admins of every repository. On a personal account's repository only the owner can be an admin, so `admin_not_owner` can't occur there (owner ruling 2026-12-13, #331 D1). `project validate` lists collaborators with admin permission (`GET /repos/{o}/{r}/collaborators?permission=admin&affiliation=all`), and fails on any that isn't an owner account.
3. **Before every implement, address and merge**, and in a project with `[environment]` before the further runs TECHNICAL-SPEC §8.3 names, `Trust` checks:
   - the pull request isn't from a fork (`head.repo` equals the base repository);
   - the change's branch is under `branch_prefix`. Otherwise every commit the owner hasn't approved is untrusted (`branch_outside_prefix`, §6.2, I14);
   - the three rulesets still exist, unchanged, and are active, and the admin list still holds only owner accounts (results are cached for one poll interval). A new admin who isn't an owner account makes every open change untrusted, like a ruleset change (I9);
   - every commit not reachable from the base tip arrived while the rulesets were active. In practice: the branch was created after the loop-branch ruleset's `created_at`, and the rulesets haven't changed since the last check;

   If any check fails, the change is untrusted. The report names the cause and the commits since the last trusted head.

   GitHub gives no push time, and a commit is never dated from commit data. So a commit's push lies in a window that ends at the first `Changes` read that saw it, the latest it can have happened, and starts just after the previous poll, the earliest it can have happened. The commit is dated at the window's start (work plan #16 D2). The previous poll is the last `Changes` call that read the feed to its end, whether or not it returned events; a call that stopped at a full page isn't one, since the head moves past that page were pushed before it (#360 D1, D2, which replace #16 D2's "last poll that returned no events"). The window has no margin: the 30 s margin #360 D1 added applied only to attributing a pusher, which product spec D47 replaced (#360 D3). Before the host has polled, the window starts at the window start of its first cursor, which the worker keeps across restarts, so a head already there at the first read after a restart is dated from that cursor. Only a host with no cursor at all (the project's first poll) dates a head already there at the earliest time, so it counts as pushed before every ruleset (`pushed_before_ruleset`) until its next push. This is deliberate (#340 D2). Until the host has read its change feed once, `Trust` returns `ErrTransient`, and the caller retries (#323 D5). The `TrustCheck` and `CheckMerge` activities log a warning `trust check found untrusted commits`, with `change`, `causes` and `commits`, whenever the report has a cause, before the owner's approvals apply (#398 D3).

   **3a. An item with no change yet** (TECHNICAL-SPEC §8.3): `CodeHost.TrustBranch(ctx, branch string, head Commit, since time.Time) (TrustReport, error)` makes the same checks for a branch and its head, except the fork check, and reports the same causes. The change feed lists no push to a branch without a change, so its commits have no push time from it. They all count as pushed at `since`, which is when the item was first claimed, read from its claim records in the tracker. A later claim doesn't move it, because the branch stays after a release and can hold commits from before that claim. So a ruleset that changed after the first claim makes them untrusted, until the owner approves them (step 4). One limit remains: commits that were on the branch before the item's first claim also count as pushed at that claim. The rule that dates every commit at `since` is tested in the GitHub adapter, not in the conformance suite, because the fake has no ruleset creation time (#518 D10).
4. **Owner approvals** (FR-13 AC6): when the owner resumes an item that was escalated for an untrusted change, the loop writes an `approved_commits` record with the commits the report named. Those commits are trusted from then on. A fork is never approved this way.
5. **Rulesets on private repositories** need a plan that supports them. If `GET /repos/{o}/{r}/rulesets` is refused, `project validate` fails and says why. No weaker fallback is used on GitHub.
6. **Who pushed (I11).** The review kind after a head move depends on whether the coder or an owner pushed it (FR-6 AC6, D16), and step 1 means no one else can. Product spec D47 (owner ruling 2026-12-15, #376) settles it by the item's state, so the code host's push list and the worker's run records are not read:
   - The owner never pushes to an item's branch while the item runs. To push, the owner first stops the item (escalation or pause), pushes, then resumes it.
   - A head that moved while the item was escalated or paused is an owner push (an `owner_push` review follows, which isn't counted). A head that moved at any other time is the coder's, including the worker's base merge. The one exception is a coder run (implement or address) still in flight under an owner's escalation or pause, whose push is the coder's. A review, a merge call or a dependency block in flight under the hold doesn't push, so a head that moved then is the owner's.
   - The change feed can list a push late, so when the owner resumes an item, by removing the marker or by the resume command, the worker reads the change's head first and tells the item about it before the resume. A push made before the resume is then the owner's however late the feed lists it. A head the item already knows is ignored when the feed lists it.
   - An owner push made while the item runs breaks the rule. The loop treats it as the coder's: the review after it is a counted `round`. The push is still checked by step 3, and the loop-branch ruleset still lets only the coder app and owner accounts push (step 1).
   - A push that reaches the branch from another item's coder run (the coder token can push to any loop branch) is not told apart from the item's own. The ruleset can't tell either, so this is accepted (D47).

7. **Deleting merged branches.** *Restrict deletions* on the loop branches may also stop GitHub's "automatically delete head branches" setting from deleting them (to verify, IQ4). Merged loop branches then stay until an owner deletes them. The loop never deletes branches (product spec §8 item 3).
8. **Bypass lists the loop app can't see.** The loop app's `administration: read` token can read a ruleset's rules but not its bypass list, and §9.1 gives it no more access. So the bypass lists are read with the owner's login: `init` (§12.2 step 8) and `agent-loop project validate --owner-login` read every ruleset with it, held in memory only (the `gh` CLI's token, or a device-flow login with `--oauth-client-id`), and only read from GitHub. They record each ruleset's ID, `updated_at` and bypass list in the projection (TECHNICAL-SPEC §10), never the token. Plain `project validate` and the server use that record:
   - `Trust` accepts a hidden bypass list only from the record, and only when the record has the ruleset's current `updated_at` and agrees with the loop app's own `current_user_can_bypass`. Otherwise the ruleset is unverified, and every commit on the change is untrusted with `ruleset_changed`, including commits pushed after the ruleset changed, until the owner reads the rulesets again. This is stricter than step 3 alone, which marks only the commits pushed before the change: with the list unverified, the rule vouches for no commit (FR-13 AC5). After a ruleset change the owner runs `project validate --owner-login` (or `init`) and then resumes the escalated items (getting-started guide, "Troubleshooting").
   - `project validate` fails with `ruleset_bypass_unverified` for a required ruleset whose bypass list is hidden and not recorded, with the fix `agent-loop project validate --owner-login`. For the base ruleset, whether the loop app is on its bypass list (`ruleset_bypass_missing`) is read from the loop app's own `current_user_can_bypass` when the list is hidden; the coder app's checks need the record.
   - `--oauth-client-id` without `--owner-login` is a usage error (exit 2), so the owner never thinks the rulesets were recorded when they weren't.

The commit's verified author isn't used on GitHub, because agent commits made with local git aren't signed. FR-13 AC5's pusher-record and verified-author fallbacks are for code hosts with no push rule (D40).

## 10. Jira notes (later adapter)

These notes show the ports don't assume GitHub. They are not a design for the Jira adapter.

| Concern | Jira mapping |
|---|---|
| Item | Issue key (`PROJ-42`) |
| Markers | `ready` and `in_progress` as workflow statuses (for example *Selected for Development* and *In Progress*). The others as labels. Set per marker in `[markers]` |
| Claim | Transition plus a compare on the issue's `updated` timestamp. Assigning a technical user is possible (`Assign = true`) |
| Dependencies | Issue links of type "is blocked by". Done means the resolution is in the profile's done set (default `Done`) |
| Changes | JQL `project = X AND updated >= <cursor>` and the changelog for each issue (gives the actor for every field change) |
| Owner check | Atlassian `accountId` in `owners` |
| Records | Same markers, inside a hidden panel or a comment property instead of an HTML comment |
| Change link | Open: TECHNICAL-SPEC Q6. The branch name `agent/PROJ-42` works for the code host side in any case |

## 11. Conformance suite

Every `WorkTracker` and `CodeHost` adapter must pass `conformance/` (TECHNICAL-SPEC T16). The suite drives the adapter against a sandbox project and checks:

| # | Behaviour |
|---|---|
| C1 | Every write method called twice with the same key leaves one result (NFR-2 AC1) |
| C2 | `Claim` returns `ErrConflict` when a human changed the item after it was read |
| C3 | `FindRecords` and `ReviewRecords` ignore records whose author isn't the allowed identity, even with a valid marker |
| C4 | `Changes` reports each label change with the right actor, and a change made by a non-owner human is reported as such |
| C5 | Closed-as-done and closed-not-done are told apart for items and dependencies |
| C6 | Manual comments: human resolve clears, identity resolve doesn't, unresolve blocks again, and dismissal works the same way |
| C7 | `Merge` with an old pinned commit returns `HeadMoved` and doesn't merge, also while the change isn't mergeable at its new head (#434 D3) |
| C8 | `ContainsBase` is false after the base moves and true after the base is merged into the branch |
| C9 | `Gates` reports `Pending`, `Missing`, `Pass` and `Fail` correctly for the head commit only |
| C10 | `Trust` names the head it checked, also after a push and in a report with no cause. It reports a fork, a removed or changed ruleset, a new admin who isn't an owner, a branch outside the prefix, and a push by an account outside the bypass list (on GitHub: the push is refused). `TrustBranch` names the commit it was given, and reports the same for a branch with no change, except the fork (§9.8 step 3a) |
| C11 | Text fields from humans come back only as `UntrustedText` |
| C12 | `Changes` from a cursor never skips an event when the feed has more events than one page. The tracker's `Changes` from a cursor it can't read returns `ErrCursorLost`, a kind of `ErrConflict` (#550). The case can't check a cursor that fell out of the feed, because no driver can age a real event out of it (#550 D7) |
| C13 | With the coder handler token: a push to the base branch, a merge of a pull request, and creating a tag are all refused (I10) |
| C14 | On a base branch that requires one approval, the reviewer app's `APPROVE` review lets the loop app merge (FR-4 AC7, IQ4) |
| C15 | Every head move is a `HeadMoved` naming its commit once, whoever pushed it: a push during the item's coder run, the worker's base merge and an owner push (I11, D47) |
| C16 | Manual comments (D43): a human's reply in a reviewer finding thread blocks, and still blocks after the worker resolves that thread for its finding. An empty `CHANGES_REQUESTED` review blocks, has `Kind` `EmptyChangesRequested`, and is cleared only by a human dismissal |
| C17 | An actor added to a required ruleset's bypass list (driver action `add_bypass`) makes the change's earlier commits, and a commit pushed after the change, untrusted with `ruleset_changed`. It runs for each of the three rulesets (§9.8 steps 3 and 8). The added actor is an app installed on the repository and not on that ruleset's list (#331 D2) |
| C18 | `ResolveFinding` resolves the finding's thread as the loop identity: `Changes` reports one `ThreadResolved` whose actor is the loop. The loop resolves by design (product D45, D46); the reviewer app has `contents: write` (§9.1), so GitHub no longer refuses its resolve, and the suite doesn't assert that it does. In C6, an identity whose resolve the code host refuses counts as not clearing |
| C19 | `PlanAt` on a plan changed by two merged changes returns the later change's commit, that change, and its merger by ID, with the plan's files at that commit. A later merged change outside the plan and an open change to the plan don't move it. A plan that no commit changed is `ErrNotFound`. A `dir` that names a file, is empty or has a `..` segment is `ErrConflict` (FR-17 AC8, FR-13 AC7) |
| C20 | `OpenChange` with a `proposal` record on a plan branch, called twice with the same key, opens one proposal. `Change` reports its plan key, and no plan key on other changes. A proposal off a plan branch, or one with an item, is `ErrConflict` |
| C21 | `CreateItem` with a `task` or a `plan` record, repeated with the same key and `Since` right after the write, returns the first item. Another key creates a new item (FR-17 AC3) |
| C22 | `Proposals` lists a proposal the coder opened on a plan branch, still after it is closed without merging, with its plan key. `OpenProposals` lists it only while it is open. A change linked to an item, and a change a human opened on a plan branch with no `proposal` record, are not listed |
| C23 | `CommentOnChange` called twice with the same key leaves one comment on the change, authored by the loop identity and carrying the record. Another key adds a second comment. An unknown change is `ErrNotFound` |
| C24 | `FindItem` returns the item a `CreateItem` with the same record type and key made, from a `since` before the write, and `ErrNotFound` for another key, and for a `since` after the write. It creates nothing |
| C25 | `Gates` on a failing gate reports its `Conclusion`, `URL`, `BuildSystem` and `RunRef` as §8.3 and §9.7 say, and `Gates` with the base tip commit reports that commit's results, not the head's (TECHNICAL-SPEC §8.4) |
| C26 | `ReviewRecords` links each finding that has a thread to that thread on the code host, not to the change and not by its thread ID. A finding with no thread has no link (§6.6, FR-8 AC1) |
| C27 | `Conflicts` on a change whose head and base branch changed the same file differently is `Yes`. It is `No` when the base only moved in another file, and after the base is merged into the branch. For a commit that isn't the change's head it is `Unknown` (TECHNICAL-SPEC §8.4 rule 5) |
| C28 | A gate whose job never started is `NotStarted`, not `Fail`, with a link and a `RerunRef`. Two `RerunGate` calls with that `RerunRef` run it again once, and the gate then reads `Pending`. If it never starts again, the `RerunRef` is another one. A job whose run was cancelled is `NotStarted` with no `RerunRef`. After a push, `RerunGate` for the old head's job is `ErrHeadMoved` and runs nothing (§8.3, §9.7). A real code host can't be made to script this, so there the case records that and checks nothing |
| C29 | `Claimed` lists the open items with the `in_progress` marker: one the loop claimed and one a person labelled. An item without the marker and a closed item with it are not listed (TECHNICAL-SPEC §6.2 step 3) |
| C30 | `LastChange` is nil for an item with no change. It returns an open change, the same change after it is closed without merging, with `ClosedAt`, and then the item's second change after it is merged, with `MergedBy` and `MergedAt` (§6.2) |

The `fake` adapter passes the same suite, so scenario tests against it mean the same as they would against GitHub.

C25 sets a failing gate with the driver method `SetGateStatus(c, name, state, targetURL)` and checks status-shaped results (`status:<context>`, the `target_url`, no run reference). A test driver can create commit statuses on GitHub, but not check runs, which need a GitHub App with `checks: write`. The check-run mapping (§9.7) is covered by the `githubtest` stub's unit test. In the fake adapter, `SetGate` keeps reporting no details and `SetGateResult` sets a full result for workflow tests (#484 D2, D3).

Against GitHub (live tier 2, TECHNICAL-SPEC §14):

- The adapter gets one token per identity, each with its worker scope from §9.1: the coder's `Coder, worker` token (it opens changes, and the driver pushes with it), the reviewer's `Reviewer, worker` token and the loop's token (#322 D1).
- Each case's host starts from the rulesets as the owner reads and records them (what `init` does), taken when the case's environment is built. Without that record no change can be trusted on GitHub, where the loop's token can't see bypass lists. A ruleset changed after that read, by the case or by anyone, makes the change untrusted, as C10 and C17 need (#340 D4).
- Each case starts with its host having read its change feed once, as the worker does when it starts, so a push the case makes is dated after that read (§9.8 step 3, #340 D1).
- GitHub's lists lag its writes by a few seconds. Only for a host that sets a settle time (`Env.Settle`), the suite allows for it; the fake and any host without lag keep the plain assertions. In C4 the item's own creation label (its type marker, set by the owner) isn't one of the case's changes, so a single leading event for it is dropped and the suite waits for the case's three (#323 D4); the suite also waits for the creation label's event before it adds the next label (#348 D1). C10 retries `Trust` while it returns `ErrTransient` because the host hasn't read its feed, at most 15 times (#323 D5). C15 reads the change feed again until the head move it waits for shows, at most 15 more times. The count it asserts is unchanged, and its last check, that another read reports nothing more, doesn't wait (#542 D6).
- C10's admin who isn't an owner can't exist on a personal account's repository, where only the owner can be an admin: the case records that and passes there without a skip, and runs as written on an organisation's repository. The gate's repositories stay on the personal account (owner ruling 2026-12-13, #331 D1).
- The driver's ruleset action `revert` undoes `change` and `add_bypass`. A case undoes every configuration change it makes through the driver (rulesets, required approvals, admin rights) in a test cleanup, and a failed undo fails the case, so a broken undo can't leave the sandbox changed for later cases (#330 D5).
- C17's added bypass actor is the reviewer app, which is installed and in none of the three rulesets, because GitHub refuses an app that isn't installed (#331 D2).
- The test driver retries GitHub's 422 "Reference update failed" on creating a ref up to 8 times, 250 ms apart and growing, since it follows the commit's creation by a moment; any other error is returned at once (#323 D3). The same 422 on creating a tag that outlasts its retries is the tags ruleset refusing the coder app, so C13 reads it as `ErrPermission`: GitHub gives no rule text for it (#339 D7).
- The driver's merges wait out GitHub's bare 405 as `Merge` does (§9.7, #339 D1). `Driver.Push` puts its new line first in the changed file, so that findings on line 1 still resolve after earlier cases merged that file into the base (#339 D9).
- The GitHub adapter's unit tests run the suite against an HTTP stub of GitHub (`githubtest`). It models GitHub's lags, such as the pull request's `head.sha` trailing a push (`SetPullLag`), and counts an approval only from an app whose installation has `contents: write`, as GitHub does (#339 D3, #343 D7). The GitHub-specific merge order behind C7 (405 before 409, a stale `head.sha`) is tested against that stub only, because the suite's driver is code-host-neutral (#434 D3).

## 12. Adoption

A project should go from nothing to its first change merged by agent-loop in **under 30 minutes**, without writing code (D39). This section defines the tooling that makes that possible. `docs/GETTING-STARTED.md` is the step-by-step guide for users.

### 12.1 Integration levels

| Level | The project | Writes | Typical effort |
|---|---|---|---|
| 0. Starter | Runs `agent-loop init` and picks the starter handlers (§12.4) | Nothing | Minutes |
| 1. Custom prompts | Keeps the starter handlers, and points them at its own prompt files or skills | Markdown prompts | An hour |
| 2. Custom handler | Writes its own handler program that meets §3–§5 | A program in any language | A day |
| 3. New tracker or code host | Writes a Go adapter for §8 that passes the conformance suite (§11) | Go code in agent-loop | Days. Rare, done once per system |

Every level uses the same contracts. Moving up a level never needs a change to the core.

### 12.2 `agent-loop init` (FR-1 AC5)

`init` runs on the owner's machine, in the project's repository. It acts with the **owner's own login** (on GitHub, a device-flow login or the `gh` CLI's token) only while it runs, and never stores that login. The loop never uses it (FR-13 AC1). Every step shows what it will change and asks first. `--yes` accepts every step, and `--check` only reports. Running it again skips what already exists, and repairs anything that drifted.

| Step | What it does (GitHub) |
|---|---|
| 1. Detect | Reads the git remote, the default branch and the owner's login. Checks that the owner has admin rights on the repository, and that the plan allows rulesets (§9.8 step 5). If either is missing, it stops and says why. It also stops, before anything is created or written, when another registered project uses the repository, or one that an existing profile names, as tracker or code host. It compares without case and names that project (product spec FR-15 AC7, #665 D10). It says `the repository <repo> is already used by project <a> (<profile>), and two projects can't share one`. A second checkout of a project's repository, or the same one under another `--name`, is another project; for the same checkout it adds `: to set that project up again, run init with --name <a>` (#670 D1, D7). When the first checkout's profile is gone, for example because the checkout was moved, it can't be read and isn't compared. `init` then stops because the name is registered for the old path, and says to pass `--name` (#670 D7) |
| 2. Identities | Creates the three GitHub Apps (`<project>-coder`, `-reviewer`, `-loop`) through GitHub's App Manifest flow, with exactly the permissions in §9.1. Each app needs one browser confirmation. It installs each app on the repository only, and stores each private key in the `SecretStore` (TECHNICAL-SPEC T12). Existing apps can be named instead. On macOS it then checks that the Keychain items trust the running build (TECHNICAL-SPEC §7.2). `--check` counts stale items as drift and stops after this step (exit 1), because the later steps read the items and macOS would ask for each. `init` asks once ("Re-trust them?"), then reads each item (macOS asks once per item) and rewrites it for the running binary; a failed or denied re-trust is a warning and counts as a failed step. An ad-hoc signed build gets a warning that names `agent-loop sign`, not drift. A locked keychain can't be checked: both note it and go on, and macOS asks the owner to unlock it when a later step reads the items |
| 3. Profile | Writes `.agent-loop.toml` with the defaults: tracker and code host `github`, the base branch, `owners = [{ login, id }]` for the owner's account (I13), the default markers and limits, and the stages (step 6). It asks only about values that have no safe default. It registers the project in the deployment config (TECHNICAL-SPEC §13), so the server loads it when it starts, or at step 9. A running worker waits for the server to load it first, so the owner can still change the profile in the steps below (TECHNICAL-SPEC §6.4, #665 D16). When it writes a new profile and the repository has a label `status:ready` (matched case-insensitively) but none named `ready`, it offers to map the ready marker to `status:ready`. `--yes` takes the offer, `--check` doesn't ask, and declining keeps `ready`. No other label is detected or mapped. An existing profile is kept as it is |
| 4. Labels | Creates the labels in the profile's marker mapping (product spec §5.1) that don't exist yet. Existing labels are left unchanged |
| 5. Push rules | Creates or repairs the three rulesets in §9.8 step 1: loop branches, base branch and tags. Offers the optional ruleset for other branches. On the base branch it also offers "require branches to be up to date" when there are required checks, and otherwise a separate ruleset that requires the profile's `gates` (§9.7, #612 D1). If the owner accepted changes to the three rulesets, it reads the checks again before that offer, also when one of the changes failed, because a repair can take required checks out of the base ruleset (#612 D5). Reports base-branch rules the loop can't meet (§9.7). Missing required checks aren't one of those: step 8 shows that warning (#542 D4). Warns about any admin who isn't an owner account (§9.8 step 2), and offers to add them to `owners` |
| 6. Handlers | Asks for each stage: the starter handler (§12.4), or a command. For every stage it writes, also one whose command the owner typed, it writes `contract = "1.2"`, the latest version, which the starter handler reports (§12.4, "Contract versions") (owner decision 2026-12-27, #653). After a typed command whose program isn't `agent-loop-claude` (by its file name, so a path to it counts as it), it prints the stage and the version it declares and says to lower it in the profile if the handler was written for an older one (#657 D2). It keeps an existing profile's stages as they are (#489 D1). For the starter it checks that the `claude` CLI is installed and logged in. Then, for each distinct handler program, it runs the setup hook (§3.5): `<program> init --check` reports "ready" (exit 0) or "no setup" (exit 64); any other exit shows the check's output, and `init` asks before running `<program> init` (`--yes` accepts). `--check` runs only the check form and counts a needed setup as drift. A hook that can't start, fails or runs past its time limit is reported as a failed step (drift with `--check`), and `init` goes on |
| 7. Gates | Shows the required checks it found on the base branch (§9.7). If there are none, it warns that merges would wait only on review, and offers to name checks in `gates`. When the profile lists `gates`, it warns instead that GitHub doesn't hold merges to any check, and names the gates the loop waits for. Step 8 warns where the required checks and `gates` differ (§9.7) |
| 8. Validate | Runs `agent-loop project validate --owner-login` with the owner's login, which also records the rulesets' bypass lists (§9.8 step 8), and shows every problem with a fix |
| 9. Next steps | When step 8 found no error and a server answers, asks that server to load the project, as `agent-loop project reload` does (TECHNICAL-SPEC §11, 0.7.0 plan D8), so nothing needs a restart. This comes last because the labels and push rules must exist before the first poll. Like every step it asks first (#665 D9): the change is `have the running server load project <project>, with no restart`, and the question `Load it?`. Then it prints what `project reload` prints. If the owner declines, it prints `to load it later: agent-loop project reload <project>`, and that counts as a skipped step, so `init` exits 1 as after any other (#669 D3). If step 8 found an error, it doesn't ask, and prints `fix the problems above, then have the running server load it: agent-loop project reload <project>` (#669 D2). If the server refuses, fails or takes longer than 2 minutes, `init` prints the server's problems, `error: the running server didn't load <project>: <error>` and the command to load it later, and counts a failed step (exit 1); what the earlier steps did stays (#665 D21). When no server answers, it prints how to start one. `--check` never calls the server. Then it prints how to label a first item `ready` and watch `agent-loop board` |

`init` never creates or changes issues or pull requests, and never pushes to the repository. It doesn't commit the profile either: the owner reviews and commits `.agent-loop.toml` like any other change.

A tracker or code-host adapter provides its own `init` steps through an optional `Initializer` interface next to `Validate`. The steps above are the GitHub adapter's. A Jira adapter adds its own (for example, mapping markers to workflow statuses).

### 12.3 `agent-loop run --dry-run` (FR-1 AC6)

Runs one supervisor pass (TECHNICAL-SPEC §6.2) with **write-recording adapters**: every read goes to the real tracker, and every write is recorded instead of sent. No handler starts. The output lists:

- each candidate in pick order, marked "would pick" or with the FR-2 AC1 rule that excludes it (for example "has human assignee" or "dependency #17 not done");
- the WIP, daily-limit and pause state that limits picking;
- for each claimed item, its state and the next action, with the rule from TECHNICAL-SPEC §8 that chose it;
- each claimed item that has no run, which the pass would take up again (TECHNICAL-SPEC §6.2, "Missing runs"), also one that was closed or lost `in-progress` and is still on the server's board; without a running server, every open claimed item with the label, since only the server knows which ones run and has the board;
- the tracker writes the pass would have made.

It needs only the loop identity's read access, and is safe to run at any time, including while the loop is running.

### 12.4 Starter handlers (D38)

Official starter handlers live in agent-loop's repository under `handlers/`, apart from the core (D34): no core package imports them, and they import only `contract/` (TECHNICAL-SPEC §3.1). They moved there from the `mayusuk/agent-loop-handlers` repository, now archived (PRODUCT-SPEC D38). They are one program, `agent-loop-claude`, with one subcommand per stage:

```toml
[stages.implement]
command  = ["agent-loop-claude", "implement"]
contract = "1.2"

[stages.review]
command  = ["agent-loop-claude", "review"]
contract = "1.2"

[stages.address]
command  = ["agent-loop-claude", "address"]
contract = "1.2"

[stages.mint]
command  = ["agent-loop-claude", "mint"]
contract = "1.2"
```

The handlers' README shows this profile with the same defaults block on every stage, mint included (`capabilities = ["agent"]`, `runner = "local"`, `time_limit = "2h"`), and `TestI12_4_ReadmeProfileHasMint` checks that its `[stages.mint]` has command `["agent-loop-claude", "mint"]` and contract `"1.2"` (#431 D1). Every stage declares 1.2, so a new project gets gate fixes (#487 D5), and environment fixes once it has `[environment]` (#519 D6).

- **Contract versions** (#483 D5, #487 D5): the starter handlers have their own contract version, `run.Version`, apart from the core's `contract.Version`. They use it for `agent-loop-claude version`. The results they write, and a result that `ValidateResult` replaced, name the worker's `AGENT_LOOP_CONTRACT` version when that is a lower 1.x than `run.Version`, and `run.Version` otherwise, because a worker rejects a result for a later minor than its own (§2) (#519 D1). So raising the core's version never makes the handler claim a version before it handles it. `agent-loop-claude` 0.4.0 and 0.5.0 report contract 1.1 only (`version --json` prints `"contracts":["1.1"]`), and later releases 1.2 only. It still runs any 1.x input, and stages declared `1.0` keep working, because the worker checks only the major.
- **Agent flags** (from 0.5.0, #479): everything after `--` in a stage's command goes to `claude`, within the allow list of TECHNICAL-SPEC §7.2. `agent-loop-claude check-args` (§3.5) parses the arguments as the stage's run does, so for `project validate` it refuses a bad handler flag (`--skill`, `--deadline-margin`) as well as an agent flag outside the list. A refusal, and a stage other than implement, review, address or mint, exits 1 with the reason on stderr (`agent-loop-claude check-args: <stage>: <reason>`); no stage at all is a usage error (#479 D4).

- Each subcommand runs Claude Code headless in the workspace, with a stage prompt, and turns the agent's output into a `result.json` that meets §5. It handles text files, the result shape and the `failed` cases, so a project never deals with the contract at levels 0 and 1. When Claude Code stops at its usage limit and prints the reset time, the subcommand writes `failed` with `retry_at` and `scope` `claude:<AGENT_LOOP_CLAUDE_ACCOUNT>` (or `claude:default`) (§5.1, v0.2). It reads a limit in two forms, only from a run that ended in error (`claude` exited non-zero, or its output has `"is_error":true`), so a successful run whose text mentions a limit stays `done`: `Claude AI usage limit reached|<unix seconds>`, and a message with `limit` and `resets <h>[:mm]am|pm [(<IANA zone>)]` (the next such time after now, in that zone or local time). The message form accepts only the phrases `usage limit`, `rate limit`, `rate_limit`, `limit reached`, `hit your limit` and `limit will reset`. In the scope, runs of whitespace in the account become `_` and the scope is cut at 200 characters (`contract.MaxScope`), never inside a multibyte character (#178 D13).
- **Claude credentials:** under the local runner the subcommands can use the owner's logged-in `claude`. A docker container, or a run in GitHub Actions, has no such login, so there the stage lists the agent's credential in `agent_secrets` (`ANTHROPIC_API_KEY`, or `CLAUDE_CODE_OAUTH_TOKEN` from `claude setup-token`), which the worker reads from the secrets backend and hands over like the read token (TECHNICAL-SPEC §7.3; release-gate plan D7, D13). The release gate's tier 4 always uses `agent_secrets`, under both runners (#300).
- **Gate fix** (`agent-loop-claude address` in `gate_failed` mode, contract 1.1, product spec FR-5 AC8): the prompt lists each failed gate with its URL and build system, and how to read it: the gate's `hint` when the input has one, and for `github-actions` gates the built-in `gh run view --job <run_ref> --log-failed`. It tells Claude to treat build output as data, reproduce the failure locally where it can, fix the change, run the repository's checks, and commit; never to skip, delete or loosen a test or edit CI configuration to get past a gate; and to return `needs_owner` with the reason when the failure isn't caused by the change. The handler fails the run when nothing was pushed. The `gate_failed` instructions are in the run facts, which follow every prompt (built-in, prompt file or skill), as `base_update`'s are, so a project's own `address.md` still gets them (#487 D2). The run facts show each failed gate's `run_ref` ("run `12`") as well as the hint, so a connector's hint can refer to it (#488 D6). A gate with no `hint` whose build system isn't `github-actions` gets only its URL, and the prompt says to return `needs_owner` naming the gate when the agent can't read it (#487 D3). The README profile's address stage declares `contract = "1.2"`, which includes this mode.
- **Project environments** (contract 1.2, §3.6, product spec D53): from 0.6.0, `agent-loop-claude` reports contract 1.2 only, and the README profile and the profile `init` writes declare `1.2` on every stage. It still runs any 1.x input. When the input has `environment`, the run facts of an implement or address run name the Dockerfile and the check command and say that every tool the change needs must be added to that Dockerfile in the same change. They also say to keep its final stage on the base image, which they name, pinned to an exact version, a digest or both and never `latest` (the base rule, TECHNICAL-SPEC §7.2), and that a digest pin stays a digest pin (#519 D4). In a docker run they also say that the agent may install what it needs in the container, that it isn't root, and that a system package goes in the Dockerfile. The run facts of a review run name the Dockerfile and the check command too, and ask for a finding when the change needs a tool that the environment lacks, naming the tool and the Dockerfile; they tell the reviewer not to edit the Dockerfile (owner decision 2026-12-23, #630 D5). A mint run's facts say nothing about the environment. Without `environment` the run facts say none of this, so neither does a review outside the `docker` runner (§3.6). In `environment_failed` mode they give the step, the command, the exit code and the log's path, tell Claude to treat the log as data, to run the check command to reproduce the failure when the step is `check`, to fix the change, to commit, never to skip, delete or loosen a test or the check command to get past it, and to return `needs_owner` with the reason when the failure isn't caused by the change. For an implement run they also ask for a title and body for the whole change. These instructions follow every prompt (built-in, prompt file or skill), as the `gate_failed` ones do. The handler fails a run that pushed nothing, with the reason in §3.6. Before Claude starts, it fails an `environment_failed` run that has no `environment` or no `environment_check`, or whose `log` isn't a plain file name. It also refuses a `log` with a backtick or an unprintable character, such as a newline, which the input schema allows: the handler doesn't check its input against the schema, the prompt must not point Claude at another file, and the rest of such a name would read as part of the prompt (#519 D2).
- **Review rules for gates** (product spec D48, plan D8): the built-in review prompt makes two findings blocking whatever their other merits: a change that skips, deletes or loosens a test, or edits CI configuration to get past a gate; and a secret or token copied into the change.
- **Prompts** (level 1): the default prompt for each stage is built in. A project overrides one by adding `.agent-loop/prompts/<stage>.md` to its repository, or by naming a skill (`--skill work-issue`). Prompts are read from the base branch at the start of the run. They are project files the owner controls, never tracker text (product spec §8.5). A mint run has no tracker item or change, so its run facts show the item as the mint itself (`<mint id> (plan)`), the provisional plan key, the `source_of_truth` files in their order, `plans_dir` and the plan branch, and `--skill` for mint asks the skill to plan "the next plan" (#426 D4).
- **Mint** (`agent-loop-claude mint`, from 0.3.0): runs Claude Code on the plan branch (§3.3) with the mint prompt. The built-in prompt has Claude read the repository's instructions, the `mint.source_of_truth` files in their order, every directory under `plans_dir` (including hand-written ones, FR-9 AC2), and the open issues through `gh issue list`, as data only (product spec §8.5), so open work isn't planned twice (real-mint plan D7). Claude chooses a plan key, writes `<plans_dir><key>/plan.md`, `tasks.yaml` and `tasks/<task>.md`, commits only under `<plans_dir><key>/`, and returns a draft: `done`, `complete` or `needs_owner`. The `done` draft keeps the proposal body inline, as the other stages' drafts do, and the handler writes it to `proposal-body.md` in `AGENT_LOOP_OUT`; a draft that names a path, or any field inside `complete`, is `failed` as an unknown field (`handlers/docs/agent-draft.md`, #426 D1, D2). Before it pushes, the handler checks what the worker checks (§5.2 mint): the key matches `[a-z0-9-]{1,64}`, `<plans_dir><key>/` doesn't exist at the base tip, the branch changes nothing outside it, `plan.md` is a regular file, and `tasks.yaml` passes the task-list rules (§7) (real-mint plan D5). The proposal title must be one non-blank line, like implement's change title (#426 D3). Task types are checked against `feature` and `bug`, because the mint input carries no profile types; the worker checks again with the profile's types (real-mint plan D1). External `depends_on` refs (`#17`) aren't checked, because the handler has no tracker access; the worker checks them (real-mint plan D2). A bad key, a plan directory that already exists at the base tip, a change outside the plan directory, a HEAD that doesn't build on the workspace head, or no commit since the base tip is `failed` at once, with nothing pushed. Only plan-file problems (`plan.md` missing or not a regular file, `tasks.yaml` missing, not a regular file or over 1 MiB, or failing the task-list rules, each worded as the worker words it) get a fix pass: the handler runs Claude once more in the same workspace with the list of problems, then checks again. If the plan is still invalid, it returns `failed` with the first problem and pushes nothing (real-mint plan D4). On success it pushes the plan branch and returns `done` with `plan_key`, `head` and the proposal. `complete` means nothing is left to plan, and is valid only when the plan branch has no new commits; a `complete` draft with commits is `failed` (real-mint plan D6, FR-9 AC5). The details:
  - The base tip is `refs/remotes/origin/<repo.base_branch>` in the workspace, read before Claude runs: the same ref the worker records after `Prepare`, because the input carries no base tip for mint. A workspace without that ref, or whose head doesn't build on it, is `failed` before Claude runs. The workspace head is the base tip only on a new plan branch: a rerun's branch may hold an interrupted run's pushes (§4.1) (#427 D1).
  - New commits are counted from the base tip, not from the workspace head, as the worker counts them. So a rerun whose interrupted run already pushed the plan may return `done` with no new commit, and a `complete` on a branch that already holds commits is `failed` (#427 D2). A HEAD that doesn't build on the workspace head is refused, as implement refuses it, because the push is never forced (#427 D3).
  - `plans_dir` is read as the worker reads it (§5.2 mint) (#427 D4).
  - The checks read the plan directory from the committed tree at HEAD, not the working tree, so an untracked or uncommitted file never makes a plan pass, because the worker checks the pushed commit (#428 D1).
  - The fix pass's prompt is the same stage prompt with a "Fix the plan" section that lists every problem, after the stage part (built-in, override or `--skill`) and before the rules (#428 D3). The fix run's draft replaces the first one. If it is not `done` (`blocked`, `needs_owner`, `failed` or a provider limit), it is the result as it is, and a `complete` after commits is `failed` (real-mint plan D6). The pre-push checks run again on the fix run's HEAD, and a failure is final (#428 D4).
  - The result's `usage` is the sum of both runs: cost and tokens added, with the currency of the first run that reports one; a field one run leaves out counts as 0 for that run (§5.1, #428 D5).
  - When the plan is still invalid, the `failed` reason is the first problem, as `<plan dir>tasks.yaml: <problem>` or the `plan.md` or `tasks.yaml` file problem, followed by `; nothing was pushed` (#428 D6).
- The starter handlers follow the contract's major version. A release of `agent-loop-claude` names the contract versions it supports, and `project validate` checks it like any other handler (§2). Between releases, `handlers/CHANGELOG.md` starts with an `Unreleased` section that names the versions the source supports, and the handlers' README also says which version the last release speaks (#519 D3).
- The first adopter's skills (`work-issue`, `review-pr`, `address-pr`, `plan-work`) run through the starter handlers with `--skill` (owner decision N12, 2026-11-15). Each skill gets a result-only mode, which writes its result for the starter handler to turn into `result.json` and never posts to GitHub itself (I1, I2). `plan-work` in that mode creates no issues (FR-9 AC3).

## 13. Profile reference (contract-relevant keys)

| Key | Type | Default | Used by |
|---|---|---|---|
| `tracker.adapter`, `code_host.adapter` | string | `github` | §8 |
| `branch_prefix` | string | `agent/` | §3.3, §9.8 |
| `plans_dir` | string | `plans/` | §7 |
| `markers.<marker>` | `{label}` or `{status}` | labels with the §5.1 names | §9.2, §10 |
| `identities.coder`, `.reviewer`, `.loop` | secret reference | required | §9.1 |
| `identities.owners` | list of `{ login, id }`. `id` is the stable account ID and is what counts. `login` is for people reading the file, and `validate` warns when it no longer matches the ID | required | §9.8, FR-13, I13 |
| `stages.<stage>.command` | list of strings | required for each stage used | §3.1 |
| `stages.<stage>.contract` | `MAJOR.MINOR` | required | §2 |
| `stages.<stage>.capabilities`, `.runner`, `.time_limit`, `.attempts` | | `["agent"]`, `local`, `2h`, `2` | TECHNICAL-SPEC §6–§7 |
| `stages.<stage>.image` | container image reference (v0.2) of a pre-built image that extends the base image | with `runner = "docker"`: the project's environment, and required when there is no `[environment]`. Rejected for any other runner | TECHNICAL-SPEC T10, §7.2, §13 |
| `environment.dockerfile` | path in the repository | required in `[environment]`. The table itself is optional | §3.6, TECHNICAL-SPEC §7.2 |
| `environment.context` | directory in the repository | the directory that holds `environment.dockerfile` | §3.6, TECHNICAL-SPEC §7.2 |
| `environment.check` | non-empty list of strings | required in `[environment]` | §3.6, product spec FR-3 AC4 |
| `environment.max_fixes` | integer, 1 to 10 | `2` | product spec FR-3 AC6, TECHNICAL-SPEC §8.5 |
| `gates` | list of strings | the base branch's required checks | §9.7 |
| `manual_comment_bots` | list of bot logins | `[]` | §9.6 (I7) |
| `merge_method` | `squash` \| `merge` \| `rebase` | `squash` | §9.7 |
| `egress.allow`, `egress.replace` | list of domains, bool | the defaults in TECHNICAL-SPEC §7.2, `false` | TECHNICAL-SPEC §7.2 |
| `caches` | list of environment variable names | `[]`: the runner's default caches only | TECHNICAL-SPEC §7.2 (each named variable points into the run's temp directory) |
| `release_apps` | list of app IDs | `[]` | §9.8 step 1 (tag ruleset bypass) |
| `max_gate_fixes` | integer, 1 to 10 | `2` | product spec FR-6 AC11, TECHNICAL-SPEC §8.4 |
| `max_gate_reruns` | integer, 1 to 10 | `2` | product spec FR-6 AC11, TECHNICAL-SPEC §8.4 rule 4a |
| `connectors.<name>` | `{ build_systems, agent_secrets, egress, hint }` | none (the built-in `github-actions` connector needs no entry) | §4.2 (`hint`), TECHNICAL-SPEC §7.3, §13 |

The other profile keys (limits, rounds, intervals, follow-up policy, time zone, priority) are in TECHNICAL-SPEC §13.

## 14. Open questions

Resolved (2026-11-14, owner):

- **IQ1 Other review bots → yes (I7).** A profile can list bots in `manual_comment_bots`. Their comments count as manual comments (§9.6).
- **IQ2 Line-less findings → file-level threads plus a status table (I8).** A finding with a file but no line gets a resolvable file-level thread. Only findings with no file go in the review text, and their status is shown in every review's status table (§6.3).
- **IQ3 Ruleset changes → strict (I9).** A ruleset that was disabled and re-enabled counts as changed, and open items escalate until the owner resumes them (§9.8).

Still open:

- **IQ4 GitHub behaviours to verify on a sandbox repository before v0.1.** (a) Settled by the owner on #343: an approval by an app with `contents: read` does not count (probed 2026-12-13), so the reviewer app has `contents: write`. Still open: whether a review token narrowed to `contents: read` still counts once the installation has `contents: write`. Live C14 does not settle it (it approves with the `reviewer-worker` token, which has `contents: write`). To probe it, one time by hand on the sandbox repository, mint a reviewer installation token narrowed to `contents: read`, approve a pull request that requires one approval, and see whether the merge is allowed. If it is, narrow the reviewer, worker use to `contents: read`. (b) Whether *restrict deletions* stops "automatically delete head branches" (§9.8 step 7). (c) That *restrict updates* on the base branch refuses a pull-request merge by the coder app and allows one by the bypassing loop app with the other rulesets still enforced (C13). (d) That every edit to a ruleset, its bypass list included, moves its `updated_at`, which `ruleset_changed` and the bypass-list record (§9.8 step 8) rely on. Verified on the sandbox repository on 2026-11-25 (#118 D8) with the owner's token: adding a bypass actor, changing only its `bypass_mode`, and removing it each moved `updated_at`, and re-sending an unchanged bypass list did not. `updated_at` has millisecond precision (two edits 0.66 s apart got different values), so an edit in the same second as the previous one isn't hidden. The design stands. Still to verify: whether the loop app's token, which can't see `bypass_actors`, sees the same `updated_at`.

- **IQ5 Duplicate label events (#348 D1).** On GitHub, a label added right after an issue was created with a label can show up twice in the events feed (seen on the sandbox, 2026-12-13). The adapter reports what the feed says and doesn't drop duplicates. C4 avoids the race by waiting for the creation label's event. Whether `Changes` should drop such duplicates is not settled.
- **IQ6 A 409 from a ruleset timeout (#383 D1).** `Merge` maps every 409 to `HeadMoved` (§9.7), so a 409 for a ruleset check that timed out is retried from the top of the merge-failure order, not escalated. Only the conformance driver retries the timeout on its own. Whether §9.7 should keep "every 409 is `HeadMoved`", or the adapter should tell a ruleset timeout apart (and as what), is not settled.
- **IQ7 The permission for a check run's `steps` (#581 D16).** GitHub doesn't document which permission the GraphQL `steps` field needs (§9.7). It was read with the owner's token on public repositories only. If a private repository refuses it to the loop token, a job that never started stays `Fail` there.

Owner decisions from the 2026-11-15 review, all applied: X1 as product D40 (§9.8), R5 as D41 (§5.3, §9.1), X6 as D42 (§4.1), X8 as D43 (§9.6), N8 as D44 (§3.3, §6.2), N4a (§9.7), N12 (§12.4), and I10 to I16 confirmed. IQ4 to IQ7 are still open.
