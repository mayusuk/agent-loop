package workflows

import (
	"context"
	"fmt"
	"slices"
	"strings"

	commonpb "go.temporal.io/api/common/v1"
	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/converter"
	"go.temporal.io/sdk/interceptor"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/worker"
	"go.temporal.io/sdk/workflow"
)

// Project scoping (TECHNICAL-SPEC §6.1, FR-15 AC3, #477): every activity a
// project, item, mint or materialise workflow schedules carries its
// project's name in the ProjectHeader header (work plan #477 D1), and a
// worker refuses an activity for a project it doesn't serve, so it never
// runs one project's work with another project's adapters.

// ProjectHeader is the activity header that names the project.
const ProjectHeader = "agent-loop-project"

// ForeignProjectError is the type of the non-retryable error a worker
// refuses another project's activity with (work plan #477 D3).
const ForeignProjectError = "ForeignProject"

// ProjectOfWorkflow is the project a workflow ID names: project/<p>,
// item/<p>/<n>, mint/<p> or plan/<p>/<plan>. It is false for any other ID,
// such as the deployment workflow's. In item and plan IDs the project is
// everything before the last slash.
func ProjectOfWorkflow(id string) (string, bool) {
	kind, rest, ok := strings.Cut(id, "/")
	if !ok || rest == "" {
		return "", false
	}
	switch kind {
	case "project", "mint":
		// The rest is the whole name, slashes and all (review R4).
		return rest, true
	case "item", "plan":
		// The last segment is the item ref or plan key, which hold no
		// slash, so a project name may (work plan #477 D2, review R6).
		if i := strings.LastIndex(rest, "/"); i > 0 && i < len(rest)-1 {
			return rest[:i], true
		}
	}
	return "", false
}

// inputProject is the project a workflow's input names, or "" for a
// workflow that belongs to no project (the deployment workflow).
func inputProject(args []any) string {
	if len(args) == 0 {
		return ""
	}
	switch in := args[0].(type) {
	case ProjectInput:
		return in.Config.Name
	case *ProjectInput:
		return in.Config.Name
	case ItemInput:
		return in.Settings.Project
	case *ItemInput:
		return in.Settings.Project
	case MintInput:
		return in.Settings.Project
	case *MintInput:
		return in.Settings.Project
	case MaterialiseInput:
		return in.Settings.Project
	case *MaterialiseInput:
		return in.Settings.Project
	}
	return ""
}

// projectScope is the worker interceptor. On the workflow side it puts the
// workflow's project in every activity's header. On the activity side,
// when served is set, it refuses activities of other projects.
type projectScope struct {
	interceptor.WorkerInterceptorBase
	served []string
}

// ScopeInterceptors are the interceptors a workflow worker and a replayer
// run with: they set the project header and refuse nothing.
func ScopeInterceptors() []interceptor.WorkerInterceptor {
	return []interceptor.WorkerInterceptor{&projectScope{}}
}

// ServeOnly limits a worker's activities to the projects it serves
// (TECHNICAL-SPEC §6.1 "Project scoping", FR-15 AC3). It replaces any
// project scope opts already has.
func ServeOnly(opts worker.Options, projects []string) worker.Options {
	opts.Interceptors = slices.DeleteFunc(slices.Clone(opts.Interceptors), func(i interceptor.WorkerInterceptor) bool {
		_, ok := i.(*projectScope)
		return ok
	})
	opts.Interceptors = append(opts.Interceptors, &projectScope{served: append([]string{}, projects...)})
	return opts
}

func (s *projectScope) InterceptWorkflow(_ workflow.Context, next interceptor.WorkflowInboundInterceptor) interceptor.WorkflowInboundInterceptor {
	i := &scopeInbound{}
	i.Next = next
	return i
}

func (s *projectScope) InterceptActivity(_ context.Context, next interceptor.ActivityInboundInterceptor) interceptor.ActivityInboundInterceptor {
	i := &scopeActivity{served: s.served}
	i.Next = next
	return i
}

// scopeInbound reads the workflow's project from its input.
type scopeInbound struct {
	interceptor.WorkflowInboundInterceptorBase
	project string
}

func (i *scopeInbound) Init(outbound interceptor.WorkflowOutboundInterceptor) error {
	o := &scopeOutbound{in: i}
	o.Next = outbound
	return i.Next.Init(o)
}

func (i *scopeInbound) ExecuteWorkflow(ctx workflow.Context, in *interceptor.ExecuteWorkflowInput) (any, error) {
	i.project = inputProject(in.Args)
	return i.Next.ExecuteWorkflow(ctx, in)
}

// scopeOutbound sets the project header on every activity. Local
// activities aren't scoped: they run in the workflow's own process, the
// server, never on a worker (work plan #477 D1), and none is used. Replay matches
// an activity's command by its ID and type, not its header, so histories
// recorded without the header still replay (work plan #477 Context).
type scopeOutbound struct {
	interceptor.WorkflowOutboundInterceptorBase
	in *scopeInbound
}

func (o *scopeOutbound) setHeader(ctx workflow.Context) {
	h := interceptor.WorkflowHeader(ctx)
	if o.in.project == "" || h == nil {
		return
	}
	p, _ := converter.GetDefaultDataConverter().ToPayload(o.in.project) // a string always encodes
	h[ProjectHeader] = p
}

func (o *scopeOutbound) ExecuteActivity(ctx workflow.Context, activityType string, args ...any) workflow.Future {
	o.setHeader(ctx)
	return o.Next.ExecuteActivity(ctx, activityType, args...)
}

// scopeActivity refuses an activity of a project the worker doesn't serve.
type scopeActivity struct {
	interceptor.ActivityInboundInterceptorBase
	served []string
}

// activityProject is the project an activity belongs to: its header, or
// for an activity scheduled without one (by an earlier build) the project
// its workflow ID names (work plan #477 D2).
func activityProject(header map[string]*commonpb.Payload, workflowID string) (string, bool) {
	if p := header[ProjectHeader]; p != nil {
		var name string
		if err := converter.GetDefaultDataConverter().FromPayload(p, &name); err == nil && name != "" {
			return name, true
		}
	}
	return ProjectOfWorkflow(workflowID)
}

func (a *scopeActivity) ExecuteActivity(ctx context.Context, in *interceptor.ExecuteActivityInput) (any, error) {
	if a.served == nil {
		return a.Next.ExecuteActivity(ctx, in)
	}
	info := activity.GetInfo(ctx)
	project, ok := activityProject(interceptor.Header(ctx), info.WorkflowExecution.ID)
	if ok && !slices.Contains(a.served, project) {
		activity.GetLogger(ctx).Error("Refused another project's activity", "Project", project, "Served", strings.Join(a.served, ","))
		return nil, foreignProject(info.ActivityType.Name, info.WorkflowExecution.ID, project, a.served)
	}
	return a.Next.ExecuteActivity(ctx, in)
}

// foreignProject is the refusal (work plan #477 D3).
func foreignProject(activityType, workflowID, project string, served []string) error {
	return temporal.NewNonRetryableApplicationError(fmt.Sprintf(
		"activity %s of workflow %s is for project %s, and this worker serves %s: remove the project with agent-loop project remove %s, or start a worker for it",
		activityType, workflowID, project, strings.Join(served, ", "), project), ForeignProjectError, nil)
}
