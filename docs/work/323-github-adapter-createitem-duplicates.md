# Work plan: GitHub adapter: CreateItem duplicates and live conformance fails on GitHub's read-after-write lag

**Issue:** [#323](https://github.com/mayusuk/agent-loop/issues/323) (bug)
**Branch:** `issue/323-github-adapter-createitem-duplicates`
**Base:** `origin/main @ 5bc05de` (checked before branching)
**Status:** Done

## Summary

The GitHub adapter now remembers, per process, what it created under an idempotency key (issues, comments, pull requests), so a retry inside GitHub's list lag returns the first write instead of duplicating it. The live conformance driver and suite tolerate GitHub's documented read-after-write lag with bounded waits.

## Context

Root cause: `CreateItem`, `FindItem`, `Comment` and `OpenChange`/`openProposal` stay idempotent by listing (issues, comments, pulls) and matching the record key. GitHub's lists are eventually consistent, so a retry right after a write misses it and writes again (INTEGRATION-SPEC §8 idempotency; TECHNICAL-SPEC §9). Audit of list-then-write paths in internal/adapters/github: CreateItem, Comment (findComment), OpenChange and openProposal (pullsOn). PostReview, Claim, SetMarker etc. read single resources by number (consistent) and are unaffected. FindItem is a read of the same list.

## Approach

- `idem.go`: `madeCache`, a mutex-guarded map from key to the reference and GitHub's creation time. Tracker holds `items` and `madeComments`; Host holds `changes`. A write consults it first and fills it after a successful POST; `Since` is honoured as in findItem.
- githubtest: `Server.SetListLag` hides new issues, PRs and comments from list endpoints until the stub clock advances. Driver `createRef` retries only 422 "Reference update failed", 8 tries, growing backoff.
- conformance: `Env.Settle` (zero for the fake: read once). C4 waits for its last change and drops the item's own creation-label event if it arrives late; `suite.trust` reads the host feed and retries on ErrTransient. The live test sets Settle to 2s.

## Steps

- [x] Lag stub and failing tests (CreateItem, FindItem, Comment, OpenChange)
- [x] Idempotency cache in the adapter
- [x] Driver ref retry and tests
- [x] Suite waits (C4, C10) with Settle

## Acceptance criteria

- Unit tests with a list-lag stub fail before the fix and pass after: CreateItem, FindItem after CreateItem, Comment, OpenChange.
- Conformance cases pass against the fake unchanged: `go test -race -count=1 ./conformance/... ./internal/adapters/...`.
- Changed cases (C4, C10) assert the same requirements; see D4, D5.

## Decisions

- **D1** [gap] INTEGRATION-SPEC §8 / TECHNICAL-SPEC §9 idempotency: the adapter remembers in memory the issue, comment or pull request it created under a key, and checks that before listing. Why: GET by number is consistent, lists are not; the issue offered "remember in process and/or strongly consistent route" and GitHub has no consistent lookup by marker. The cache is bounded: once it holds 1024 entries a put drops those created more than an hour before the new one (the lag is seconds). Not covered: a retry after a worker restart inside the lag window, or after a POST whose response was lost; the spec does not say how to close that.
- **D2** [open] TECHNICAL-SPEC §9: durable idempotency across process restarts inside GitHub's list lag is unsolved; the Temporal activity key could be recorded outside GitHub. Not settled here.
- **D3** [gap] INTEGRATION-SPEC §11 (test driver): POST /git/refs 422 "Reference update failed" is retried up to 8 times with 250ms steps growing; any other error is returned at once. Why: documented transient lag after creating the commit.
- **D4** [ambiguity] INTEGRATION-SPEC §11 C4: "Changes reports each label change with the right actor". Read as, only for a host with Env.Settle > 0 (the fake and any non-lagging host keep the original assertion): the item's own creation label (type marker on by the owner) is not one of the changes the case made, so a host whose feed delivers it after the cursor may show it first; the suite drops that single leading event and waits for the case's three. The fake is unchanged. 
- **D5** [ambiguity] INTEGRATION-SPEC §11 C10 / §9.8: Trust returning ErrTransient before the host has read its feed is documented behaviour; the suite reads the feed and retries (only when Env.Settle is set, at most 15 times) rather than fail.

## Verification

`$WF verify --plan`, `GOOS=linux go build ./...`, `CGO_ENABLED=0 GOOS=darwin go build ./...`. Live tier 2 not run (needs real GitHub).

## Risks and open questions

_If a question needs the owner, block the issue instead of guessing._

## Outcome

Done as planned. Not fixed: durable idempotency across restarts (D2). The 403 in the tier 2 token scope is a separate issue (#322).

Review round 1 (#327): R1 added the openProposal lag test; R2 gated the creation-label drop on Settle > 0; R3 extracted settleMarkers and retryTransient and unit-tested their Settle paths; R4 added the ref-retry exhaustion test; R5 bounded the cache (D1); R6 renamed the lag tests to NFR2AC1. No pushbacks.
