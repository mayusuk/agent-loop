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

// reloads holds the locks for the state reloads change. serial is held
// for a whole reload, validation and signal included, so reloads run one
// after the other (work plan #525 D6). mu guards only Running and
// StageCaps, for the board's read and the reload's swap, so the board
// never waits on a reload's validation (review R1).
type reloads struct {
	serial sync.Mutex
	mu     sync.RWMutex
}

// runCaps are the capabilities the board judges a queued run's wait
// against: those recorded with the run, from its item's own settings, or
// the project's current set for a run recorded without them, by a build
// before 0.5.0 (TECHNICAL-SPEC §6.4, work plan #525 D9). A set that no stage
// has any more needs docker too when a stage uses it (work plan #640 D10).
func (s *Service) runCaps(project string, st contract.Stage, caps []string, recorded bool) []string {
	s.reload.mu.RLock()
	defer s.reload.mu.RUnlock()
	if recorded {
		return workflows.RunNeeds(s.StageCaps[project], caps)
	}
	return s.StageCaps[project][st]
}

// ProjectReload reads the project's profile again, validates it and, when
// it has no errors, sends its server settings to the project's workflow
// with the config signal (FR-12 AC5, TECHNICAL-SPEC §6.2, §11, #523 D-c).
// A refusal is in the reply, not an error, so its problems can be printed
// (work plan #525 D2). The workflow must be running: a reload doesn't start
// it (D3). A dry run answers the same, counted from the running config,
// and sends and changes nothing (work plan #532 D6).
func (s *Service) ProjectReload(ctx context.Context, req *apiv1.ProjectReloadRequest) (*apiv1.ProjectReloadReply, error) {
	p := req.GetProject()
	if err := s.known(p); err != nil {
		return nil, err
	}
	if s.Reloader == nil {
		return nil, status.Error(codes.Unimplemented, "this server can't reload a project")
	}
	s.reload.serial.Lock()
	defer s.reload.serial.Unlock()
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
	if req.GetDryRun() {
		s.reload.mu.RLock()
		defer s.reload.mu.RUnlock()
		out.ServerChanges = workflows.ConfigChanges(s.Running[p], r.Config)
		return out, nil
	}
	id := workflows.ProjectID(p)
	if err := s.signal(ctx, id, workflows.SignalConfig, workflows.ConfigSignal{Config: r.Config}); err != nil {
		return nil, err
	}
	out.WorkflowId = id
	s.reload.mu.Lock()
	defer s.reload.mu.Unlock()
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
