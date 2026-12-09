# Releasing

One `v*` tag releases `agent-loop` and `agent-loop-claude` together
(`.goreleaser.yaml`, `.github/workflows/release.yml`).

## Steps

1. Pick the version `X.Y.Z`. Add a `## X.Y.Z` section to `CHANGELOG.md` and to
   `handlers/CHANGELOG.md`, and set `Release` in
   `handlers/cmd/agent-loop-claude/main.go` to `X.Y.Z`. Merge that to `main`.
2. For a minor or major release (`vX.Y.0`), run the release gate on the
   commit you will tag, as the owner account (TECHNICAL-SPEC §14, §15):

   ```sh
   git switch --detach <commit>
   go run ./tools/release-gate run            # tiers 0 to 4, writes release-gate-report.md and release-gate-result.json
   go run ./tools/release-gate status --post  # posts the release-gate commit status
   ```

   `status --post` refuses a partial run, a failed run, a run on a dirty work
   tree, a result for another commit, and a token that is not the owner's. The
   status description gives the tiers passed and the SHA-256 of the report. The
   gate can also run in GitHub Actions (`release-gate.yml`, see below).
3. Tag that commit and push the tag: `git tag vX.Y.Z <commit> && git push origin vX.Y.Z`.
4. `release.yml` runs `scripts/check-release-gate.sh` before GoReleaser. It
   passes when any of these holds, and otherwise fails the release before
   anything is published, naming the gate command:
   - the tag is a patch tag `vX.Y.Z` with Z > 0 (release-gate plan D5);
   - the tag's commit has a `release-gate` status of `success` created by the
     account in the repository variable `AGENT_LOOP_GATE_OWNER`. A success
     created by anyone else does not count (D11);
   - the version's `CHANGELOG.md` section has a line
     `release-gate-waived: <reason>` with a reason (D2).

## One-time setup

Run `scripts/release-gate-bootstrap.sh` once from the repository root on your
Mac: it sets up the apps, accounts, dummy repositories and secrets the gate
needs (docs/LIVE-SCENARIO.md, section 0), including tier 4's Claude credential (its `claude` step: a subscription token from `claude setup-token`, or an API key), and with its `actions` step the
`release-gate` environment. Then `scripts/release-gate-bootstrap.sh run` runs
the gate on the checked-out commit and offers to post the status.

Set the repository variable `AGENT_LOOP_GATE_OWNER` to the owner's GitHub
login (Settings, Secrets and variables, Actions, Variables). The workflow's
own token needs only `statuses: read`.

## Running the gate in GitHub Actions

Once the `release-gate` environment (with its secrets as environment secrets,
deployment branches limited to `main` and the owner as a required reviewer) and
the repository variables in `docs/LIVE-SCENARIO.md` ("Run it in GitHub
Actions") are set, dispatch the workflow with the commit you will tag:

```sh
gh workflow run release-gate.yml -f ref=<commit-sha-or-branch>
gh run watch                                    # tiers 3 and 4 take hours
```

The workflow resolves `ref` to one commit, runs tiers 0 to 3 and then tier 4
(its local and Docker runners as two jobs), and stops at the first failed tier.
Its last job merges the results and posts the `release-gate` status on that
commit as the owner, only when every tier job succeeded. Download the
`release-gate-report` artifact for the merged report. Only one gate run goes at
a time. Each job waits for the owner to approve it in the run's page. Tag the commit it printed (`git tag vX.Y.Z <commit>`) as in step 3.

## Waiving the gate

Use a waiver only when the gate cannot run, for example while GitHub or Claude
is down. Add a line to the version's `CHANGELOG.md` section:

```
release-gate-waived: <why this release goes out without the gate>
```

The line is on the record in the repository, and the release notes show the
reason under a "Release gate" heading. A waiver with no reason is not a waiver.
The check reads `CHANGELOG.md` at the tagged commit, so the waiver is part of
what you tag.
