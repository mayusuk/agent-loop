// Command release-gate sets up and resets the release gate's two
// repositories (release-gate plan T3). Later subcommands run the tiers.
//
//	release-gate setup
//	release-gate reset [owner/name ...]
//	release-gate manifests <dir>
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/mayusuk/agent-loop/internal/ports"
	"github.com/mayusuk/agent-loop/internal/profile"
	"github.com/mayusuk/agent-loop/internal/releasegate"
	"github.com/mayusuk/agent-loop/internal/secrets"
)

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "usage: release-gate setup|reset|manifests [flags]")
		return 2
	}
	cmd, args := args[0], args[1:]
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	fs.SetOutput(stderr)
	var (
		cfg      releasegate.Config
		backend  = fs.String("secrets", "keychain", "where the apps' keys are: keychain or env-file")
		envFile  = fs.String("secrets-file", "", "the env file, for --secrets env-file")
		seedDir  = fs.String("seed-dir", "testdata/e2e-project", "the e2e project's seed")
		workDir  = fs.String("work-dir", "", "where setup keeps its clones (default the user cache directory)")
		binary   = fs.String("agent-loop", "agent-loop", "the agent-loop binary setup runs init with")
		deployCf = fs.String("config", "", "the deployment config init writes (default init's own)")
	)
	fs.StringVar(&cfg.API, "api", envOr("AGENT_LOOP_GITHUB_API", "https://api.github.com"), "the GitHub API base")
	fs.StringVar(&cfg.Owner, "owner", os.Getenv("AGENT_LOOP_GATE_OWNER"), "the owner account that holds both repositories")
	fs.StringVar(&cfg.Human, "human", os.Getenv("AGENT_LOOP_GATE_HUMAN"), "the HUMAN account's login")
	fs.StringVar(&cfg.Bot, "bot", os.Getenv("AGENT_LOOP_GATE_BOT"), "the BOT account's login")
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
	if cmd == "setup" {
		apps, err := openApps(*backend, *envFile, cfg.API)
		if err != nil {
			fmt.Fprintf(stderr, "release-gate: %v\n", err)
			return 1
		}
		g.Apps = apps
		if g.OwnerLogin, g.OwnerID, err = ownerAccount(ctx); err != nil {
			fmt.Fprintf(stderr, "release-gate: %v\n", err)
			return 1
		}
		g.Init = func(ctx context.Context, full string) error {
			return initRepo(ctx, stdout, stderr, *workDir, *binary, *deployCf, full)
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
	// Reset re-pushes a changed seed, whose profile names the owner account.
	if g.OwnerLogin, g.OwnerID, err = ownerAccount(ctx); err != nil {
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

func openApps(backend, envFile, api string) (*secrets.GitHubApps, error) {
	s := profile.Secrets{Backend: profile.SecretsKeychain}
	switch backend {
	case "keychain":
	case "env-file":
		s = profile.Secrets{Backend: profile.SecretsEnvFile, Path: envFile}
	default:
		return nil, fmt.Errorf("--secrets must be keychain or env-file, not %q", backend)
	}
	b, err := secrets.Open(s)
	if err != nil {
		return nil, err
	}
	apps, err := secrets.NewGitHubApps(b, profile.Identities{
		Coder: "secret://github-app/coder", Reviewer: "secret://github-app/reviewer", Loop: "secret://github-app/loop",
	}, secrets.NewRedactor())
	if err != nil {
		return nil, err
	}
	apps.BaseURL = api
	return apps, nil
}

// initRepo clones the repository into the work directory (or updates the
// clone) and runs agent-loop init on it. The clone stays: init registers
// its profile path in the deployment config.
func initRepo(ctx context.Context, stdout, stderr io.Writer, workDir, binary, deployCfg, full string) error {
	if workDir == "" {
		cache, err := os.UserCacheDir()
		if err != nil {
			return err
		}
		workDir = filepath.Join(cache, "agent-loop-release-gate")
	}
	dir := filepath.Join(workDir, strings.ReplaceAll(full, "/", "_"))
	if _, err := os.Stat(filepath.Join(dir, ".git")); err != nil {
		if err := os.MkdirAll(workDir, 0o755); err != nil {
			return err
		}
		if err := runCmd(ctx, stdout, stderr, "", "gh", "repo", "clone", full, dir); err != nil {
			return err
		}
	} else if err := runCmd(ctx, stdout, stderr, dir, "git", "pull", "--ff-only"); err != nil {
		return err
	}
	args := []string{"init", "--yes", "--repo-dir", dir}
	if deployCfg != "" {
		args = append(args, "--config", deployCfg)
	}
	return runCmd(ctx, stdout, stderr, "", binary, args...)
}

func runCmd(ctx context.Context, stdout, stderr io.Writer, dir, name string, args ...string) error {
	c := exec.CommandContext(ctx, name, args...)
	c.Dir, c.Stdout, c.Stderr = dir, stdout, stderr
	if err := c.Run(); err != nil {
		return fmt.Errorf("%s %s: %w", name, strings.Join(args[:min(len(args), 2)], " "), err)
	}
	return nil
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
