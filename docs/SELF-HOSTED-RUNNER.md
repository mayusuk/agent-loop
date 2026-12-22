# Self-hosted macOS runner (Tart)

The macOS CI jobs of `mayusuk/agent-loop` and `mayusuk/Focus` can run on the
owner's Mac instead of GitHub's hosted `macos-latest`. GitHub's macOS arm64 pool
often has no free machine in US working hours: the job waits 15 minutes and fails
with *"The job was not acquired by Runner of type hosted even after multiple
attempts"*. In December 2026 that was 12 of agent-loop's 16 CI failures.

Everything lives in `scripts/tart-runner.sh`.

## How it works

- [Tart](https://github.com/openai/tart) runs macOS VMs with Apple's
  Virtualization framework. A **template** VM (`gh-runner-template`) is built once
  from `ghcr.io/cirruslabs/macos-tahoe-base` with the GitHub Actions runner and
  `tmux` (Focus's tests need it) installed.
- For each repo, a loop clones the template into a fresh VM, registers an
  **ephemeral** runner in it, and lets the VM take exactly one job. Then it deletes
  the VM and starts over. Nothing a job does carries over to the next job, which
  matters because both repos are public and a fork PR's code can run on the runner.
- The host's `gh` token never enters a VM. The host asks GitHub for a one-time
  registration token and hands only that to the VM.
- A LaunchAgent per repo keeps its loop running. LaunchAgents start when you log
  in, and `KeepAlive` restarts a loop that dies. While the laptop sleeps the VMs
  sleep too; after a wake the idle runner reconnects by itself.
- macOS allows at most **2 macOS VMs at once** on one Mac, so one loop per repo
  for two repos is the maximum. Each VM gets 4 CPUs and 6 GB of RAM by default.
- The workflows pick the machine from the repo variable `MACOS_RUNS_ON` (a JSON
  `runs-on` value). Unset, they use `macos-latest`, so switching back is a single
  command and needs no commit. The job names stay the same, so required checks
  (Focus requires `test`) aren't affected.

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

# 4. Install the LaunchAgents (one per repo; default: agent-loop and Focus).
scripts/tart-runner.sh install            # or: install owner/repo [owner/repo]

# 5. Send the macOS jobs to it.
for r in mayusuk/agent-loop mayusuk/Focus; do
  gh variable set MACOS_RUNS_ON -R "$r" --body '["self-hosted","macOS","ARM64","tart"]'
done

# 6. Make fork PRs wait for approval before any workflow runs.
for r in mayusuk/agent-loop mayusuk/Focus; do
  gh api -X PUT "repos/$r/actions/permissions/fork-pr-contributor-approval" \
    -f approval_policy=all_external_contributors
done
```

`install` copies the script to `~/Library/Application Support/tart-runner/`, so
the agents don't depend on a checkout. Run `install` again after you change the script.

## Check on it

```sh
scripts/tart-runner.sh status     # agents, VMs, the runners GitHub sees, MACOS_RUNS_ON
tail -f ~/Library/Logs/tart-runner/mayusuk-agent-loop.log
```

An idle healthy runner shows as `online busy=false` on GitHub, and `tart list`
shows a running `runner-<owner>-<repo>` VM.

## Maintenance

- **Runner updates.** The runner updates itself when GitHub requires it, but each
  new VM then downloads the update again. Rebuild the template about monthly, or
  when the logs show updates: `scripts/tart-runner.sh setup`. The loops pick up
  the new template with their next job.
- **New tools for a job.** Install them in a workflow step, or add them to the
  `brew install` line in `cmd_setup` and rebuild the template.
- **Disk.** The base image and the template take ~30–50 GB in `~/.tart`. Clones
  are copy-on-write. `tart prune` removes old cached images.

## Switch back to GitHub's runners

```sh
# Temporarily (laptop away for a while), no other change needed:
for r in mayusuk/agent-loop mayusuk/Focus; do gh variable delete MACOS_RUNS_ON -R "$r"; done

# Remove it entirely:
scripts/tart-runner.sh uninstall
tart delete gh-runner-template
```

Jobs already queued for the `tart` label keep waiting (up to 24 h) until a runner
picks them up. Re-run them after you delete the variable.

## Limits

- When the laptop is off or asleep, macOS jobs queue until it's back, unless
  `MACOS_RUNS_ON` is deleted.
- No Docker in the macOS VM: Apple's nested virtualization doesn't extend to macOS
  guests. Jobs that need Docker stay on `ubuntu-latest`.
- `release.yml` stays on GitHub's `macos-latest` on purpose: releases are rare and
  shouldn't depend on the laptop.
