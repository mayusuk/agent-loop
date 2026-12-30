package main

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/mayusuk/agent-loop/internal/profile"
)

const (
	// retrySkipped is how often a worker tries a skipped project again when
	// neither its profile nor the deployment config changed: trying a bad key
	// on every heartbeat would call GitHub and the Keychain for nothing (0.7.0
	// plan D9).
	retrySkipped = 5 * time.Minute
	// openLimit bounds one try while the worker runs, so that a project whose
	// host doesn't answer holds up the others for no longer.
	openLimit = time.Minute
	// revokeLimit bounds each round of revocations, for all projects together,
	// so that a GitHub that doesn't answer holds up neither the other projects
	// nor the worker's end (review R3 of #693).
	revokeLimit = 20 * time.Second
	// revokeFor is how long a worker tries to revoke a closed project's tokens:
	// they expire after an hour.
	revokeFor = time.Hour
)

// liveProjects are a worker's projects while it runs. On every heartbeat it
// opens the projects that are new in the deployment config, tries the skipped
// ones again and closes the removed ones, and the others go on (PRODUCT-SPEC
// FR-15 AC6, TECHNICAL-SPEC §6.4 "Loading projects").
//
// Everything but loads belongs to one goroutine: the caller's until follow, and
// follow's from then on. So a slow GitHub or Keychain call never delays a
// heartbeat.
type liveProjects struct {
	shared *workerShared
	// serve starts polling a project's queues.
	serve func(p workerProject) (*servedProject, error)
	// running reports whether the project's workflow runs: a server has then
	// loaded the project.
	running func(ctx context.Context, project string) (bool, error)
	now     func() time.Time
	// reread is how long an entry must be gone before its project is closed,
	// since an editor can empty the file before it writes it (#665 D19).
	reread time.Duration
	// openLimit and revokeLimit are the constants; tests shorten them.
	openLimit, revokeLimit time.Duration

	projects map[string]*liveProject
	revoking []revocation
	said     map[string]string // the last message on each subject, printed once
	stop     func()            // ends follow's goroutine

	stdout, stderr io.Writer

	mu    sync.Mutex
	loads projectLoads
}

// liveProject is a project that the worker serves, or, with err set, one that
// it skipped.
type liveProject struct {
	workerProject
	served *servedProject
	tried  time.Time // when a skipped project was last tried
}

// revocation is a closed project, or one that didn't open, whose tokens are to
// be revoked.
type revocation struct {
	project workerProject
	until   time.Time
	said    bool // that it failed
}

// newLiveProjects are the projects as the worker opened them at its start.
func newLiveProjects(s *workerShared, opened []workerProject, stdout, stderr io.Writer) *liveProjects {
	l := &liveProjects{shared: s, now: time.Now, reread: time.Second, openLimit: openLimit, revokeLimit: revokeLimit, projects: map[string]*liveProject{}, said: map[string]string{},
		stop: func() {}, stdout: stdout, stderr: stderr, loads: s.loads(opened)}
	for _, p := range opened {
		lp := &liveProject{workerProject: p}
		if p.err != nil {
			lp.tried = l.now()
			l.giveBack(p)                                     // what openAll couldn't revoke
			l.said[p.name] = strings.Join(s.skipped(p), "\n") // the start prints them
		}
		l.projects[p.name] = lp
	}
	return l
}

// loaded is what the next heartbeat records of the projects.
func (l *liveProjects) loaded() projectLoads {
	l.mu.Lock()
	defer l.mu.Unlock()
	return maps.Clone(l.loads)
}

// serveAll starts polling for every project that opened. It returns their names
// and queues.
func (l *liveProjects) serveAll() (names, queues []string, err error) {
	for _, name := range slices.Sorted(maps.Keys(l.projects)) {
		p := l.projects[name]
		if p.err != nil {
			continue
		}
		if p.served, err = l.serve(p.workerProject); err != nil {
			return nil, nil, err
		}
		names, queues = append(names, name), append(queues, p.served.queues...)
	}
	return names, queues, nil
}

// follow runs step in a goroutine of its own, once after each call of the
// function it returns, until ctx ends or stop is called. A call while a step
// runs has one more step run after it.
func (l *liveProjects) follow(ctx context.Context) (wake func()) {
	ctx, cancel := context.WithCancel(ctx)
	woken, done := make(chan struct{}, 1), make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-ctx.Done():
				return
			case <-woken:
				if ctx.Err() == nil {
					l.step(ctx)
				}
			}
		}
	}()
	l.stop = func() { cancel(); <-done }
	return func() {
		select {
		case woken <- struct{}{}:
		default:
		}
	}
}

// step polls the queues that the served projects' items need, and brings the
// projects in line with the deployment config.
func (l *liveProjects) step(ctx context.Context) {
	for _, name := range slices.Sorted(maps.Keys(l.projects)) {
		if s := l.projects[name].served; s != nil {
			s.items.poll(ctx)
		}
	}
	entries, ok := l.entries(ctx)
	if ok {
		for _, name := range slices.Sorted(maps.Keys(l.projects)) {
			if _, registered := entries[name]; !registered {
				l.close(name)
			}
		}
		// What was said of an entry that is gone doesn't hold for a new one
		// with its name. "" is the config itself.
		maps.DeleteFunc(l.said, func(name, _ string) bool {
			_, registered := entries[name]
			return name != "" && !registered
		})
	}
	l.revoke(ctx)
	old := len(l.revoking)
	for _, name := range slices.Sorted(maps.Keys(entries)) {
		if ctx.Err() != nil {
			break
		}
		p, path := l.projects[name], entries[name].Profile
		switch {
		case p == nil:
			l.openNew(ctx, name, path)
		case p != nil && p.err != nil && l.due(p, path):
			l.open(ctx, name, path)
		}
	}
	if len(l.revoking) > old {
		l.revoke(ctx) // of projects that didn't open
	}
}

// entries are the projects that the deployment config registers now. ok is
// false when it can't be read, which changes nothing and is logged once. A
// config without a project that the worker has is read a second time.
func (l *liveProjects) entries(ctx context.Context) (entries map[string]profile.Project, ok bool) {
	dep, err := withProjectsNow(l.shared.dep)
	if err == nil && slices.ContainsFunc(slices.Collect(maps.Keys(l.projects)), func(name string) bool {
		_, registered := dep.Projects[name]
		return !registered
	}) {
		select {
		case <-ctx.Done():
			return nil, false
		case <-time.After(l.reread):
		}
		dep, err = withProjectsNow(l.shared.dep)
	}
	if err != nil {
		if l.said[""] != "" {
			return nil, false // logged already, maybe with another reason
		}
		l.sayOnce("", fmt.Sprintf("the deployment config can't be read, so no project is added or removed: %s", strings.Join(problemLines(err), "; ")))
		return nil, false
	}
	l.sayOnce("", "")
	return dep.Projects, true
}

// openNew opens a new project once a server has loaded it. Until then its owner
// can still be editing the profile, and the worker would keep what it opened
// (#665 D16), so it only logs a clash with a project that it serves: the server
// refuses such a project, whose workflow then never runs (PRODUCT-SPEC FR-15
// AC7, #670 D4).
func (l *liveProjects) openNew(ctx context.Context, name, path string) {
	runs, err := l.running(ctx, name)
	if ctx.Err() != nil {
		return
	}
	if err == nil && runs {
		l.open(ctx, name, path)
		return
	}
	var lines []string
	// A profile that can't be read says nothing: its owner may still be
	// writing it.
	if prof, perr := profile.LoadProfile(path, l.shared.dep); perr == nil {
		lines = l.shared.skipped(workerProject{name: name, err: repoServed(name, prof, l.serving())})
	}
	if len(lines) == 0 && err != nil {
		lines = []string{fmt.Sprintf("can't tell whether project %s has started: %v", name, err)}
	}
	l.sayOnce(name, lines...)
}

// serving are the projects that the worker serves.
func (l *liveProjects) serving() []workerProject {
	var out []workerProject
	for _, name := range slices.Sorted(maps.Keys(l.projects)) {
		if p := l.projects[name]; p.served != nil {
			out = append(out, p.workerProject)
		}
	}
	return out
}

// due reports whether to try a skipped project again: its profile or the
// deployment config changed, or the last try was long enough ago.
func (l *liveProjects) due(p *liveProject, path string) bool {
	return l.now().Sub(p.tried) >= retrySkipped || projectFiles(l.shared.dep.Path, path) != p.files
}

// open opens a new or skipped project and polls its queues, or skips it.
func (l *liveProjects) open(ctx context.Context, name, path string) {
	tried := l.now()
	octx, cancel := context.WithTimeout(ctx, l.openLimit)
	defer cancel()
	p := &liveProject{workerProject: l.shared.open(octx, name, path, l.serving()), tried: tried}
	if ctx.Err() != nil {
		// The worker is stopping, so a failure says nothing of the project.
		l.giveBack(p.workerProject)
		return
	}
	if p.err == nil {
		p.served, p.err = l.serve(p.workerProject)
	}
	if p.err != nil {
		l.giveBack(p.workerProject)
	}
	l.projects[name] = p
	l.record(name, l.shared.load(p.workerProject))
	if p.err != nil {
		l.sayOnce(name, l.shared.skipped(p.workerProject)...)
		return
	}
	delete(l.said, name)
	fmt.Fprintf(l.stdout, "agent-loop worker: loaded project %s, queues %s\n", name, strings.Join(p.served.queues, ", "))
	p.served.items.poll(ctx)
}

// close ends the worker's part in a project whose entry is gone: its polling
// and its runs, and, with the next revoke, its tokens.
func (l *liveProjects) close(name string) {
	p := l.projects[name]
	delete(l.projects, name)
	delete(l.said, name)
	l.forget(name)
	if p.served != nil {
		p.served.stop()
	}
	l.giveBack(p.workerProject)
	fmt.Fprintf(l.stdout, "agent-loop worker: closed project %s: it isn't in the deployment config any more\n", name)
}

// giveBack has the next revoke revoke the project's tokens.
func (l *liveProjects) giveBack(p workerProject) {
	if p.tokens != nil {
		l.revoking = append(l.revoking, revocation{project: p, until: l.now().Add(revokeFor)})
	}
}

// revoke revokes the tokens that were given back, of all projects at the same
// time, until ctx ends or revokeLimit is over. Those it can't revoke are tried
// again on the next heartbeats and when the worker ends, until they expire.
func (l *liveProjects) revoke(ctx context.Context) {
	rctx, cancel := context.WithTimeout(ctx, l.revokeLimit)
	defer cancel()
	errs := make([]error, len(l.revoking))
	var wg sync.WaitGroup
	for i, r := range l.revoking {
		wg.Go(func() { errs[i] = r.project.close(rctx) })
	}
	wg.Wait()
	var left []revocation
	for i, r := range l.revoking {
		if errs[i] == nil || !l.now().Before(r.until) {
			continue
		}
		if !r.said && ctx.Err() == nil {
			r.said = true
			fmt.Fprintf(l.stderr, "agent-loop worker: revoking project %s's tokens: %s\n", r.project.name, l.shared.red.Redact(strings.Join(problemLines(errs[i]), "; ")))
		}
		left = append(left, r)
	}
	l.revoking = left
}

func (l *liveProjects) record(name string, load projectLoad) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.loads[name] = load
}

func (l *liveProjects) forget(name string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.loads, name)
}

// sayOnce prints the lines, unless they are the last that were said on the
// subject. No line lets the next be printed again.
func (l *liveProjects) sayOnce(subject string, lines ...string) {
	m := strings.Join(lines, "\n")
	if l.said[subject] == m {
		return
	}
	l.said[subject] = m
	for _, line := range lines {
		if line != "" {
			fmt.Fprintf(l.stderr, "agent-loop worker: %s\n", line)
		}
	}
}

// stopServing ends the polling and the runs of every project when the worker
// ends, all at the same time.
func (l *liveProjects) stopServing() {
	l.stop()
	var served []*servedProject
	for _, p := range l.projects {
		if p.served != nil {
			served = append(served, p.served)
		}
	}
	stopAll(served)
}

// end takes the worker's settings out of the hosts table, since one that starts
// under the same name may have newer ones, and revokes every project's tokens.
func (l *liveProjects) end(ctx context.Context) {
	bg, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := l.shared.db.LeaveHost(bg, l.shared.host, workerID, l.now()); err != nil {
		fmt.Fprintf(l.stderr, "agent-loop worker: %v\n", err)
	}
	for _, p := range l.projects {
		l.giveBack(p.workerProject)
	}
	l.revoke(context.WithoutCancel(ctx))
}

// projectFiles identifies the contents of the files that a project is opened
// from: the deployment config and its profile.
func projectFiles(config, prof string) string {
	h := sha256.New()
	for _, path := range []string{config, prof} {
		b, err := os.ReadFile(path)
		if err != nil {
			b = []byte(err.Error())
		}
		fmt.Fprintf(h, "%s %d %s\n", path, len(b), b)
	}
	return string(h.Sum(nil))
}
