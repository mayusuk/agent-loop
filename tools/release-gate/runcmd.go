package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mayusuk/agent-loop/internal/ports"
	"github.com/mayusuk/agent-loop/internal/profile"
	"github.com/mayusuk/agent-loop/internal/releasegate"
	"github.com/mayusuk/agent-loop/internal/secrets"
	"github.com/mayusuk/agent-loop/internal/workspace"
)

type runOptions struct {
	cfg     releasegate.Config
	backend string
	envFile string
	workDir string
	tiers   string
	// release is --release: major, minor or a tag (#392).
	release   string
	filter    string
	out       string
	serverCmd []string
	// dockerImage is tier 4's image for the docker runner.
	dockerImage string
	// seedDir and deployCfg are what reset needs: the e2e seed, and the
	// deployment config agent-loop init repairs the rulesets with.
	seedDir, deployCfg string
}

// userCacheDir is os.UserCacheDir; the tests point it at a temporary
// directory so they never write the real gate work dir (issue #421).
var userCacheDir = os.UserCacheDir

// defaultWorkDir is the absolute work directory: --work-dir resolved
// against the current directory, or the default under the user cache
// directory. init resolves the clone paths it is given, so a relative one
// here would register profiles it then refuses (issue #316).
func defaultWorkDir(workDir string) (string, error) {
	if workDir == "" {
		cache, err := userCacheDir()
		if err != nil {
			return "", err
		}
		workDir = filepath.Join(cache, "agent-loop-release-gate")
	}
	return filepath.Abs(workDir)
}

// cloneDir is where setup keeps the clone of a repository.
func cloneDir(workDir, full string) string {
	return filepath.Join(workDir, strings.ReplaceAll(full, "/", "_"))
}

// parseTiers reads --tiers: tier numbers, the sub-tier 3gatefix, and for
// tier 4 the sub-tiers 4local, 4docker, 4mint and 4projects, so each run can be
// its own Actions job (work plan #274 D12, #430 D1, #489 D5, #671 D1). A bare 3 or 4 runs all
// of that tier.
func parseTiers(s string) ([]int, []string, error) {
	if s == "" {
		return nil, nil, nil
	}
	var out []int
	var subs []string
	whole := map[string]bool{}
	tierSubs := map[string][]string{"3": releasegate.Tier3Subs, "4": releasegate.Tier4Subs}
	for _, f := range strings.Split(s, ",") {
		f = strings.TrimSpace(f)
		if len(f) > 1 && tierSubs[f[:1]] != nil {
			tier, sub := f[:1], f[1:]
			if !slices.Contains(tierSubs[tier], sub) {
				return nil, nil, fmt.Errorf("--tiers: %q is not a tier or sub-tier (3gatefix, 4local, 4docker, 4mint, 4projects)", f)
			}
			subs = append(subs, sub)
			f = tier
		} else if tierSubs[f] != nil {
			whole[f] = true
		}
		n, err := strconv.Atoi(f)
		if err != nil || n < 0 || n > 4 {
			return nil, nil, fmt.Errorf("--tiers: %q is not a tier from 0 to 4", f)
		}
		if !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	// A bare tier runs all of it: drop its sub-tiers.
	subs = slices.DeleteFunc(subs, func(sub string) bool {
		return (whole["3"] && slices.Contains(releasegate.Tier3Subs, sub)) || (whole["4"] && slices.Contains(releasegate.Tier4Subs, sub))
	})
	if len(subs) == 0 {
		subs = nil
	}
	return out, subs, nil
}

// runTiers is `release-gate run`: it builds the binaries, runs the tiers and
// writes the report. It returns an error when the gate did not pass, but
// writes the report either way.
func runTiers(ctx context.Context, o runOptions, stdout, stderr io.Writer) error {
	subset, subs, err := parseTiers(o.tiers)
	if err != nil {
		return err
	}
	kind, err := releasegate.ReleaseKind(orDefault(o.release, releasegate.ReleaseMinor))
	if err != nil {
		return fmt.Errorf("--release: %w", err)
	}
	sec := profile.Secrets{Backend: profile.SecretsKeychain}
	switch o.backend {
	case "keychain":
	case "env-file":
		abs, err := filepath.Abs(o.envFile)
		if err != nil || o.envFile == "" {
			return errors.New("--secrets env-file needs --secrets-file")
		}
		sec = profile.Secrets{Backend: profile.SecretsEnvFile, Path: abs}
	default:
		return fmt.Errorf("--secrets must be keychain or env-file, not %q", o.backend)
	}
	workDir, err := defaultWorkDir(o.workDir)
	if err != nil {
		return err
	}
	tmp, err := os.MkdirTemp("", "alg")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	// The run's own deployment config for reset's init, in its run
	// directory: no other process writes it (issue #421).
	initCfg, err := runDeployment(tmp, o)
	if err != nil {
		return err
	}
	bin := filepath.Join(tmp, "agent-loop")
	if err := runCmd(ctx, stdout, stderr, "", "go", "build", "-o", bin, "./cmd/agent-loop"); err != nil {
		return err
	}
	claude := filepath.Join(tmp, "agent-loop-claude")
	if err := runCmd(ctx, stdout, stderr, "", "go", "build", "-o", claude, "./handlers/cmd/agent-loop-claude"); err != nil {
		return err
	}
	if err := handlerFirstOnPath(tmp); err != nil {
		return err
	}
	backend, err := secrets.Open(sec)
	if err != nil {
		return err
	}
	apps, err := secrets.NewGitHubApps(backend, profile.Identities{
		Coder: "secret://github-app/coder", Reviewer: "secret://github-app/reviewer", Loop: "secret://github-app/loop",
	}, secrets.NewRedactor())
	if err != nil {
		return err
	}
	apps.BaseURL = o.cfg.API
	cfg := o.cfg

	r := &releasegate.Runner{
		Dir:     tmp,
		Base:    filepath.Join(cloneDir(workDir, cfg.SandboxRepo()), ".agent-loop.toml"),
		Secrets: releasegate.SecretsSource{Backend: sec.Backend, Path: sec.Path},
		Out:     stdout,
		// Tier 4 (work plan #274 D10).
		E2EBase:       filepath.Join(cloneDir(workDir, cfg.E2ERepo()), ".agent-loop.toml"),
		ClaudeHandler: claude,
		DockerImage:   o.dockerImage,
	}
	cmd := o.serverCmd
	if len(cmd) == 0 || strings.Join(cmd, " ") == "agent-loop server start" {
		cmd = []string{bin, "server", "start"}
	}
	r.StartTemporal = startTemporal
	r.ProjectImage = projectImage(orDefault(o.seedDir, "testdata/e2e-project"), func(ctx context.Context, args ...string) error {
		return runCmdTail(ctx, stdout, stderr, "", "docker", args...)
	})
	r.Scrub = releasegate.SecretValues(ctx, backend.Get)
	r.AgentVar = releasegate.ChooseAgentCredential(ctx, backend.Get)
	r.StartServer = releasegate.ExecServer{Cmd: cmd}.Start
	r.GoTest = func(ctx context.Context, run releasegate.Run, env []string) ([]byte, error) {
		ctx, cancel := context.WithTimeout(ctx, run.Timeout+2*time.Minute)
		defer cancel()
		c := exec.CommandContext(ctx, "go", "test", "-json", "-count=1", "-timeout", run.Timeout.String(), "-run", run.Pattern, run.Pkg)
		c.Env = releasegate.ChildEnv(os.Environ(), env)
		c.Stderr = stderr
		return c.Output() // the JSON is on stdout even when tests fail
	}
	r.Env = func(ctx context.Context, tier int) ([]string, error) {
		repo := cfg.SandboxRepo()
		if tier == 4 {
			repo = cfg.E2ERepo() // tier 4 runs on the e2e project
		}
		env, vals, err := liveEnv(ctx, cfg, repo, backend, apps)
		r.Scrub = append(r.Scrub, vals...)
		return env, err
	}
	g := &releasegate.Gate{Cfg: cfg, Apps: apps, Open: func(full string) *releasegate.Repo {
		return &releasegate.Repo{API: cfg.API, Full: full, Token: ""}
	}}
	// Every run starts from reset repositories (issue #330). The gate is
	// built when the reset runs, so tier 0 failures never reach it.
	r.Reset = func(ctx context.Context) ([]string, error) {
		tok, err := backend.Get(ctx, "gate/owner_token")
		if err != nil {
			return nil, fmt.Errorf("the owner token for reset: %w", err)
		}
		rg := &releasegate.Gate{Cfg: cfg, Out: stdout, Seed: os.DirFS(orDefault(o.seedDir, "testdata/e2e-project")),
			Open: func(full string) *releasegate.Repo { return &releasegate.Repo{API: cfg.API, Full: full, Token: tok} }}
		if rg.OwnerLogin, rg.OwnerID, err = ownerAccount(ctx); err != nil {
			return nil, err
		}
		if rg.Init, err = setupInit(stdout, stderr, o.workDir, o.backend, o.envFile, initCfg, bin, backend); err != nil {
			return nil, err
		}
		return rg.ResetAll(ctx)
	}
	r.Checks = preflightChecks(ctx, o, r, g, backend, apps, bin, workDir, stdout, stderr)

	tools := toolVersions(ctx, bin)
	commit := strings.TrimSpace(cmdOutput(ctx, "git", "rev-parse", "HEAD"))
	r.Dirty = strings.TrimSpace(cmdOutput(ctx, "git", "status", "--porcelain")) != ""
	if r.Dirty {
		fmt.Fprintln(stderr, "the work tree has uncommitted changes: this run is recorded as dirty and can never be a pass")
	}
	r.Subs = subs
	r.Release = kind
	if subset == nil {
		fmt.Fprintf(stdout, "a %s release: tiers %s\n", kind, releasegate.JoinTiers(releasegate.TiersFor(kind)))
	}
	// The run directory is removed on return; the logs are kept beside the
	// report (issue #359 part 2).
	r.LogDir, r.LogRel = filepath.Join(o.out, "release-gate-logs"), "release-gate-logs"
	// The workers the live tests start keep each handler run under the
	// default workspace root's results (cmd/agent-loop wire.go); the gate
	// keeps the runs that did not end done (issue #404).
	if root, err := workspace.DefaultRoot(); err == nil {
		r.RunsDir = filepath.Join(root, "results")
	}
	r.Filter = o.filter
	res := r.Execute(ctx, subset, commit, tools)
	if err := releasegate.WriteReport(o.out, res, r.Scrub); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "wrote %s and %s\n", filepath.Join(o.out, "release-gate-report.md"), filepath.Join(o.out, "release-gate-result.json"))
	return gateExit(res, stdout)
}

// runDeployment is the deployment config a gate run's reset runs init
// with: --config when given, else one written in the run's own directory
// (removed when the run ends), never the shared work dir's, which setup, a
// standalone reset or another process may rewrite (issue #421, work plan
// D1).
func runDeployment(runDir string, o runOptions) (string, error) {
	if o.deployCfg != "" {
		return o.deployCfg, nil
	}
	return gateDeployment(filepath.Join(runDir, "init"), o.backend, o.envFile)
}

// gateExit is the exit status of `release-gate run` for a result: an error
// for a failed or dirty run, nil for a pass or a passing subset (work plan
// #276 D7).
func gateExit(res releasegate.Result, stdout io.Writer) error {
	switch {
	case res.FirstFailure != "":
		return fmt.Errorf("the gate failed: %s", res.FirstFailure)
	case res.Dirty:
		return errors.New("the work tree is dirty: the run is not a pass")
	case !res.Complete:
		// A subset that passed is a success for its Actions job, but
		// never a pass: merge and status --post need every tier (#276 D7).
		fmt.Fprintln(stdout, "partial run: every tier it ran passed, but a partial run is not a pass")
	}
	return nil
}

func cmdOutput(ctx context.Context, name string, args ...string) string {
	out, err := exec.CommandContext(ctx, name, args...).Output()
	if err != nil {
		return "unknown"
	}
	return string(out)
}

func toolVersions(ctx context.Context, bin string) map[string]string {
	first := func(s string) string { s, _, _ = strings.Cut(strings.TrimSpace(s), "\n"); return s }
	return map[string]string{
		"go":         first(cmdOutput(ctx, "go", "version")),
		"agent-loop": first(cmdOutput(ctx, bin, "version")),
		"docker":     first(cmdOutput(ctx, "docker", "--version")),
		"git":        first(cmdOutput(ctx, "git", "--version")),
	}
}

// tier2Uses is the token use each tier 2 identity gets. The live harness hands
// the adapter one token per identity, so each gets its worker scope (INTEGRATION-SPEC
// §9.1): CODER opens the change and pushes, which the push use (pull_requests
// read) cannot do (#322).
var tier2Uses = []struct {
	id   ports.Identity
	use  secrets.Use
	role string
}{
	{ports.IdentityCoder, secrets.UseCoderWorker, "CODER"},
	{ports.IdentityReviewer, secrets.UseReviewerWorker, "REVIEWER"},
	{ports.IdentityLoop, secrets.UseLoop, "LOOP"},
}

// liveEnv builds the variables the live tests read (docs/LIVE-SCENARIO.md),
// from the secrets. It returns every secret value too, for scrubbing.
func liveEnv(ctx context.Context, cfg releasegate.Config, repo string, b secrets.Backend, apps *secrets.GitHubApps) (env, values []string, err error) {
	get := func(name string) string {
		v, e := b.Get(ctx, name)
		if e != nil {
			err = errors.Join(err, fmt.Errorf("secret %s: %w", name, e))
		}
		values = append(values, v)
		return v
	}
	owner, human, bot := get("gate/owner_token"), get("gate/human_token"), get("gate/bot_token")
	if err != nil {
		return nil, values, err
	}
	humanID, err := userID(ctx, cfg.API, owner, cfg.Human)
	if err != nil {
		return nil, values, err
	}
	env = []string{
		"AGENT_LOOP_GITHUB_REPO=" + repo, "AGENT_LOOP_GITHUB_API=" + cfg.API,
		"AGENT_LOOP_GITHUB_OWNER_TOKEN=" + owner, "AGENT_LOOP_GITHUB_OWNER_LOGIN=" + cfg.Owner,
		"AGENT_LOOP_GITHUB_HUMAN_TOKEN=" + human, "AGENT_LOOP_GITHUB_HUMAN_LOGIN=" + cfg.Human, "AGENT_LOOP_GITHUB_HUMAN_ID=" + humanID,
		"AGENT_LOOP_GITHUB_BOT_TOKEN=" + bot, "AGENT_LOOP_GITHUB_BOT_LOGIN=" + cfg.Bot,
	}
	for _, a := range tier2Uses {
		_, scope, e := secrets.ScopeFor(a.use, repo)
		if e != nil {
			return nil, values, e
		}
		tok, e := apps.Token(ctx, a.id, scope)
		if e != nil {
			return nil, values, fmt.Errorf("%s app token: %w", a.id, e)
		}
		info, e := apps.App(ctx, a.id)
		if e != nil {
			return nil, values, fmt.Errorf("%s app: %w", a.id, e)
		}
		values = append(values, tok.Secret())
		env = append(env, "AGENT_LOOP_GITHUB_"+a.role+"_TOKEN="+tok.Secret(), "AGENT_LOOP_GITHUB_"+a.role+"_LOGIN="+info.Slug+"[bot]",
			"AGENT_LOOP_GITHUB_"+a.role+"_APP_ID="+strconv.FormatInt(info.ID, 10))
	}
	return env, values, nil
}

func userID(ctx context.Context, api, token, login string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimSuffix(api, "/")+"/users/"+url.PathEscape(login), nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		return "", fmt.Errorf("reading the HUMAN account: %w", err)
	}
	defer resp.Body.Close()
	var u struct {
		ID int64 `json:"id"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&u) != nil || u.ID == 0 {
		return "", fmt.Errorf("reading the HUMAN account %s: %s", login, resp.Status)
	}
	return strconv.FormatInt(u.ID, 10), nil
}

// preflightChecks are tier 0's checks (TECHNICAL-SPEC §14). The server start
// is added by the runner.
func preflightChecks(ctx context.Context, o runOptions, r *releasegate.Runner, g *releasegate.Gate, b secrets.Backend, apps *secrets.GitHubApps, bin, workDir string, stdout, stderr io.Writer) []releasegate.Check {
	cs := []releasegate.Check{
		{Name: "secrets are present", Do: func(ctx context.Context) error { return releasegate.CheckSecrets(ctx, b.Get) }},
		{Name: "the owner token works", Do: func(ctx context.Context) error {
			tok, err := b.Get(ctx, "gate/owner_token")
			if err != nil {
				return err
			}
			g.Open = func(full string) *releasegate.Repo { return &releasegate.Repo{API: o.cfg.API, Full: full, Token: tok} }
			return checkAccounts(ctx, o.cfg, tok)
		}},
	}
	for _, full := range o.cfg.Repos() {
		base := filepath.Join(cloneDir(workDir, full), ".agent-loop.toml")
		name := strings.ReplaceAll(full, "/", "_")
		cs = append(cs,
			releasegate.Check{Name: "apps and accounts on " + full, Do: func(ctx context.Context) error { return g.CheckRepo(ctx, full) }},
			releasegate.Check{Name: "agent-loop init --check on " + full, Do: func(ctx context.Context) error {
				if err := releasegate.UseSharedIdentities(base); err != nil {
					return fmt.Errorf("the sandbox profile: %w (run release-gate setup)", err)
				}
				dep, err := r.CheckConfig(ctx, "pre-"+name, base)
				if err != nil {
					return err
				}
				return checkCmd(ctx, bin, "init", "--check", "--repo-dir", cloneDir(workDir, full), "--config", dep)
			}},
			releasegate.Check{Name: "agent-loop project validate on " + full, Do: func(ctx context.Context) error {
				dep, project, err := r.PlainConfig(ctx, "pre-"+name, base)
				if err != nil {
					return err
				}
				return checkCmd(ctx, bin, "project", "validate", "--config", dep, project)
			}},
		)
	}
	return append(cs,
		releasegate.Check{Name: "Docker answers", Do: func(ctx context.Context) error {
			return runCmd(ctx, io.Discard, io.Discard, "", "docker", "info")
		}},
		releasegate.Check{Name: "the temporal CLI is on PATH", Do: func(ctx context.Context) error {
			if _, err := exec.LookPath("temporal"); err != nil {
				return errors.New("the temporal CLI is not on PATH: every scenario server runs on its own Temporal dev server (brew install temporal)")
			}
			return nil
		}},
	)
}

// versioningArgs turn on worker versioning and workflow Update on a dev
// server, as internal/workflows/live_temporal_test.go does.
var versioningArgs = []string{
	"--dynamic-config-value", "system.enableDeploymentVersions=true",
	"--dynamic-config-value", "frontend.workerVersioningWorkflowAPIs=true",
	"--dynamic-config-value", "frontend.workerVersioningDataAPIs=true",
	"--dynamic-config-value", "frontend.enableUpdateWorkflowExecution=true",
}

// startTemporal starts an in-memory Temporal dev server on a free port,
// with the versioning dynamic config `server start` needs, and returns its
// address and stop function (D9).
func startTemporal(ctx context.Context, dir string) (string, func() error, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", nil, err
	}
	addr := l.Addr().String()
	port := addr[strings.LastIndex(addr, ":")+1:]
	l.Close()
	log, err := os.Create(filepath.Join(dir, "temporal.log"))
	if err != nil {
		return "", nil, err
	}
	args := append([]string{"server", "start-dev", "--headless", "--ip", "127.0.0.1", "--port", port}, versioningArgs...)
	c := exec.Command("temporal", args...)
	c.Stdout, c.Stderr = log, log
	if err := c.Start(); err != nil {
		log.Close()
		return "", nil, err
	}
	exited := make(chan struct{})
	go func() { c.Wait(); close(exited) }()
	stop := func() error {
		defer log.Close()
		select {
		case <-exited:
			return nil
		default:
		}
		c.Process.Signal(os.Interrupt)
		select {
		case <-exited:
		case <-time.After(15 * time.Second):
			c.Process.Kill()
			<-exited
		}
		return nil
	}
	deadline := time.After(60 * time.Second)
	for {
		if conn, err := net.DialTimeout("tcp", addr, time.Second); err == nil {
			conn.Close()
			return addr, stop, nil
		}
		select {
		case <-exited:
			return "", nil, errors.New("temporal server start-dev exited; see temporal.log")
		case <-deadline:
			stop()
			return "", nil, fmt.Errorf("Temporal did not answer at %s within 60s", addr)
		case <-ctx.Done():
			stop()
			return "", nil, ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
}

// handlerFirstOnPath puts dir, which holds the agent-loop-claude this run
// built, first on the process's PATH (issue #307). The profiles name
// agent-loop-claude, which tier 0's init --check and project validate look
// up on PATH; every child the run starts inherits it, so the whole run uses
// this commit's handler rather than whatever is installed. The local runner
// is given the binary's path as well (Runner.ClaudeHandler), and the docker
// runner uses the image's own copy.
func handlerFirstOnPath(dir string) error {
	return os.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// ProjectImageTag is the image the gate builds from the e2e seed's
// Dockerfile.agent-loop for tier 4's docker runner (issue #404).
const ProjectImageTag = "agent-loop-e2e-project:gate"

// projectImage builds the e2e project's image, the base image plus the
// project's toolchain (TECHNICAL-SPEC T10), with the seed as the build
// context, without the layer cache (#451 D3). docker runs a docker CLI
// command.
func projectImage(seed string, docker func(ctx context.Context, args ...string) error) func(context.Context, string) (string, error) {
	return func(ctx context.Context, base string) (string, error) {
		err := docker(ctx, "build", "--no-cache", "-f", filepath.Join(seed, releasegate.ProjectDockerfile),
			"--build-arg", "BASE="+base, "-t", ProjectImageTag, seed)
		if err != nil {
			return "", err
		}
		return ProjectImageTag, nil
	}
}
