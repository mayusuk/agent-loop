package main

import (
	"context"
	"time"

	"github.com/mayusuk/agent-loop/internal/api"
	"github.com/mayusuk/agent-loop/internal/ports"
	"github.com/mayusuk/agent-loop/internal/profile"
)

// serverReloader is one loaded project's api.Reloader for `project reload`
// (FR-12 AC5, TECHNICAL-SPEC §11, #523 D-c, #525): it reads the project's
// profile again from the path registered when the server started (work plan
// #525 D1), validates it as project validate does, and builds the config the
// server sends.
type serverReloader struct {
	name string
	dep  *profile.Deployment
	// start is the profile the server loaded the project with: worker
	// settings are compared with it, since the workers started from it too
	// (§11).
	start *profile.Profile
	// clockOffset is the live test clock the server started with, which a
	// reload keeps (work plan #525 D7).
	clockOffset time.Duration
}

var _ api.Reloader = (*serverReloader)(nil)

func (r *serverReloader) Reload(ctx context.Context) (api.Reload, error) {
	lp := &localProject{name: r.name, dep: r.dep}
	lp.prof, lp.profErr = profile.LoadProfile(r.dep.Projects[r.name].Profile, r.dep)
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
	out.Config = serverConfig(r.name, lp.prof, r.clockOffset)
	out.WorkerChanges = workerChanges(r.start, lp.prof)
	return out, nil
}
