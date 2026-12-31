package workflows

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	enumspb "go.temporal.io/api/enums/v1"
	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/interceptor"
	"go.temporal.io/sdk/worker"
	"go.temporal.io/sdk/workflow"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/internal/core"
	"github.com/mayusuk/agent-loop/internal/ports"
	"github.com/mayusuk/agent-loop/internal/projection"
)

// PRODUCT-SPEC §11.3, the v0.3 acceptance scenario, against the fakes.

// scenDeployment is a deployment with projects of its own fake repository,
// adapters, handlers and activities each, beside one DeploymentWorkflow and with
// one projection, as one server and its workers have them. Both repositories
// number their items from 1, so the projects' items have the same keys.
type scenDeployment struct {
	t        *testing.T
	ctx      workflow.Context // the script's
	projects map[string]*scen
}

const scenarioID = "fake/scenario"

// runDeployment runs script beside a DeploymentWorkflow with the agent-run limit.
// The projects are made, but their workflows start when script starts them.
func runDeployment(t *testing.T, agentRuns int, script func(*scenDeployment), names ...string) *scenDeployment {
	t.Helper()
	d := &scenDeployment{t: t, projects: map[string]*scen{}}
	for _, name := range names {
		s := newScenario(t)
		s.a.Project, s.cfg.Name, s.cfg.Item.Project = name, name, name
		s.cfg.SupervisorInterval = 72 * time.Hour // longer than a scenario
		d.projects[name] = s
	}
	first := d.projects[names[0]]
	env := first.suite.NewTestWorkflowEnvironment()
	env.SetStartTime(first.f.Now())
	env.SetTestTimeout(2 * time.Minute)
	env.SetStartWorkflowOptions(client.StartWorkflowOptions{ID: scenarioID})
	env.SetWorkerOptions(ServeOnly(worker.Options{Interceptors: []interceptor.WorkerInterceptor{first.queues}}, names))
	RegisterWorkflows(env)
	for _, s := range d.projects {
		s.env, s.db = env, first.db
		s.a.Now = env.Now
		s.a.Projection = teeProjection{rec: s.rec, db: first.db}
		s.a.Heartbeat = func(ctx context.Context) { activity.RecordHeartbeat(ctx) }
	}
	d.registerActivities(env)
	env.RegisterWorkflowWithOptions(func(ctx workflow.Context) error {
		d.ctx = ctx
		d.start(DeploymentID, DeploymentWorkflow, DeploymentState{Limit: agentRuns})
		script(d)
		return nil
	}, workflow.RegisterOptions{Name: "scenario"})
	env.ExecuteWorkflow("scenario")
	if err := env.GetWorkflowError(); err != nil {
		t.Fatal(err)
	}
	return d
}

// registerActivities registers every activity once and gives each call to the
// activities of the project whose workflow made it, as the projects' queues do.
func (d *scenDeployment) registerActivities(env interface {
	RegisterActivityWithOptions(any, activity.RegisterOptions)
}) {
	typ := reflect.TypeFor[*Activities]()
	for i := range typ.NumMethod() {
		m := typ.Method(i)
		sig := reflect.ValueOf(&Activities{}).Method(i).Type()
		if sig.NumIn() == 0 || sig.In(0) != reflect.TypeFor[context.Context]() {
			continue // not an activity
		}
		env.RegisterActivityWithOptions(reflect.MakeFunc(sig, func(args []reflect.Value) []reflect.Value {
			id := activity.GetInfo(args[0].Interface().(context.Context)).WorkflowExecution.ID
			name, _ := ProjectOfWorkflow(id)
			s := d.projects[name]
			if s == nil {
				d.t.Errorf("%s was called by %s, which is of no project", m.Name, id)
				s = &scen{wfHarness: &wfHarness{harness: &harness{a: &Activities{}}}}
			}
			switch m.Name {
			case "CheckGates":
				return reflect.ValueOf(s.checkGates).Call(args)
			case "CheckMerge":
				return reflect.ValueOf(s.checkMerge).Call(args)
			case "RunStage":
				return reflect.ValueOf(s.runStage).Call(args)
			}
			return reflect.ValueOf(s.a).Method(i).Call(args)
		}).Interface(), activity.RegisterOptions{Name: m.Name})
	}
}

func (d *scenDeployment) start(id string, wf, in any) {
	d.t.Helper()
	ctx := workflow.WithChildOptions(d.ctx, workflow.ChildWorkflowOptions{WorkflowID: id, ParentClosePolicy: enumspb.PARENT_CLOSE_POLICY_TERMINATE})
	if err := workflow.ExecuteChildWorkflow(ctx, wf, in).GetChildWorkflowExecution().Get(ctx, nil); err != nil {
		d.t.Errorf("starting %s: %v", id, err)
	}
}

// load starts the project's workflow, as a server does when it loads the project.
func (d *scenDeployment) load(name string) {
	d.t.Helper()
	d.start(ProjectID(name), ProjectWorkflow, ProjectInput{Config: d.projects[name].cfg})
}

// pause pauses or resumes the project, as the owner's command does.
func (d *scenDeployment) pause(name string, on bool) {
	d.t.Helper()
	if err := workflow.SignalExternalWorkflow(d.ctx, ProjectID(name), "", SignalPause, PauseSignal{Paused: on}).Get(d.ctx, nil); err != nil {
		d.t.Errorf("pausing %s (%v): %v", name, on, err)
	}
}

func (d *scenDeployment) sleep(t time.Duration) { _ = workflow.Sleep(d.ctx, t) }

// merged reports whether the project's item is closed by its merge.
func (s *scen) merged(item ports.ItemRef) bool {
	return s.itemState(item).CloseReason == ports.CloseCompleted
}

// untouched fails the test unless nothing was done with the ready item.
func (s *scen) untouched(when string, item ports.ItemRef) {
	s.t.Helper()
	it := s.itemState(item)
	if !hasMarker(it, ports.MarkerReady) || hasMarker(it, ports.MarkerInProgress) || it.CloseReason != ports.CloseOpen {
		s.t.Errorf("%s: %s's item is %+v, want it open and ready", when, s.cfg.Name, it)
	}
	if st, runs := s.itemStates(item), s.stagesOf(item); len(st) != 0 || len(runs) != 0 {
		s.t.Errorf("%s: %s's item went through %v with runs of %v, want none", when, s.cfg.Name, st, runs)
	}
	if text := s.posted.all(); text != "" {
		s.t.Errorf("%s: %s's repository was written to: %s", when, s.cfg.Name, text)
	}
}

// view is the state of the project's workflow, as the board reads it.
func (d *scenDeployment) view(name string) (v ProjectView) {
	d.t.Helper()
	q, err := d.projects[name].env.QueryWorkflowByID(ProjectID(name), QueryState)
	if err == nil {
		err = q.Get(&v)
	}
	if err != nil {
		d.t.Errorf("the state of %s: %v", name, err)
	}
	return v
}

// Step 12: the second project is loaded and paused while the implement handler of
// the first one's item runs. The handler is called once and its result counts, and
// the item is reviewed and merges, while the second project has a ready item of its
// own. Many polls later the second project is still paused and nothing has touched
// that item. Once resumed the project takes it to its merge, so the pause is all
// that held it.
//
// That neither the server nor a worker restarts is shown by the test of the same
// name in cmd/agent-loop, and by the live step.
func TestScenario11_3_Step12_SecondProjectAddedAndPausedWhileTheFirstRuns(t *testing.T) {
	const first, second = "first", "second"
	running, added := make(chan struct{}), make(chan struct{})
	var a, b ports.ItemRef
	d := runDeployment(t, 0, func(d *scenDeployment) {
		one, two := d.projects[first], d.projects[second]
		a = one.newItem("A")
		one.on(a, contract.StageImplement, func(h *harness, in contract.Input, out string) string {
			// The script adds the project now, and ends the wait.
			close(running)
			one.env.SignalWorkflowByID(scenarioID, "running", nil)
			select {
			case <-added:
			case <-time.After(time.Minute):
				t.Error("the second project wasn't added while the first one's stage ran")
			}
			return one.impl()(h, in, out)
		})
		one.on(a, contract.StageReview, one.clean())
		d.load(first)
		workflow.GetSignalChannel(d.ctx, "running").Receive(d.ctx, nil)

		d.load(second)
		d.pause(second, true)
		if st := one.itemStates(a); !slices.Equal(st, []core.State{core.StateImplementing}) || one.merged(a) {
			t.Errorf("A went through %v before its stage ended", st)
		}
		one.hold(a) // so that A still has its merge ahead when B is ready
		close(added)

		// A pick that began before the pause has ended by now.
		d.sleep(10 * time.Minute)
		b = two.newItem("B")
		two.on(b, contract.StageImplement, two.impl())
		two.on(b, contract.StageReview, two.clean())
		d.sleep(10 * time.Minute)
		if one.merged(a) {
			t.Error("A merged before B was ready")
		}
		one.release(a)
		d.sleep(24 * time.Hour)
		if !one.merged(a) {
			t.Error("A didn't merge while the second project was paused")
		}
		if !d.view(second).State.Paused || d.view(first).State.Paused {
			t.Errorf("paused: first %v, second %v; want the second alone", d.view(first).State.Paused, d.view(second).State.Paused)
		}
		two.untouched("while paused", b)

		d.pause(second, false)
		d.sleep(time.Hour)
	}, first, second)

	<-running
	one, two := d.projects[first], d.projects[second]
	if a != b {
		t.Errorf("the items are %s and %s, want one key in both projects", a, b)
	}
	if !two.merged(b) {
		t.Errorf("B didn't merge after the second project was resumed: %v", two.itemStates(b))
	}
	want := []contract.Stage{contract.StageImplement, contract.StageReview}
	for _, s := range []*scen{one, two} {
		if got := s.stagesOf(a); !slices.Equal(got, want) {
			t.Errorf("%s's item ran %v, want %v once each", s.cfg.Name, got, want)
		}
		runs, err := s.db.Runs(context.Background(), s.cfg.Name, string(a))
		if err != nil || len(runs) != 2 || slices.ContainsFunc(runs, func(r projection.StageRun) bool { return r.Result != string(contract.OutcomeDone) || r.Attempt != 1 }) {
			t.Errorf("%s's runs %+v, %v; want two first attempts, both done", s.cfg.Name, runs, err)
		}
		for _, in := range s.ins {
			if in.Project.Name != s.cfg.Name || !strings.HasPrefix(in.RunID, "item/"+s.cfg.Name+"/"+string(a)+"#") {
				t.Errorf("%s's handler got run %s of project %s", s.cfg.Name, in.RunID, in.Project.Name)
			}
		}
		s.noCredentials()
	}
}

// Items of both projects run at the same time and share the deployment's
// agent-run slots (FR-16 AC2, FR-15 AC2): with one slot no two handlers run at
// once, and with two slots the two implement handlers do. Both items merge
// either way.
func TestScenario11_3_Step12_ItemsOfBothProjectsShareTheSlots(t *testing.T) {
	for name, slots := range map[string]int{"one slot": 1, "two slots": 2} {
		t.Run(name, func(t *testing.T) {
			var now, most atomic.Int32
			both := make(chan struct{})
			counted := func(hd handler) handler {
				return func(h *harness, in contract.Input, out string) string {
					n := now.Add(1)
					defer now.Add(-1)
					for m := most.Load(); n > m && !most.CompareAndSwap(m, n); m = most.Load() {
					}
					if slots == 2 && in.Stage == contract.StageImplement {
						// Each waits for the other, so it needs the second slot.
						if n == 2 {
							close(both)
						}
						select {
						case <-both:
						case <-time.After(time.Minute):
							t.Error("the implement handlers didn't run at the same time")
						}
					}
					return hd(h, in, out)
				}
			}
			items := map[string]ports.ItemRef{}
			d := runDeployment(t, slots, func(d *scenDeployment) {
				for name, s := range d.projects {
					item := s.newItem(name)
					items[name] = item
					s.on(item, contract.StageImplement, counted(s.impl()))
					s.on(item, contract.StageReview, counted(s.clean()))
				}
				d.load("first")
				d.load("second")
				d.sleep(3 * time.Hour)
			}, "first", "second")
			for name, s := range d.projects {
				if !s.merged(items[name]) {
					t.Errorf("%s's item didn't merge: %v", name, s.itemStates(items[name]))
				}
				s.noCredentials()
			}
			if got := int(most.Load()); got != slots {
				t.Errorf("%d handlers ran at once, want %d", got, slots)
			}
		})
	}
}
