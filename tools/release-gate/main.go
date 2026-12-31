// Command release-gate sets up and resets the release gate's two
// repositories (release-gate plan T3). Later subcommands run the tiers.
//
//	release-gate setup
//	release-gate reset [owner/name ...]
//	release-gate run [--release major|minor|<tag>] [--tiers 0,1,2,3] [--run <tier 2 case regexp>]
//	release-gate manifests <dir>
//	release-gate merge [--release major|minor|<tag>] --out <dir> <result.json | dir>...
//	release-gate status --post | --check <tag>
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/mayusuk/agent-loop/internal/ports"
	"github.com/mayusuk/agent-loop/internal/profile"
	"github.com/mayusuk/agent-loop/internal/releasegate"
	"github.com/mayusuk/agent-loop/internal/secrets"
)

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "usage: release-gate setup|reset|run|manifests|merge|status [flags]")
		return 2
	}
	cmd, args := args[0], args[1:]
	if cmd == "status" {
		return statusCmd(args, stdout, stderr)
	}
	if cmd == "merge" {
		return mergeCmd(args, stdout, stderr)
	}
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	fs.SetOutput(stderr)
	var (
		cfg       releasegate.Config
		backend   = fs.String("secrets", "keychain", "where the apps' keys are: keychain or env-file")
		envFile   = fs.String("secrets-file", "", "the env file, for --secrets env-file")
		seedDir   = fs.String("seed-dir", "testdata/e2e-project", "the e2e project's seed")
		workDir   = fs.String("work-dir", "", "where setup keeps its clones (default the user cache directory)")
		binary    = fs.String("agent-loop", "agent-loop", "the agent-loop binary setup runs init with")
		deployCf  = fs.String("config", "", "the deployment config init uses (default the gate's own: <work-dir>/deployment.toml for setup and reset, one in the run's directory for run; never the user's default deployment)")
		tiers     = fs.String("tiers", "", "run only: the tiers to run, such as 0,1, or 4local, 4docker, 4mint or 4projects for one tier-4 run (default the tiers --release needs; a subset is never a pass)")
		release   = fs.String("release", releasegate.ReleaseMinor, "run only: the release kind, major (tiers 0-4) or minor (tiers 0,1,2,4), or the tag vX.Y.Z, whose kind is major when X >= 1 and Y and Z are 0")
		filter    = fs.String("run", "", "run only: a regular expression that narrows tier 2 to the conformance cases it matches, such as '^TestC(7|14)_' (a filtered run is never a pass)")
		outDir    = fs.String("out", ".", "run only: where release-gate-report.md and release-gate-result.json go")
		dockerImg = fs.String("docker-image", "ghcr.io/mayusuk/agent-loop-base:latest", "run only: tier 4's base image for the docker runner (it must hold agent-loop-claude), such as agent-loop-base:dev; the gate builds the e2e project's image (Go) on it")
		serverCmd = fs.String("server-cmd", "agent-loop server start", "run only: the server command, to which --config is added")
	)
	fs.StringVar(&cfg.API, "api", envOr("AGENT_LOOP_GITHUB_API", "https://api.github.com"), "the GitHub API base")
	fs.StringVar(&cfg.Owner, "owner", os.Getenv("AGENT_LOOP_GATE_OWNER"), "the owner account that holds both repositories")
	fs.StringVar(&cfg.Human, "human", os.Getenv("AGENT_LOOP_GATE_HUMAN"), "the HUMAN account's login")
	fs.StringVar(&cfg.Bot, "bot", os.Getenv("AGENT_LOOP_GATE_BOT"), "the BOT account's login")
	fs.StringVar(&cfg.Adopt, "adopt", "", "setup only: an existing repository (owner/name) without the gate topic that setup may tag anyway")
	fs.StringVar(&cfg.Sandbox, "sandbox", "", "the sandbox repository's name (default agent-loop-sandbox)")
	fs.StringVar(&cfg.E2E, "e2e", "", "the e2e project's name (default agent-loop-e2e-project)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	cfg = cfg.WithDefaults()
	ctx := context.Background()

	if cmd == "manifests" {
		if fs.NArg() != 1 {
			fmt.Fprintln(stderr, "usage: release-gate manifests <dir>")
			return 2
		}
		return report(stderr, writeManifests(fs.Arg(0)))
	}
	if cmd == "run" {
		if err := cfg.Validate(); err != nil {
			fmt.Fprintf(stderr, "release-gate: %v\n", err)
			return 2
		}
		o := runOptions{cfg: cfg, backend: *backend, envFile: *envFile, workDir: *workDir, tiers: *tiers, release: *release, filter: *filter,
			out: *outDir, serverCmd: strings.Fields(*serverCmd), dockerImage: *dockerImg, seedDir: *seedDir, deployCfg: *deployCf}
		return report(stderr, runTiers(ctx, o, stdout, stderr))
	}
	if cmd != "setup" && cmd != "reset" {
		fmt.Fprintf(stderr, "release-gate: unknown command %q\n", cmd)
		return 2
	}
	if cmd == "reset" {
		// Reset needs no accounts; only the owner and repositories matter.
		cfg.Human, cfg.Bot = orDefault(cfg.Human, "-"), orDefault(cfg.Bot, "-")
	}
	if err := cfg.Validate(); err != nil {
		fmt.Fprintf(stderr, "release-gate: %v\n", err)
		return 2
	}
	token, err := ownerToken(ctx)
	if err != nil {
		fmt.Fprintf(stderr, "release-gate: %v\n", err)
		return 1
	}
	if cmd == "setup" {
		if err := checkAccounts(ctx, cfg, token); err != nil {
			fmt.Fprintf(stderr, "release-gate: %v\n", err)
			return 1
		}
	}
	g := &releasegate.Gate{
		Cfg:  cfg,
		Out:  stdout,
		Seed: os.DirFS(*seedDir),
		Open: func(full string) *releasegate.Repo {
			return &releasegate.Repo{API: cfg.API, Full: full, Token: token}
		},
		Create: func(ctx context.Context, full string) error {
			return runCmd(ctx, stdout, stderr, "", "gh", "repo", "create", full, "--private", "--add-readme")
		},
	}
	apps, sb, err := openApps(*backend, *envFile, cfg.API)
	if err != nil {
		fmt.Fprintf(stderr, "release-gate: %v\n", err)
		return 1
	}
	if cmd == "setup" {
		g.Apps = apps
		if g.OwnerLogin, g.OwnerID, err = ownerAccount(ctx); err != nil {
			fmt.Fprintf(stderr, "release-gate: %v\n", err)
			return 1
		}
		if g.Init, err = setupInit(stdout, stderr, *workDir, *backend, *envFile, *deployCf, *binary, sb); err != nil {
			fmt.Fprintf(stderr, "release-gate: %v\n", err)
			return 1
		}
		return report(stderr, g.Setup(ctx))
	}
	repos := fs.Args()
	if len(repos) == 0 {
		repos = cfg.Repos()
	}
	// Check every argument first, so a typo resets nothing.
	var refused []error
	for _, full := range repos {
		refused = append(refused, g.CheckResettable(ctx, full))
	}
	if err := errors.Join(refused...); err != nil {
		return report(stderr, err)
	}
	if err := checkAccounts(ctx, cfg, token); err != nil {
		fmt.Fprintf(stderr, "release-gate: %v\n", err)
		return 1
	}
	// Reset re-pushes a changed seed, whose profile names the owner account.
	if g.OwnerLogin, g.OwnerID, err = ownerAccount(ctx); err != nil {
		fmt.Fprintf(stderr, "release-gate: %v\n", err)
		return 1
	}
	// Reset also repairs the rulesets, through agent-loop init (issue #330).
	if g.Init, err = setupInit(stdout, stderr, *workDir, *backend, *envFile, *deployCf, *binary, sb); err != nil {
		fmt.Fprintf(stderr, "release-gate: %v\n", err)
		return 1
	}
	var errs []error
	for _, full := range repos {
		_, err := g.Reset(ctx, full)
		errs = append(errs, err)
	}
	return report(stderr, errors.Join(errs...))
}

func report(stderr io.Writer, err error) int {
	if err != nil {
		fmt.Fprintf(stderr, "release-gate: %v\n", err)
		return 1
	}
	return 0
}

func envOr(name, def string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return def
}

func orDefault(v, def string) string {
	if v == "" {
		return def
	}
	return v
}

// ownerToken is the owner's token: AGENT_LOOP_GITHUB_OWNER_TOKEN (the
// variable the live tests use), else the gh CLI's.
func ownerToken(ctx context.Context) (string, error) {
	if v := os.Getenv("AGENT_LOOP_GITHUB_OWNER_TOKEN"); v != "" {
		return v, nil
	}
	out, err := exec.CommandContext(ctx, "gh", "auth", "token").Output()
	if err != nil {
		return "", errors.New("no owner token: set AGENT_LOOP_GITHUB_OWNER_TOKEN or run `gh auth login`")
	}
	return strings.TrimSpace(string(out)), nil
}

// ownerAccount (a variable, so tests replace it) is the login and numeric ID of the token's account.
var ownerAccount = func(ctx context.Context) (login, id string, err error) {
	out, err := exec.CommandContext(ctx, "gh", "api", "user", "--jq", `.login + " " + (.id|tostring)`).Output()
	if err != nil {
		return "", "", fmt.Errorf("reading the owner account with gh: %w", err)
	}
	login, id, ok := strings.Cut(strings.TrimSpace(string(out)), " ")
	if !ok {
		return "", "", errors.New("unexpected output from gh api user")
	}
	return login, id, nil
}

// tokenAccount (a variable, so tests replace it) is the login the token
// belongs to, read from the API the gate will write to.
var tokenAccount = func(ctx context.Context, api, token string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimSuffix(api, "/")+"/user", nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/vnd.github+json")
	resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		return "", fmt.Errorf("reading the token's account: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("reading the token's account: %s", resp.Status)
	}
	var u struct {
		Login string `json:"login"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&u); err != nil || u.Login == "" {
		return "", errors.New("reading the token's account: unexpected response")
	}
	return u.Login, nil
}

// checkAccounts refuses to go on unless the token's account, gh's account
// and --owner are one account, so no write lands under another identity.
func checkAccounts(ctx context.Context, cfg releasegate.Config, token string) error {
	tokenLogin, err := tokenAccount(ctx, cfg.API, token)
	if err != nil {
		return err
	}
	ghLogin, _, err := ownerAccount(ctx)
	if err != nil {
		return err
	}
	if !strings.EqualFold(tokenLogin, cfg.Owner) || !strings.EqualFold(ghLogin, cfg.Owner) {
		return fmt.Errorf("the owner token is for %q and gh is logged in as %q, but --owner is %q; all three must be the same account", tokenLogin, ghLogin, cfg.Owner)
	}
	return nil
}

func openApps(backend, envFile, api string) (*secrets.GitHubApps, secrets.Backend, error) {
	s := profile.Secrets{Backend: profile.SecretsKeychain}
	switch backend {
	case "keychain":
	case "env-file":
		s = profile.Secrets{Backend: profile.SecretsEnvFile, Path: envFile}
	default:
		return nil, nil, fmt.Errorf("--secrets must be keychain or env-file, not %q", backend)
	}
	b, err := secrets.Open(s)
	if err != nil {
		return nil, nil, err
	}
	apps, err := secrets.NewGitHubApps(b, profile.Identities{
		Coder: "secret://github-app/coder", Reviewer: "secret://github-app/reviewer", Loop: "secret://github-app/loop",
	}, secrets.NewRedactor())
	if err != nil {
		return nil, nil, err
	}
	apps.BaseURL = api
	return apps, b, nil
}

// initRepo clones the repository into the work directory (or updates the
// clone) and runs agent-loop init on it. The clone stays: init registers
// its profile path in the deployment config.
func initRepo(ctx context.Context, stdout, stderr io.Writer, workDir, binary, deployCfg, full string) error {
	if deployCfg == "" {
		// Without --config init uses the user's own deployment and secrets
		// (issue #317). Refuse before anything is cloned or run.
		return errors.New("the gate's own deployment config is missing: agent-loop must never run against the default deployment")
	}
	workDir, err := defaultWorkDir(workDir)
	if err != nil {
		return err
	}
	dir := cloneDir(workDir, full)
	if _, err := os.Stat(filepath.Join(dir, ".git")); err != nil {
		if err := os.MkdirAll(workDir, 0o755); err != nil {
			return err
		}
		if err := runCmdTail(ctx, stdout, stderr, "", "gh", "repo", "clone", full, dir); err != nil {
			return err
		}
	} else {
		// A tracked profile (the e2e seed's) is restored before the pull, in
		// case the rewrite below changed it. The sandbox's is untracked.
		if runCmd(ctx, io.Discard, io.Discard, dir, "git", "ls-files", "--error-unmatch", ".agent-loop.toml") == nil {
			if err := runCmdTail(ctx, stdout, stderr, dir, "git", "checkout", "--", ".agent-loop.toml"); err != nil {
				return err
			}
		}
		if err := runCmdTail(ctx, stdout, stderr, dir, "git", "pull", "--ff-only"); err != nil {
			return err
		}
	}
	prof := filepath.Join(dir, ".agent-loop.toml")
	switch _, err := os.Stat(prof); {
	case os.IsNotExist(err):
		// A fresh sandbox clone has no profile: write one with the shared
		// refs, so init reads and stores the apps where the gate keeps them.
		login, id, err := ownerAccount(ctx)
		if err != nil {
			return err
		}
		if err := os.WriteFile(prof, []byte(releasegate.StarterProfile(full, login, id)), 0o600); err != nil {
			return err
		}
	case err != nil:
		return err
	default:
		if err := releasegate.UseSharedIdentities(prof); err != nil {
			return err
		}
	}
	return runCmdTail(ctx, stdout, stderr, "", binary, "init", "--yes", "--repo-dir", dir, "--config", deployCfg)
}

func runCmd(ctx context.Context, stdout, stderr io.Writer, dir, name string, args ...string) error {
	c := exec.CommandContext(ctx, name, args...)
	c.Dir, c.Stdout, c.Stderr = dir, stdout, stderr
	if err := c.Run(); err != nil {
		return fmt.Errorf("%s %s: %w", name, strings.Join(args[:min(len(args), 2)], " "), err)
	}
	return nil
}

// runCmdTail is runCmd for a command whose failure must be explainable: the
// output goes to stderr, and a failure's error also carries the last lines of
// it, scrubbed with releasegate.Redact (issue #371). The reset's commands
// (clone, pull, init) run through it.
//
// The command's stdout and stderr share one writer, so exec gives the child
// one pipe and the lines keep the order they were written in. With two pipes
// a failing command's last stderr line (usually the reason) could land before
// earlier stdout lines and fall outside the tail (PR #379 review R2).
func runCmdTail(ctx context.Context, _, stderr io.Writer, dir, name string, args ...string) error {
	var out bytes.Buffer
	w := io.MultiWriter(stderr, &out)
	err := runCmd(ctx, w, w, dir, name, args...)
	if err == nil {
		return nil
	}
	// Redact the whole output first, so a key whose BEGIN line falls outside
	// the window is still scrubbed, then take the tail.
	full := strings.TrimRight(releasegate.Redact(out.String(), nil), "\n")
	lines := strings.Split(full, "\n")
	cut := len(lines) > checkOutputLines
	if cut {
		lines = lines[len(lines)-checkOutputLines:]
	}
	tail := releasegate.RedactTail(strings.Join(lines, "\n"), 4000, cut, nil)
	return fmt.Errorf("%w\n%s", err, tail)
}

// checkOutputLines is how much of a failed check command's output its error
// carries into the report.
const checkOutputLines = 40

// checkCmd runs a preflight command and, when it fails, returns an error
// carrying the last lines of what it printed, so the report shows why
// (issue #307) rather than only its exit status.
func checkCmd(ctx context.Context, name string, args ...string) error {
	var out bytes.Buffer
	err := runCmd(ctx, &out, &out, "", name, args...)
	if err == nil {
		return nil
	}
	return fmt.Errorf("%w\n%s", err, tailLines(out.String(), checkOutputLines))
}

// tailLines is the last n lines of s, without trailing blank lines.
func tailLines(s string, n int) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) > n {
		lines = append([]string{"..."}, lines[len(lines)-n:]...)
	}
	return strings.Join(lines, "\n")
}

func writeManifests(dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	for _, id := range []ports.Identity{ports.IdentityCoder, ports.IdentityReviewer, ports.IdentityLoop} {
		b, err := releasegate.Manifest(id)
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, string(id)+".json"), b, 0o644); err != nil {
			return err
		}
	}
	return nil
}

// setupInit builds setup's init step: it makes the work directory absolute,
// defaults --config to the gate's own deployment, and stops before init
// unless the shared apps are in the secrets init will read (the --config
// file's own when one is given, else the --secrets ones). The default
// config is written only when the first init runs, so a reset refused
// before then writes nothing (issue #421, work plan D2).
func setupInit(stdout, stderr io.Writer, workDir, backend, envFile, deployCfg, binary string, sb secrets.Backend) (func(ctx context.Context, full string) error, error) {
	wd, err := defaultWorkDir(workDir)
	if err != nil {
		return nil, err
	}
	if wd, err = filepath.Abs(wd); err != nil {
		return nil, err
	}
	check := sb
	var write func() (string, error)
	if deployCfg == "" {
		if _, err := gateDeploymentText(wd, backend, envFile); err != nil {
			return nil, err
		}
		var once sync.Once
		var path string
		var werr error
		write = func() (string, error) {
			once.Do(func() { path, werr = gateDeployment(wd, backend, envFile) })
			return path, werr
		}
	} else {
		d, err := profile.LoadDeployment(deployCfg)
		if err != nil {
			return nil, err
		}
		if check, err = secrets.Open(d.Secrets); err != nil {
			return nil, err
		}
		write = func() (string, error) { return deployCfg, nil }
	}
	return func(ctx context.Context, full string) error {
		if err := requireSharedApps(ctx, check); err != nil {
			return err
		}
		cfg, err := write()
		if err != nil {
			return err
		}
		return initRepo(ctx, stdout, stderr, wd, binary, cfg, full)
	}, nil
}

// gateDeployment writes the deployment config every agent-loop command the
// gate runs uses, in the gate's work directory: its own secrets backend and
// file, projection and API socket, and no projects up front (init registers
// the clones there). It is never the user's default deployment (issue #317).
func gateDeployment(workDir, backend, envFile string) (string, error) {
	text, err := gateDeploymentText(workDir, backend, envFile)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		return "", err
	}
	path := filepath.Join(workDir, "deployment.toml")
	return path, os.WriteFile(path, []byte(text), 0o600)
}

// gateDeploymentText is gateDeployment's file, checked but not written.
func gateDeploymentText(workDir, backend, envFile string) (string, error) {
	kind := backend
	if backend == "env-file" {
		kind = string(profile.SecretsEnvFile)
	}
	text := fmt.Sprintf("[projection]\npath = %q\n\n[api]\nsocket = %q\n\n[secrets]\nbackend = %q\n",
		filepath.Join(workDir, "projection.db"), filepath.Join(workDir, "api.sock"), kind)
	switch backend {
	case "keychain":
	case "env-file":
		if envFile == "" {
			return "", errors.New("--secrets env-file needs --secrets-file")
		}
		abs, err := filepath.Abs(envFile)
		if err != nil {
			return "", err
		}
		text += fmt.Sprintf("path = %q\n", abs)
	default:
		return "", fmt.Errorf("--secrets must be keychain or env-file, not %q", backend)
	}
	return text, nil
}

// requireSharedApps fails unless the gate's shared apps are in its secrets,
// so init never reaches the step that creates apps through the manifest flow
// and stores their keys under other names (issue #317).
func requireSharedApps(ctx context.Context, b secrets.Backend) error {
	var missing []string
	for _, ref := range []string{"coder", "reviewer", "loop"} {
		for _, f := range []string{secrets.FieldAppID, secrets.FieldPrivateKey} {
			name := strings.TrimPrefix(releasegate.SharedIdentityRefs[ref], secrets.RefScheme) + "/" + f
			if _, err := b.Get(ctx, name); err != nil {
				missing = append(missing, name)
			}
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("the gate's apps are not in its secrets (%s); init would create new apps, so setup stops: register them as docs/LIVE-SCENARIO.md says, or run scripts/release-gate-bootstrap.sh", strings.Join(missing, ", "))
	}
	return nil
}
