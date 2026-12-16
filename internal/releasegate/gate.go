package releasegate

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/url"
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
	// Topic is the repository topic setup adds. Reset writes only to a
	// repository that carries it.
	Topic = "agent-loop-release-gate"
	// NamePrefix starts every gate repository's name, so the repository this
	// tool runs from (agent-loop) can never be one.
	NamePrefix = "agent-loop-"
)

var nameSyntax = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

// validName reports whether s is a GitHub owner or repository name that
// holds no path: letters, digits, '.', '_' and '-', and not '.' or '..'.
func validName(s string) bool {
	return nameSyntax.MatchString(s) && !strings.Contains(s, "..") && s != "."
}

// Config names the repositories the gate may touch. Reset refuses any other.
type Config struct {
	API     string // the GitHub API base
	Owner   string // the owner's account, which holds both repositories
	Sandbox string // repository name, default agent-loop-sandbox
	E2E     string // repository name, default agent-loop-e2e-project
	Human   string // login of the HUMAN account
	Bot     string // login of the BOT account
	// Adopt names one existing repository without the topic that setup may
	// tag anyway (--adopt owner/name). Empty means setup tags only what it
	// creates.
	Adopt string
}

// loopbackAPI reports whether the API base is https, or http on a loopback
// host, so the owner's token never travels in the clear.
func loopbackAPI(api string) error {
	u, err := url.Parse(api)
	if err != nil || u.Host == "" {
		return fmt.Errorf("the GitHub API base %q is not a URL", api)
	}
	if u.Scheme == "https" {
		return nil
	}
	h := u.Hostname()
	if ip := net.ParseIP(h); u.Scheme == "http" && (h == "localhost" || (ip != nil && ip.IsLoopback())) {
		return nil
	}
	return fmt.Errorf("the GitHub API base %q must be https (http only on a loopback address), or the owner's token would travel unprotected", api)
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
	if c.API != "" {
		if err := loopbackAPI(c.API); err != nil {
			errs = append(errs, err)
		}
	}
	if c.Adopt != "" && !slices.Contains(c.Repos(), c.Adopt) {
		errs = append(errs, fmt.Errorf("--adopt %q is not one of the gate's repositories (%s)", c.Adopt, strings.Join(c.Repos(), ", ")))
	}
	if c.Sandbox == c.E2E {
		errs = append(errs, errors.New("the sandbox and the e2e project must be different repositories"))
	}
	if err := c.validateNames(); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// validateNames checks the owner and the repository names against GitHub's
// syntax, and that each repository name starts with "agent-loop-".
func (c Config) validateNames() error {
	var errs []error
	if c.Owner != "" && !validName(c.Owner) {
		errs = append(errs, fmt.Errorf("the owner %q is not a GitHub account name", c.Owner))
	}
	for _, n := range []string{c.Sandbox, c.E2E} {
		switch {
		case n == "":
		case !validName(n):
			errs = append(errs, fmt.Errorf("the repository name %q is not a GitHub repository name", n))
		case !strings.HasPrefix(n, NamePrefix):
			errs = append(errs, fmt.Errorf("the repository name %q must start with %q, so the gate never touches a real project", n, NamePrefix))
		}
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
	// Read first, write later: an existing repository without the topic is
	// not ours, so setup tags it only when --adopt names exactly it.
	missing := map[string]bool{}
	var refused []error
	for _, full := range g.Cfg.Repos() {
		r := g.Open(full)
		ok, err := r.Exists(ctx)
		if err != nil {
			return err
		}
		if !ok {
			missing[full] = true
			continue
		}
		topics, err := r.Topics(ctx)
		if err != nil {
			return err
		}
		if !slices.Contains(topics, Topic) && g.Cfg.Adopt != full {
			refused = append(refused, fmt.Errorf("refusing to set up %s: it exists and does not carry the topic %s, so setup did not create it; pass --adopt %s to tag it, only if it is a gate repository whose contents may be reset", full, Topic, full))
		}
	}
	if err := errors.Join(refused...); err != nil {
		return err
	}
	for _, full := range g.Cfg.Repos() {
		if missing[full] {
			g.say("creating %s", full)
			if err := g.Create(ctx, full); err != nil {
				return fmt.Errorf("creating %s: %w", full, err)
			}
			// Tag at once, so a later failed check (the apps are not
			// installed yet) leaves a repository the rerun recognises.
			if err := g.Open(full).AddTopic(ctx, Topic); err != nil {
				return fmt.Errorf("marking %s with the topic %s: %w", full, Topic, err)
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
		// Every repository here is one setup created, one that already
		// carries the topic, or the one --adopt names.
		if err := g.Open(full).AddTopic(ctx, Topic); err != nil {
			return fmt.Errorf("marking %s with the topic %s: %w", full, Topic, err)
		}
		if full == g.Cfg.E2ERepo() {
			// Start from the seed tag, so the tag never moves over merged work.
			if _, err := g.restoreMain(ctx, g.Open(full)); err != nil {
				return err
			}
		}
		if _, err := g.seed(ctx, full); err != nil {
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

// restoreMain puts main's files back to the seed tag's when they differ, by
// a forward commit on main whose tree is the seed's, then moves the tag to
// it, so main and the tag agree again. It never force-pushes: GitHub refuses
// a force move of the protected main even to an admin (issue #404). A
// repository without the tag is left alone. It reports whether main moved.
func (g *Gate) restoreMain(ctx context.Context, r *Repo) (bool, error) {
	seed, err := r.Ref(ctx, "tags/"+SeedTag)
	if errors.Is(err, ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	head, err := r.Ref(ctx, "heads/main")
	if err != nil || head == seed {
		return false, err
	}
	seedTree, err := r.CommitTree(ctx, seed)
	if err != nil {
		return false, err
	}
	headTree, err := r.CommitTree(ctx, head)
	if err != nil {
		return false, err
	}
	if seedTree != headTree {
		c, err := r.CreateCommit(ctx, "release gate reset: main back to the "+SeedTag+" tag's files", seedTree, []string{head})
		if err != nil {
			return false, fmt.Errorf("committing the seed's files on %s: %w", r.Full, err)
		}
		if err := r.FastForward(ctx, "heads/main", c); err != nil {
			return false, fmt.Errorf("moving main on %s forward to the seed's files: %w", r.Full, err)
		}
		head = c
	}
	if err := r.SetRef(ctx, "tags/"+SeedTag, head); err != nil {
		return false, fmt.Errorf("moving the %s tag on %s to main: %w", SeedTag, r.Full, err)
	}
	return seedTree != headTree, nil
}

// seed pushes the files that differ, then points the seed tag at main when
// anything was pushed or the tag is missing. It returns the files pushed.
func (g *Gate) seed(ctx context.Context, full string) (int, error) {
	files, err := g.seedFiles(full)
	if err != nil {
		return 0, err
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
			return 0, err
		}
		if err == nil && have == files[n] {
			continue
		}
		if err := r.PutFile(ctx, n, files[n], sha); err != nil {
			return 0, fmt.Errorf("pushing %s to %s: %w", n, full, err)
		}
		pushed++
	}
	_, tagErr := r.Ref(ctx, "tags/"+SeedTag)
	if tagErr != nil && !errors.Is(tagErr, ErrNotFound) {
		return 0, tagErr
	}
	if pushed > 0 || tagErr != nil {
		head, err := r.Ref(ctx, "heads/main")
		if err != nil {
			return 0, err
		}
		if err := r.SetRef(ctx, "tags/"+SeedTag, head); err != nil {
			return 0, fmt.Errorf("tagging %s on %s: %w", SeedTag, full, err)
		}
	}
	g.say("%s: seed pushed (%d files changed), tagged %s", full, pushed, SeedTag)
	return pushed, nil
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

// ConformanceBranches are the branches conformance case C10 pushes outside
// the loop's prefix. Reset deletes them from the repository when present.
var ConformanceBranches = []string{"conformance-feature", "conformance-fork"}

// ResetResult counts what Reset changed.
type ResetResult struct {
	Closed, Branches, Unlabelled int
	MainReset                    bool
	Reseeded                     int  // seed files pushed because the seed had changed
	Protected, Repaired          bool // main's protection put back; init ran to repair the rulesets
}

// CheckResettable refuses, without calling GitHub, a repository the config
// doesn't name or a config whose names are not valid gate names.
func (g *Gate) CheckResettable(ctx context.Context, full string) error {
	if err := g.Cfg.validateNames(); err != nil {
		return fmt.Errorf("refusing to reset %s: %w", full, err)
	}
	if !slices.Contains(g.Cfg.Repos(), full) {
		return fmt.Errorf("refusing to reset %s: the gate config names only %s", full, strings.Join(g.Cfg.Repos(), " and "))
	}
	return nil
}

// Reset puts a gate repository back to its starting state: it closes open
// issues and pull requests, deletes the loop's branches, removes loop
// labels left on closed items and, on the e2e project, commits the seed
// tag's files on top of main (restoreMain) and re-pushes the seed if the tag's files no longer
// match it. It refuses any repository the config doesn't name or that
// setup didn't mark with the topic, before it writes anything.
func (g *Gate) Reset(ctx context.Context, full string) (ResetResult, error) {
	var res ResetResult
	if err := g.CheckResettable(ctx, full); err != nil {
		return res, err
	}
	r := g.Open(full)
	topics, err := r.Topics(ctx)
	if err != nil {
		return res, err
	}
	if !slices.Contains(topics, Topic) {
		return res, fmt.Errorf("refusing to reset %s: it does not carry the topic %s that setup adds", full, Topic)
	}
	isE2E := full == g.Cfg.E2ERepo()
	if isE2E {
		// Fail before changing anything when the repository was never seeded.
		if _, err := r.Ref(ctx, "tags/"+SeedTag); err != nil {
			return res, fmt.Errorf("%s has no %s tag: run setup first: %w", full, SeedTag, err)
		}
	}
	// A failed conformance case can leave required approvals on main (C14)
	// or a missing ruleset (C10, C17): put back setup's protection and let
	// init repair the rulesets before anything else runs (issue #330).
	if err := r.Protect(ctx, "main", []string{CIStatus}); err != nil {
		return res, fmt.Errorf("restoring the protection of main on %s: %w", full, err)
	}
	res.Protected = true
	if g.Init != nil {
		if err := g.Init(ctx, full); err != nil {
			return res, fmt.Errorf("repairing the rulesets on %s (agent-loop init): %w", full, err)
		}
		res.Repaired = true
	}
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
	// The conformance suite's helper branches (C10) are outside the loop's
	// prefix; a branch a past run left would make the next OpenChange fail.
	for _, b := range ConformanceBranches {
		// GitHub answers 422, not 404, to a delete of a missing ref: look first.
		if _, err := r.Ref(ctx, "heads/"+b); errors.Is(err, ErrNotFound) {
			continue
		} else if err != nil {
			return res, err
		}
		branches = append(branches, b)
	}
	for _, b := range branches {
		if err := r.DeleteBranch(ctx, b); err != nil {
			return res, err
		}
		res.Branches++
	}
	if isE2E {
		if res.MainReset, err = g.restoreMain(ctx, r); err != nil {
			return res, err
		}
		// The seed lives in this repository and changes with it: re-push
		// what differs and move the tag, so tier 4 runs the current seed.
		if res.Reseeded, err = g.seed(ctx, full); err != nil {
			return res, err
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

// CheckRepo checks, for the preflight, that the three apps are installed on
// full with their permissions and that HUMAN and BOT have access.
func (g *Gate) CheckRepo(ctx context.Context, full string) error {
	return errors.Join(g.checkApps(ctx, full), g.checkAccounts(ctx, full))
}

// ResetAll resets every gate repository, in config order, and returns one
// report line each. It stops at the first failure. `release-gate run` calls
// it before the live tiers (TECHNICAL-SPEC §14, issue #330).
func (g *Gate) ResetAll(ctx context.Context) ([]string, error) {
	var lines []string
	for _, full := range g.Cfg.Repos() {
		res, err := g.Reset(ctx, full)
		if err != nil {
			return lines, fmt.Errorf("resetting %s: %w", full, err)
		}
		lines = append(lines, fmt.Sprintf("%s: closed %d, deleted %d branches, removed %d labels, main reset %v, protection restored %v, rulesets repaired %v",
			full, res.Closed, res.Branches, res.Unlabelled, res.MainReset, res.Protected, res.Repaired))
	}
	return lines, nil
}
