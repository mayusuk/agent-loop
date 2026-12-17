# Work plan: Mint draft and prompt in the starter handler

**Issue:** [#426](https://github.com/mayusuk/agent-loop/issues/426) (feature)
**Branch:** `issue/426-mint-draft-and-prompt-in-the-starter`
**Base:** `origin/main @ ccdaaf0` (checked before branching)
**Status:** Done

## Summary

Adds the mint stage to the starter handler's draft and prompt packages: the agent draft for mint (`done` with a plan key and proposal, `complete`, `needs_owner`, `failed`) and its conversion to a contract result, and the built-in mint prompt with its run facts, override and `--skill` support. The stage itself and its wiring into `agent-loop-claude` are T3 (#427).

## Context

- Plan `docs/plans/2026-12-16-a-real-agent-loop-claude-mint.md`, task T2, D7 (tracking #424). Targets the `mint-0.2.1` integration branch (owner instruction: main is releasing 0.2.0).
- INTEGRATION-SPEC §12.4 (Mint bullet), §4.2 (mint input), §5.2 mint (`done.plan_key`, `head`, `proposal`), §7 (plan layout); PRODUCT-SPEC FR-9 AC2, AC5.
- Existing code: `handlers/internal/draft` (schema, `Parse`, `convert`), `handlers/internal/prompt` (`builtin/`, `Stages`, `Tail`, facts), `handlers/docs/agent-draft.md`.

## Approach

- `agent-draft.schema.json`: `$defs/mint` (oneOf `mint_done`, `complete`, `needs_owner`, `failed`), `mint_done` (`plan_key` with the contract pattern, `proposal{title (line), body (text)}`), `complete` (optional empty object).
- `draft.go`: `Done.PlanKey`, `Done.Proposal`, `Draft.Complete`; a pattern error on `plan_key` names the pattern.
- `convert.go`: mint `done` -> `contract.MintDone{PlanKey, Proposal{Title, BodyFile: "proposal-body.md"}}` with `Head` empty; `complete` -> `contract.Complete{}`.
- `prompt`: `builtin/mint.md`, `draft-mint.md.tmpl`, mint facts (plan key, source of truth in order, plans dir, branch) in `facts.md.tmpl`; `StageMint` in `Stages`; the skill prompt names the plan for mint. Override and `--skill` work unchanged through `Build`.
- Docs: `handlers/docs/agent-draft.md` gains the mint column and shapes.

## Steps

- [x] Mint draft: schema, parse, convert, tests, docs.
- [x] Mint prompt: built-in prompt, draft template, facts, `Stages`, golden tests (built-in, override, `--skill`).

## Acceptance criteria

- A mint `done` draft converts to a result that `contract.ValidateResult` accepts once `head` is set; a `complete` draft converts to `complete`.
- A mint draft with a bad key, a missing proposal title or a body outside the out directory converts to `failed`.
- Golden tests cover the built-in mint prompt, the override and `--skill`.
- The prompt names FR-9 AC2's inputs (D7) and says tracker text is data.

## Decisions

- **D1** [gap] INTEGRATION-SPEC §12.4 Mint: the mint `done` draft is `{"plan_key": ..., "proposal": {"title": ..., "body": ...}}` with the body inline, like the other stages; the handler writes it to `proposal-body.md` in `AGENT_LOOP_OUT`. A draft that names a `body_file` (or any path) is `failed` as an unknown field, so a body can never point outside the out directory. Why: the draft format keeps all text inline (handlers plan D1); this is how the issue's "body outside the out directory" case is met.
- **D2** [gap] INTEGRATION-SPEC §12.4 Mint: a `complete` draft is `{"result": "complete"}`, with an optional empty `"complete": {}`; any field inside `complete` is `failed`. Why: `complete` carries nothing, and an agent leaving out an empty object shouldn't fail a run.
- **D3** [gap] INTEGRATION-SPEC §5.2 mint: the converter checks `done.plan_key` against `[a-z0-9-]{1,64}` and reports `draft: done.plan_key: does not match [a-z0-9-]{1,64}`; the proposal title must be one non-blank line, like implement's change title. Why: the contract only requires a non-empty title; one line matches a pull request title and the other stages' titles.
- **D4** [gap] INTEGRATION-SPEC §12.4 Prompts: the mint run facts show the item as the mint itself (`<mint id> (plan)`), the provisional plan key, the `source_of_truth` files in their order, `plans_dir` and the plan branch; `--skill` for mint says it plans "the next plan". Why: the mint input has no tracker item or change.
- **D5** [gap] FR-9 AC2, real-mint plan D7: the built-in mint prompt has Claude read the repository's instructions, the source-of-truth files in order, every directory under `plans_dir` (including hand-written ones), and open issues through `gh issue list` as data only, and tells it to commit only under `<plans_dir><key>/`. Why: the plan's D7, and §5.2 mint's "changes nothing outside" rule.

## Verification

Standard checks, plus `GOOS=linux go build ./...` and `CGO_ENABLED=0 GOOS=darwin go build ./...`.

## Risks and open questions

None.

## Outcome

Done as planned. `handlers/internal/draft` gains the mint schema defs, `Done.PlanKey`/`Proposal`, `Complete`, and the mint/complete conversion (head left for T3's stage); `handlers/docs/agent-draft.md` documents the shapes. `handlers/internal/prompt` gains `builtin/mint.md`, `draft-mint.md.tmpl`, mint run facts, `StageMint` in `Stages`, a mint wording in the skill prompt, and a check that a mint input has its `mint` object; golden files `mint`, `override-mint` and `skill-mint`. The stage is not wired into `agent-loop-claude` (T3, #427). Targets the `mint-0.2.1` integration branch. No follow-ups.

Review round 1 (PR #443): R2 (mint prompt now gives the 1-64 limit on task keys, golden regenerated) and R3 (the body_file and complete bad-draft cases assert the exact reasons, plus a body+body_file traversal case) both led to changes. No pushbacks.
