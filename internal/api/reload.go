package api

import (
	"context"
	"sync"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/mayusuk/agent-loop/contract"
	apiv1 "github.com/mayusuk/agent-loop/internal/api/v1"
	"github.com/mayusuk/agent-loop/internal/workflows"
)

// Reloader reads a project's profile again for `project reload` (FR-12 AC5,
// TECHNICAL-SPEC §11, #525). The server implements it: the API has no
// profile code.
type Reloader interface {
	Reload(ctx context.Context, project string) (Reload, error)
}

// Reload is a profile read again: the config the server would send, the
// validation problems (any error refuses it), and the worker settings that
// differ from the profile the server started with.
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

// reloads holds the state reloads change: each project's config as last
// sent, and the board's capability sets. mu also serialises reloads (work
// plan #525 D6).
type reloads struct {
	mu sync.Mutex
}

// stageCaps is the project's stage capabilities for the board, under the
// lock a reload takes.
func (s *Service) stageCaps(project string, st contract.Stage) []string {
	s.reload.mu.Lock()
	defer s.reload.mu.Unlock()
	return s.StageCaps[project][st]
}

// ProjectReload reads the project's profile again, validates it and, when
// it has no errors, sends its server settings to the project's workflow
// with the config signal (FR-12 AC5, TECHNICAL-SPEC §6.2, §11, #523 D-c).
// A refusal is in the reply, not an error, so its problems can be printed
// (work plan #525 D2). The workflow must be running: a reload doesn't start
// it (D3).
func (s *Service) ProjectReload(ctx context.Context, req *apiv1.ProjectReloadRequest) (*apiv1.ProjectReloadReply, error) {
	p := req.GetProject()
	if err := s.known(p); err != nil {
		return nil, err
	}
	if s.Reloader == nil {
		return nil, status.Error(codes.Unimplemented, "this server can't reload a project")
	}
	s.reload.mu.Lock()
	defer s.reload.mu.Unlock()
	r, err := s.Reloader.Reload(ctx, p)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "reload %s: %v", p, err)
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
	id := workflows.ProjectID(p)
	if err := s.signal(ctx, id, workflows.SignalConfig, workflows.ConfigSignal{Config: r.Config}); err != nil {
		return nil, err
	}
	out.WorkflowId = id
	out.ServerChanges = workflows.ConfigChanges(s.Running[p], r.Config)
	if s.Running == nil {
		s.Running = map[string]workflows.ProjectConfig{}
	}
	s.Running[p] = r.Config
	if s.StageCaps == nil {
		s.StageCaps = map[string]map[contract.Stage][]string{}
	}
	s.StageCaps[p] = r.Config.Item.StageCaps
	return out, nil
}
