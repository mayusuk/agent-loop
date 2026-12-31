package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"go.temporal.io/sdk/worker"

	"github.com/mayusuk/agent-loop/internal/notify"
	"github.com/mayusuk/agent-loop/internal/ports"
	"github.com/mayusuk/agent-loop/internal/profile"
	"github.com/mayusuk/agent-loop/internal/projection"
	"github.com/mayusuk/agent-loop/internal/runners"
	"github.com/mayusuk/agent-loop/internal/secrets"
	"github.com/mayusuk/agent-loop/internal/workflows"
	"github.com/mayusuk/agent-loop/internal/workspace"
)

// workerShared is what one worker process has once for all its projects
// (TECHNICAL-SPEC §3 "Several projects", 0.7.0 plan D3). Nothing in it belongs
// to a project: the redactor knows every project's tokens, so that it also
// hides one project's in another's output.
type workerShared struct {
	dep     *profile.Deployment
	host    string   // this worker's name
	caps    []string // and its capabilities
	db      *projection.DB
	backend secrets.Backend
	red     *secrets.Redactor
	docker  *runners.Docker
	runner  runners.ByRunner
	note    ports.Notifier
}

func newWorkerShared(dep *profile.Deployment, host string, caps []string, db *projection.DB, stderr io.Writer) (*workerShared, error) {
	s := &workerShared{dep: dep, host: host, caps: caps, db: db, red: secrets.NewRedactor()}
	var err error
	if s.backend, err = openBackend(dep.Secrets); err != nil {
		return nil, err
	}
	area, err := workspace.DefaultRoot() // as activities' workspace.New("")
	if err != nil {
		return nil, err
	}
	local, err := runners.NewLocal(dep, area, s.red)
	if err != nil {
		return nil, err
	}
	// A docker stage runs only on a worker that advertises docker, which
	// it does only when the daemon answers (FR-14 AC2, work plan #164 D9).
	s.docker = &runners.Docker{Redactor: s.red, Worker: host}
	s.runner = runners.ByRunner{Local: local, Docker: s.docker}
	var warnings []string
	if s.note, warnings, err = notify.New(dep.Notifiers, notify.Options{}); err != nil {
		return nil, err
	}
	for _, w := range warnings {
		fmt.Fprintln(stderr, "agent-loop worker:", w)
	}
	return s, nil
}

// workerProject is one registered project as the worker opened it, or, with
// err set, why it couldn't: the worker skips such a project and serves the
// others (PRODUCT-SPEC FR-15 AC5, TECHNICAL-SPEC §6.4 "Loading projects"). Its
// profile, tokens, adapters, workspace and activities are its own.
type workerProject struct {
	name     string
	prof     *profile.Profile
	settings string // the projection.SettingsHash of prof as it was read
	files    string // the projectFiles it was opened with, taken before that
	acts     *workflows.Activities
	tokens   *secrets.Run
	err      error
}

// open opens one project with the profile at path. The error is
// errKeychainLocked when the keychain is locked, which is no fault of the
// project's. A project on the repository of one that the worker serves isn't
// opened (PRODUCT-SPEC FR-15 AC7). The tokens that a failed one has taken are
// the caller's to revoke.
func (s *workerShared) open(ctx context.Context, name, path string, served []workerProject) workerProject {
	// An edit made from here on isn't in what is opened, so it must show as a
	// change (TECHNICAL-SPEC §6.4).
	p := workerProject{name: name, files: projectFiles(s.dep.Path, path)}
	p.err = s.fill(ctx, &p, path, served)
	return p
}

func (s *workerShared) fill(ctx context.Context, p *workerProject, path string, served []workerProject) error {
	var err error
	if p.prof, err = profile.LoadProfile(path, s.dep); err != nil {
		return err
	}
	if err := repoServed(p.name, p.prof, served); err != nil {
		return err
	}
	p.settings = projection.SettingsHash(workerSettings(p.prof))
	if err := checkItemTrust(ctx, s.backend, projectSecretNames(p.prof)); err != nil {
		return err
	}
	store, err := secrets.NewGitHubApps(s.backend, p.prof.Identities, s.red)
	if err != nil {
		return err
	}
	store.BaseURL = githubAPI
	setup, tokens, err := resolveGitHub(ctx, store, p.prof.CodeHost.Repo, p.prof.BaseBranch)
	p.tokens = tokens
	if err != nil {
		return err
	}
	// An empty base_branch is the repository's default branch; from here
	// the host, the workspace and the handler input all see the one value.
	p.prof.BaseBranch = setup.BaseBranch
	gh, err := newGitHubAdapters(p.name, p.prof, s.db, setup)
	if err != nil {
		return err
	}
	p.acts, err = s.activities(ctx, p, gh, setup, store)
	return err
}

// activities are the project's own, with its coder-run store shared with its
// host.
func (s *workerShared) activities(ctx context.Context, p *workerProject, gh *githubAdapters, g githubSetup, store ports.SecretStore) (*workflows.Activities, error) {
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
	runsDir := filepath.Join(git.Root, "results")
	if err := os.MkdirAll(runsDir, 0o700); err != nil {
		return nil, err
	}
	a := projectActivities(activityConfig(p.name, p.prof, g.Identities, approvals > 0, runsDir), gh, s.db)
	a.AgentSecrets, a.Environments = s.backend, s.runner
	a.Workspace, a.Runner, a.Secrets, a.Git, a.Notifier, a.Redactor = git, s.runner, store, git, s.note, s.red
	onHost(a, s.host, s.caps)
	return a, nil
}

// close revokes the project's tokens, until ctx ends. After an error it can be
// called again for those that are left.
func (p workerProject) close(ctx context.Context) error {
	if p.tokens == nil {
		return nil
	}
	return p.tokens.Close(ctx)
}

// openAll opens every registered project, in name order, so that one
// project's error doesn't stop the others. A locked keychain is the only
// error: no project's secrets can be read then (TECHNICAL-SPEC §7.2
// "Unattended commands"). The projects returned with it are the ones it
// already opened or skipped. It gives back the tokens of those it skipped, as
// far as it can within revokeLimit each.
func (s *workerShared) openAll(ctx context.Context) ([]workerProject, error) {
	var out []workerProject
	var locked error
	for _, name := range s.dep.ProjectNames() {
		p := s.open(ctx, name, s.dep.Projects[name].Profile, opened(out))
		if p.err != nil {
			rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), revokeLimit)
			_ = p.close(rctx)
			cancel()
		}
		if errors.Is(p.err, errKeychainLocked) {
			locked = p.err
			continue
		}
		out = append(out, p)
	}
	return out, locked
}

// problems are why the project was skipped, one a line, with every known token
// and secret hidden. They are printed, and shown on the board.
func (s *workerShared) problems(p workerProject) []string {
	lines := problemLines(p.err)
	for i := range lines {
		lines[i] = s.red.Redact(lines[i])
	}
	return lines
}

// printSkipped prints every problem of each project that the worker couldn't
// open, one a line.
func (s *workerShared) printSkipped(w io.Writer, projects []workerProject) {
	for _, p := range projects {
		for _, l := range s.skipped(p) {
			fmt.Fprintf(w, "agent-loop worker: %s\n", l)
		}
	}
}

// skipped is what the worker prints of a project that it couldn't open.
func (s *workerShared) skipped(p workerProject) []string {
	lines := s.problems(p)
	for i := range lines {
		lines[i] = fmt.Sprintf("project %s not loaded: %s", p.name, lines[i])
	}
	return lines
}

// load is what the worker records of the project with every heartbeat.
func (s *workerShared) load(p workerProject) projectLoad {
	if p.err != nil {
		return projectLoad{reason: strings.Join(s.problems(p), "; ")}
	}
	return projectLoad{settings: p.settings}
}

// loads are the projects' loads.
func (s *workerShared) loads(projects []workerProject) projectLoads {
	out := projectLoads{}
	for _, p := range projects {
		out[p.name] = s.load(p)
	}
	return out
}

// opened are the projects that the worker could open.
func opened(projects []workerProject) []workerProject {
	return slices.DeleteFunc(slices.Clone(projects), func(p workerProject) bool { return p.err != nil })
}

// servedProject is a project whose queues the worker polls, each with a
// Temporal worker of its own that has only this project's activities.
type servedProject struct {
	name    string
	queues  []string // the profile's
	items   *queueSet
	workers []worker.Worker
	added   *itemWorkers
}

// beginWorker starts a Temporal worker that polls a queue for the activities.
type beginWorker func(queue string, opts worker.Options, acts *workflows.Activities) (worker.Worker, error)

// serve polls the project's queues that caps cover, and those that waiting
// runs of its items still use from the next poll of items on. On an error it
// has stopped what it started.
func (p workerProject) serve(config string, caps []string, opts worker.Options, begin beginWorker, db queueStore, stdout, stderr io.Writer) (*servedProject, error) {
	// The Temporal workers refuse activities of any other project, so a
	// workflow of one never runs with this project's adapters (TECHNICAL-SPEC
	// §6.1 "Project scoping", #477).
	opts = workflows.ServeOnly(opts, []string{p.name})
	s := &servedProject{name: p.name, queues: workflows.WorkerQueues(p.name, caps, stageCaps(p.prof), p.prof.Environment.Set())}
	s.added = newItemWorkers(opts, func(q string, o worker.Options) (worker.Worker, error) { return begin(q, o, p.acts) })
	keep := func(q string) error {
		w, err := begin(q, opts, p.acts)
		if err == nil {
			s.workers = append(s.workers, w)
		}
		return err
	}
	for _, q := range s.queues {
		if err := keep(q); err != nil {
			s.stop()
			return nil, err
		}
	}
	s.items = newQueueSet(p.name, caps, stageCaps(p.prof), s.queues, db, keep, s.added.start, stdout, stderr)
	s.items.outdated = func() error { return stagesChanged(config, p.name, p.prof) }
	return s, nil
}

// stop ends the project's polling and its runs.
func (s *servedProject) stop() {
	s.added.close()
	for _, w := range slices.Backward(s.workers) {
		w.Stop()
	}
}

// stopAll stops the projects at the same time, so that one with a run that
// hangs doesn't hold up the others.
func stopAll(served []*servedProject) {
	var wg sync.WaitGroup
	for _, s := range served {
		wg.Go(s.stop)
	}
	wg.Wait()
}
