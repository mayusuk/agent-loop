package api

import (
	"context"
	"errors"
	"slices"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	apiv1 "github.com/mayusuk/agent-loop/internal/api/v1"
	"github.com/mayusuk/agent-loop/internal/projection"
	"github.com/mayusuk/agent-loop/internal/workflows"
)

// Reloader reads the deployment config and a project's profile again for
// `project reload` (FR-12 AC5, FR-15 AC6, TECHNICAL-SPEC §11). The server
// implements it: the API has no profile code.
type Reloader interface {
	// Reload reads the project's entry, and the profile at the path the entry
	// has now. loaded says whether the server runs the project. A config that
	// can't be read is an ErrConfig.
	Reload(ctx context.Context, project string, loaded bool) (Reload, error)
	// Start starts the project's workflow with the config, or signals the
	// config to the one that runs.
	Start(ctx context.Context, cfg workflows.ProjectConfig) error
}

// ErrConfig is a Reloader's error for a deployment config that can't be read.
var ErrConfig = errors.New("the deployment config can't be read")

// Reload is a project read again: the config the server would send, its worker
// settings by key, and the validation problems (any error refuses it).
type Reload struct {
	// Gone is set when the deployment config has no entry for the project.
	// Running are then its workflows that still run, and the rest is empty.
	Gone           bool
	Running        []string
	Config         workflows.ProjectConfig
	Problems       []Problem
	WorkerSettings map[string]string
}

// Problem is one validation problem, as project validate reports it.
type Problem struct {
	Error               bool
	Code, Message, Hint string
}

// ProjectReload reads the project's entry and profile again (TECHNICAL-SPEC
// §11 "Project reload"):
//
//   - A project the server runs gets its server settings with the config signal
//     (FR-12 AC5). Its workflow must be running: a reload doesn't start it
//     (work plan #525 D3).
//   - A new or skipped project is loaded and started (FR-15 AC6).
//   - One whose entry is gone is dropped. No workflow is stopped (#665 D5).
//
// A profile with errors is refused in the reply, not with an error, so its
// problems can be printed (work plan #525 D2). A refused or failed reload
// changes nothing, and nothing is sent to any other project. A dry run answers
// the same, counted from the running config, and sends and changes nothing
// (work plan #532 D6).
func (s *Service) ProjectReload(ctx context.Context, req *apiv1.ProjectReloadRequest) (*apiv1.ProjectReloadReply, error) {
	if s.Reloader == nil {
		return nil, status.Error(codes.Unimplemented, "this server can't reload a project")
	}
	name := req.GetProject()
	s.reloading.Lock()
	defer s.reloading.Unlock()
	// Read under the lock, so it is what the reload before this one left.
	p, known := s.projects.get(name)
	loaded := known && p.NotLoaded == ""
	r, err := s.Reloader.Reload(ctx, name, loaded)
	switch {
	case errors.Is(err, ErrConfig):
		return nil, status.Errorf(codes.FailedPrecondition, "reload %s: %v; nothing was changed", name, err)
	case err != nil:
		return nil, status.Errorf(codes.Internal, "reload %s: %v", name, err)
	case r.Gone && !known:
		return nil, unknownProject(name)
	case r.Gone:
		if !req.GetDryRun() {
			s.RemoveProject(name)
		}
		return &apiv1.ProjectReloadReply{Dropped: true, Running: r.Running}, nil
	}
	out := &apiv1.ProjectReloadReply{}
	for _, pr := range r.Problems {
		sev := "warning"
		if pr.Error {
			sev = "error"
			out.Refused = true
		}
		out.Problems = append(out.Problems, &apiv1.ValidationProblem{Severity: sev, Code: pr.Code, Message: pr.Message, Hint: pr.Hint})
	}
	if out.Refused {
		return out, nil
	}
	if out.OlderHosts, err = s.olderHosts(ctx, name, r.WorkerSettings); err != nil {
		return nil, err
	}
	next := Project{Config: r.Config, WorkerSettings: r.WorkerSettings}
	if loaded {
		out.ServerChanges = workflows.ConfigChanges(p.Config, r.Config)
		out.WorkerChanges = ChangedSettings(p.WorkerSettings, r.WorkerSettings)
		next.WorkerSettings = p.WorkerSettings
	} else {
		out.Loaded = true
	}
	if req.GetDryRun() {
		return out, nil
	}
	id := workflows.ProjectID(name)
	if loaded {
		err = s.signal(ctx, id, workflows.SignalConfig, workflows.ConfigSignal{Config: r.Config})
	} else if err = s.Reloader.Start(ctx, r.Config); err != nil {
		err = status.Errorf(codes.Unavailable, "starting %s: %v", id, err)
	}
	if err != nil {
		return nil, err
	}
	out.WorkflowId = id
	s.SetProject(name, next)
	return out, nil
}

// olderHosts are the healthy hosts, by name, with a worker that serves the
// project with other worker settings (TECHNICAL-SPEC §6.4 "Older settings").
func (s *Service) olderHosts(ctx context.Context, project string, settings map[string]string) ([]string, error) {
	hosts, err := s.Projection.Hosts(ctx)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "reload %s: %v", project, err)
	}
	hash, now := projection.SettingsHash(settings), s.now()
	var out []string
	for _, h := range hosts {
		if h.Healthy(now) && h.OlderSettings(project, hash, now) {
			out = append(out, h.Name)
		}
	}
	return out, nil
}

// ChangedSettings are the keys whose values differ between a and b, sorted.
func ChangedSettings(a, b map[string]string) []string {
	var out []string
	for k, v := range b {
		if a[k] != v {
			out = append(out, k)
		}
	}
	for k := range a {
		if _, ok := b[k]; !ok {
			out = append(out, k)
		}
	}
	slices.Sort(out)
	return out
}
