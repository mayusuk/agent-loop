package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/internal/ports"
	"github.com/mayusuk/agent-loop/internal/profile"
	"github.com/mayusuk/agent-loop/internal/runners"
	"github.com/mayusuk/agent-loop/internal/secrets"
)

// runValidate is `agent-loop project validate <project>` (FR-1 AC2, FR-13
// AC1, AC4, NFR-4 AC1). It exits 1 when any problem is an error (work plan
// #23 D1).
func runValidate(args []string, stdout, stderr io.Writer) int {
	var asOwner bool
	var clientID string
	cfg, name, ok := projectFlags("project validate", args, stderr, func(fs *flag.FlagSet) {
		fs.BoolVar(&asOwner, "owner-login", false, "also read the rulesets' bypass lists with your GitHub login (the gh CLI's token, held in memory only), and record them for the loop")
		fs.StringVar(&clientID, "oauth-client-id", "", "with --owner-login: log in with the device flow of this OAuth App, instead of the gh CLI's token")
	})
	if !ok {
		return 2
	}
	if clientID != "" && !asOwner {
		// Without --owner-login the flag would be ignored, and the owner
		// might think the rulesets were recorded (work plan #101 D3).
		fmt.Fprintln(stderr, "agent-loop project validate: --oauth-client-id needs --owner-login")
		return 2
	}
	lp, err := loadProject(cfg, name)
	if err != nil {
		fmt.Fprintf(stderr, "agent-loop project validate: %v\n", err)
		return 1
	}
	ctx := context.Background()
	if asOwner {
		// The loop app's token can't see bypass lists (work plan #101 D3).
		if lp.ownerToken, err = ownerToken(ctx, &initOptions{clientID: clientID, out: stderr}); err != nil {
			fmt.Fprintf(stderr, "agent-loop project validate: getting your GitHub login: %v\n", err)
			return 1
		}
	}
	probs := validateProject(ctx, lp)
	return printProblems(stdout, name, probs)
}

// validateProject runs every check on the project (work plan #23 D2–D10).
func validateProject(ctx context.Context, lp *localProject) []ports.Problem {
	if lp.profErr != nil {
		var pe *profile.Error
		if !errors.As(lp.profErr, &pe) {
			return []ports.Problem{{Severity: ports.SeverityError, Code: "profile", Message: lp.profErr.Error(), Hint: "fix the profile"}}
		}
		var out []ports.Problem
		for _, p := range pe.Problems {
			q := ports.Problem{Severity: ports.SeverityError, Code: "profile", Message: p.String(),
				Hint: "fix the value; the profile keys are in TECHNICAL-SPEC §13"}
			if p.Code != "" {
				q.Code = p.Code
			}
			out = append(out, q)
		}
		return out
	}
	p := lp.prof
	out := append(repoProblem(lp), checkStages(ctx, p)...)
	out = append(out, checkEnvironmentFiles(p)...)
	out = append(out, checkAgentSecrets(ctx, lp)...)
	for i, k := range p.Caches {
		if err := runners.CheckCacheName(k); err != nil {
			out = append(out, ports.Problem{Severity: ports.SeverityError, Code: "cache_reserved",
				Message: fmt.Sprintf("caches[%d]: %v", i, err),
				Hint:    "remove it from caches; caches names only the toolchain cache variables to point into the run's temp directory (TECHNICAL-SPEC §7.2)"})
		}
	}
	if p.Gates != nil && len(p.Gates) == 0 {
		out = append(out, ports.Problem{Severity: ports.SeverityWarning, Code: "no_gates",
			Message: "gates = [] replaces the base branch's required checks with none, so changes merge without any check",
			Hint:    "remove gates to use the base branch's required checks, or list the checks that must pass"})
	}
	ad, probs, err := openAdapters(ctx, lp)
	out = append(out, probs...)
	if err != nil {
		return append(out, ports.Problem{Severity: ports.SeverityError, Code: "adapters_unavailable",
			Message: fmt.Sprintf("can't open the project's adapters: %v", err), Hint: "fix the problem above, then validate again"})
	}
	if ad == nil {
		return out
	}
	defer ad.close()
	if _, err := p.Policy().WithIdentityIDs(ad.ids); err != nil {
		out = append(out, ports.Problem{Severity: ports.SeverityError, Code: "identity_conflict", Message: err.Error(),
			Hint: "use three different GitHub Apps, and list only human accounts as owners (FR-13 AC1)"})
	}
	out = append(out, checkCapabilities(p, ad.tracker.Capabilities())...)
	out = append(out, ad.tracker.Validate(ctx, trackerProfile(p))...)
	out = append(out, ad.host.Validate(ctx, hostProfile(p))...)
	return out
}

// checkEnvironmentFiles checks the environment's Dockerfile and context on
// disk, in the directory that holds the profile, which is the repository's
// root (TECHNICAL-SPEC §7.2, §11 "Validating the environment").
func checkEnvironmentFiles(p *profile.Profile) []ports.Problem {
	if !p.Environment.Set() {
		return nil
	}
	_, probs := p.Environment.CheckTree(filepath.Dir(p.Path))
	var out []ports.Problem
	for _, q := range probs {
		r := ports.Problem{Severity: ports.SeverityError, Code: q.Code, Message: q.Key + ": " + q.Message, Hint: "add it to the repository, or fix the path"}
		if q.Code == profile.CodeEnvironmentBase {
			r.Message = fmt.Sprintf("%s: %s:%d: %s", q.Key, p.Environment.Dockerfile, q.Line, q.Message)
			r.Hint = "build the final stage on a pinned " + profile.BaseImage + " (TECHNICAL-SPEC §7.2)"
		}
		out = append(out, r)
	}
	return out
}

// checkAgentSecrets reports each secret a stage's agent_secrets names that
// the secrets backend doesn't hold. It names the secret, never a value
// (TECHNICAL-SPEC §7.3, work plan #283 D4).
func checkAgentSecrets(ctx context.Context, lp *localProject) []ports.Problem {
	p := lp.prof
	type need struct{ key, variable string }
	var needs []need
	for _, name := range agentStages {
		for _, v := range p.Stages[name].AgentSecrets {
			needs = append(needs, need{fmt.Sprintf("stages.%s.agent_secrets", name), v})
		}
	}
	// A connector's secrets are checked like a stage's (work plan #488 D4).
	for _, name := range slices.Sorted(maps.Keys(p.Connectors)) {
		for _, v := range p.Connectors[name].AgentSecrets {
			needs = append(needs, need{fmt.Sprintf("connectors.%s.agent_secrets", name), v})
		}
	}
	if len(needs) == 0 {
		return nil
	}
	b, err := openBackend(lp.dep.Secrets)
	if err != nil {
		return []ports.Problem{{Severity: ports.SeverityError, Code: "agent_secret_unreadable",
			Message: fmt.Sprintf("can't open the %s secrets backend to check agent_secrets: %v", lp.dep.Secrets.Backend, err),
			Hint:    "fix the deployment's [secrets] settings"}}
	}
	var out []ports.Problem
	for _, n := range needs {
		secret := profile.AgentSecretName(n.variable)
		v, err := b.Get(ctx, secret)
		key := n.key
		hint := fmt.Sprintf("store it with: agent-loop secrets set %s", n.variable)
		switch {
		case errors.Is(err, ports.ErrNotFound):
			out = append(out, ports.Problem{Severity: ports.SeverityError, Code: "agent_secret_missing",
				Message: fmt.Sprintf("%s: the secret %s (variable %s) isn't in the %s secrets backend", key, secret, n.variable, lp.dep.Secrets.Backend), Hint: hint})
		case err != nil:
			out = append(out, ports.Problem{Severity: ports.SeverityError, Code: "agent_secret_unreadable",
				Message: fmt.Sprintf("%s: can't read the secret %s (variable %s) from the %s secrets backend", key, secret, n.variable, lp.dep.Secrets.Backend), Hint: hint})
		case strings.TrimSpace(v) == "":
			out = append(out, ports.Problem{Severity: ports.SeverityError, Code: "agent_secret_missing",
				Message: fmt.Sprintf("%s: the secret %s (variable %s) is empty", key, secret, n.variable), Hint: hint})
		}
	}
	return out
}

// dockerCommand is the docker CLI validate runs. Nil means "docker"; tests
// replace it with a fake.
var dockerCommand []string

// agentStages are the v0.1 stages that run a handler, in order.
var agentStages = []string{profile.StageImplement, profile.StageReview, profile.StageAddress, profile.StageMint}

// checkStages checks each stage's handler: its command, contract version
// and sandbox rule (INTEGRATION-SPEC §2, TECHNICAL-SPEC §7.2, work plan
// #23 D3–D5).
func checkStages(ctx context.Context, p *profile.Profile) []ports.Problem {
	var out []ports.Problem
	add := func(sev ports.Severity, code, msg, hint string) {
		out = append(out, ports.Problem{Severity: sev, Code: code, Message: msg, Hint: hint})
	}
	// The daemon is probed at most once per run, and only if a docker
	// stage needs it (work plan #241 R8).
	var daemonProbed bool
	var daemonVersion string
	dockerUp := func() bool {
		if !daemonProbed {
			daemonProbed, daemonVersion = true, runners.DockerVersion(ctx, dockerCommand)
		}
		return daemonVersion != ""
	}
	// The environment check builds the image whatever runner the stages use
	// (TECHNICAL-SPEC §11).
	if p.Environment.Set() {
		if !dockerUp() {
			add(ports.SeverityError, "docker_unreachable", "[environment] is built with Docker, and the Docker daemon doesn't answer on this host",
				"start Docker, or run the project on a host where it is available")
		} else if !runners.DockerBuildsEnvironments(daemonVersion) {
			add(ports.SeverityError, "docker_too_old", fmt.Sprintf("environment builds need Docker Engine %d.0 or later; this daemon is %s", runners.MinEnvironmentDocker, daemonVersion),
				"update Docker on this host")
		}
	}
	for _, name := range agentStages {
		st, ok := p.Stages[name]
		if !ok {
			continue
		}
		key := "stages." + name
		if len(st.Command) == 0 {
			add(ports.SeverityError, "handler_not_found", key+".command is empty", "set the handler's command, for example [\"agent-loop-claude\", \""+name+"\"]")
		} else if st.Runner == profile.RunnerDocker {
			// The command is looked up in the image, not on this host;
			// the daemon and the image are checked below (work plan #165 D1).
		} else if err := findCommand(st.Command[0], filepath.Dir(p.Path)); err != nil {
			add(ports.SeverityError, "handler_not_found", fmt.Sprintf("%s.command: %v", key, err), "install the handler, or fix the command's path")
		} else if hasExtraArgs(name, st.Command) {
			out = append(out, checkArgs(ctx, name, st.Command, filepath.Dir(p.Path))...)
		}
		if err := contract.CheckVersion(st.Contract); err != nil {
			add(ports.SeverityError, "handler_contract_unsupported", fmt.Sprintf("%s.contract: %v", key, err),
				fmt.Sprintf("use a handler written for contract %d.x, up to %s", contract.Major, contract.Version))
		}
		switch st.Runner {
		case profile.RunnerLocal:
			if len(st.Command) > 0 && !runners.Wrapped(st.Command) {
				add(ports.SeverityError, "handler_not_sandboxed", fmt.Sprintf("%s: %q isn't a handler the Claude Code sandbox wraps (%s), and runner is local", key, st.Command[0], strings.Join(runners.WrappedHandlers, ", ")),
					"use a sandboxed handler, or set runner = \"local-unsandboxed\" to opt out (TECHNICAL-SPEC §7.2)")
			}
		case profile.RunnerLocalUnsandboxed:
			add(ports.SeverityWarning, "handler_unsandboxed", fmt.Sprintf("%s runs with runner = \"local-unsandboxed\". %s", key, runners.UnsandboxedWarning),
				"use a sandboxed handler with runner = \"local\"")
		case profile.RunnerDocker:
			// Run by DockerRunner on a worker with the docker capability
			// (#164). The profile load checks that there is an image or an
			// environment; here
			// the daemon must answer (an error, like a missing host
			// handler) and the image should be local (a warning: the
			// first run pulls it).
			if !dockerUp() {
				add(ports.SeverityError, "docker_unreachable", key+" runs in docker, and the Docker daemon doesn't answer on this host",
					"start Docker, or run the stage on a host where it is available")
			} else if st.Image == "" {
				// The project's environment, checked once for the project.
			} else if !runners.DockerImagePresent(ctx, dockerCommand, st.Image) {
				add(ports.SeverityWarning, "image_not_local", fmt.Sprintf("%s.image %q isn't on this host, so the first run pulls it", key, st.Image),
					"docker pull "+st.Image)
			} else if label, err := runners.DockerImageBaseLabel(ctx, dockerCommand, st.Image); err == nil && label == "" {
				add(ports.SeverityError, profile.CodeEnvironmentBase, fmt.Sprintf("%s.image: image %s doesn't extend the agent-loop base image", key, st.Image),
					"build it FROM a "+profile.BaseImage+" release that has the label "+runners.BaseLabel)
			}
		default:
			add(ports.SeverityError, "runner_unsupported", fmt.Sprintf("%s.runner = %q isn't available in this release", key, st.Runner),
				"use runner = \"local\" or \"docker\"")
		}
	}
	return out
}

// hasExtraArgs reports whether a stage's command passes its handler
// arguments to check: it has the form `<program> <stage> <args...>`, with
// the stage's own name as command[1] and at least one argument after it,
// as agent-loop-claude's commands do. Any other command, such as
// ["python3", "handler.py"] or ["sh", "-c", "..."], has nothing the check
// is for and isn't checked (owner ruling on work plan #479 D9).
func hasExtraArgs(stage string, command []string) bool {
	return len(command) > 2 && command[1] == stage
}

// checkArgs runs the handler's argument check (INTEGRATION-SPEC §3.5):
// `<command[0]> check-args <stage> <command[2:]...>`, in dir, the way init
// runs `init --check`. Exit 0 accepts and 64 means the program has no such
// check; any other exit is stage_args_refused, with the hook's stderr,
// redacted and indented. A check that can't start or runs past the limit
// is the warning stage_args_unchecked (work plan #479 D5 to D7).
func checkArgs(ctx context.Context, stage string, command []string, dir string) []ports.Problem {
	key := "stages." + stage + ".command"
	prog := command[0]
	args := []string{"check-args", stage}
	if len(command) > 2 {
		args = append(args, command[2:]...)
	}
	// A relative path names a file in the repository, as findCommand
	// resolves it; the hook runs in dir, so it starts there too.
	res, err := runHookForm(ctx, prog, args, dir, hookEnv(os.Environ()), hookCheckStderr, nil, nil)
	red := secrets.NewRedactor()
	switch {
	case err != nil:
		return []ports.Problem{{Severity: ports.SeverityWarning, Code: "stage_args_unchecked",
			Message: fmt.Sprintf("%s: %s check-args couldn't run: %s", key, prog, red.Redact(err.Error())),
			Hint:    "make sure the handler can start; a run still refuses arguments it doesn't accept"}}
	case res.timedOut:
		return []ports.Problem{{Severity: ports.SeverityWarning, Code: "stage_args_unchecked",
			Message: fmt.Sprintf("%s: %s check-args ran past %s and was stopped", key, prog, hookTimeout),
			Hint:    "make sure the handler's check-args answers; a run still refuses arguments it doesn't accept"}}
	case res.code == 0 || res.code == HookNoSetup:
		return nil
	}
	msg := fmt.Sprintf("%s: %s check-args refused the arguments (exit %d)", key, prog, res.code)
	var lines []string
	for _, l := range strings.Split(strings.TrimRight(red.Redact(res.output), "\n"), "\n") {
		if strings.TrimSpace(l) != "" {
			lines = append(lines, "        "+l)
		}
	}
	if len(lines) > 0 {
		msg += ":\n" + strings.Join(lines, "\n")
	}
	return []ports.Problem{{Severity: ports.SeverityError, Code: "stage_args_refused", Message: msg,
		Hint: "fix the stage's command; the handler's documentation lists the arguments it accepts"}}
}

// findCommand resolves a handler command as the runner would start it in
// the repository's tree (work plan #23 D3).
func findCommand(cmd, repo string) error {
	path := cmd
	switch {
	case filepath.IsAbs(cmd):
	case strings.ContainsRune(cmd, '/'):
		path = filepath.Join(repo, cmd)
	default:
		if _, err := exec.LookPath(cmd); err != nil {
			return fmt.Errorf("%q isn't on PATH", cmd)
		}
		return nil
	}
	fi, err := os.Stat(path)
	switch {
	case err != nil:
		return fmt.Errorf("%s doesn't exist", path)
	case fi.IsDir() || fi.Mode()&0o111 == 0:
		return fmt.Errorf("%s isn't an executable file", path)
	}
	return nil
}

// checkCapabilities compares what the profile needs with what the tracker
// supports (TECHNICAL-SPEC §5, work plan #23 D9).
func checkCapabilities(p *profile.Profile, caps ports.TrackerCaps) []ports.Problem {
	var out []ports.Problem
	if !caps.NativeDependencies {
		out = append(out, ports.Problem{Severity: ports.SeverityWarning, Code: "dependencies_unsupported",
			Message: "the tracker has no native dependencies, so no item waits for another (FR-2 AC1)",
			Hint:    "use a tracker adapter with native dependencies"})
	}
	if !caps.StatusMarkers {
		var ms []string
		for m, mm := range p.Markers {
			if mm.Status != "" {
				ms = append(ms, m)
			}
		}
		sort.Strings(ms)
		for _, m := range ms {
			out = append(out, ports.Problem{Severity: ports.SeverityError, Code: "status_markers_unsupported",
				Message: fmt.Sprintf("marker %s maps to a workflow status, which the tracker doesn't support", m),
				Hint:    fmt.Sprintf("map markers.%s to a label", m)})
		}
	}
	return out
}

func portMarkers(p *profile.Profile) map[ports.Marker]ports.MarkerMapping {
	out := map[ports.Marker]ports.MarkerMapping{}
	for m, mm := range p.Markers {
		out[ports.Marker(m)] = ports.MarkerMapping{Label: mm.Label, Status: mm.Status}
	}
	return out
}

func portOwners(p *profile.Profile) []ports.OwnerAccount {
	out := make([]ports.OwnerAccount, len(p.Identities.Owners))
	for i, o := range p.Identities.Owners {
		out[i] = ports.OwnerAccount{Login: o.Login, ID: o.ID}
	}
	return out
}

func portIdentities(p *profile.Profile) ports.ProfileIdentities {
	return ports.ProfileIdentities{Coder: p.Identities.Coder, Reviewer: p.Identities.Reviewer, Loop: p.Identities.Loop}
}

func trackerProfile(p *profile.Profile) ports.ProfileTracker {
	return ports.ProfileTracker{Adapter: p.Tracker.Adapter, Repo: p.Tracker.Repo, Markers: portMarkers(p),
		Identities: portIdentities(p), Owners: portOwners(p)}
}

func hostProfile(p *profile.Profile) ports.ProfileCodeHost {
	apps := make([]string, len(p.ReleaseApps))
	for i, a := range p.ReleaseApps {
		apps[i] = fmt.Sprint(a)
	}
	return ports.ProfileCodeHost{Adapter: p.CodeHost.Adapter, Repo: p.CodeHost.Repo, BaseBranch: p.BaseBranch,
		BranchPrefix: p.BranchPrefix, Markers: portMarkers(p), Identities: portIdentities(p), Owners: portOwners(p),
		Gates: slices.Clone(p.Gates), ManualCommentBots: slices.Clone(p.ManualCommentBots),
		MergeMethod: ports.MergeMethod(p.MergeMethod), ReleaseApps: apps}
}

// printProblems prints the report and returns the exit code (work plan #23
// D1, D2).
func printProblems(w io.Writer, name string, probs []ports.Problem) int {
	errs, warns := 0, 0
	for _, p := range probs {
		if p.Severity == ports.SeverityError {
			errs++
		} else {
			warns++
		}
		fmt.Fprintf(w, "%-7s %s: %s\n", p.Severity, p.Code, p.Message)
		if p.Hint != "" {
			fmt.Fprintf(w, "        fix: %s\n", p.Hint)
		}
	}
	fmt.Fprintf(w, "%s: %d error(s), %d warning(s)\n", name, errs, warns)
	if errs > 0 {
		return 1
	}
	return 0
}
