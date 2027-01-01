package api

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	apiv1 "github.com/mayusuk/agent-loop/internal/api/v1"
	"github.com/mayusuk/agent-loop/internal/core"
	"github.com/mayusuk/agent-loop/internal/projection"
	"github.com/mayusuk/agent-loop/internal/workflows"
)

// stuckService is buildWaitService with item 42, the mint and plan 003-auth of
// project p stuck on 0.4.0, and item 7 healthy on the server's build 0.5.0.
func stuckService(t *testing.T) (*Service, *stubWorkflows) {
	t.Helper()
	s, db, wf := buildWaitService(t)
	wf.runs = map[string]Run{"project/p": {RunID: "r", Running: true}, "item/p/7": {RunID: "run-item/p/7", Running: true, BuildID: "0.5.0"}}
	for _, id := range []string{"item/p/42", "mint/p", "plan/p/003-auth"} {
		refuse(t, db, id)
		wf.runs[id] = Run{RunID: "run-" + id, Running: true, BuildID: "0.4.0"}
	}
	return s, wf
}

func restart(s *Service, id string) error {
	_, err := s.Restart(context.Background(), &apiv1.RestartRequest{Workflow: id})
	return err
}

func item(s *Service, kind apiv1.ItemCommandKind, key string) (*apiv1.CommandReply, error) {
	return s.ItemCommand(context.Background(), &apiv1.ItemCommandRequest{Item: key, Command: kind})
}

// wantErr checks an error's code, and that its message has every part.
func wantErr(t *testing.T, err error, code codes.Code, parts ...string) {
	t.Helper()
	if status.Code(err) != code {
		t.Fatalf("error %v, want %s", err, code)
	}
	for _, p := range parts {
		if !strings.Contains(err.Error(), p) {
			t.Errorf("error %q doesn't say %q", err, p)
		}
	}
}

// TestFR12AC5_RestartEndsAStuckWorkflow (#704): restart ends the run of an
// item, mint or plan that can't move to the server's build, by its run ID,
// and then tells its project which run that was.
func TestFR12AC5_RestartEndsAStuckWorkflow(t *testing.T) {
	for _, id := range []string{"item/p/42", "mint/p", "plan/p/003-auth"} {
		s, wf := stuckService(t)
		r, err := s.Restart(context.Background(), &apiv1.RestartRequest{Workflow: id})
		if err != nil || r.GetAlreadyEnded() {
			t.Fatalf("%s: %v, %v, want its run ended now", id, r, err)
		}
		if want := []string{id + "@run-" + id}; !reflect.DeepEqual(wf.ended, want) {
			t.Errorf("ended %v, want %v", wf.ended, want)
		}
		if want := []string{"project/p restart"}; !reflect.DeepEqual(wf.signals, want) {
			t.Errorf("signals %v, want %v", wf.signals, want)
		}
		if want := []workflows.RestartSignal{{WorkflowID: id, RunID: "run-" + id}}; !reflect.DeepEqual(wf.restarts, want) {
			t.Errorf("restarts %+v, want %+v", wf.restarts, want)
		}
	}
}

// TestFR12AC5_RestartLeavesHealthyWorkAlone (#704): only a run recorded as
// unable to move to this server's build is ended. A healthy one, one that the
// server hasn't checked, a newer run of an item that was stuck, one of an
// unknown project, and a project's own workflow are refused.
func TestFR12AC5_RestartLeavesHealthyWorkAlone(t *testing.T) {
	s, wf := stuckService(t)
	wf.runs["item/p/8"] = Run{RunID: "r8", Running: true, BuildID: "0.4.0"}
	wf.runs["item/p/42"] = Run{RunID: "a new run", Running: true, BuildID: "0.5.0"}
	wantErr(t, restart(s, "item/p/7"), codes.FailedPrecondition, "nothing was ended", "isn't stuck")
	wantErr(t, restart(s, "item/p/42"), codes.FailedPrecondition, "nothing was ended", "isn't stuck")
	wantErr(t, restart(s, "item/p/8"), codes.FailedPrecondition, "nothing was ended", "build 0.4.0", "Start the server again")
	wantErr(t, restart(s, "item/p/99"), codes.FailedPrecondition, "item/p/99 isn't running")
	wantErr(t, restart(s, "item/q/42"), codes.NotFound, `"q"`)
	for _, id := range []string{"", "42", "project/p", "deployment", "item/p"} {
		wantErr(t, restart(s, id), codes.InvalidArgument, "item/my-project/42")
	}
	if len(wf.ended) != 0 || len(wf.signals) != 0 {
		t.Fatalf("ended %v, signals %v, want none", wf.ended, wf.signals)
	}
}

// TestFR12AC5_RestartEndsNothingWithoutAProjectToTakeItUp (#704): when the
// project isn't loaded, doesn't run, or can't be read, the stuck run is kept.
func TestFR12AC5_RestartEndsNothingWithoutAProjectToTakeItUp(t *testing.T) {
	s, wf := stuckService(t)
	delete(wf.runs, "project/p")
	wantErr(t, restart(s, "item/p/42"), codes.FailedPrecondition, "nothing was ended", "project p isn't running")
	wf.runs["project/p"] = Run{RunID: "r"}
	wantErr(t, restart(s, "item/p/42"), codes.FailedPrecondition, "nothing was ended", "project p isn't running")
	wf.runErr = errUnavailable
	wantErr(t, restart(s, "item/p/42"), codes.Unavailable, "unavailable")
	wf.runErr = nil
	s.SetProject("p", Project{NotLoaded: "bad profile"})
	wantErr(t, restart(s, "item/p/42"), codes.FailedPrecondition, "nothing was ended", "bad profile")
	if len(wf.ended) != 0 || len(wf.signals) != 0 {
		t.Fatalf("ended %v, signals %v, want none", wf.ended, wf.signals)
	}
}

// TestFR12AC5_ARepeatFinishesARestart (#704): a restart that failed at either
// step is finished by the same command. The run that is ended already isn't
// ended again.
func TestFR12AC5_ARepeatFinishesARestart(t *testing.T) {
	s, wf := stuckService(t)
	wf.endErr = errUnavailable
	wantErr(t, restart(s, "item/p/42"), codes.Unavailable, "ending the stuck run of item/p/42")
	wf.endErr, wf.signalErr = nil, errUnavailable
	wantErr(t, restart(s, "item/p/42"), codes.Unavailable, "is ended", "Run the same command again")
	wf.signalErr = nil
	if err := restart(s, "item/p/42"); err != nil {
		t.Fatal(err)
	}
	if len(wf.ended) != 1 || len(wf.restarts) != 1 {
		t.Fatalf("ended %v, restarts %v, want one of each", wf.ended, wf.restarts)
	}
}

// TestFR10AC7_AbortEndsAStuckItem (#704): the owner's abort of a stuck item
// ends its run and has the project set it aborted, and a repeat after a
// failure still aborts it. A healthy item gets the abort as before.
func TestFR10AC7_AbortEndsAStuckItem(t *testing.T) {
	s, wf := stuckService(t)
	abort := apiv1.ItemCommandKind_ITEM_COMMAND_KIND_ABORT
	wf.signalErr = errUnavailable
	_, err := item(s, abort, "42")
	wantErr(t, err, codes.Unavailable, "Run the same command again")
	wf.signalErr = nil
	r, err := item(s, abort, "42")
	if err != nil || !r.GetEndedStuck() || !r.GetAlreadyEnded() || r.GetWorkflowId() != "item/p/42" {
		t.Fatalf("reply %v, %v", r, err)
	}
	if want := []workflows.RestartSignal{{WorkflowID: "item/p/42", RunID: "run-item/p/42", Abort: true}}; !reflect.DeepEqual(wf.restarts, want) || len(wf.ended) != 1 {
		t.Fatalf("restarts %+v, ended %v", wf.restarts, wf.ended)
	}
	r, err = item(s, abort, "7")
	if err != nil || r.GetEndedStuck() || wf.signals[len(wf.signals)-1] != "item/p/7 event" || len(wf.ended) != 1 {
		t.Fatalf("healthy item: reply %v, %v, signals %v, ended %v", r, err, wf.signals, wf.ended)
	}
}

// stuckMint is stuckService's Temporal with a project that says its mint runs.
type stuckMint struct{ *stubWorkflows }

func (stuckMint) Mint(context.Context, string, workflows.MintRequest) (workflows.MintReply, error) {
	return workflows.MintReply{WorkflowID: "mint/p", Refused: core.ReasonMinterRunning}, nil
}

// TestFR12AC5_CommandsNameTheRestartOfAStuckWorkflow (#704): a command that
// would wait unread in a stuck workflow is refused, and says what to run.
func TestFR12AC5_CommandsNameTheRestartOfAStuckWorkflow(t *testing.T) {
	s, wf := stuckService(t)
	s.Workflows = stuckMint{wf}
	for _, k := range []apiv1.ItemCommandKind{apiv1.ItemCommandKind_ITEM_COMMAND_KIND_PAUSE, apiv1.ItemCommandKind_ITEM_COMMAND_KIND_RESUME} {
		_, err := item(s, k, "42")
		wantErr(t, err, codes.FailedPrecondition, "stuck on build 0.4.0", "agent-loop restart item/p/42", "agent-loop item abort --project p 42")
	}
	_, err := s.PlanAbandon(context.Background(), &apiv1.PlanAbandonRequest{Plan: "003-auth"})
	wantErr(t, err, codes.FailedPrecondition, "stuck on build 0.4.0", "agent-loop restart plan/p/003-auth")
	_, err = s.Mint(context.Background(), &apiv1.MintRequest{Project: "p"})
	wantErr(t, err, codes.FailedPrecondition, "stuck on build 0.4.0", "agent-loop restart mint/p")
	if len(wf.ended) != 0 || len(wf.signals) != 0 {
		t.Fatalf("ended %v, signals %v, want none", wf.ended, wf.signals)
	}
}

// TestFR12AC5_ARepeatFinishesARestartAfterAnotherUpgrade (#704): a restart that
// stopped after it ended the run is finished by the same command also when the
// server has another build by then, for which nothing was refused.
func TestFR12AC5_ARepeatFinishesARestartAfterAnotherUpgrade(t *testing.T) {
	for _, id := range []string{"item/p/42", "mint/p", "plan/p/003-auth"} {
		s, wf := stuckService(t)
		wf.signalErr = errUnavailable
		wantErr(t, restart(s, id), codes.Unavailable, "is ended", "Run the same command again")
		wf.signalErr = nil
		s.BuildID = "0.6.0"
		if err := restart(s, id); err != nil {
			t.Fatalf("%s: %v", id, err)
		}
		if want := []workflows.RestartSignal{{WorkflowID: id, RunID: "run-" + id}}; !reflect.DeepEqual(wf.restarts, want) || len(wf.ended) != 1 {
			t.Errorf("%s: restarts %+v, ended %v", id, wf.restarts, wf.ended)
		}
	}
}

// TestFR12AC5_AnEndedItemOrMintIsRefused (#717): an item or mint whose run is
// over, and that no restart or abort ended, isn't restarted, whatever builds
// refused it before: the command says that it doesn't run, and the project
// isn't told. The next full pass takes the item up, and the next mint the mint.
func TestFR12AC5_AnEndedItemOrMintIsRefused(t *testing.T) {
	over := func(reason string) func(*stubWorkflows, string) {
		return func(wf *stubWorkflows, id string) {
			wf.runs[id] = Run{RunID: "run-" + id, Terminated: true, Closed: hostsNow}
			wf.reasons = map[string]string{"run-" + id: reason}
		}
	}
	for name, tc := range map[string]struct {
		id, build string
		prepare   func(*testing.T, *Service, string)
		end       func(*stubWorkflows, string)
	}{
		"never refused, ended by project remove":   {id: "item/p/7", build: "0.5.0", end: over("agent-loop project remove")},
		"refused, ended with Temporal's tools":     {id: "item/p/42", build: "0.5.0", end: over("")},
		"a stuck mint ended with Temporal's tools": {id: "mint/p", build: "0.5.0", end: over("by hand")},
		"a later build took it over (review R1)": {id: "item/p/42", build: "0.6.0", end: over("by hand"),
			prepare: func(t *testing.T, s *Service, id string) {
				record(t, s, id, "0.4.0", "0.6.0", time.Hour, projection.MoveMoved)
			}},
		// Going back to the build that the run is pinned to records no move.
		"back on the older build (review R3)": {id: "item/p/42", build: "0.4.0", end: over("by hand")},
		"ended by itself on an older server": {id: "item/p/42", build: "0.5.0", end: func(wf *stubWorkflows, id string) {
			wf.runs[id] = Run{RunID: "run-" + id, Closed: hostsNow}
		}},
		"a newer run than the one refused": {id: "item/p/42", build: "0.5.0", end: func(wf *stubWorkflows, id string) {
			wf.runs[id] = Run{RunID: "another run", Terminated: true, Closed: hostsNow}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			s, wf := stuckService(t)
			s.BuildID = tc.build
			if tc.prepare != nil {
				tc.prepare(t, s, tc.id)
			}
			tc.end(wf, tc.id)
			wantErr(t, restart(s, tc.id), codes.FailedPrecondition, tc.id+" isn't running, so there is nothing to restart")
			if key, ok := strings.CutPrefix(tc.id, "item/p/"); ok {
				wf.signalErr = ErrNotRunning // as Temporal answers for a run that is over
				_, err := item(s, apiv1.ItemCommandKind_ITEM_COMMAND_KIND_ABORT, key)
				wantErr(t, err, codes.FailedPrecondition, tc.id+" isn't running")
			}
			if len(wf.ended) != 0 || len(wf.signals) != 0 || len(wf.restarts) != 0 {
				t.Fatalf("ended %v, signals %v, restarts %v, want none", wf.ended, wf.signals, wf.restarts)
			}
		})
	}
}

// TestFR12AC5_ARepeatFinishesARestartWhateverBuildsRan (#717, review R3): the
// owner went back to an older build, which took the run over, and then to the
// build that had refused it. A restart there stopped halfway. The same command
// finishes it, also after another upgrade, and says that the run had ended.
func TestFR12AC5_ARepeatFinishesARestartWhateverBuildsRan(t *testing.T) {
	for _, id := range []string{"item/p/42", "mint/p", "plan/p/003-auth"} {
		for _, build := range []string{"0.5.0", "0.6.0", "0.4.0"} {
			s, wf := stuckService(t)
			record(t, s, id, "0.4.0", "0.4.5", time.Hour, projection.MoveMoved)
			wf.signalErr = errUnavailable
			wantErr(t, restart(s, id), codes.Unavailable, "is ended", "Run the same command again")
			wf.signalErr = nil
			s.BuildID = build
			r, err := s.Restart(context.Background(), &apiv1.RestartRequest{Workflow: id})
			if err != nil || !r.GetAlreadyEnded() {
				t.Fatalf("%s on %s: %v, %v, want it taken up as ended before", id, build, r, err)
			}
			if want := []workflows.RestartSignal{{WorkflowID: id, RunID: "run-" + id}}; !reflect.DeepEqual(wf.restarts, want) || len(wf.ended) != 1 {
				t.Errorf("%s on %s: restarts %+v, ended %v", id, build, wf.restarts, wf.ended)
			}
		}
	}
}

// TestFR12AC5_RestartBringsBackAStoppedPlan (#717 D2, owner ruling 2027-01-01):
// a plan whose run something else stopped is taken up again, since nothing else
// does it. The reply says that the run had ended, and none is ended. A plan
// whose run ended by itself has nothing to restart.
func TestFR12AC5_RestartBringsBackAStoppedPlan(t *testing.T) {
	const id = "plan/p/009-stopped"
	terminated := Run{RunID: "r9", Terminated: true, Closed: hostsNow}
	// A cancelled plan workflow completes, and leaves its row as it was.
	completed := Run{RunID: "r9", Closed: hostsNow}
	for name, tc := range map[string]struct {
		run    Run
		states []core.State // the plan's rows, oldest first
		want   bool
		closed bool // the last row's log says that every task was closed
	}{
		"terminated while it materialises":    {run: terminated, states: []core.State{core.StateMaterialising}, want: true},
		"terminated while it watches tasks":   {run: terminated, states: []core.State{core.StateMaterialised}, want: true},
		"terminated, and no row":              {run: terminated, want: true},
		"cancelled while it materialises":     {run: completed, states: []core.State{core.StateMaterialising}, want: true},
		"cancelled while it waits for a fix":  {run: completed, states: []core.State{core.StateMaterialiseEscalated}, want: true},
		"cancelled while it watches tasks":    {run: completed, states: []core.State{core.StateMaterialised}, want: true},
		"all its tasks are closed":            {run: completed, states: []core.State{core.StateMaterialised}, closed: true},
		"abandoned":                           {run: completed, states: []core.State{core.StatePlanAbandoned}},
		"the latest row counts":               {run: completed, states: []core.State{core.StateMaterialising, core.StatePlanAbandoned}},
		"ended by itself, and no row is left": {run: completed},
	} {
		t.Run(name, func(t *testing.T) {
			s, wf := stuckService(t)
			wf.runs[id] = tc.run
			for i, st := range tc.states {
				if err := s.Projection.(*projection.DB).RecordPlanDecision(context.Background(), projection.PlanDecision{
					WorkflowID: workflows.MintWorkflowID("p"), MintNumber: i + 1,
					Record: core.DecisionRecord{Seq: 1, At: hostsNow, Event: "stage_result", To: st},
					Plan:   projection.PlanRow{Project: "p", MintID: fmt.Sprintf("mint-%d", i+1), PlanKey: "009-stopped", State: st, Proposal: "12"},
				}); err != nil {
					t.Fatal(err)
				}
			}
			if tc.closed {
				n := len(tc.states)
				if err := s.Projection.(*projection.DB).RecordPlanDecision(context.Background(), projection.PlanDecision{
					WorkflowID: workflows.MintWorkflowID("p"), MintNumber: n,
					Record: core.DecisionRecord{Seq: 2, At: hostsNow, Event: "plan_tasks_closed", From: tc.states[n-1], To: tc.states[n-1]},
					Plan:   projection.PlanRow{Project: "p", MintID: fmt.Sprintf("mint-%d", n), PlanKey: "009-stopped", State: tc.states[n-1], Proposal: "12"},
				}); err != nil {
					t.Fatal(err)
				}
			}
			r, err := s.Restart(context.Background(), &apiv1.RestartRequest{Workflow: id})
			if !tc.want {
				wantErr(t, err, codes.FailedPrecondition, id+" isn't running, so there is nothing to restart")
				if len(wf.signals) != 0 {
					t.Fatalf("signals %v, want none", wf.signals)
				}
				return
			}
			if err != nil || !r.GetAlreadyEnded() || r.GetWorkflowId() != id {
				t.Fatalf("reply %v, %v, want the plan taken up as ended before", r, err)
			}
			if want := []workflows.RestartSignal{{WorkflowID: id, RunID: "r9"}}; !reflect.DeepEqual(wf.restarts, want) || len(wf.ended) != 0 {
				t.Fatalf("restarts %+v, ended %v, want %+v and none ended", wf.restarts, wf.ended, want)
			}
		})
	}
}

// noLog is a projection whose decision logs can't be read.
type noLog struct{ *projection.DB }

func (noLog) Decisions(context.Context, string, string) ([]projection.DecisionRow, error) {
	return nil, errUnavailable
}

// TestFR12AC5_RestartNeedsWhatItAsks (#717): when the recorded moves, the
// plan's row or log, or the way the run ended can't be read, nothing is ended and the
// project isn't told.
func TestFR12AC5_RestartNeedsWhatItAsks(t *testing.T) {
	s, wf := stuckService(t)
	wf.runs["item/p/7"] = Run{RunID: "r7", Terminated: true}
	wf.reasonErr = errUnavailable
	wantErr(t, restart(s, "item/p/7"), codes.Unavailable, "how the last run of item/p/7 ended")
	db := s.Projection.(*projection.DB)
	if err := db.RecordPlanDecision(context.Background(), projection.PlanDecision{WorkflowID: workflows.MintWorkflowID("p"), MintNumber: 9,
		Record: core.DecisionRecord{Seq: 1, At: hostsNow, Event: "stage_result", To: core.StateMaterialised},
		Plan:   projection.PlanRow{Project: "p", MintID: "mint-9", PlanKey: "009-done", State: core.StateMaterialised}}); err != nil {
		t.Fatal(err)
	}
	wf.runs["plan/p/009-done"] = Run{RunID: "r9"}
	s.Projection = noLog{db}
	wantErr(t, restart(s, "plan/p/009-done"), codes.Internal, errUnavailable.Error())
	s.Projection = db
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	wantErr(t, restart(s, "item/p/42"), codes.Internal, "refused move")
	abandon := func() error {
		_, err := s.PlanAbandon(context.Background(), &apiv1.PlanAbandonRequest{Plan: "003-auth"})
		return err
	}
	wantErr(t, abandon(), codes.Internal, "refused move")
	wf.runErr = errUnavailable
	wantErr(t, abandon(), codes.Unavailable, "reading workflow plan/p/003-auth")
	wf.runErr = nil
	wf.runs["plan/p/003-auth"] = Run{RunID: "r3"}
	wantErr(t, restart(s, "plan/p/003-auth"), codes.Internal, "plans")
	if len(wf.ended) != 0 || len(wf.signals) != 0 {
		t.Fatalf("ended %v, signals %v, want none", wf.ended, wf.signals)
	}
}

// record records a move of the workflow's run run-<id>, after the time at
// which refuse records.
func record(t *testing.T, s *Service, id, from, to string, after time.Duration, o projection.MoveOutcome) {
	t.Helper()
	if _, err := s.Projection.(*projection.DB).RecordMove(context.Background(), projection.Move{WorkflowID: id, RunID: "run-" + id,
		From: from, To: to, At: hostsNow.Add(after), Outcome: o}); err != nil {
		t.Fatal(err)
	}
}

// askedMint records what each mint brings.
type askedMint struct {
	*stubWorkflows
	asked *[]workflows.MintRequest
}

func (m askedMint) Mint(_ context.Context, _ string, req workflows.MintRequest) (workflows.MintReply, error) {
	*m.asked = append(*m.asked, req)
	return workflows.MintReply{WorkflowID: "mint/p"}, nil
}

// TestFR9AC3_MintBringsTheLastRunThatWasEnded (#704): after a restart that
// stopped halfway, the owner's mint tells the project which run was ended and
// when. A mint that runs, ended by itself or never was is not one, and when
// Temporal can't say, nothing is started.
func TestFR9AC3_MintBringsTheLastRunThatWasEnded(t *testing.T) {
	s, wf := stuckService(t)
	var asked []workflows.MintRequest
	s.Workflows = askedMint{wf, &asked}
	mint := func() error {
		_, err := s.Mint(context.Background(), &apiv1.MintRequest{Project: "p"})
		return err
	}
	ended := Run{RunID: "stuck", Terminated: true, Closed: hostsNow}
	for _, r := range []*Run{{RunID: "r", Running: true}, {RunID: "r", Closed: hostsNow}, nil, &ended} {
		delete(wf.runs, "mint/p")
		if r != nil {
			wf.runs["mint/p"] = *r
		}
		if err := mint(); err != nil {
			t.Fatal(err)
		}
	}
	if want := []workflows.MintRequest{{}, {}, {}, {Ended: &workflows.EndedMint{RunID: "stuck", At: hostsNow}}}; !reflect.DeepEqual(asked, want) {
		t.Errorf("mints brought %+v, want %+v", asked, want)
	}
	wf.runErr = errUnavailable
	wantErr(t, mint(), codes.Unavailable, "reading the last mint")
	if len(asked) != 4 {
		t.Errorf("a mint was sent though the last one couldn't be read")
	}
}
