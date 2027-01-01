package api

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/mayusuk/agent-loop/contract"
	apiv1 "github.com/mayusuk/agent-loop/internal/api/v1"
	"github.com/mayusuk/agent-loop/internal/core"
	"github.com/mayusuk/agent-loop/internal/projection"
	"github.com/mayusuk/agent-loop/internal/workflows"
)

// ErrNotRunning is a Workflows error for a workflow that isn't running.
var ErrNotRunning = errors.New("api: workflow not running")

// ErrStarting is a Workflows error for a workflow that runs but can't
// answer a query yet, because it hasn't registered the query (work plan
// #105 D2).
var ErrStarting = errors.New("api: workflow starting")

// Workflows are the calls the API makes on the running workflows: signals
// for commands and state queries for the board (TECHNICAL-SPEC §11).
// TemporalWorkflows implements it over a Temporal client.
type Workflows interface {
	Signal(ctx context.Context, workflowID, name string, arg any) error
	QueryProject(ctx context.Context, project string) (workflows.ProjectView, error)
	QueryDeployment(ctx context.Context) (workflows.DeploymentState, error)
	// Mint sends the owner's mint Update to the project's workflow
	// (FR-9 AC1, work plan #158 D1).
	Mint(ctx context.Context, project string, req workflows.MintRequest) (workflows.MintReply, error)
	// PlanAbandon sends the owner's abandon Update to the plan's workflow
	// (FR-17 AC9, work plan #160 D1).
	PlanAbandon(ctx context.Context, project, plan string) (workflows.PlanAbandonReply, error)
	// Pinned lists the open item, mint and materialise workflows with the
	// build each is pinned to, for the build wait (TECHNICAL-SPEC §6.4).
	Pinned(ctx context.Context) ([]PinnedWorkflow, error)
	// Run describes the latest run of a workflow, and End terminates one
	// run, for the restart of a stuck workflow (restart.go).
	// TerminationReason is the reason that End, or whatever else terminated
	// the run, gave.
	Run(ctx context.Context, workflowID string) (Run, error)
	End(ctx context.Context, workflowID, runID, reason string) error
	TerminationReason(ctx context.Context, workflowID, runID string) (string, error)
}

// Projection is the read model the API reads; *projection.DB implements
// it.
type Projection interface {
	Board(ctx context.Context, project string, now time.Time) ([]projection.BoardRow, error)
	FindOnBoard(ctx context.Context, project, item string) ([]projection.BoardItem, error)
	ItemLog(ctx context.Context, project, item string) ([]projection.LogEntry, error)
	Hosts(ctx context.Context) ([]projection.Host, error)
	RunQueued(ctx context.Context, project, runID string) (projection.RunQueue, error)
	RefusedRuns(ctx context.Context, to string) (map[projection.WorkflowRun]string, error)
	RefusedFrom(ctx context.Context, workflowID, runID, to string) (string, bool, error)
	Plans(ctx context.Context, project string) ([]projection.PlanRow, error)
	Decisions(ctx context.Context, project, item string) ([]projection.DecisionRow, error)
}

var _ Projection = (*projection.DB)(nil)

// Service is the local API. Every call acts as the owner (TECHNICAL-SPEC
// §11): it is reachable only through the owner's socket or the
// token-protected gateway.
type Service struct {
	apiv1.UnimplementedAgentLoopServer

	Workflows  Workflows
	Projection Projection
	// BuildID is the server's build (its release version). A workflow
	// pinned to it never shows the build wait (work plan #529 D1).
	BuildID string
	// Reloader reads a project again for ProjectReload; nil refuses reloads.
	Reloader Reloader
	// Now is the clock. Nil means time.Now.
	Now func() time.Time

	// projects are the registered projects, loaded or not, changed with
	// SetProject and RemoveProject.
	projects projectSet
	// reloading is held for a whole reload, validation and signal included,
	// so reloads run one after the other (work plan #525 D6).
	reloading sync.Mutex
}

var _ apiv1.AgentLoopServer = (*Service)(nil)

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// Board lists every claimed item of each project, with the project's and
// deployment's waits that have no label: a pause and the daily limit
// (FR-11 AC1), a stage waiting for a capable host, and a workflow waiting
// for its build. A project the server couldn't load is listed
// too, with the error (FR-15 AC5). It also lists the hosts with their
// capabilities and health (FR-11 AC4).
func (s *Service) Board(ctx context.Context, req *apiv1.BoardRequest) (*apiv1.BoardReply, error) {
	projects := s.projects.all()
	names := slices.Sorted(maps.Keys(projects))
	if p := req.GetProject(); p != "" {
		if _, ok := projects[p]; !ok {
			return nil, unknownProject(p)
		}
		names = []string{p}
	}
	out := &apiv1.BoardReply{}
	if d, err := s.Workflows.QueryDeployment(ctx); err != nil {
		out.DeploymentUnknown = true
	} else {
		out.DeploymentPaused = d.Paused
	}
	now := s.now()
	hosts, err := s.Projection.Hosts(ctx)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "board: %v", err)
	}
	for _, h := range hosts {
		ago := int64(-1)
		if !h.LastSeen.IsZero() {
			ago = int64(max(now.Sub(h.LastSeen), 0) / time.Second)
		}
		out.Hosts = append(out.Hosts, &apiv1.BoardHost{Name: h.Name, Capabilities: h.Capabilities, Healthy: h.Healthy(now), LastSeenSecondsAgo: ago})
	}
	builds, err := s.buildWaits(ctx)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "board: %v", err)
	}
	for _, p := range names {
		proj := projects[p]
		pb := &apiv1.ProjectBoard{Name: p, NotLoaded: proj.NotLoaded, NoHost: true}
		for _, h := range hosts {
			if !h.Healthy(now) {
				continue
			}
			if h.Serves(p, now) {
				pb.NoHost = false
			}
			if reason, failed := h.NotLoaded(p, now); failed {
				pb.HostsNotLoaded = append(pb.HostsNotLoaded, &apiv1.HostNotLoaded{Host: h.Name, Reason: reason})
			}
		}
		v, err := s.Workflows.QueryProject(ctx, p)
		if err != nil {
			pb.Unknown = true
			pb.Error = proj.notRunning(err, p)
		} else {
			pb.Paused = v.State.Paused
			pb.DailyLimitReached = v.DailyLimitReached
			for item := range v.State.Items {
				pb.RunningItems = append(pb.RunningItems, item)
			}
			slices.Sort(pb.RunningItems)
			pb.Plans = boardPlans(v.State)
			if m := v.State.Minting; m != nil && m.StageRunID != "" && !v.State.SlotWaiting("", true) {
				// The mint run waits for a capable host (FR-14 AC2, issue #254).
				q, err := s.Projection.RunQueued(ctx, p, m.StageRunID)
				if err != nil {
					return nil, status.Errorf(codes.Internal, "board: %v", err)
				}
				if caps := proj.runCaps(contract.StageMint, q.Caps, q.CapsRecorded); q.Queued && !capableHost(hosts, p, caps, now) {
					pb.Plans[0].Reason = CapableHostWait(caps)
				}
			}
			setPlanBuildWaits(pb.Plans, p, builds)
			pb.DailyRuns, pb.Day = int64(v.State.Daily.Runs), v.State.Daily.Day
			if v.State.ConfigHash != "" {
				// The config it runs with (TECHNICAL-SPEC §10, work plan
				// #532 D4).
				pb.ConfigHash = v.State.ConfigHash
				pb.ConfigApplied = v.State.ConfigApplied.UTC().Format(time.RFC3339)
			}
			if v.State.Spend.Day == v.State.Daily.Day {
				pb.DailySpend = v.State.Spend.Amount
			}
		}
		rows, err := s.Projection.Board(ctx, p, now)
		if err != nil {
			return nil, status.Errorf(codes.Internal, "board: %v", err)
		}
		for _, r := range rows {
			if !pb.Unknown && v.State.SlotWaiting(r.Item, false) {
				// The stage waits for an agent-run slot (NFR-6 AC1,
				// work plan #161 D7).
				r.WaitReason = workflows.SlotWait
			} else if r.QueuedStage != "" {
				if caps := proj.runCaps(r.QueuedStage, r.QueuedCaps, r.QueuedCapsRecorded); !capableHost(hosts, p, caps, now) {
					r.WaitReason = CapableHostWait(caps)
				}
			}
			if b, ok := builds[r.WorkflowID]; ok {
				// It waits for its build, which replaces every other
				// wait (TECHNICAL-SPEC §6.4 "Build wait").
				r.WaitReason = BuildWait(b.BuildID)
				if b.Refused {
					r.NextAction = "run " + RestartCommand(r.WorkflowID)
				}
			}
			pb.Items = append(pb.Items, &apiv1.BoardItem{
				Item: r.Item, State: string(r.State), Round: int64(r.Round), RoundsAllowed: int64(r.RoundsAllowed),
				Blocking: int64(r.Blocking), Host: r.Host, TimeInStateSeconds: int64(r.TimeInState / time.Second),
				NextAction: r.NextAction, WaitReason: r.WaitReason,
			})
		}
		out.Projects = append(out.Projects, pb)
	}
	return out, nil
}

// buildWaits are the workflows that wait for a build, by workflow ID
// (TECHNICAL-SPEC §6.4). When Temporal can't list them, the board shows no
// build waits (work plan #529 D5).
func (s *Service) buildWaits(ctx context.Context) (map[string]Waiting, error) {
	pinned, err := s.Workflows.Pinned(ctx)
	if err != nil {
		return nil, nil
	}
	refused, err := s.Projection.RefusedRuns(ctx, s.BuildID)
	if err != nil {
		return nil, err
	}
	out := map[string]Waiting{}
	for _, w := range Stranded(pinned, refused, s.BuildID) {
		out[w.WorkflowID] = w
	}
	return out, nil
}

// setPlanBuildWaits puts the build wait on the minting row, for the
// project's mint workflow, and on each plan row whose materialise workflow
// waits (work plan #529 D6).
func setPlanBuildWaits(plans []*apiv1.BoardPlan, project string, builds map[string]Waiting) {
	for _, bp := range plans {
		var id string
		switch {
		case bp.State == string(core.StateMinting):
			id = workflows.MintWorkflowID(project)
		case bp.PlanKey != "":
			id = workflows.PlanWorkflowID(project, bp.PlanKey)
		default:
			continue
		}
		if b, ok := builds[id]; ok {
			bp.Reason = BuildWait(b.BuildID)
			if b.Refused {
				bp.NextAction = "run " + RestartCommand(id)
			}
		}
	}
}

// boardPlans are the project's planning waits (FR-11 AC1, FR-10 AC1, work
// plan #158 D8): the running mint, a mint in mint_escalated, and every open
// plan proposal.
func boardPlans(st workflows.ProjectState) []*apiv1.BoardPlan {
	var out []*apiv1.BoardPlan
	if st.Minting != nil {
		bp := &apiv1.BoardPlan{State: string(core.StateMinting), NextAction: "the minter proposes a plan"}
		if st.SlotWaiting("", true) {
			bp.Reason = workflows.SlotWait // work plan #161 D7
		}
		out = append(out, bp)
	}
	if m := st.LastMint; m != nil && m.State == core.StateMintEscalated {
		bp := &apiv1.BoardPlan{State: string(m.State), MintId: m.MintID, NextAction: "run agent-loop mint again"}
		if m.Escalation != nil {
			bp.Reason = m.Escalation.Reason
		}
		out = append(out, bp)
	}
	for _, pl := range st.Plans {
		bp := &apiv1.BoardPlan{State: string(pl.State), NextAction: planNext(pl), MintId: pl.MintID, PlanKey: pl.PlanKey, Proposal: pl.Proposal}
		if pl.Escalation != nil {
			bp.Reason = pl.Escalation.Reason
		}
		out = append(out, bp)
	}
	return out
}

// planNext is what happens next to a plan in the project's planning state,
// or what the owner can do (FR-11 AC1, work plan #160 D4).
func planNext(pl core.PlanState) string {
	switch pl.State {
	case core.StatePlanProposed:
		return "merge the proposal to approve it, or close it to reject it"
	case core.StateMaterialising:
		return "materialise creates the task items"
	case core.StateMaterialiseEscalated:
		return "merge a fix to the plan, or run agent-loop plan abandon " + pl.PlanKey
	}
	return ""
}

// MintRefusal is the plain-language cause of each mint refusal (FR-9 AC1,
// work plan #158 D7).
var MintRefusal = map[core.Reason]string{
	workflows.ReasonMinterDisabled:   "the profile has no source_of_truth or no mint stage command",
	core.ReasonProjectPaused:         "the project or the deployment is paused",
	core.ReasonMinterRunning:         "a mint is already running for the project",
	core.ReasonOpenProposal:          "the project has an open plan proposal: merge or close it first",
	core.ReasonMaterialiseUnfinished: "a materialise run hasn't finished: fix the plan, or abandon it with agent-loop plan abandon",
	workflows.ReasonMintStopping:     "the last mint was stopped and its agent may still run: try again in 2 minutes",
	core.ReasonDailyLimit:            "the project's daily limit (agent runs or spend) is reached: try again after 00:00",
}

// Mint starts the project's MintWorkflow (TECHNICAL-SPEC §11, FR-9 AC1).
// A refusal is FAILED_PRECONDITION naming the reason (work plan #158 D7).
func (s *Service) Mint(ctx context.Context, req *apiv1.MintRequest) (*apiv1.MintReply, error) {
	if err := s.known(req.GetProject()); err != nil {
		return nil, err
	}
	// A restart that stopped after it ended the mint's run told the project
	// nothing, or is still waiting to be read, so the mint brings it.
	var mint workflows.MintRequest
	switch last, err := s.Workflows.Run(ctx, workflows.MintWorkflowID(req.GetProject())); {
	case err != nil && !errors.Is(err, ErrNotRunning):
		return nil, status.Errorf(codes.Unavailable, "mint: reading the last mint: %v", err)
	case err == nil && last.Terminated:
		mint.Ended = &workflows.EndedMint{RunID: last.RunID, At: last.Closed}
	}
	r, err := s.Workflows.Mint(ctx, req.GetProject(), mint)
	if err == nil && r.Refused == core.ReasonMinterRunning {
		// A stuck mint never ends by itself.
		if err := s.refuseStuck(ctx, r.WorkflowID); err != nil {
			return nil, err
		}
	}
	switch {
	case errors.Is(err, ErrNotRunning), errors.Is(err, ErrStarting):
		p, _ := s.projects.get(req.GetProject())
		msg := p.notRunning(err, req.GetProject())
		if p.NotLoaded != "" && errors.Is(err, ErrNotRunning) {
			msg += ", because the server couldn't load it: " + p.NotLoaded
		}
		return nil, status.Error(codes.FailedPrecondition, msg)
	case err != nil:
		return nil, status.Errorf(codes.Unavailable, "mint: %v", err)
	case r.Refused != "":
		why := MintRefusal[r.Refused]
		if why == "" {
			why = string(r.Refused)
		}
		if r.Proposal != "" {
			why = "the mint that was stopped had already opened plan proposal " + r.Proposal + ": close it first"
		}
		return nil, status.Errorf(codes.FailedPrecondition, "mint refused (%s): %s", r.Refused, why)
	}
	return &apiv1.MintReply{WorkflowId: r.WorkflowID}, nil
}

// PlanAbandon abandons a plan in materialise_escalated (TECHNICAL-SPEC §11,
// FR-17 AC9). A plan in any other state, or one with no running workflow,
// is FAILED_PRECONDITION naming why (work plan #160 D1, D5).
func (s *Service) PlanAbandon(ctx context.Context, req *apiv1.PlanAbandonRequest) (*apiv1.PlanAbandonReply, error) {
	project, names := req.GetProject(), s.projects.names()
	switch {
	case req.GetPlan() == "":
		return nil, status.Error(codes.InvalidArgument, "name the plan to abandon")
	case len(names) == 0:
		return nil, status.Error(codes.FailedPrecondition, "no projects are registered, so there is no plan to abandon")
	case project == "" && len(names) == 1:
		project = names[0]
	case project == "":
		return nil, status.Errorf(codes.InvalidArgument, "name the plan's project with --project: registered projects are %s", strings.Join(names, ", "))
	default:
		if err := s.known(project); err != nil {
			return nil, err
		}
	}
	// Nothing answers an Update to a stuck workflow.
	if err := s.refuseStuck(ctx, workflows.PlanWorkflowID(project, req.GetPlan())); err != nil {
		return nil, err
	}
	r, err := s.Workflows.PlanAbandon(ctx, project, req.GetPlan())
	switch {
	case errors.Is(err, ErrNotRunning):
		return nil, status.Errorf(codes.FailedPrecondition, "plan %s of project %s isn't waiting for the owner: only a plan in %s can be abandoned",
			req.GetPlan(), project, core.StateMaterialiseEscalated)
	case errors.Is(err, ErrStarting):
		return nil, status.Error(codes.FailedPrecondition, notRunning(err, "plan "+req.GetPlan()))
	case err != nil:
		return nil, status.Errorf(codes.Unavailable, "plan abandon: %v", err)
	case !r.Abandoned:
		return nil, status.Errorf(codes.FailedPrecondition, "plan %s is in %s: only a plan in %s can be abandoned", req.GetPlan(), r.State, core.StateMaterialiseEscalated)
	}
	return &apiv1.PlanAbandonReply{WorkflowId: workflows.PlanWorkflowID(project, req.GetPlan())}, nil
}

// capableHost reports whether a healthy host serves the project and has every
// capability in caps, so it polls the stage's queue (TECHNICAL-SPEC §6.4, work
// plan #162 D3).
func capableHost(hosts []projection.Host, project string, caps []string, now time.Time) bool {
	for _, h := range hosts {
		if h.Healthy(now) && h.Serves(project, now) && h.Covers(caps) {
			return true
		}
	}
	return false
}

// CapableHostWait is the board's wait reason for a stage that waits for a
// healthy host with caps: capable_host and the sorted set, comma-separated
// (FR-14 AC2, work plan #162 D4). No caps means the default, agent.
func CapableHostWait(caps []string) string {
	q := strings.TrimPrefix(workflows.CapabilityQueue(caps), "cap:")
	return "capable_host " + strings.ReplaceAll(q, "+", ",")
}

func notRunning(err error, what string) string {
	if errors.Is(err, ErrStarting) {
		return what + " is starting: try again in a moment"
	}
	if errors.Is(err, ErrNotRunning) {
		return what + " isn't running: start it with agent-loop server start"
	}
	return err.Error()
}

// notRunning is notRunning for the project's own workflow. A project the
// server skipped gets no hint to start the server, which is what skipped it
// (work plan #667 D2).
func (p Project) notRunning(err error, name string) string {
	if p.NotLoaded != "" && errors.Is(err, ErrNotRunning) {
		return "project " + name + " isn't running"
	}
	return notRunning(err, "project "+name)
}

func (s *Service) known(project string) error {
	if _, ok := s.projects.get(project); !ok {
		return unknownProject(project)
	}
	return nil
}

func unknownProject(name string) error {
	return status.Errorf(codes.NotFound, "project %q isn't registered in the deployment config", name)
}

var itemCommands = map[apiv1.ItemCommandKind]core.Command{
	apiv1.ItemCommandKind_ITEM_COMMAND_KIND_PAUSE:  core.CommandPause,
	apiv1.ItemCommandKind_ITEM_COMMAND_KIND_RESUME: core.CommandResume,
	apiv1.ItemCommandKind_ITEM_COMMAND_KIND_ABORT:  core.CommandAbort,
}

// ItemCommand signals an owner command to the item's workflow (FR-10 AC3,
// AC7). The item is found on the board of a registered project; without a
// project it must be on one project's board only (FR-15 AC8, work plan #22 D3).
func (s *Service) ItemCommand(ctx context.Context, req *apiv1.ItemCommandRequest) (*apiv1.CommandReply, error) {
	cmd, ok := itemCommands[req.GetCommand()]
	if !ok {
		return nil, status.Error(codes.InvalidArgument, "item command: pause, resume or abort")
	}
	if req.GetItem() == "" {
		return nil, status.Error(codes.InvalidArgument, "item command: no item")
	}
	if req.GetProject() != "" {
		if err := s.known(req.GetProject()); err != nil {
			return nil, err
		}
	}
	found, err := s.Projection.FindOnBoard(ctx, req.GetProject(), req.GetItem())
	if err != nil {
		return nil, status.Errorf(codes.Internal, "item command: %v", err)
	}
	// The projection keeps the items of removed projects.
	found = slices.DeleteFunc(found, func(f projection.BoardItem) bool { return s.known(f.Project) != nil })
	switch len(found) {
	case 0:
		return nil, status.Errorf(codes.NotFound, "item %s isn't on the board", req.GetItem())
	case 1:
	default:
		var ps []string
		for _, f := range found {
			ps = append(ps, f.Project)
		}
		return nil, status.Errorf(codes.FailedPrecondition, "item %s is on the board of %s: name one with --project", req.GetItem(), strings.Join(ps, ", "))
	}
	id := found[0].WorkflowID
	if cmd == core.CommandAbort {
		st, err := s.restartable(ctx, id)
		if err != nil {
			return nil, err
		}
		if st != nil {
			if err := s.takeUp(ctx, found[0].Project, *st, true); err != nil {
				return nil, err
			}
			return &apiv1.CommandReply{WorkflowId: id, EndedStuck: true, AlreadyEnded: !st.running}, nil
		}
	} else if err := s.refuseStuck(ctx, id); err != nil {
		return nil, err
	}
	sig := workflows.MustSignal(core.OwnerCommand{At: core.At{Time: s.now()}, Command: cmd})
	if err := s.signal(ctx, id, workflows.SignalEvent, sig); err != nil {
		return nil, err
	}
	return &apiv1.CommandReply{WorkflowId: id}, nil
}

func pauseOf(k apiv1.PauseCommandKind) (workflows.PauseSignal, error) {
	switch k {
	case apiv1.PauseCommandKind_PAUSE_COMMAND_KIND_PAUSE:
		return workflows.PauseSignal{Paused: true}, nil
	case apiv1.PauseCommandKind_PAUSE_COMMAND_KIND_RESUME:
		return workflows.PauseSignal{Paused: false}, nil
	}
	return workflows.PauseSignal{}, status.Error(codes.InvalidArgument, "pause or resume")
}

// ProjectCommand signals a pause or resume to the project's workflow
// (FR-10 AC3).
func (s *Service) ProjectCommand(ctx context.Context, req *apiv1.ProjectCommandRequest) (*apiv1.CommandReply, error) {
	sig, err := pauseOf(req.GetCommand())
	if err != nil {
		return nil, err
	}
	if err := s.known(req.GetProject()); err != nil {
		return nil, err
	}
	id := workflows.ProjectID(req.GetProject())
	if err := s.signal(ctx, id, workflows.SignalPause, sig); err != nil {
		return nil, err
	}
	return &apiv1.CommandReply{WorkflowId: id}, nil
}

// DeploymentCommand signals a pause or resume to the deployment workflow
// (FR-10 AC3).
func (s *Service) DeploymentCommand(ctx context.Context, req *apiv1.DeploymentCommandRequest) (*apiv1.CommandReply, error) {
	sig, err := pauseOf(req.GetCommand())
	if err != nil {
		return nil, err
	}
	if err := s.signal(ctx, workflows.DeploymentID, workflows.SignalPause, sig); err != nil {
		return nil, err
	}
	return &apiv1.CommandReply{WorkflowId: workflows.DeploymentID}, nil
}

func (s *Service) signal(ctx context.Context, id, name string, arg any) error {
	err := s.Workflows.Signal(ctx, id, name, arg)
	switch {
	case err == nil:
		return nil
	case errors.Is(err, ErrNotRunning):
		return status.Errorf(codes.FailedPrecondition, "workflow %s isn't running", id)
	}
	return status.Errorf(codes.Unavailable, "signal %s: %v", id, err)
}

// ItemLog returns an item's stage runs and decisions in time order (FR-11
// AC2). Without a project the item must be in one project's log only (FR-15
// AC8).
func (s *Service) ItemLog(ctx context.Context, req *apiv1.ItemLogRequest) (*apiv1.ItemLogReply, error) {
	if req.GetItem() == "" {
		return nil, status.Error(codes.InvalidArgument, "log: no item")
	}
	projects := []string{req.GetProject()}
	if req.GetProject() != "" {
		if err := s.known(req.GetProject()); err != nil {
			return nil, err
		}
	} else {
		projects = s.projects.names()
	}
	var (
		found   []string // the projects whose log has the item
		entries []projection.LogEntry
	)
	for _, p := range projects {
		es, err := s.Projection.ItemLog(ctx, p, req.GetItem())
		if err != nil {
			return nil, status.Errorf(codes.Internal, "log: %v", err)
		}
		if len(es) == 0 {
			continue
		}
		found, entries = append(found, p), es
	}
	switch len(found) {
	case 0:
		return nil, status.Errorf(codes.NotFound, "item %s has no log", req.GetItem())
	case 1:
	default:
		return nil, status.Errorf(codes.FailedPrecondition, "item %s is in the log of %s: name one with --project", req.GetItem(), strings.Join(found, ", "))
	}
	out := &apiv1.ItemLogReply{Project: found[0]}
	for _, e := range entries {
		out.Entries = append(out.Entries, logEntry(e))
	}
	return out, nil
}

func logEntry(e projection.LogEntry) *apiv1.LogEntry {
	out := &apiv1.LogEntry{AtUnixNano: e.At.UnixNano()}
	switch {
	case e.Decision != nil:
		r := e.Decision.Record
		out.Kind = "decision"
		out.Event, out.FromState, out.ToState, out.Rule = r.Event, string(r.From), string(r.To), r.Rule
		out.Claim = int64(e.Decision.Claim)
		out.Actions = slices.Clone(r.Actions)
	case e.Run != nil:
		r := e.Run
		out.Kind = "run_start"
		if e.RunEnd {
			out.Kind = "run_end"
			out.Result, out.LogPath = r.Result, r.LogPath
		}
		out.Stage, out.RunKind, out.RunId, out.Attempt, out.Host = string(r.Stage), r.Kind, r.RunID, int64(r.Attempt), r.Host
	}
	return out
}
