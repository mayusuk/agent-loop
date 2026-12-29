package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/mayusuk/agent-loop/internal/api"
	"github.com/mayusuk/agent-loop/internal/profile"
	"github.com/mayusuk/agent-loop/internal/secrets"
	"github.com/mayusuk/agent-loop/internal/workflows"
)

// serverProject is one registered project as the server loaded it, or, with
// err set, why it couldn't: the server skips such a project (PRODUCT-SPEC
// FR-15 AC5, TECHNICAL-SPEC §11 "Server start"). prof and cfg are set
// whenever the profile could be read, also for a project skipped for its
// Keychain items.
type serverProject struct {
	name string
	prof *profile.Profile
	cfg  workflows.ProjectConfig
	err  error
}

// loadServerProject loads one registered project on its own: its profile,
// and on macOS the Keychain trust of the secrets the deployment's processes
// read for it, the workers' included, so a stale one shows up here and not
// as a stalled run (work plan #95 D5). The error is errKeychainLocked when
// the keychain is locked, which is no fault of the project's.
func loadServerProject(ctx context.Context, dep *profile.Deployment, name string, b secrets.Backend, clockOffset time.Duration) serverProject {
	prof, err := profile.LoadProfile(dep.Projects[name].Profile, dep)
	if err != nil {
		return serverProject{name: name, err: err}
	}
	return serverProject{name: name, prof: prof, cfg: serverConfig(name, prof, clockOffset),
		err: checkItemTrust(ctx, b, append(identitySecretNames(prof.Identities), agentSecretNames(prof)...))}
}

// loadServerProjects loads every registered project, in name order, so that
// one project's error doesn't stop the others. A locked keychain is the only
// error: no project's secrets can be checked then, so the server stops
// (TECHNICAL-SPEC §7.2 "Unattended commands"). The projects returned with it
// are the ones skipped for a problem of their own, which the owner can fix
// at the same time.
func loadServerProjects(ctx context.Context, dep *profile.Deployment, b secrets.Backend, clockOffset time.Duration) ([]serverProject, error) {
	var out []serverProject
	var locked error
	for _, name := range dep.ProjectNames() {
		p := loadServerProject(ctx, dep, name, b, clockOffset)
		if errors.Is(p.err, errKeychainLocked) {
			locked = p.err
			continue
		}
		out = append(out, p)
	}
	return out, locked
}

// serverConfig is the config the server sends the project's workflow, at
// start and on a reload: the profile's server settings and the live test
// clock.
func serverConfig(name string, p *profile.Profile, clockOffset time.Duration) workflows.ProjectConfig {
	cfg := projectConfig(name, p)
	cfg.ClockOffset = clockOffset
	return cfg
}

// loadedNames are the names of the projects that loaded.
func loadedNames(projects []serverProject) []string {
	var out []string
	for _, p := range projects {
		if p.err == nil {
			out = append(out, p.name)
		}
	}
	return out
}

// projectsLabel names the loaded projects on server start's start line:
// "project a", or "projects a, b" (work plan #667 D3).
func projectsLabel(loaded []string) string {
	if len(loaded) == 1 {
		return "project " + loaded[0]
	}
	return "projects " + strings.Join(loaded, ", ")
}

// printSkipped prints every problem of each project that didn't load, one a
// line (work plan #667 D3).
func printSkipped(w io.Writer, projects []serverProject) {
	for _, p := range projects {
		for _, l := range problemLines(p.err) {
			fmt.Fprintf(w, "agent-loop server start: project %s not loaded: %s\n", p.name, l)
		}
	}
}

// problemLines are err's problems, each on one line. A nil error has none.
func problemLines(err error) []string {
	if err == nil {
		return nil
	}
	msgs := []string{err.Error()}
	var pe *profile.Error
	if errors.As(err, &pe) {
		msgs = nil
		for _, p := range pe.Problems {
			msgs = append(msgs, p.String())
		}
	}
	for i, m := range msgs {
		ls := strings.Split(m, "\n")
		for j := range ls {
			ls[j] = strings.TrimSpace(ls[j])
		}
		msgs[i] = strings.Join(slices.DeleteFunc(ls, func(l string) bool { return l == "" }), " ")
	}
	return msgs
}

// apiProject is the project as the API holds it. A skipped one keeps its
// config when its profile could be read, so that the board judges its items'
// capable-host waits as for any project, and has no reloader.
func (p serverProject) apiProject(dep *profile.Deployment) api.Project {
	if p.err != nil {
		return api.Project{Config: p.cfg, NotLoaded: strings.Join(problemLines(p.err), "; ")}
	}
	return api.Project{Config: p.cfg, Reloader: &serverReloader{name: p.name, dep: dep, start: p.prof, clockOffset: p.cfg.ClockOffset}}
}

// serverService is the API service with every registered project on it, also
// the ones that didn't load.
func serverService(dep *profile.Deployment, projects []serverProject, wf api.Workflows, db api.Projection, buildID string) *api.Service {
	svc := &api.Service{Workflows: wf, Projection: db, BuildID: buildID}
	for _, p := range projects {
		svc.SetProject(p.name, p.apiProject(dep))
	}
	return svc
}
