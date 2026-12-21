package main

import (
	"context"
	"fmt"
	"time"

	"github.com/mayusuk/agent-loop/internal/api"
	"github.com/mayusuk/agent-loop/internal/ports"
	"github.com/mayusuk/agent-loop/internal/profile"
)

// serverReloader is the server's api.Reloader for `project reload` (FR-12
// AC5, TECHNICAL-SPEC §11, #523 D-c, #525): it reads the project's profile
// again from the path registered when the server started (work plan #525
// D1), validates it as project validate does, and builds the config the
// server sends.
type serverReloader struct {
	name string
	dep  *profile.Deployment
	// start is the profile the server started with: worker settings are
	// compared with it, since the workers started from it too (§11).
	start *profile.Profile
	// clockOffset is the live test clock the server started with, which a
	// reload keeps (work plan #525 D7).
	clockOffset time.Duration
}

var _ api.Reloader = (*serverReloader)(nil)

func (r *serverReloader) Reload(ctx context.Context, project string) (api.Reload, error) {
	reg, ok := r.dep.Projects[project]
	if !ok || project != r.name {
		return api.Reload{}, fmt.Errorf("project %q isn't the one this server runs", project)
	}
	lp := &localProject{name: project, dep: r.dep}
	lp.prof, lp.profErr = profile.LoadProfile(reg.Profile, r.dep)
	var out api.Reload
	bad := false
	for _, p := range validateProject(ctx, lp) {
		isErr := p.Severity == ports.SeverityError
		bad = bad || isErr
		out.Problems = append(out.Problems, api.Problem{Error: isErr, Code: p.Code, Message: p.Message, Hint: p.Hint})
	}
	if bad || lp.prof == nil {
		return out, nil
	}
	out.Config = projectConfig(project, lp.prof)
	out.Config.ClockOffset = r.clockOffset
	out.WorkerChanges = workerChanges(r.start, lp.prof)
	return out, nil
}
