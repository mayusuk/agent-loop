package releasegate

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/mayusuk/agent-loop/internal/adapters/github"
	"github.com/mayusuk/agent-loop/internal/ports"
	"github.com/mayusuk/agent-loop/internal/profile"
)

const (
	// SeedTag is the tag that marks the seed commit (release-gate plan D9).
	SeedTag = "seed"
	// LoopPrefix is the prefix of the loop's branches.
	LoopPrefix = "agent/"
	// CIStatus is the status check main requires, the one the seed's CI reports.
	CIStatus = "ci"
)

// Config names the repositories the gate may touch. Reset refuses any other.
type Config struct {
	API     string // the GitHub API base
	Owner   string // the owner's account, which holds both repositories
	Sandbox string // repository name, default agent-loop-sandbox
	E2E     string // repository name, default agent-loop-e2e-project
	Human   string // login of the HUMAN account
	Bot     string // login of the BOT account
}

// WithDefaults fills the repository names.
func (c Config) WithDefaults() Config {
	if c.Sandbox == "" {
		c.Sandbox = "agent-loop-sandbox"
	}
	if c.E2E == "" {
		c.E2E = "agent-loop-e2e-project"
	}
	return c
}

// SandboxRepo is the sandbox's owner/name.
func (c Config) SandboxRepo() string { return c.Owner + "/" + c.Sandbox }

// E2ERepo is the e2e project's owner/name.
func (c Config) E2ERepo() string { return c.Owner + "/" + c.E2E }

// Repos returns the repositories the gate owns.
func (c Config) Repos() []string { return []string{c.SandboxRepo(), c.E2ERepo()} }

// Validate checks that the config is usable.
func (c Config) Validate() error {
	var errs []error
	for _, f := range []struct{ name, v string }{{"owner", c.Owner}, {"human", c.Human}, {"bot", c.Bot}} {
		if f.v == "" {
			errs = append(errs, fmt.Errorf("the gate config has no %s", f.name))
		}
	}
	if c.Sandbox == c.E2E {
		errs = append(errs, errors.New("the sandbox and the e2e project must be different repositories"))
	}
	return errors.Join(errs...)
}

// AppChecker reads an app's installation on a repository.
// *secrets.GitHubApps is one.
type AppChecker interface {
	InstalledPermissions(ctx context.Context, id ports.Identity, repo string) (map[string]string, error)
}

// Gate runs setup and reset. Every dependency is injected so tests use the
// GitHub stand-in and no process runs.
type Gate struct {
	Cfg Config
	// Open returns the API client for one of the gate's repositories.
	Open func(full string) *Repo
	// Apps checks the three apps' installations.
	Apps AppChecker
	// Create creates a missing repository (gh repo create).
	Create func(ctx context.Context, full string) error
	// Init runs agent-loop init on a repository.
	Init func(ctx context.Context, full string) error
	// Seed is the e2e project's files (testdata/e2e-project).
	Seed fs.FS
	// OwnerLogin and OwnerID fill the seed profile's owners line.
	OwnerLogin string
	OwnerID    string
	Out        io.Writer
}

func (g *Gate) say(format string, a ...any) {
	if g.Out != nil {
		fmt.Fprintf(g.Out, format+"\n", a...)
	}
}

// sandboxSeed is all the sandbox holds: the scenario tests bring their own
// commits and workflows, and no workflow may report the gate status.
var sandboxSeed = map[string]string{"README.md": "# agent-loop sandbox\n\nThe release gate's scratch repository. It is reset by `release-gate reset`; don't use it for anything else.\n"}

// seedFiles returns path to content for a repository.
func (g *Gate) seedFiles(full string) (map[string]string, error) {
	if full != g.Cfg.E2ERepo() {
		return sandboxSeed, nil
	}
	out := map[string]string{}
	err := fs.WalkDir(g.Seed, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := fs.ReadFile(g.Seed, p)
		if err != nil {
			return err
		}
		out[p] = string(b)
		if p == ".agent-loop.toml" {
			out[p] = RenderProfile(string(b), full, g.OwnerLogin, g.OwnerID)
		}
		return nil
	})
	return out, err
}

var (
	profileRepo   = regexp.MustCompile(`(?m)^(repo\s*=\s*)"[^"]*"`)
	profileOwners = regexp.MustCompile(`(?m)^owners\s*=.*$`)
)

// RenderProfile points the seed's profile template at repo and the owner.
func RenderProfile(text, repo, login, id string) string {
	text = profileRepo.ReplaceAllString(text, `${1}"`+repo+`"`)
	return profileOwners.ReplaceAllLiteralString(text, fmt.Sprintf("owners = [{ login = %q, id = %s }]", login, id))
}

// Setup creates or reuses both repositories, checks the apps and accounts,
// pushes the seed, protects main and runs agent-loop init. It is safe to
// run again.
func (g *Gate) Setup(ctx context.Context) error {
	if err := g.Cfg.Validate(); err != nil {
		return err
	}
	for _, full := range g.Cfg.Repos() {
		r := g.Open(full)
		ok, err := r.Exists(ctx)
		if err != nil {
			return err
		}
		if !ok {
			g.say("creating %s", full)
			if err := g.Create(ctx, full); err != nil {
				return fmt.Errorf("creating %s: %w", full, err)
			}
		}
	}
	// Check everything before changing anything, so one run names every
	// missing app and account.
	var problems []error
	for _, full := range g.Cfg.Repos() {
		problems = append(problems, g.checkApps(ctx, full), g.checkAccounts(ctx, full))
	}
	if err := errors.Join(problems...); err != nil {
		return err
	}
	for _, full := range g.Cfg.Repos() {
		if err := g.seed(ctx, full); err != nil {
			return err
		}
		if err := g.Open(full).Protect(ctx, "main", []string{CIStatus}); err != nil {
			return fmt.Errorf("protecting main on %s: %w", full, err)
		}
		g.say("%s: main requires %q; admins may bypass", full, CIStatus)
		if err := g.Init(ctx, full); err != nil {
			return fmt.Errorf("agent-loop init on %s: %w", full, err)
		}
	}
	return nil
}

// seed pushes the files that differ, then points the seed tag at main.
func (g *Gate) seed(ctx context.Context, full string) error {
	files, err := g.seedFiles(full)
	if err != nil {
		return err
	}
	r := g.Open(full)
	names := make([]string, 0, len(files))
	for n := range files {
		names = append(names, n)
	}
	sort.Strings(names)
	pushed := 0
	for _, n := range names {
		have, sha, err := r.File(ctx, n)
		if err != nil && !errors.Is(err, ErrNotFound) {
			return err
		}
		if err == nil && have == files[n] {
			continue
		}
		if err := r.PutFile(ctx, n, files[n], sha); err != nil {
			return fmt.Errorf("pushing %s to %s: %w", n, full, err)
		}
		pushed++
	}
	_, tagErr := r.Ref(ctx, "tags/"+SeedTag)
	if tagErr != nil && !errors.Is(tagErr, ErrNotFound) {
		return tagErr
	}
	if pushed > 0 || tagErr != nil {
		head, err := r.Ref(ctx, "heads/main")
		if err != nil {
			return err
		}
		if err := r.SetRef(ctx, "tags/"+SeedTag, head); err != nil {
			return fmt.Errorf("tagging %s on %s: %w", SeedTag, full, err)
		}
	}
	g.say("%s: seed pushed (%d files changed), tagged %s", full, pushed, SeedTag)
	return nil
}

// checkApps reports every app that isn't installed on the repository, or
// lacks a permission INTEGRATION-SPEC §9.1 gives it.
func (g *Gate) checkApps(ctx context.Context, full string) error {
	var errs []error
	for _, id := range []ports.Identity{ports.IdentityCoder, ports.IdentityReviewer, ports.IdentityLoop} {
		have, err := g.Apps.InstalledPermissions(ctx, id, full)
		if errors.Is(err, ports.ErrNotFound) {
			errs = append(errs, fmt.Errorf("the %s app is not installed on %s (see docs/LIVE-SCENARIO.md, \"Register the apps\")", id, full))
			continue
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("the %s app on %s: %w", id, full, err))
			continue
		}
		var missing []string
		for perm, level := range github.WantPermissions(id) {
			if !covers(have[perm], level) {
				missing = append(missing, perm+":"+level)
			}
		}
		if len(missing) > 0 {
			slices.Sort(missing)
			errs = append(errs, fmt.Errorf("the %s app on %s lacks permissions %s", id, full, strings.Join(missing, ", ")))
		}
	}
	return errors.Join(errs...)
}

func covers(have, want string) bool {
	rank := map[string]int{"": 0, "read": 1, "write": 2, "admin": 3}
	return rank[have] >= rank[want]
}

// checkAccounts checks that HUMAN can push and BOT has access.
func (g *Gate) checkAccounts(ctx context.Context, full string) error {
	cs, err := g.Open(full).Collaborators(ctx)
	if err != nil {
		return fmt.Errorf("listing the collaborators of %s: %w", full, err)
	}
	var errs []error
	find := func(login string) *Collaborator {
		for i := range cs {
			if strings.EqualFold(cs[i].Login, login) {
				return &cs[i]
			}
		}
		return nil
	}
	if h := find(g.Cfg.Human); h == nil || !h.Push {
		errs = append(errs, fmt.Errorf("the HUMAN account %s needs write access to %s (see docs/LIVE-SCENARIO.md, \"The HUMAN and BOT accounts\")", g.Cfg.Human, full))
	}
	if find(g.Cfg.Bot) == nil {
		errs = append(errs, fmt.Errorf("the BOT account %s needs access to %s (see docs/LIVE-SCENARIO.md, \"The HUMAN and BOT accounts\")", g.Cfg.Bot, full))
	}
	return errors.Join(errs...)
}

// ResetResult counts what Reset changed.
type ResetResult struct {
	Closed, Branches, Unlabelled int
	MainReset                    bool
}

// Reset puts a gate repository back to its starting state: it closes open
// issues and pull requests, deletes the loop's branches, removes loop
// labels left on closed items and, on the e2e project, force-moves main
// back to the seed tag. It refuses any repository the config doesn't name.
func (g *Gate) Reset(ctx context.Context, full string) (ResetResult, error) {
	var res ResetResult
	if !slices.Contains(g.Cfg.Repos(), full) {
		return res, fmt.Errorf("refusing to reset %s: the gate config names only %s", full, strings.Join(g.Cfg.Repos(), " and "))
	}
	r := g.Open(full)
	open, err := r.Items(ctx, "open")
	if err != nil {
		return res, err
	}
	for _, it := range open {
		if err := r.Close(ctx, it); err != nil {
			return res, err
		}
		res.Closed++
	}
	branches, err := r.Branches(ctx, LoopPrefix)
	if err != nil {
		return res, err
	}
	for _, b := range branches {
		if err := r.DeleteBranch(ctx, b); err != nil {
			return res, err
		}
		res.Branches++
	}
	if full == g.Cfg.E2ERepo() {
		seed, err := r.Ref(ctx, "tags/"+SeedTag)
		if err != nil {
			return res, fmt.Errorf("%s has no %s tag: run setup first: %w", full, SeedTag, err)
		}
		if head, err := r.Ref(ctx, "heads/main"); err != nil {
			return res, err
		} else if head != seed {
			if err := r.SetRef(ctx, "heads/main", seed); err != nil {
				return res, fmt.Errorf("moving main back to %s: %w", SeedTag, err)
			}
			res.MainReset = true
		}
	}
	loop := map[string]bool{}
	for _, l := range profile.LoopMarkers {
		loop[l] = true
	}
	closed, err := r.Items(ctx, "closed")
	if err != nil {
		return res, err
	}
	for _, it := range closed {
		for _, l := range it.Labels {
			if loop[l] {
				if err := r.RemoveLabel(ctx, it.Number, l); err != nil {
					return res, err
				}
				res.Unlabelled++
			}
		}
	}
	g.say("%s: closed %d, deleted %d branches, removed %d labels, main reset %v", full, res.Closed, res.Branches, res.Unlabelled, res.MainReset)
	return res, nil
}
