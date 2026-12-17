# Work plan: Specs: fold the release-gate design, setup and secrets follow-ups

**Issue:** [#464](https://github.com/mayusuk/agent-loop/issues/464) (feature)
**Branch:** `issue/464-specs-fold-the-release-gate-design`
**Base:** `origin/main @ 3a5c564` (checked before branching)
**Status:** Done

## Summary

Folds the decisions of spec follow-ups #277, #279, #281, #285, #287, #291, #295, #298, #301, #305, #313, #314, #318, #417, #422 and #440 (the release gate and `agent_secrets`) into the specs and the guides they name. Docs only.

## Context

TECHNICAL-SPEC §14 (live tiers, the gate's runs) and §15 (the release gate bullet) were written by #270 and kept current by later issues (#392, #405, #430), so many entries are already there. TECHNICAL-SPEC §14 names `docs/LIVE-SCENARIO.md` as the gate's setup guide; entries that cite the release-gate plan's tasks (T2, T3, T7) or LIVE-SCENARIO / RELEASING go there, since the plan is history. Later rulings replaced some entries: #392 (minor releases skip tier 3; the step 9 live clock replaces #277 D8), #405 (reset never force-pushes; replaces #277 D9 and #285 D14's force move), #300 (tier 4 uses `agent_secrets` under both runners; replaces the logged-in `claude` of #277 D7 for the gate), #430 (the real mint replaces #279 D3's step-10 exception), #276 D9 (environment secrets replace #277 D1's repository secrets). Each was checked against the code on `origin/main` before being written.

## Approach

Where each entry went (T = TECHNICAL-SPEC, I = INTEGRATION-SPEC, LS = docs/LIVE-SCENARIO.md, R = docs/RELEASING.md):

- **#277** D1 T §15 (two places, one program; secrets now environment secrets per #276 D9, written); D2 T §15 (covered); D3 T §14 (covered, in its #392 form); D4 T §14 last sentence (covered); D5 T §15 (covered); D6 T §14 conformance row (covered); D7 I §12.4 new "Claude credentials" bullet and T §15 (written; the gate's final form is #300); D8 replaced by #392, T §14 tier 3 row (covered); D9 replaced by #405, T §14 (covered); D10, D12 T §14 (covered); D11 T §15 (covered); D13 T §7.3 "Agent secrets" (covered).
- **#279** D1 T §15 bullet after "Release tags" (covered); D2 T §14 "Live tier 4" row (covered); D3 replaced by #430: no skip, the real mint runs (covered T §14); D4 T §7.3 (covered); D5 T §14 tier 2 row "C1 to C24" (covered).
- **#281** D1, D2, D4 LS §0 "The seed's issues" (written); D3 LS §0 "The seed" (written).
- **#285** D1, D2, D5, D12, D13 LS §0 "The seed" / "The clones" (written; D12 also covered in LS §0 first list); D3, D14 LS §0 "Protection" (written; D14's force move replaced by #405, covered in LS "Run it"); D4 LS §0 setup list (covered); D6 LS §0 "What reset clears" (written); D7 LS "Secrets" table (covered); D8 LS "The apps" (written); D9 LS "Secrets" paragraph after the table (covered); D10, D15, D16, D17 LS §0 "Refusals" (written; D10 partly covered in LS "Run it"); D11 LS "Run it" reset paragraph (covered).
- **#287** D1, D2 T §13 `agent_secrets` row (covered); D3, D9 T §11 `secrets set` row (written); D4 T §13 row (`agent_secret_unreadable` written); D5, D7, D8 T §7.3 (written); D6 T §7.3 reserved-variable sentence (covered).
- **#291** D1, D4, D5, D7, D8 T §15 "The check" (written; D5's description is now per-tier per #392, covered); D2, D6 T §15 "The waiver line" (written); D3 T §15 "Posting" (written; also R step 2).
- **#295** D1, D7, D8 T §14 "Partial runs and the merge" (written); D2, D6 LS "Run it in GitHub Actions" (written); D3 LS and R (covered: order, one run at a time; tier 4 is now three jobs, #430); D4, D5 LS "Run it in GitHub Actions" (covered); D9 LS and R (covered) and T §15 (written).
- **#298** D1 LS §0 short way (covered) and T §15 (written); D2, D5, D7 LS §0 short way (written); D3 LS "The apps" (written); D4, D6 R "One-time setup" (written; D6 also LS).
- **#301** D1 internal structure of `CheckSecrets` / `AgentCredentials`; the behaviour (token first, else key; preflight needs one) is covered in T §7.3 and T §14 tier 4 row. D2 LS "Run it in GitHub Actions" (covered). D3 LS §0 short way (written). D4 LS "Secrets" paragraph (covered: the preflight names both).
- **#305** D1 LS "The HUMAN and BOT accounts" (covered).
- **#313** D1, D2 T §14 "The gate's own runs" (written).
- **#314** D1, D2, D3 LS §0 "The clones" (written). Not INTEGRATION-SPEC §11: the shared refs are the gate's own setup, and `agent-loop init` is unchanged (owner, 2026-12-09: no product change).
- **#318** D1 to D4 T §14 "Deployment config" (written; also LS §0).
- **#417** D1, D2 LS "Run it in GitHub Actions" (written).
- **#422** D1, D2 T §14 "Deployment config" (written; also LS §0).
- **#440** D1 T §14 "Deployment config" (written).

Also fixed: LS "Secrets" said Actions uses repository secrets; it now says environment secrets, as #276 D9 made them.

## Steps

- [x] Edit specs and guides
- [x] Verify

## Acceptance criteria

Every decision in the listed issues is reflected in the specs, marked as covered, or listed as a question for the owner. `wf.py verify --plan` passes.

## Decisions

None.

## Verification

`wf.py verify --plan`.

## Risks and open questions

None: every entry is either an owner decision, replaced by a later ruling, or describes gate tooling already built and merged.

## Outcome

Done as in Approach. All sixteen spec issues are fully folded.

Review round 1 (PR #471): R2 led to a change. docs/LIVE-SCENARIO.md "Secrets" now says `agent-loop secrets set` stores only the two Claude rows, since it takes only names matching `^[A-Z][A-Z0-9_]*$`, and the other rows are written with `security add-generic-password`. No pushbacks.
