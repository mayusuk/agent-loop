package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/internal/adapters/github"
	"github.com/mayusuk/agent-loop/internal/core"
	"github.com/mayusuk/agent-loop/internal/notify"
	"github.com/mayusuk/agent-loop/internal/ports"
	"github.com/mayusuk/agent-loop/internal/profile"
	"github.com/mayusuk/agent-loop/internal/projection"
	"github.com/mayusuk/agent-loop/internal/runners"
	"github.com/mayusuk/agent-loop/internal/secrets"
	"github.com/mayusuk/agent-loop/internal/workflows"
	"github.com/mayusuk/agent-loop/internal/workspace"
)

// onlyProject returns the one registered project. v0.1 runs one project
// (PRODUCT-SPEC §12; FR-15 is v0.3): the activities of a worker are named
// by method, so two projects' activities on one core queue would act on
// each other's repositories (work plan D8).
func onlyProject(dep *profile.Deployment) (string, *profile.Profile, error) {
	names := dep.ProjectNames()
	switch len(names) {
	case 0:
		return "", nil, errors.New("no project is registered in the deployment config: run agent-loop init in the repository")
	case 1:
	default:
		return "", nil, fmt.Errorf("projects %v are registered, but v0.1 runs one project per deployment (FR-15 is v0.3)", names)
	}
	profs, err := dep.LoadProjects()
	if err != nil {
		return "", nil, err
	}
	return names[0], profs[names[0]], nil
}

// githubSetup is what the GitHub adapters need beyond the profile: the API,
// a token source per identity, and the identities' accounts and apps.
type githubSetup struct {
	BaseURL     string // "" is api.github.com
	Tokens      map[ports.Identity]github.TokenSource
	Rerun       github.TokenSource // the loop's rerun token (INTEGRATION-SPEC §9.1); nil refuses reruns
	Identities  github.Identities
	Apps        github.AppIDs
	Permissions github.AppPermissions
	Now         func() time.Time
	// BaseBranch is the profile's base branch, or the repository's default
	// branch when the profile leaves it empty (FR-1 AC4). It is read once.
	BaseBranch string
}

// githubAdapters are one project's GitHub adapters and the coder-run store
// they share with the activities.
type githubAdapters struct {
	Tracker *github.Tracker
	Host    *github.Host
	// Runs is the one coder-run store: the activities record coder runs in
	// it and the host reads them to tell who pushed a head (INTEGRATION-SPEC
	// §9.8 step 6, I11, #21 D3).
	Runs projection.CoderRuns
}

func markerLabels(p *profile.Profile) map[ports.Marker]string {
	out := map[ports.Marker]string{}
	for m, mm := range p.Markers {
		if mm.Label != "" {
			out[ports.Marker(m)] = mm.Label
		}
	}
	return out
}

// newGitHubAdapters builds the project's tracker and code host. They share
// one client, and so one rate budget, when they are on one repository
// (INTEGRATION-SPEC §9.4).
func newGitHubAdapters(name string, p *profile.Profile, db *projection.DB, g githubSetup) (*githubAdapters, error) {
	if p.Tracker.Adapter != "github" || p.CodeHost.Adapter != "github" {
		return nil, fmt.Errorf("project %s: only the github tracker and code host are built in v0.1", name)
	}
	client := func(repo string) (*github.Client, error) {
		return github.NewClient(github.ClientConfig{BaseURL: g.BaseURL, Repo: repo, Tokens: g.Tokens, Now: g.Now})
	}
	hc, err := client(p.CodeHost.Repo)
	if err != nil {
		return nil, err
	}
	tc := hc
	if p.Tracker.Repo != p.CodeHost.Repo {
		if tc, err = client(p.Tracker.Repo); err != nil {
			return nil, err
		}
	}
	labels := markerLabels(p)
	tr, err := github.NewTracker(tc, github.TrackerConfig{Labels: labels, Identities: g.Identities, BranchPrefix: p.BranchPrefix})
	if err != nil {
		return nil, err
	}
	runs := projection.CoderRuns{DB: db, Project: name}
	var owners []string
	for _, o := range p.Identities.Owners {
		owners = append(owners, o.ID)
	}
	hcfg := github.HostConfig{
		Labels: labels, Identities: g.Identities, BaseBranch: p.BaseBranch, BranchPrefix: p.BranchPrefix,
		ManualCommentBots: p.ManualCommentBots, Owners: owners, Apps: g.Apps, ReleaseApps: p.ReleaseApps,
		Permissions: g.Permissions, PollInterval: p.Intervals.Poll,
		// The owner's last read of the rulesets (work plan #101 D1, D4).
		Rulesets: projection.Rulesets{DB: db, Project: name},
	}
	if g.Rerun != nil {
		if hcfg.RerunClient, err = github.NewClient(github.ClientConfig{BaseURL: g.BaseURL, Repo: p.CodeHost.Repo, Now: g.Now,
			Tokens: map[ports.Identity]github.TokenSource{ports.IdentityLoop: g.Rerun}}); err != nil {
			return nil, err
		}
	}
	if !p.GatesFromBase {
		hcfg.Gates = p.Gates
	}
	host, err := github.NewHost(hc, hcfg)
	if err != nil {
		return nil, err
	}
	return &githubAdapters{Tracker: tr, Host: host, Runs: runs}, nil
}

// activityConfig is the activities' view of the profile.
func activityConfig(name string, p *profile.Profile, ids github.Identities, requireApproval bool, runsDir string) workflows.Config {
	stages := map[contract.Stage]workflows.StageConfig{}
	for n, s := range p.Stages {
		if len(s.Command) > 0 {
			stages[contract.Stage(n)] = workflows.StageConfig{Command: s.Command, Runner: s.Runner, Image: s.Image, Contract: s.Contract, TimeLimit: s.TimeLimit, AgentSecrets: s.AgentSecrets}
		}
	}
	var owners []ports.OwnerAccount
	var ownerIDs []string
	for _, o := range p.Identities.Owners {
		owners = append(owners, ports.OwnerAccount{Login: o.Login, ID: o.ID})
		ownerIDs = append(ownerIDs, o.ID)
	}
	coder := ids.Coder
	return workflows.Config{
		Project: name, TrackerAdapter: p.Tracker.Adapter, CodeHostAdapter: p.CodeHost.Adapter,
		Repo:     ports.RepoRef{URL: "https://github.com/" + p.CodeHost.Repo + ".git", BaseBranch: p.BaseBranch},
		RepoName: p.CodeHost.Repo, BranchPrefix: p.BranchPrefix, BlockingThreshold: p.BlockingThreshold,
		RequireApproval: requireApproval, MergeMethod: ports.MergeMethod(p.MergeMethod), Stages: stages,
		Egress: p.Egress.Effective, Connectors: connectors(p), Environment: inputEnvironment(p), Caches: p.Caches, Owners: owners,
		Identities: core.Identities{Owners: ownerIDs, Coder: ids.Coder.ID, Reviewer: ids.Reviewer.ID, Loop: ids.Loop.ID},
		// GitHub's noreply address of the coder app's bot (INTEGRATION-SPEC
		// §5.3, work plan D12).
		CoderSignature: workspace.Signature{Name: coder.Login, Email: coder.ID + "+" + coder.Login + "@users.noreply.github.com"},
		FollowUpType:   ports.Marker(profile.TypeMarkerPrefix + p.FollowUp.Type), FollowUpReady: p.FollowUp.Ready,
		PlansDir: p.PlansDir, SourceOfTruth: p.SourceOfTruth, Types: p.Types,
		RunsDir: runsDir,
	}
}

// projectConfig is the supervisor's view of the profile.
func projectConfig(name string, p *profile.Profile) workflows.ProjectConfig {
	stages := map[contract.Stage]core.StageLimits{}
	caps := map[contract.Stage][]string{}
	for n, s := range p.Stages {
		stages[contract.Stage(n)] = core.StageLimits{TimeLimit: s.TimeLimit, Attempts: s.Attempts}
		caps[contract.Stage(n)] = s.Capabilities
	}
	return workflows.ProjectConfig{
		Name: name,
		Item: workflows.ItemSettings{
			Project: name,
			Policy: core.Policy{MaxRounds: p.MaxRounds, ResumeRounds: p.ResumeRounds, BlockingThreshold: p.BlockingThreshold,
				AddressThreshold: p.AddressThreshold, MaxBaseUpdates: p.MaxBaseUpdates, MaxGateFixes: p.MaxGateFixes, MaxGateReruns: p.MaxGateReruns, NoGateFixes: !gateFixes(p),
				Environment: p.Environment.Set(), MaxEnvironmentFixes: p.Environment.MaxFixes, EnvironmentFixStages: environmentFixStages(p),
				Stages: stages, ProviderWait: p.Limits.ProviderWait},
			StageCaps: caps, PollInterval: p.Intervals.Poll, SupervisorInterval: p.Intervals.Supervisor,
		},
		Pick:      core.PickPolicy{Types: p.Types, Priority: p.Priority, WIP: p.WIP},
		DailyRuns: p.Limits.DailyAgentRuns, DailySpend: p.Limits.DailySpend, Timezone: p.TimezoneName, AgentRuns: p.Limits.AgentRuns,
		PollInterval: p.Intervals.Poll, SupervisorInterval: p.Intervals.Supervisor,
		MintEnabled: mintEnabled(p),
	}
}

// mintEnabled: the profile names a source_of_truth and a mint stage
// command (TECHNICAL-SPEC §13, work plan #158 D3).
func mintEnabled(p *profile.Profile) bool {
	return len(p.SourceOfTruth) > 0 && len(p.Stages[profile.StageMint].Command) > 0
}

// boardStageCaps are the stage capabilities the board judges capable-host
// waits by: the ones the project workflow gives its items, every stage
// included (work plan #162 D3).
func boardStageCaps(cfg workflows.ProjectConfig) map[string]map[contract.Stage][]string {
	return map[string]map[contract.Stage][]string{cfg.Name: cfg.Item.StageCaps}
}

// stageCaps are each stage's required capabilities, for the worker's queues.
func stageCaps(p *profile.Profile) map[contract.Stage][]string {
	out := map[contract.Stage][]string{}
	for n, s := range p.Stages {
		if len(s.Command) > 0 {
			out[contract.Stage(n)] = s.Capabilities
		}
	}
	return out
}

// clientScope is the token the GitHub client acts with for an identity.
// The coder's is the "Coder, worker" row without contents: write: it opens
// changes and replies but can't push, so no coder push token is live
// outside a recorded coder run (I11, work plan D14).
func clientScope(id ports.Identity, repo string) (ports.Scope, error) {
	use := map[ports.Identity]secrets.Use{
		ports.IdentityLoop: secrets.UseLoop, ports.IdentityCoder: secrets.UseCoderWorker, ports.IdentityReviewer: secrets.UseReviewerWorker,
	}[id]
	_, s, err := secrets.ScopeFor(use, repo)
	if err != nil {
		return s, err
	}
	if id == ports.IdentityCoder {
		s.Permissions["contents"] = "read"
	}
	return s, nil
}

// lazyToken is a token source that issues its lease on first use. The rerun
// token needs one: an installation may lack its permission, which must not
// stop the worker, and a permission granted later works with no restart.
type lazyToken struct {
	run   *secrets.Run
	id    ports.Identity
	scope ports.Scope

	mu    sync.Mutex
	lease *secrets.Lease
}

func (l *lazyToken) Token(ctx context.Context) (ports.Token, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.lease == nil {
		lease, err := l.run.Issue(ctx, l.id, l.scope)
		if err != nil {
			return ports.Token{}, err
		}
		l.lease = lease
	}
	return l.lease.Token(ctx)
}

// resolveGitHub issues the client's token leases and finds each identity's
// app and bot account (work plan D12). The leases renew themselves; tokens
// closes them.
func resolveGitHub(ctx context.Context, store *secrets.GitHubApps, repo, base string) (githubSetup, *secrets.Run, error) {
	tokens := secrets.NewRun(store)
	g := githubSetup{Tokens: map[ports.Identity]github.TokenSource{}, Permissions: store}
	for _, id := range []ports.Identity{ports.IdentityLoop, ports.IdentityCoder, ports.IdentityReviewer} {
		s, err := clientScope(id, repo)
		if err != nil {
			return g, tokens, err
		}
		l, err := tokens.Issue(ctx, id, s)
		if err != nil {
			return g, tokens, fmt.Errorf("%s token: %w", id, err)
		}
		g.Tokens[id] = l
	}
	id, s, err := secrets.ScopeFor(secrets.UseLoopRerun, repo)
	if err != nil {
		return g, tokens, err
	}
	g.Rerun = &lazyToken{run: tokens, id: id, scope: s}
	c, err := github.NewClient(github.ClientConfig{Repo: repo, Tokens: g.Tokens})
	if err != nil {
		return g, tokens, err
	}
	if g.BaseBranch, err = github.ResolveBaseBranch(ctx, c, base); err != nil {
		return g, tokens, fmt.Errorf("%s's default branch: %w", repo, err)
	}
	for _, id := range []ports.Identity{ports.IdentityLoop, ports.IdentityCoder, ports.IdentityReviewer} {
		app, err := store.App(ctx, id)
		if err != nil {
			return g, tokens, err
		}
		var u struct {
			ID    int64  `json:"id"`
			Login string `json:"login"`
		}
		if err := c.Get(ctx, ports.IdentityLoop, "/users/"+url.PathEscape(app.Slug+"[bot]"), nil, &u); err != nil {
			return g, tokens, fmt.Errorf("the %s app's bot account: %w", id, err)
		}
		a := ports.Actor{ID: strconv.FormatInt(u.ID, 10), Login: u.Login, Kind: ports.ActorBot}
		switch id {
		case ports.IdentityLoop:
			g.Identities.Loop, g.Apps.Loop = a, app.ID
		case ports.IdentityCoder:
			g.Identities.Coder, g.Apps.Coder = a, app.ID
		case ports.IdentityReviewer:
			g.Identities.Reviewer, g.Apps.Reviewer = a, app.ID
		}
	}
	return g, tokens, nil
}

// newActivities builds the worker's activities for the project, with the
// coder-run store shared with the host.
func newActivities(ctx context.Context, dep *profile.Deployment, name string, p *profile.Profile, db *projection.DB,
	gh *githubAdapters, g githubSetup, store ports.SecretStore, red *secrets.Redactor, host string) (*workflows.Activities, error) {
	approvals, err := gh.Host.RequiredApprovals(ctx)
	if err != nil {
		return nil, err
	}
	git, err := workspace.New("")
	if err != nil {
		return nil, err
	}
	// The fetch uses the client's coder token, which reads contents and
	// can't push (work plan D16).
	if coder := g.Tokens[ports.IdentityCoder]; coder != nil {
		git.Auth = func(ctx context.Context, _ ports.RepoRef) (ports.Token, error) { return coder.Token(ctx) }
	}
	local, err := runners.NewLocal(dep, red)
	if err != nil {
		return nil, err
	}
	// A docker stage runs only on a worker that advertises docker, which
	// it does only when the daemon answers (FR-14 AC2, work plan #164 D9).
	runner := runners.ByRunner{Local: local, Docker: &runners.Docker{Redactor: red, Worker: host}}
	note, warnings, err := notify.New(dep.Notifiers, notify.Options{})
	if err != nil {
		return nil, err
	}
	for _, w := range warnings {
		fmt.Fprintln(os.Stderr, "agent-loop worker:", w)
	}
	runsDir := filepath.Join(git.Root, "results")
	if err := os.MkdirAll(runsDir, 0o700); err != nil {
		return nil, err
	}
	a := projectActivities(activityConfig(name, p, g.Identities, approvals > 0, runsDir), gh, db)
	if a.AgentSecrets, err = secrets.Open(dep.Secrets); err != nil {
		return nil, err
	}
	a.Environments = runner
	a.Workspace, a.Runner, a.Secrets, a.Git, a.Notifier, a.Redactor = git, runner, store, git, note, red
	return a, nil
}

// projectActivities are the activities' adapters and stores: the coder
// runs they record go to the projection.
func projectActivities(cfg workflows.Config, gh *githubAdapters, db *projection.DB) *workflows.Activities {
	return &workflows.Activities{Config: cfg, Tracker: gh.Tracker, Host: gh.Host, CoderRuns: gh.Runs, Projection: db}
}

// environmentFixStages are the coder stages whose handler takes environment
// fixes: they declare contract 1.2 or later (INTEGRATION-SPEC §2). None for a
// project with no environment, where nothing asks.
func environmentFixStages(p *profile.Profile) []contract.Stage {
	if !p.Environment.Set() {
		return nil
	}
	var out []contract.Stage
	for _, st := range []contract.Stage{contract.StageImplement, contract.StageAddress} {
		if s, ok := p.Stages[string(st)]; ok && contract.SupportsEnvironment(s.Contract) {
			out = append(out, st)
		}
	}
	return out
}

// gateFixes reports whether the address stage takes gate_failed runs: it
// declares contract 1.1 or later (INTEGRATION-SPEC §2, plan #481 D3).
func gateFixes(p *profile.Profile) bool {
	st, ok := p.Stages[string(contract.StageAddress)]
	if !ok {
		return false
	}
	_, minor, err := contract.ParseVersion(st.Contract)
	return err == nil && minor >= 1
}

// inputEnvironment is the environment a handler's input names, nil when the
// project has none (INTEGRATION-SPEC §3.6).
func inputEnvironment(p *profile.Profile) *contract.Environment {
	if !p.Environment.Set() {
		return nil
	}
	return &contract.Environment{Dockerfile: p.Environment.Dockerfile, Context: p.Environment.Context, Check: slices.Clone(p.Environment.Check)}
}

// connectors are the profile's build-system connectors, in name order
// (TECHNICAL-SPEC §7.3).
func connectors(p *profile.Profile) []workflows.Connector {
	var out []workflows.Connector
	for _, name := range slices.Sorted(maps.Keys(p.Connectors)) {
		c := p.Connectors[name]
		out = append(out, workflows.Connector{BuildSystems: slices.Clone(c.BuildSystems), AgentSecrets: slices.Clone(c.AgentSecrets),
			Egress: slices.Clone(c.Egress), Hint: c.Hint})
	}
	return out
}
