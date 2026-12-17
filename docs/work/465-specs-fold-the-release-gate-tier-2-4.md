# Work plan: Specs: fold the release-gate tier 2–4 run follow-ups

**Issue:** [#465](https://github.com/mayusuk/agent-loop/issues/465) (feature)
**Branch:** `issue/465-specs-fold-the-release-gate-tier-2-4`
**Base:** `origin/main @ bdc998e` (checked before branching)
**Status:** Done

## Summary

Folds the decisions of spec follow-ups #289, #293, #334, #352, #355, #361, #372, #381, #387, #396, #405, #413, #419, #445 and #459 (how the release gate runs tiers 0 to 4) into the specs and the guides they name. Docs only. Two open entries, #396 D11 and #405 D4, are questions for the owner, so those two issues stay open.

## Context

PR #471 (#464) added the list "The gate's own runs" to TECHNICAL-SPEC §14; the new entries go there as further bullets, in its shape. Many entries were already written into §14, §15, `docs/LIVE-SCENARIO.md` and the release-gate plan by the issues that made them or by later ones (#392, #404, #430). Later rulings replaced some entries: #392 (the live test clock replaces #273 D1's wait for 00:00; minor releases skip tier 3), #300 (tier 4's Claude credential is the token or the key, replacing #274 D6's key only), #405 D5 (no force push), #430 D6 (no skip is allowed, replacing #392 D1's allowed step-10 skip). Each entry was checked against the code on `origin/main` before it was written.

## Approach

Where each entry went (T = TECHNICAL-SPEC §14 "The gate's own runs" unless another section is named, I = INTEGRATION-SPEC, LS = docs/LIVE-SCENARIO.md, P = the release-gate plan):

- **#289** (#273): D1 replaced by #392 D10, T §14 tier 3 row (covered) and P D8 (marked replaced). D2 T "Tier 3's runs". D3 T "Tier 0". D4, D9 T "Servers and Temporal" (also covered LS "Run it"). D5, D12 T "The result" (D12 also covered T §15 "Posting"). D6, D13 T "Time limits". D7, D10 T "No secrets in the report". D8 LS "Secrets" paragraph. D11 T "Servers and Temporal", "Tier 0", "Run directory and kept logs".
- **#293** (#274): D1 to D5, D7, D9, D11, D13, D14 T "Real delivery". D6 replaced by #300: covered T §14 tier 4 row and T §15. D8 T "The result". D10 covered: T "Handler" (#307 D1), LS "Secrets" paragraph (the default image is #405 D4's question). D12 covered P D10, LS, T "Partial runs and the merge"; the 5h30m timeout in T "Time limits".
- **#334** (#330): D1 to D4, D6 T "Resets" (also covered LS "Run it" reset paragraph). D5 I §11 "Against GitHub" list.
- **#352** (#351): D1 LS §3 setup step 4 (it said "unset" would do) and T "Tier 3's runs". D2 LS §3 and T "Tier 3's runs"; step 9's wait is gone (#392).
- **#355** (#354): D1 T "Servers and Temporal". D2 LS §3.
- **#361** (#359): D1 covered T §14 paragraph after the table ("record the owner's read of the rulesets", #359, #398 D1) and LS §3. D2 T "Retries" (in its final form with the #392 retry; also covered LS §3). D3 T "Run directory and kept logs" (also covered LS §3).
- **#372** (#371): D1 LS §0 "Protection", LS "Run it" and T "Resets". D2 T "Resets".
- **#381** (#380): D1 to D4 T "Resets"; LS "Run it" points there.
- **#387** (#386): D1, D3 T "Real delivery" (the seed's `.agent-loop.toml` names both; #389 is fixed, and the gate still names `main` when the base profile has no `base_branch`). D2 T "Real delivery".
- **#396** (#392): D1, D2 T "Retries" (D1's allowed-skip exception is replaced by #430 D6: no skip is retried or allowed). D3, D5, D7 T "Release kind" (D3 also covered T §14 paragraph after the table). D4 T §15 "Release gate" (the comma list and `tiers 0-4` covered; "no tiers fails" written) and T "Release kind" (no `release` field counts as major). D6 covered T §15 and LS "Run it in GitHub Actions"; the `--release` merge in T "Release kind". D8, D9 T "Live test clock" (partly covered by the tier 3 row). D10 covered T §14 tier 3 row and LS §3 step 9. **D11 open: question for the owner** (Refs).
- **#405** (#404): D1 T "Resets" (also covered LS "Secrets" paragraph). D2 T "Run directory and kept logs" (also covered LS). D3 T "Real delivery" (also covered LS and the tier 4 row's no-cache sentence). **D4 open: question for the owner** (Refs). D5 (owner ruling 2026-12-16) covered: T §14 paragraph after the table ("`reset` returns its `main` to the seed's files without a force push..."), P D9 and P T3's reset list, LS §0 and LS "Run it"; all already say the forward commit, the moved `seed` tag, no force push and untouched rulesets. D6 covered: P T2 and its acceptance criteria.
- **#413** (#358): D1, D2 LS "Secrets" paragraph (tier 4).
- **#419** (#357): D1 LS §3.
- **#445** (#444): D1, D2 T "The harness's GitHub reads".
- **#459** (#430): D1, D2, D4 covered T §14 tier 4 row and LS §4. D3, D5 covered LS §4. D6 covered T §14 paragraph after the table ("A skipped test fails its tier; no skip is allowed"). D7 covered T §14 tier 4 row and paragraph; its 200-minute `tier4mint` job limit written in LS "Run it in GitHub Actions", and the 90-minute run in T "Time limits".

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

Questions for the owner (not decided here):

- #396 D11: tier 3's Actions job (345 minutes) was sized for one attempt per run, and a retried run can exceed it (the steps 1 to 8 run's own timeout is 12 hours).
- #405 D4: the default `--docker-image` is `ghcr.io/mayusuk/agent-loop-base:latest`, but TECHNICAL-SPEC T10 says the base image is never tagged `latest`.

## Outcome

Done as in Approach. Thirteen spec issues are fully folded; #396 and #405 are folded except their open entries, which are questions for the owner, so they stay open.

Review round 1 (PR #476): all three findings led to changes, none pushed back. R1: "Servers and Temporal" no longer gives port 7233 for tier 1's Compose test as the reason (#321 moved that test to a free port), and `docs/LIVE-SCENARIO.md` §1 no longer asks for port 7233 free. R2: "Real delivery" quotes the e2e build with `--no-cache` (#451 D3), as the code and the tier 4 row do. R3: T §14 and P D9 add #405 D5's same-tree case: when the files already match, only the `seed` tag moves to `main`.
