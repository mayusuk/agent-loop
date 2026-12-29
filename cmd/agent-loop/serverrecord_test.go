package main

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	commonpb "go.temporal.io/api/common/v1"
	enumspb "go.temporal.io/api/enums/v1"
	namespacepb "go.temporal.io/api/namespace/v1"
	workflowpb "go.temporal.io/api/workflow/v1"
	"go.temporal.io/api/workflowservice/v1"
	"google.golang.org/grpc"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/internal/profile"
	"github.com/mayusuk/agent-loop/internal/projection"
	"github.com/mayusuk/agent-loop/internal/workflows"
)

// temporalStub is an in-process Temporal frontend with just enough of the API
// for serveProjects to reach its start line. It notes who owns the shared
// queues in the projection whenever a workflow could begin to run: when the
// server's workflow worker starts, and when a workflow is started.
type temporalStub struct {
	workflowservice.UnimplementedWorkflowServiceServer
	running []string // the IDs of the workflows that run before the start
	db      *projection.DB

	mu             sync.Mutex
	worker, polled bool
	started        []string
	seen           []string // the record at the worker's start and at each workflow's
}

// see notes the record as it is now. The caller holds mu.
func (s *temporalStub) see(when string) {
	owner, recorded, err := s.db.SharedQueues(context.Background())
	switch {
	case err != nil:
		s.seen = append(s.seen, when+": "+err.Error())
	case !recorded:
		s.seen = append(s.seen, when+": no record")
	default:
		s.seen = append(s.seen, when+": owner "+owner)
	}
}

func (s *temporalStub) GetSystemInfo(context.Context, *workflowservice.GetSystemInfoRequest) (*workflowservice.GetSystemInfoResponse, error) {
	return &workflowservice.GetSystemInfoResponse{Capabilities: &workflowservice.GetSystemInfoResponse_Capabilities{}}, nil
}

// DescribeNamespace is a worker's first call, which it makes before it polls.
func (s *temporalStub) DescribeNamespace(_ context.Context, r *workflowservice.DescribeNamespaceRequest) (*workflowservice.DescribeNamespaceResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.worker {
		s.worker = true
		s.see("worker")
	}
	return &workflowservice.DescribeNamespaceResponse{NamespaceInfo: &namespacepb.NamespaceInfo{Name: r.GetNamespace()}}, nil
}

// ListWorkflowExecutions lists the running workflows, none of them pinned.
func (s *temporalStub) ListWorkflowExecutions(_ context.Context, r *workflowservice.ListWorkflowExecutionsRequest) (*workflowservice.ListWorkflowExecutionsResponse, error) {
	out := &workflowservice.ListWorkflowExecutionsResponse{}
	if strings.Contains(r.GetQuery(), "WorkflowType IN") { // the move's list of pinned workflows
		return out, nil
	}
	for _, id := range s.running {
		out.Executions = append(out.Executions, &workflowpb.WorkflowExecutionInfo{
			Execution: &commonpb.WorkflowExecution{WorkflowId: id, RunId: "r"}, Status: enumspb.WORKFLOW_EXECUTION_STATUS_RUNNING})
	}
	return out, nil
}

func (s *temporalStub) PollWorkflowTaskQueue(ctx context.Context, _ *workflowservice.PollWorkflowTaskQueueRequest) (*workflowservice.PollWorkflowTaskQueueResponse, error) {
	s.mu.Lock()
	s.polled = true
	s.mu.Unlock()
	select {
	case <-ctx.Done():
	case <-time.After(100 * time.Millisecond):
	}
	return &workflowservice.PollWorkflowTaskQueueResponse{}, nil
}

// SetWorkerDeploymentCurrentVersion accepts the build once its worker polls,
// as Temporal does.
func (s *temporalStub) SetWorkerDeploymentCurrentVersion(context.Context, *workflowservice.SetWorkerDeploymentCurrentVersionRequest) (*workflowservice.SetWorkerDeploymentCurrentVersionResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.polled {
		return nil, errors.New("no worker of this version has polled")
	}
	return &workflowservice.SetWorkerDeploymentCurrentVersionResponse{}, nil
}

func (s *temporalStub) SignalWithStartWorkflowExecution(_ context.Context, r *workflowservice.SignalWithStartWorkflowExecutionRequest) (*workflowservice.SignalWithStartWorkflowExecutionResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.started = append(s.started, r.GetWorkflowId())
	s.see(r.GetWorkflowId())
	return &workflowservice.SignalWithStartWorkflowExecutionResponse{RunId: "r"}, nil
}

// stopAtStart is the server's stdout: it stops the server at its start line.
type stopAtStart struct {
	strings.Builder
	stop func()
}

func (w *stopAtStart) Write(b []byte) (int, error) {
	if strings.Contains(string(b), "API on ") {
		w.stop()
	}
	return w.Builder.Write(b)
}

// TestTECH64_ServerStartRecordsTheOwnerBeforeAnyWorkflowRuns (0.7.0 plan D2,
// review R3 of #682) runs serveProjects itself. The record is there when the
// server's workflow worker starts and at every workflow start, it names
// the project that already ran and not one this start adds, also when the
// server skips that project, and it is what has only that project's worker
// poll the shared queues. A start that is refused for a project that isn't
// registered records nothing.
func TestTECH64_ServerStartRecordsTheOwnerBeforeAnyWorkflowRuns(t *testing.T) {
	const invalid = "wip = 99\n" + cleanProfile
	for _, c := range []struct {
		name     string
		profiles map[string]string
		running  []string
		before   string   // the owner that an earlier start recorded
		started  []string // the workflows started, or none when the start is refused
		owner    string
	}{
		{name: "one project that 0.6.0 ran", profiles: map[string]string{"a": cleanProfile},
			running: []string{"deployment", "item/a/7", "project/a"}, started: []string{"deployment", "project/a"}, owner: "a"},
		{name: "beside a new project", profiles: map[string]string{"a": cleanProfile, "b": gadgets},
			running: []string{"deployment", "project/b"}, started: []string{"deployment", "project/a", "project/b"}, owner: "b"},
		{name: "the project that ran is skipped", profiles: map[string]string{"a": invalid, "b": gadgets},
			running: []string{"deployment", "project/a"}, started: []string{"deployment", "project/b"}, owner: "a"},
		{name: "a new deployment", profiles: map[string]string{"a": cleanProfile},
			started: []string{"deployment", "project/a"}},
		{name: "a later start", profiles: map[string]string{"a": cleanProfile, "b": gadgets}, before: "a",
			running: []string{"deployment", "project/b"}, started: []string{"deployment", "project/a", "project/b"}, owner: "a"},
		{name: "a project that isn't registered", profiles: map[string]string{"a": cleanProfile},
			running: []string{"deployment", "project/gone"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			useTrustStore(t, stableSig)
			dep, err := profile.LoadDeployment(writeDeployment(t, c.profiles))
			if err != nil {
				t.Fatal(err)
			}
			dir, err := os.MkdirTemp("", "al") // short, for the socket
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { os.RemoveAll(dir) })
			dep.API.Socket = filepath.Join(dir, "api.sock")
			db, err := projection.Open(context.Background(), dep.Projection.Path)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { db.Close() })
			if c.before != "" {
				if err := db.RecordSharedQueues(context.Background(), c.before, testNow); err != nil {
					t.Fatal(err)
				}
			}
			l, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			stub := &temporalStub{running: c.running, db: db}
			srv := grpc.NewServer()
			workflowservice.RegisterWorkflowServiceServer(srv, stub)
			go srv.Serve(l)
			t.Cleanup(srv.Stop)
			dep.Temporal.Address = l.Addr().String()

			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			var errOut strings.Builder
			code := serveProjects(ctx, dep, 0, &stopAtStart{stop: cancel}, &errOut)
			stub.mu.Lock()
			defer stub.mu.Unlock()
			owner, recorded, err := db.SharedQueues(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if c.started == nil {
				if code != 1 || !strings.Contains(errOut.String(), "project remove gone") || recorded || len(stub.seen) != 0 {
					t.Fatalf("exit %d, recorded %v, then %q, stderr %q; want the start refused with nothing recorded or run", code, recorded, stub.seen, errOut.String())
				}
				return
			}
			if code != 0 || !slices.Equal(stub.started, c.started) {
				t.Fatalf("exit %d, started %q, want %q; stderr %q", code, stub.started, c.started, errOut.String())
			}
			want := []string{"worker: owner " + c.owner}
			for _, id := range c.started {
				want = append(want, id+": owner "+c.owner)
			}
			if !slices.Equal(stub.seen, want) {
				t.Errorf("the record was %q, want %q", stub.seen, want)
			}
			if !recorded || owner != c.owner {
				t.Errorf("owner %q, recorded %v, want %q", owner, recorded, c.owner)
			}
			for name := range c.profiles {
				var queues, want []string
				caps, stages := []string{"agent"}, map[contract.Stage][]string{contract.StageImplement: nil}
				newQueueSet(name, caps, stages, workflows.WorkerQueues(name, caps, stages, false), db,
					func(q string) error { queues = append(queues, q); return nil },
					func(q string) (func(), error) { t.Errorf("no run waits, but %s was added", q); return func() {}, nil },
					&strings.Builder{}, &strings.Builder{}).poll(context.Background())
				if name == c.owner {
					want = []string{"core", "cap:agent"}
				}
				if !slices.Equal(queues, want) {
					t.Errorf("a worker of %s also polls %v, want %v: the owner is %q", name, queues, want, c.owner)
				}
			}
		})
	}
}
