package api

import (
	"context"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	apiv1 "github.com/mayusuk/agent-loop/internal/api/v1"
	"github.com/mayusuk/agent-loop/internal/workflows"
)

// Reloader reads one project's profile again for `project reload` (FR-12
// AC5, TECHNICAL-SPEC §11, #525). Each loaded project has its own. The
// server implements it: the API has no profile code.
type Reloader interface {
	Reload(ctx context.Context) (Reload, error)
}

// Reload is a profile read again: the config the server would send, the
// validation problems (any error refuses it), and the worker settings that
// differ from the profile the server loaded the project with.
type Reload struct {
	Config        workflows.ProjectConfig
	Problems      []Problem
	WorkerChanges []string
}

// Problem is one validation problem, as project validate reports it.
type Problem struct {
	Error               bool
	Code, Message, Hint string
}

// ProjectReload reads the project's profile again, validates it and, when
// it has no errors, sends its server settings to the project's workflow
// with the config signal (FR-12 AC5, TECHNICAL-SPEC §6.2, §11, #523 D-c).
// A refusal is in the reply, not an error, so its problems can be printed
// (work plan #525 D2). The workflow must be running: a reload doesn't start
// it (D3). A project the server skipped has no config to compare with or
// send, so its reload is refused with the reason (work plan #667 D5).
// Nothing is sent to any other project. A dry run answers the same, counted
// from the running config, and sends and changes nothing (work plan #532
// D6).
func (s *Service) ProjectReload(ctx context.Context, req *apiv1.ProjectReloadRequest) (*apiv1.ProjectReloadReply, error) {
	name := req.GetProject()
	if err := s.known(name); err != nil {
		return nil, err
	}
	s.reloading.Lock()
	defer s.reloading.Unlock()
	// Read under the lock, so it is what the reload before this one left.
	p, ok := s.projects.get(name)
	switch {
	case !ok:
		return nil, unknownProject(name)
	case p.NotLoaded != "":
		return nil, status.Errorf(codes.FailedPrecondition, "project %s isn't loaded: %s (fix it, then restart the server)", name, p.NotLoaded)
	case p.Reloader == nil:
		return nil, status.Error(codes.Unimplemented, "this server can't reload a project")
	}
	r, err := p.Reloader.Reload(ctx)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "reload %s: %v", name, err)
	}
	out := &apiv1.ProjectReloadReply{WorkerChanges: r.WorkerChanges}
	for _, pr := range r.Problems {
		sev := "warning"
		if pr.Error {
			sev = "error"
			out.Refused = true
		}
		out.Problems = append(out.Problems, &apiv1.ValidationProblem{Severity: sev, Code: pr.Code, Message: pr.Message, Hint: pr.Hint})
	}
	if out.Refused {
		out.WorkerChanges = nil
		return out, nil
	}
	out.ServerChanges = workflows.ConfigChanges(p.Config, r.Config)
	if req.GetDryRun() {
		return out, nil
	}
	id := workflows.ProjectID(name)
	if err := s.signal(ctx, id, workflows.SignalConfig, workflows.ConfigSignal{Config: r.Config}); err != nil {
		return nil, err
	}
	out.WorkflowId = id
	p.Config = r.Config
	s.SetProject(name, p)
	return out, nil
}
