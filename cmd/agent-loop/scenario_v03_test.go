package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	commonpb "go.temporal.io/api/common/v1"
	enumspb "go.temporal.io/api/enums/v1"
	namespacepb "go.temporal.io/api/namespace/v1"
	"go.temporal.io/api/serviceerror"
	workflowpb "go.temporal.io/api/workflow/v1"
	"go.temporal.io/api/workflowservice/v1"
	"go.temporal.io/sdk/converter"
	"google.golang.org/grpc"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/internal/core"
	"github.com/mayusuk/agent-loop/internal/profile"
	"github.com/mayusuk/agent-loop/internal/workflows"
)

// taskServer is an in-process Temporal frontend with just enough of the API for
// the worker command: it hands out the implement stages that a test gives it and
// keeps their results.
type taskServer struct {
	workflowservice.UnimplementedWorkflowServiceServer

	mu      sync.Mutex
	loaded  map[string]bool      // the projects whose workflow runs
	tasks   map[string][]string  // by queue, the projects with a stage to take
	polled  map[string]time.Time // by queue, the last poll
	results map[string]workflows.StageReport
	lost    map[string]string // stages that ended with no report
}

func startTaskServer(t *testing.T) (s *taskServer, addr string) {
	t.Helper()
	s = &taskServer{loaded: map[string]bool{}, tasks: map[string][]string{}, polled: map[string]time.Time{},
		results: map[string]workflows.StageReport{}, lost: map[string]string{}}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv, h := grpc.NewServer(), health.NewServer()
	workflowservice.RegisterWorkflowServiceServer(srv, s)
	healthpb.RegisterHealthServer(srv, h)
	h.SetServingStatus("temporal.api.workflowservice.v1.WorkflowService", healthpb.HealthCheckResponse_SERVING)
	go srv.Serve(l)
	t.Cleanup(srv.Stop)
	return s, l.Addr().String()
}

// load starts the project's workflow, as the server does when it loads it.
func (s *taskServer) load(project string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.loaded[project] = true
}

// implement puts an implement stage of the project's item 1 on its queue.
func (s *taskServer) implement(project string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	q := "project/" + project + "/cap:agent"
	s.tasks[q] = append(s.tasks[q], project)
}

// lastPoll is when a queue of the project was last polled.
func (s *taskServer) lastPoll(project string) (last time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for q, at := range s.polled {
		if strings.HasPrefix(q, "project/"+project+"/") && at.After(last) {
			last = at
		}
	}
	return last
}

// ended is the stage's report, and how it ended when it has none.
func (s *taskServer) ended(project string) (rep workflows.StageReport, lost string, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rep, ok = s.results[project]
	lost, isLost := s.lost[project]
	return rep, lost, ok || isLost
}

func (s *taskServer) GetSystemInfo(context.Context, *workflowservice.GetSystemInfoRequest) (*workflowservice.GetSystemInfoResponse, error) {
	return &workflowservice.GetSystemInfoResponse{Capabilities: &workflowservice.GetSystemInfoResponse_Capabilities{}}, nil
}

func (s *taskServer) DescribeNamespace(_ context.Context, r *workflowservice.DescribeNamespaceRequest) (*workflowservice.DescribeNamespaceResponse, error) {
	return &workflowservice.DescribeNamespaceResponse{NamespaceInfo: &namespacepb.NamespaceInfo{Name: r.GetNamespace()}}, nil
}

func (s *taskServer) DescribeWorkflowExecution(_ context.Context, r *workflowservice.DescribeWorkflowExecutionRequest) (*workflowservice.DescribeWorkflowExecutionResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if project, ok := strings.CutPrefix(r.GetExecution().GetWorkflowId(), "project/"); !ok || !s.loaded[project] {
		return nil, serviceerror.ToStatus(serviceerror.NewNotFound("no such workflow")).Err()
	}
	return &workflowservice.DescribeWorkflowExecutionResponse{WorkflowExecutionInfo: &workflowpb.WorkflowExecutionInfo{
		Execution: r.GetExecution(), Status: enumspb.WORKFLOW_EXECUTION_STATUS_RUNNING}}, nil
}

func (s *taskServer) PollActivityTaskQueue(ctx context.Context, r *workflowservice.PollActivityTaskQueueRequest) (*workflowservice.PollActivityTaskQueueResponse, error) {
	q := r.GetTaskQueue().GetName()
	for range 10 {
		if project, ok := s.take(q); ok {
			return stageTask(project)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
	}
	return &workflowservice.PollActivityTaskQueueResponse{}, nil
}

func (s *taskServer) take(queue string) (project string, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.polled[queue] = time.Now()
	if len(s.tasks[queue]) == 0 {
		return "", false
	}
	project, s.tasks[queue] = s.tasks[queue][0], s.tasks[queue][1:]
	return project, true
}

// stageTask is the RunStage activity of the project's item 1, as its workflow
// schedules it.
func stageTask(project string) (*workflowservice.PollActivityTaskQueueResponse, error) {
	id := "item/" + project + "/1"
	conv := converter.GetDefaultDataConverter()
	in, err := conv.ToPayloads(workflows.StageRequest{
		WorkflowID: id, Item: "1", ItemURL: "https://github.com/acme/" + project + "/issues/1", ItemType: "feature", Claim: 1,
		Run: core.RunStage{RunID: id + "#1:implement:1:a", Stage: contract.StageImplement, Attempt: 1, Branch: 1}})
	if err != nil {
		return nil, err
	}
	name, err := conv.ToPayload(project)
	if err != nil {
		return nil, err
	}
	return &workflowservice.PollActivityTaskQueueResponse{
		TaskToken: []byte(project), WorkflowNamespace: "default", ActivityId: "1", Attempt: 1, Input: in,
		WorkflowType: &commonpb.WorkflowType{Name: "ItemWorkflow"}, ActivityType: &commonpb.ActivityType{Name: "RunStage"},
		WorkflowExecution: &commonpb.WorkflowExecution{WorkflowId: id, RunId: "r"},
		Header:            &commonpb.Header{Fields: map[string]*commonpb.Payload{workflows.ProjectHeader: name}},
		ScheduledTime:     timestamppb.Now(), CurrentAttemptScheduledTime: timestamppb.Now(), StartedTime: timestamppb.Now(),
		StartToCloseTimeout: durationpb.New(time.Hour), ScheduleToCloseTimeout: durationpb.New(time.Hour), HeartbeatTimeout: durationpb.New(time.Minute),
	}, nil
}

func (s *taskServer) RecordActivityTaskHeartbeat(context.Context, *workflowservice.RecordActivityTaskHeartbeatRequest) (*workflowservice.RecordActivityTaskHeartbeatResponse, error) {
	return &workflowservice.RecordActivityTaskHeartbeatResponse{}, nil
}

func (s *taskServer) RespondActivityTaskCompleted(_ context.Context, r *workflowservice.RespondActivityTaskCompletedRequest) (*workflowservice.RespondActivityTaskCompletedResponse, error) {
	var rep workflows.StageReport
	err := converter.GetDefaultDataConverter().FromPayloads(r.GetResult(), &rep)
	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil {
		s.lost[string(r.GetTaskToken())] = err.Error()
	} else {
		s.results[string(r.GetTaskToken())] = rep
	}
	return &workflowservice.RespondActivityTaskCompletedResponse{}, nil
}

func (s *taskServer) RespondActivityTaskFailed(_ context.Context, r *workflowservice.RespondActivityTaskFailedRequest) (*workflowservice.RespondActivityTaskFailedResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lost[string(r.GetTaskToken())] = r.GetFailure().GetMessage()
	return &workflowservice.RespondActivityTaskFailedResponse{}, nil
}

func (s *taskServer) RespondActivityTaskCanceled(_ context.Context, r *workflowservice.RespondActivityTaskCanceledRequest) (*workflowservice.RespondActivityTaskCanceledResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lost[string(r.GetTaskToken())] = "cancelled"
	return &workflowservice.RespondActivityTaskCanceledResponse{}, nil
}

// sandboxed gives each project's implement stage the runner that writes the
// Claude Code settings, with a stand-in for agent-loop-claude that leaves them
// and its own folders in the test's directory, and then runs script.
func (two *twoRepos) sandboxed(t *testing.T, script string) {
	t.Helper()
	for i, name := range twoNames {
		dir := filepath.Join(two.dir, "handler-"+name)
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		handler := filepath.Join(dir, "agent-loop-claude")
		text := "#!/bin/sh\nPROJECT=" + name + "; OTHER=" + twoNames[1-i] + "; DIR='" + two.dir + "'\n" + `
cp "$AGENT_LOOP_CLAUDE_SETTINGS" "$DIR/$PROJECT.settings"
{ pwd -P; cd "$(dirname "$AGENT_LOOP_INPUT")" && pwd -P; } > "$DIR/$PROJECT.folders"
` + script
		if err := os.WriteFile(handler, []byte(text), 0o700); err != nil {
			t.Fatal(err)
		}
		editProfile(t, two, name, func(p string) string {
			old := fmt.Sprintf("command = [\"/bin/sh\", %q]\nrunner = \"local-unsandboxed\"", filepath.Join(two.dir, name+".sh"))
			if !strings.Contains(p, old) {
				t.Fatalf("%s's profile has no implement command to replace:\n%s", name, p)
			}
			return strings.Replace(p, old, fmt.Sprintf("command = [%q, \"implement\"]", handler), 1)
		})
	}
}

// folders are the run's tree and its run directory.
func (two *twoRepos) folders(t *testing.T, name string) []string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(two.dir, name+".folders"))
	if err != nil {
		t.Fatal(err)
	}
	out := strings.Fields(string(b))
	if len(out) != 2 {
		t.Fatalf("%s's folders are %q, want its tree and its run directory", name, out)
	}
	return out
}

// reads reports whether the project's run may read the path, by the rules of the
// sandbox: the longest path that holds it decides (TECHNICAL-SPEC §7.2).
func (two *twoRepos) reads(t *testing.T, name, path string) bool {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(two.dir, name+".settings"))
	if err != nil {
		t.Fatal(err)
	}
	var s struct {
		Sandbox struct {
			Enabled    bool
			Filesystem struct{ DenyRead, AllowRead []string }
		}
	}
	if err := json.Unmarshal(b, &s); err != nil || !s.Sandbox.Enabled {
		t.Fatalf("%s's settings (%v):\n%s", name, err, b)
	}
	longest := func(in []string) int {
		n := -1
		for _, p := range in {
			if path == p || strings.HasPrefix(path, strings.TrimSuffix(p, "/")+"/") {
				n = max(n, len(p))
			}
		}
		return n
	}
	return longest(s.Sandbox.Filesystem.AllowRead) >= longest(s.Sandbox.Filesystem.DenyRead)
}

// TestScenario11_3_Step12_OneWorkerTakesOnAndDropsASecondProject is the worker's
// part of step 12: the whole worker command, from its flags to its exit, with a
// stand-in for Temporal. While a stage of widgets runs, gadgets is registered and
// loaded, and a stage of it runs beside the first. Neither run may read the other's
// folders (#689). Then gadgets is removed: its run ends and its tokens are revoked.
// The stage of widgets is one process throughout, and its result arrives.
func TestScenario11_3_Step12_OneWorkerTakesOnAndDropsASecondProject(t *testing.T) {
	two := newTwoRepos(t, "")
	two.sandboxed(t, waits)
	two.register(t, "gadgets", false)
	two.gitOnPath(t)
	// Whether this machine runs Docker doesn't matter to the test.
	noDocker := t.TempDir()
	if err := os.WriteFile(filepath.Join(noDocker, "docker"), []byte("#!/bin/sh\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", noDocker+string(os.PathListSeparator)+os.Getenv("PATH"))
	old := heartbeatInterval
	t.Cleanup(func() { heartbeatInterval = old })
	heartbeatInterval = 500 * time.Millisecond

	srv, addr := startTaskServer(t)
	addConfig(t, two.cfg, fmt.Sprintf("[temporal]\naddress = %q\n", addr))
	srv.load("widgets")
	srv.implement("widgets")
	var out, errOut output
	// The command ends on SIGTERM, which it takes from this process. The test takes
	// it too, so that a worker that has ended leaves nothing for it to kill.
	term := make(chan os.Signal, 1)
	signal.Notify(term, syscall.SIGTERM)
	t.Cleanup(func() { signal.Stop(term) })
	exit := make(chan int, 1)
	go func() {
		exit <- runWorker([]string{"--capabilities", "agent", "--name", "mac", "--config", two.cfg}, &out, &errOut)
	}()
	ended := false
	stop := func() int {
		ended = true
		if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
			t.Fatal(err)
		}
		select {
		case code := <-exit:
			return code
		case <-time.After(time.Minute):
			t.Fatalf("the worker didn't end\n%s\n%s", &out, &errOut)
			return -1
		}
	}
	t.Cleanup(func() {
		if !ended {
			stop() // after a failure
		}
	})
	state := func() string { return fmt.Sprintf("worker: %s\n%s", &out, &errOut) }
	eventually(t, "widgets' stage runs", time.Minute, func() bool {
		select {
		case code := <-exit:
			ended = true
			t.Fatalf("the worker ended with %d\n%s", code, state())
		default:
		}
		return two.starts("widgets") == 1
	}, state)
	if want := "agent-loop worker mac: project widgets, capabilities agent, queues project/widgets/core, project/widgets/cap:agent\n"; out.String() != want {
		t.Errorf("the worker printed %q, want %q", &out, want)
	}
	// host is the worker process that the hosts table has, and the projects that
	// it served at its last heartbeat.
	host := func() (worker string, projects []string) {
		hosts, err := two.db.Hosts(context.Background())
		if err != nil || len(hosts) != 1 {
			t.Fatalf("hosts %+v, %v; want one", hosts, err)
		}
		for name, p := range hosts[0].Projects {
			if p.Served.Equal(hosts[0].LastSeen) {
				projects = append(projects, name)
			}
		}
		slices.Sort(projects)
		return hosts[0].Worker, projects
	}
	process, _ := host()
	undisturbed := func(when string) {
		t.Helper()
		if _, lost, ended := srv.ended("widgets"); ended || two.starts("widgets") != 1 || !two.alive(t, "widgets") {
			t.Fatalf("%s: widgets' stage was interrupted (%q, %d starts)\n%s", when, lost, two.starts("widgets"), state())
		}
		if w, _ := host(); w != process {
			t.Errorf("%s: the host is worker process %s, want %s", when, w, process)
		}
	}

	// gadgets is added.
	if !srv.lastPoll("gadgets").IsZero() {
		t.Error("the worker polled for gadgets before it was registered")
	}
	two.register(t, "gadgets", true)
	srv.load("gadgets")
	srv.implement("gadgets")
	eventually(t, "gadgets' stage runs", time.Minute, func() bool { return two.starts("gadgets") == 1 }, state)
	if want := "agent-loop worker: loaded project gadgets, queues project/gadgets/core, project/gadgets/cap:agent\n"; !strings.Contains(out.String(), want) {
		t.Errorf("the worker printed %q, want %q", &out, want)
	}
	eventually(t, "the host has both projects", time.Minute, func() bool { _, p := host(); return slices.Equal(p, twoNames) }, state)
	undisturbed("after gadgets was added")

	// Both runs' folders exist now, and each run may read its own only.
	area := filepath.Dir(filepath.Dir(two.folders(t, "widgets")[1])) // of <area>/results/<run>
	for i, name := range twoNames {
		other := twoNames[1-i]
		for _, f := range two.folders(t, name) {
			if !strings.HasPrefix(f, area+"/") {
				t.Fatalf("%s's folder %s isn't in the work area %s", name, f, area)
			}
			if two.reads(t, other, f) {
				t.Errorf("%s's run may read %s of %s", other, f, name)
			}
		}
		if tree := two.folders(t, name)[0]; !two.reads(t, name, tree) {
			t.Errorf("%s's run may not read its own tree %s", name, tree)
		}
	}
	entries, err := os.ReadDir(area)
	if err != nil || len(entries) == 0 {
		t.Fatalf("the work area %s: %v", area, err)
	}
	for _, e := range entries {
		for _, name := range twoNames {
			if two.reads(t, name, filepath.Join(area, e.Name())) {
				t.Errorf("%s's run may read all of %s in the work area", name, e.Name())
			}
		}
	}

	// gadgets is removed.
	two.register(t, "gadgets", false)
	eventually(t, "the worker drops gadgets", time.Minute, func() bool {
		return strings.Contains(out.String(), "closed project gadgets") && !two.alive(t, "gadgets") && two.tokens("gadgets") == 0
	}, state)
	closed := time.Now()
	eventually(t, "the host has widgets alone", time.Minute, func() bool { _, p := host(); return slices.Equal(p, []string{"widgets"}) }, state)
	eventually(t, "widgets' queues are polled again", time.Minute, func() bool { return srv.lastPoll("widgets").After(closed.Add(time.Second)) }, state)
	if last := srv.lastPoll("gadgets"); last.After(closed) {
		t.Errorf("gadgets' queues were polled %v after the project was closed", last.Sub(closed))
	}
	undisturbed("after gadgets was removed")

	if err := os.WriteFile(filepath.Join(two.dir, "widgets.go"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	eventually(t, "widgets' stage ends", time.Minute, func() bool { _, _, ok := srv.ended("widgets"); return ok }, state)
	if rep, lost, _ := srv.ended("widgets"); rep.Result == nil || rep.Result.Outcome != contract.OutcomeFailed || rep.Result.Reason != "that is all" {
		t.Errorf("widgets' stage ended with %+v %q, want its handler's result", rep, lost)
	}
	if two.starts("widgets") != 1 || two.starts("gadgets") != 1 {
		t.Errorf("widgets' handler was started %d times and gadgets' %d times, want once each", two.starts("widgets"), two.starts("gadgets"))
	}
	if code := stop(); code != 0 {
		t.Errorf("the worker ended with %d, want 0\n%s", code, state())
	}
	if n := two.tokens("widgets"); n != 0 {
		t.Errorf("%d tokens of widgets weren't revoked", n)
	}
	if dep, err := profile.LoadDeployment(two.cfg); err != nil || !slices.Equal(dep.ProjectNames(), []string{"widgets"}) {
		t.Errorf("the deployment config has %v, %v; want widgets alone", dep.ProjectNames(), err)
	}
}
