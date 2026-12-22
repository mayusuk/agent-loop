# Self-hosted macOS runner (Tart)

The macOS CI jobs of `mayusuk/Focus` run on the owner's Mac instead of GitHub's
hosted `macos-latest`. agent-loop's own macOS jobs run on `macos-latest`, so they
don't slow Focus down (#582); you can [opt it back in](#opt-agent-loop-back-in).

The trade-off: GitHub's macOS arm64 pool often has no free machine in US working
hours. The job then waits 15 minutes and fails with *"The job was not acquired by
Runner of type hosted even after multiple attempts"*. Re-run the failed job. In
December 2026 that was 12 of agent-loop's 16 CI failures.

Everything lives in `scripts/tart-runner.sh`.

## How it works

- [Tart](https://github.com/openai/tart) runs macOS VMs with Apple's
  Virtualization framework. A **template** VM (`gh-runner-template`) is built once
  from `ghcr.io/cirruslabs/macos-tahoe-base` with the GitHub Actions runner and
  `tmux` (Focus's tests need it) installed.
- Each runner is a **loop**: it clones the template into a fresh VM, registers an
  **ephemeral** runner in it, and lets the VM take exactly one job. Then it deletes
  the VM and starts over. Focus has two loops, so it runs two macOS jobs at once.
  Nothing a job does carries over to the next job, which matters because Focus is
  public and a fork PR's code can run on the runner.
- The host's `gh` token never enters a VM. The host asks GitHub for a one-time
  registration token and hands only that to the VM.
- A LaunchAgent per loop keeps it running. LaunchAgents start when you log
  in, and `KeepAlive` restarts a loop that dies. While the laptop sleeps the VMs
  sleep too; after a wake an idle runner reconnects by itself.
- macOS allows at most **2 macOS VMs at once** on one Mac, so two loops
  in total is the maximum, for one repo or two.
- Each VM gets 4 CPUs and 6 GB of RAM by default. Two VMs can take 12 GB of this Mac's
  18 GB, which leaves 6 GB for macOS and everything else. If that is too tight, remove the second loop, or [rebuild the
  template](#maintenance) with less: `TART_RUNNER_MEMORY_MB=4096 scripts/tart-runner.sh setup`.
- The workflows pick the machine from the repo variable `MACOS_RUNS_ON` (a JSON
  `runs-on` value). Unset, they use `macos-latest`, so switching back is a single
  command and needs no commit. The job names stay the same, so required checks
  (Focus requires `test`) aren't affected.

A loop is named `owner/repo`, or `owner/repo:2` for the second loop on the same repo:

| Loop | VM | LaunchAgent | Log |
|---|---|---|---|
| `mayusuk/Focus` | `runner-mayusuk-focus` | `com.<user>.tart-runner.mayusuk-focus` | `mayusuk-focus.log` |
| `mayusuk/Focus:2` | `runner-slot2-mayusuk-focus` | `com.<user>.tart-runner.slot2-mayusuk-focus` | `slot2-mayusuk-focus.log` |

Runner labels: `self-hosted`, `macOS`, `ARM64`, `tart`.

## Set up (or redo it on a new Mac)

```sh
# 1. Tart. It moved from cirruslabs to OpenAI's tap in 2026.
brew trust openai/tools && brew install openai/tools/tart

# 2. Shorter DHCP leases. Every job gets a new VM and so a new IP address; with the
#    default 24 h lease the 192.168.64.0/24 pool runs out after ~250 jobs a day.
sudo defaults write /Library/Preferences/SystemConfiguration/com.apple.InternetSharing.default.plist \
  bootpd -dict DHCPLeaseTimeSecs -int 600

# 3. Build the template VM (downloads ~25 GB the first time).
scripts/tart-runner.sh setup

# 4. Install the LaunchAgents (one per loop; default: two loops for Focus).
scripts/tart-runner.sh install            # or: install owner/repo [owner/repo:2]

# 5. Send the macOS jobs to it.
gh variable set MACOS_RUNS_ON -R mayusuk/Focus --body '["self-hosted","macOS","ARM64","tart"]'

# 6. Make fork PRs wait for approval before any workflow runs.
gh api -X PUT repos/mayusuk/Focus/actions/permissions/fork-pr-contributor-approval \
  -f approval_policy=all_external_contributors
```

`install` copies the script to `~/Library/Application Support/tart-runner/`, so
the agents don't depend on a checkout. Run `install` again after you change the script.

`install` never stops a loop, because that would kill the job it is running. A loop
that is already loaded is left alone, and keeps the script it started with until its
next start (a login, or `remove` and `install`). If a loaded loop has other settings,
`install` refuses and tells you to remove it first. It also refuses to go over two
loops, counting the ones already installed.

## Remove one loop

```sh
scripts/tart-runner.sh status                     # wait until its runner shows busy=false
scripts/tart-runner.sh remove mayusuk/Focus:2     # the second loop only
scripts/tart-runner.sh remove mayusuk/agent-loop
```

This stops that loop and any job it is running, and deletes its VM. The other loop
keeps going. The removed runner may stay listed as offline on GitHub for a while;
GitHub removes such ephemeral runners itself.

## Opt agent-loop back in

agent-loop's `ci.yml` still reads `MACOS_RUNS_ON`, so this needs no commit. It takes
the place of Focus's second loop:

```sh
gh api -X PUT repos/mayusuk/agent-loop/actions/permissions/fork-pr-contributor-approval \
  -f approval_policy=all_external_contributors
scripts/tart-runner.sh remove mayusuk/Focus:2
scripts/tart-runner.sh install mayusuk/agent-loop    # Focus's first loop keeps running
gh variable set MACOS_RUNS_ON -R mayusuk/agent-loop --body '["self-hosted","macOS","ARM64","tart"]'
```

To take it out again:

```sh
gh variable delete MACOS_RUNS_ON -R mayusuk/agent-loop
scripts/tart-runner.sh remove mayusuk/agent-loop
scripts/tart-runner.sh install                       # adds Focus's second loop back
```

## Check on it

```sh
scripts/tart-runner.sh status     # agents, VMs, the runners GitHub sees, MACOS_RUNS_ON
tail -f ~/Library/Logs/tart-runner/{,slot2-}mayusuk-focus.log
```

`status` asks GitHub about Focus and about the repo of every installed loop.

An idle healthy runner shows as `online busy=false` on GitHub, and `tart list`
shows a running `runner-…` VM for each loop.

## Maintenance

- **Runner updates.** The runner updates itself when GitHub requires it, but each
  new VM then downloads the update again. Rebuild the template about monthly, or
  when the logs show updates: `scripts/tart-runner.sh setup`. The loops pick up
  the new template with their next job. The new template is built beside the old one
  and replaces it only when it is finished, so a running loop never clones a
  half-built one, and a failed build leaves the old one in place. `setup` starts a VM of its own, so with two
  loops running, free a slot first: `scripts/tart-runner.sh remove mayusuk/Focus:2`,
  then `setup`, then `install`.
- **New tools for a job.** Install them in a workflow step, or add them to the
  `brew install` line in `cmd_setup` and rebuild the template.
- **Disk.** The base image and the template take ~30–50 GB in `~/.tart`. Clones
  are copy-on-write. `tart prune` removes old cached images.

## Switch back to GitHub's runners

```sh
# Temporarily (laptop away for a while), no other change needed:
gh variable delete MACOS_RUNS_ON -R mayusuk/Focus

# Remove it entirely:
scripts/tart-runner.sh uninstall
tart delete gh-runner-template
```

Jobs already queued for the `tart` label keep waiting (up to 24 h) until a runner
picks them up. Re-run them after you delete the variable.

## Limits

- When the laptop is off or asleep, Focus's macOS jobs queue until it's back, unless
  `MACOS_RUNS_ON` is deleted.
- No Docker in the macOS VM: Apple's nested virtualization doesn't extend to macOS
  guests. Jobs that need Docker stay on `ubuntu-latest`.
- `release.yml` stays on GitHub's `macos-latest` on purpose: releases are rare and
  shouldn't depend on the laptop.
