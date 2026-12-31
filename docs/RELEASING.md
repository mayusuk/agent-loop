# Releasing

One `v*` tag releases `agent-loop` and `agent-loop-claude` together
(`.goreleaser.yaml`, `.github/workflows/release.yml`).

## Steps

1. Pick the version `X.Y.Z`. Add a `## X.Y.Z` section to `CHANGELOG.md` and to
   `handlers/CHANGELOG.md`, and set `Release` in
   `handlers/cmd/agent-loop-claude/main.go` to `X.Y.Z`. Bump what tests pin to
   the release too: `TestI12_4_VersionIsTheRelease`, the version lines in
   `handlers/README.md`, and the base image tag in the guide's example
   (`agent-loop-base:X.Y.Z`). Merge that to `main`.
   Check that the latest `base-image-check` run on `main` passed: it builds the
   base image from scratch every week, so a pin that upstream removed shows up
   there and not after the release (#455). If that run failed, is missing or is
   older than the last change to `images/base`, start a new one and wait for it:
   `gh workflow run base-image-check.yml --ref main`.
2. For a minor or major release (`vX.Y.0`), run the release gate on the
   commit you will tag, as the owner account (TECHNICAL-SPEC §14, §15):

   ```sh
   git switch --detach <commit>
   export AGENT_LOOP_GATE_OWNER=<owner login> AGENT_LOOP_GATE_HUMAN=<human login> AGENT_LOOP_GATE_BOT=<bot login>
   export AGENT_LOOP_GITHUB_OWNER_TOKEN=$(gh auth token)   # gh logged in as the owner
   out=$(mktemp -d)                                        # outside the work tree, which must stay clean
   go run ./tools/release-gate run --release vX.Y.Z --out "$out"   # the tiers the tag needs; writes release-gate-report.md and release-gate-result.json
   go run ./tools/release-gate status --post --repo "$AGENT_LOOP_GATE_OWNER/agent-loop" --dir "$out"   # posts the release-gate commit status
   ```

   `scripts/release-gate-bootstrap.sh run` sets all of this itself, from
   `~/.config/agent-loop/release-gate.conf`, and offers to post the status. It
   also builds the base image from the commit and passes `--docker-image
   agent-loop-base:dev`; without that flag, tier 4 uses the published `latest`.

   If the bootstrap did the setup, the apps' keys are in its env file, not in
   the Keychain, which is the default. Add
   `--secrets env-file --secrets-file ~/.config/agent-loop/release-gate.secrets.env`
   to the `run` line.

   A major release (`vX.0.0` with X ≥ 1) needs tiers 0 to 4; any other,
   including every `v0.Y.0`, needs tiers 0, 1, 2 and 4 (#392). `--release`
   also takes `major` or `minor`, and defaults to `minor`. A failed tier 3 run,
   or tier 4's §11.2 step-10 or §11.3 step-12 run, is reset and retried once. `status --post` refuses a partial run, a failed
   run, a run on a dirty work tree, a result for another commit, and a token
   that is not the owner's. The status description lists the tiers passed
   (`tiers 0,1,2,4 passed; report sha256:...`) and gives the SHA-256 of the
   report. The
   gate can also run in GitHub Actions (`release-gate.yml`, see below).
3. Tag that commit and push the tag: `git tag vX.Y.Z <commit> && git push origin vX.Y.Z`.
4. `release.yml` runs `scripts/check-release-gate.sh` before GoReleaser. It
   passes when any of these holds, and otherwise fails the release before
   anything is published, naming the gate command:
   - the tag is a patch tag `vX.Y.Z` with Z > 0 (release-gate plan D5);
   - the tag's commit has a `release-gate` status of `success` created by the
     account in the repository variable `AGENT_LOOP_GATE_OWNER`, whose
     description lists every tier the tag needs (so a minor run's status does
     not release a major tag). A success created by anyone else does not
     count (D11);
   - the version's `CHANGELOG.md` section has a line
     `release-gate-waived: <reason>` with a reason (D2).

   From 0.5.0 on, `scripts/release-notes.sh` in the same workflow also fails
   when the previous release (the next `## X.Y.Z` section below this one in
   `CHANGELOG.md`) has no history corpus in
   `internal/workflows/testdata/histories/<previous>/` (TECHNICAL-SPEC §14
   "Upgrade compatibility").
5. Record the new release's workflow history corpus with its own code, and
   merge it to `main` in a pull request, so the next release replays it:

   ```sh
   scripts/record-histories.sh vX.Y.Z   # a few minutes; starts a Temporal dev server
   git add internal/workflows/testdata/histories/X.Y.Z
   ```

   The script checks the tag out in a temporary worktree, runs the recorder
   (`TestFR12AC5_RecordHistoryCorpus`, build tag `recordhistories`) there and
   writes the histories and `corpus.json` into this checkout, replacing any
   earlier recording of that version. A patch release records its corpus too.

   The script uses the tag's own recorder, so check the recorder on the
   commit you will tag before step 3 (a few minutes; it writes only to a
   temporary directory):

   ```sh
   AGENT_LOOP_LIVE=1 AGENT_LOOP_CORPUS_VERSION=X.Y.Z AGENT_LOOP_CORPUS_DIR=$(mktemp -d) \
     go test -tags recordhistories -run '^TestFR12AC5_RecordHistoryCorpus$' -count=1 -timeout 30m ./internal/workflows
   ```

   If it fails, fix the recorder (`internal/workflows/record_corpus_test.go`)
   before tagging. v0.5.0 shipped a recorder whose `merging` scene fails on
   0.5.0's own code (#564), so `scripts/record-histories.sh v0.5.0` fails. Its
   corpus was recorded by the script's steps by hand, with the fixed recorder
   copied into a worktree of the tag (PR #575, #533 work plan D7).

## One-time setup

Run `scripts/release-gate-bootstrap.sh` once from the repository root on your
Mac: it sets up the apps, accounts, dummy repositories and secrets the gate
needs (docs/LIVE-SCENARIO.md, section 0), including tier 4's Claude credential (its `claude` step: a subscription token from `claude setup-token`, or an API key), and with its `actions` step the
`release-gate` environment. Then `scripts/release-gate-bootstrap.sh run` runs
the gate on the checked-out commit and offers to post the status. It first
builds `agent-loop-base:dev` from that commit and passes it as
`--docker-image`, since the default `ghcr.io/mayusuk/agent-loop-base:latest`
is never published (images are tagged by version only, TECHNICAL-SPEC T10) and
tier 4 must test this commit's `agent-loop-claude` (work plan #297 D4). It
writes each run's report and result to
`~/.config/agent-loop/runs/<time>-<commit>/`, outside the work tree (#297 D6).

Set the repository variable `AGENT_LOOP_GATE_OWNER` to the owner's GitHub
login (Settings, Secrets and variables, Actions, Variables). The workflow's
own token needs only `statuses: read`.

## Running the gate in GitHub Actions

Once the `release-gate` environment (with its secrets as environment secrets,
deployment branches limited to `main` and the owner as a required reviewer) and
the repository variables in `docs/LIVE-SCENARIO.md` ("Run it in GitHub
Actions") are set, dispatch the workflow with the commit you will tag:

```sh
gh workflow run release-gate.yml -f ref=<commit-sha-or-branch> -f release=minor   # or major for vX.0.0
gh run watch                                    # tiers 3 and 4 take hours
```

The workflow resolves `ref` to one commit, runs tiers 0 to 2, tier 3 for a
major release only, and then tier 4 (its local and Docker delivery runners and
the real mint of §11.2 step 10 as three jobs),
and stops at the first failed tier.
Its last job merges the results and posts the `release-gate` status on that
commit as the owner, only when every tier job succeeded. Download the
`release-gate-report` artifact for the merged report. Only one gate run goes at
a time. Each job waits for the owner to approve it in the run's page. Tag the commit it printed (`git tag vX.Y.Z <commit>`) as in step 3.

**Tier 4's fourth run, several projects (§11.3 step 12), has no job yet (#703).**
Until it has one, the last job fails, naming the missing `projects` run, and posts no
status, so run the gate on your Mac instead (step 2 above). The several-projects run uses both
dummy repositories, and the gate resets them after it, also when it fails.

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
