# Work plan: Run the mint stage in the worker

**Issue:** [#157](https://github.com/mayusuk/agent-loop/issues/157) (feature)
**Branch:** `issue/157-run-the-mint-stage-in-the-worker`
**Base:** `origin/main @ f24eea0` (checked before branching)
**Status:** Done

## Summary

`RunStage` learns the mint stage: it runs the mint handler on `<branch_prefix>plan/mint-<n>` as the coder, checks the plan branch (remote head, paths, an unused plan key, `plan.md`, a valid `tasks.yaml`), opens the proposal as the coder with a `proposal` record and labels it `plan-proposal` as the loop identity. A new `NextMintID` activity works out `mint-<n>` from a new `CodeHost.Proposals` read (plan D6).

## Context

- Plan `2026-11-25-v0-2-minter-materialise-and-multiple.md`: Approach "Mint", T4, D6.
- INTEGRATION-SPEC §3.3 (mint worktree), §3.4 (coder push and read tokens), §4.2 (mint input), §5.2 mint (the worker's checks), §6.1 (`proposal` record), §7 (task list), §8.3 (`OpenChange` with a `proposal` record, `Change.Plan`), §11 (conformance).
- TECHNICAL-SPEC §7.2 (the coder's git identity in a run: the runner's `Author`), §7.3 (tokens per stage), §9 (idempotency keys).
- Already merged: T1 (`contract.MintInput`, `MintDone`, `tasklist.ValidateTasks`), T2 (`core.PlanState.MintID`, `StageResult.Mint`, key format `<workflow id>#<mint id>:<verb>`, #155 D14), T3 (`PlanAt`, proposals through `OpenChange`, `Change.Plan`; #156 D8 leaves the `mint-<n>` count to this task).
- `internal/workflows/stage.go` runs implement, review and address; mint follows the same run (tokens, workspace, runner, revoke, validate, post).

## Approach

- **`CodeHost.Proposals(ctx) ([]Change, error)`**: every plan proposal on the code host, open, closed or merged (a change whose `Plan` is set). Written into INTEGRATION-SPEC §8.3, implemented in the fake (its changes) and GitHub (`GET /pulls?state=all`, filtered by plan branch and the coder's `proposal` record), with conformance case C22.
- **`Activities.NextMintID`**: `mint-<len(Proposals)+1>` (plan D6). `MintWorkflow` (T5) calls it once and passes the ID to `MintRequested`, so retries and crash reruns keep the same branch and keys.
- **`StageRequest.MintID`**: names the mint. For a mint, the run's keys are `<workflow id>#<mint id>:<verb>:...` (#155 D14) and the branch is `<prefix>plan/<mint id>`.
- **`RunStage` for mint**, in `stage.go` and a new `mint.go`:
  - adopt: a proposal already on the plan branch (from `Proposals`) is the result, after its label is set, and no handler runs;
  - workspace on the plan branch (from the base tip when the branch is new), coder read and push tokens, the coder signature, a coder run record;
  - input: `mint: {plan_key: <mint id>, source_of_truth, plans_dir}`;
  - `complete` → a complete result, nothing opened; `done` → `postMint`.
- **`postMint`**: remote head equals `done.head`; then, in the run's tree, the plan directory `<plans_dir><plan_key>` has no files at the base tip; every path changed from the base tip to the head is under it; `plan.md` is a file; `tasks.yaml` passes `ValidateTasks` with the profile's types and a tracker lookup for external refs. Any failure is `failed`. Then `OpenChange` as the coder with a `proposal` record and `SetLabel(plan_proposal)` (loop), both keyed.
- **`GitOps`** gains `ChangedPaths(d, base, head)` and `TreeFiles(d, commit, dir)`, implemented in `workspace.Git` with `git diff --name-only` and `git ls-tree`/`cat-file`.
- **`Config`** gains `PlansDir`, `SourceOfTruth` and `Types`, wired from the profile in `cmd/agent-loop/wire.go`.
- The fake records who set each label (`LabelledBy`), so tests can check that the loop identity labelled the proposal.

## Steps

- [x] `CodeHost.Proposals` in the spec, the port, the fake and GitHub, with conformance case C22 and the fake's `LabelledBy`.
- [x] `GitOps.ChangedPaths` and `TreeFiles` in `workspace.Git`, with tests against a real local repository.
- [x] The mint stage in `RunStage`, `NextMintID`, the config fields and their wiring, with tests using fake handlers.

## Acceptance criteria

- FR-9 AC3: a valid mint result opens exactly one proposal, labelled `plan-proposal`, and creates no work items. A retried activity finds the existing proposal.
- FR-9 AC7 and FR-18 AC3: a result whose branch touches a path outside `plans/<plan_key>/`, reuses an existing plan key, or has an invalid task list is `failed`.
- FR-9 AC5: `complete` opens nothing.
- FR-13 AC4: the proposal is opened by the coder and labelled by the loop identity, checked through the fake adapter's actor records.
- Tests use fake handler executables.

## Decisions

- **D1** [gap] INTEGRATION-SPEC §8.3, plan D6, #156 D8: counting the coder's `proposal` records needs a new `CodeHost` method, `Proposals(ctx) ([]Change, error)`, which returns every plan proposal (open, closed or merged) as `Change` values with `Plan` set. On GitHub it lists every pull request (`state=all`) and keeps those on a plan branch with the coder's `proposal` record. It lists them oldest first. Its conformance case is C22. This PR writes it into INTEGRATION-SPEC §8.3 and §11, and the count into §5.2. Why: no port method lists proposals, and T5 and T7 also need the open proposal (FR-9 AC1).
- **D2** [gap] Plan D6, INTEGRATION-SPEC §5.2: the mint ID is worked out once per mint, by a `NextMintID` activity that `MintWorkflow` calls before `MintRequested`, and the stage run gets it in `StageRequest.MintID`. Retries and crash reruns of the same mint keep its branch, its run's keys and so its proposal. Why: counting proposals inside the stage would give a rerun after the proposal opened a new ID and a second proposal.
- **D3** [conflict] INTEGRATION-SPEC §3.3, §5.2, plan D6, PRODUCT-SPEC §8 item 3 (review R3): counting proposals left a failed, escalated or complete mint's `mint-<n>` unused, so the next mint ran on the same branch and built on its stale commits. Deleting the stale branch would break §8 item 3 (the loop never deletes unmerged branches). Owner: skip used numbers (ruling on #193 R3, 2026-11-29). `NextMintID` gives *n* one more than the highest number among the coder's `proposal` records, open, closed or merged (from each proposal's `<branch_prefix>plan/mint-<n>` branch), and the remote's existing `<branch_prefix>plan/mint-*` branches, listed with a new worker git operation `GitOps.RemoteBranches` (`git ls-remote --heads`, filtered by prefix). So after a failed mint-3 leaves its branch, the next mint is mint-4 from the base tip. Gaps in the numbers are fine. The loop never deletes the stale branch; the owner may. Plan branches not named `mint-<n>` are ignored. No `CodeHost` port change, so no new conformance case: the branch listing is an internal git operation like `RemoteHead`. Plan D6 and INTEGRATION-SPEC §5.2 and §8.3 now say so.
- **D4** [gap] INTEGRATION-SPEC §4.1, `input.schema.json`: the input's `item` is required, but a mint has no item. A mint's input names the mint itself: `{ "ref": "<mint id>", "url": <repository URL>, "type": "plan" }`. Why: it meets the 1.0 schema without a contract change; the mint handler reads `mint`, not `item`.
- **D5** [gap] INTEGRATION-SPEC §5.2 mint: the checks run in the run's tree, after the remote head check: "no `plans/<plan_key>/` on the base branch" reads the base tip that `Prepare` fetched into the run's tree (`origin/<base>`, which a new plan branch starts from), read right after `Prepare` and recorded on the run before the handler runs, never a ref read after the handler ran, which it can move (review R2). Reading it before `Prepare` would fail a valid mint when the base moves in between, since the branch would start at a newer tip (review R6), and "changes nothing outside" is `git diff --name-only <base tip>...<head>` (from their merge base). A path counts as inside when it starts with `<plans_dir><plan_key>/`. The worker's git commands run with `GIT_NO_REPLACE_OBJECTS=1`, so a replace ref the handler wrote can't change what they read. Why: §5.2 doesn't say against which base commit.
- **D6** [gap] INTEGRATION-SPEC §5.2, §7: the plan directory is `<plans_dir><plan_key>` from the profile's `plans_dir` (default `plans/`), not a literal `plans/`. `plan.md` must be a regular file; `tasks.yaml` is checked with the profile's types, its task bodies from the same tree (a symlink is not a regular file), and external `depends_on` refs looked up in the tracker, a leading `#` dropped so `"#17"` looks up item `17` (`ErrNotFound` means missing; any other error makes the run a crash, so it is retried). A plan file over 1 MiB (`ports.MaxPlanFile`) is read only to its first 1 MiB plus one byte. Why: §5.2 says "a valid `tasks.yaml` (§7)" without the inputs `ValidateTasks` needs.
- **D7** [gap] INTEGRATION-SPEC §5.2 mint, §8.3: a mint whose plan branch already has a proposal (a rerun after the proposal opened) runs no handler: the proposal's label is set again and the result is `done` with that proposal and its plan key, as implement adopts an open change (FR-3 AC3). Why: "a retried activity finds the existing proposal" (FR-9 AC3) without a second handler run.
- **D8** [gap] INTEGRATION-SPEC §9.8 step 6 (I11): a mint run is recorded as a coder run with the mint ID in the item's place, so its coder push token is never live outside a recorded run. A push to an item's branch during a mint run is therefore `Unknown`. Why: §9.8 records runs by item, and a mint has none.
- **D9** [gap] TECHNICAL-SPEC §9: the mint's keys are `<workflow id>#<mint id>:open_proposal:<branch>` and `<workflow id>#<mint id>:label_proposal:<proposal>`. The proposal's title and body come from `done.proposal`, as text the worker doesn't read. Why: #155 D14 gives the key format, not the verbs.
- **D10** [gap] INTEGRATION-SPEC §5.2, plan D6 (review R7): a `<branch_prefix>plan/mint-<n>` branch or proposal whose *n* doesn't parse as an int, or is the int maximum so *n*+1 would overflow, is ignored by `NextMintID` like any other name that isn't `mint-<n>`. Why: anyone who can push a branch can create one, and counting it would give an ID that the mint stage rejects, blocking every later mint.

## Verification

Standard checks only. The workspace git methods are tested against local repositories; the stage against the fake adapter and fake handlers; `Proposals` through the conformance suite on the fake and the in-memory GitHub stand-in.

## Risks and open questions

- `Proposals` on GitHub lists every pull request in the repository, which grows over time. A mint is rare (one at a time per project), so the cost is acceptable for v0.2.

## Outcome

- `CodeHost.Proposals` (spec §8.3, fake, GitHub, conformance C22), `workspace.Git.ChangedPaths` and `TreeFiles`, and the mint stage in `RunStage` with `NextMintID`, `StageRequest.MintID` and the `PlansDir`, `SourceOfTruth` and `Types` config fields wired from the profile.
- The fake gains `Files` and `LabelledBy`, so tests read a commit's tree and who set a label.
- Deviation: the approach is as planned. `MintWorkflow` (T5) must call `NextMintID` once and pass the ID in `MintRequested` and `StageRequest.MintID` (D2).
- No follow-up issues filed.
- Review round 1 (#193): R2 fixed (the base tip comes from the code host before the handler runs; replace refs are ignored), R4 fixed (tests for a deleted or moved base file and a plan branch missing on the remote). R5 answered: the port has no branch-scoped proposal lookup, and a mint lists proposals once in `NextMintID` anyway. R3 waited for an owner ruling: deleting a stale `mint-<n>` branch breaks PRODUCT-SPEC §8 item 3 (the loop never deletes unmerged branches), and skipping used numbers changes plan D6.
- Review round 2 (#193): R3 fixed per the owner's ruling (skip used numbers, D3): `NextMintID` takes the highest number among proposals and remote `plan/mint-*` branches, with `GitOps.RemoteBranches`; plan D6 and INTEGRATION-SPEC §5.2, §8.3 updated.
- Review round 3 (#193): R6 fixed (the mint's base tip is read from the prepared tree after `Prepare` and before the handler runs, so a base push during preparation no longer fails a valid mint; D5 updated). R7 fixed (`NextMintID` ignores a `mint-<n>` whose *n*+1 would overflow, D10). No pushbacks.
