package api

import (
	"context"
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
		if err := restart(s, id); err != nil {
			t.Fatalf("%s: %v", id, err)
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
	if err != nil || !r.GetEndedStuck() || r.GetWorkflowId() != "item/p/42" {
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

// TestFR12AC5_ATerminatedRunThatNoBuildRefusedIsRefused (#717): a run that was
// terminated, for example by project remove, but that no build ever refused
// wasn't stuck, so restart and abort say that it doesn't run, and the project
// isn't told. The refusal of an earlier run of the same workflow doesn't count,
// and neither does that of a run which ended by itself on an older server.
func TestFR12AC5_ATerminatedRunThatNoBuildRefusedIsRefused(t *testing.T) {
	s, wf := stuckService(t)
	ids := []string{"item/p/7", "item/p/42", "mint/p", "plan/p/003-auth", "plan/p/009-done"}
	for _, id := range ids {
		wf.runs[id] = Run{RunID: "another run", Terminated: true, Closed: hostsNow}
		wantErr(t, restart(s, id), codes.FailedPrecondition, id+" isn't running, so there is nothing to restart")
	}
	wf.runs["item/p/42"] = Run{RunID: "run-item/p/42", Closed: hostsNow}
	wantErr(t, restart(s, "item/p/42"), codes.FailedPrecondition, "item/p/42 isn't running, so there is nothing to restart")
	wf.signalErr = ErrNotRunning // as Temporal answers for a run that is over
	for _, r := range []Run{{RunID: "run-item/p/42"}, {RunID: "another run", Terminated: true}} {
		wf.runs["item/p/42"] = r
		_, err := item(s, apiv1.ItemCommandKind_ITEM_COMMAND_KIND_ABORT, "42")
		wantErr(t, err, codes.FailedPrecondition, "item/p/42 isn't running")
	}
	if len(wf.ended) != 0 || len(wf.signals) != 0 || len(wf.restarts) != 0 {
		t.Fatalf("ended %v, signals %v, restarts %v, want none", wf.ended, wf.signals, wf.restarts)
	}
}

// TestFR12AC5_ATerminatedRunThatALaterBuildTookOverIsRefused (#717, review
// R1): a run that one release refused and a later one moved ran normally after
// that, so once something else terminated it, restart and abort say that it
// doesn't run.
func TestFR12AC5_ATerminatedRunThatALaterBuildTookOverIsRefused(t *testing.T) {
	s, wf := stuckService(t)
	record(t, s, "item/p/42", "0.4.0", "0.6.0", time.Hour, projection.MoveMoved)
	s.BuildID = "0.6.0"
	wf.runs["item/p/42"] = Run{RunID: "run-item/p/42", Running: true, BuildID: "0.6.0"}
	wantErr(t, restart(s, "item/p/42"), codes.FailedPrecondition, "isn't stuck")
	wf.runs["item/p/42"] = Run{RunID: "run-item/p/42", Terminated: true, Closed: hostsNow}
	wantErr(t, restart(s, "item/p/42"), codes.FailedPrecondition, "item/p/42 isn't running, so there is nothing to restart")
	wf.signalErr = ErrNotRunning
	_, err := item(s, apiv1.ItemCommandKind_ITEM_COMMAND_KIND_ABORT, "42")
	wantErr(t, err, codes.FailedPrecondition, "item/p/42 isn't running")
	if len(wf.ended) != 0 || len(wf.signals) != 0 || len(wf.restarts) != 0 {
		t.Fatalf("ended %v, signals %v, restarts %v, want none", wf.ended, wf.signals, wf.restarts)
	}
}

// TestFR12AC5_ARepeatFinishesARestartAfterGoingBackABuild (#717): the owner
// went back to an older build, which took the run over, and then to the build
// that had refused it, which couldn't check it again. The run is stuck on that
// build, so a restart that stopped halfway is finished by the same command.
func TestFR12AC5_ARepeatFinishesARestartAfterGoingBackABuild(t *testing.T) {
	s, wf := stuckService(t)
	record(t, s, "plan/p/003-auth", "0.4.0", "0.4.5", time.Hour, projection.MoveMoved)
	wf.signalErr = errUnavailable
	wantErr(t, restart(s, "plan/p/003-auth"), codes.Unavailable, "is ended", "Run the same command again")
	wf.signalErr = nil
	if err := restart(s, "plan/p/003-auth"); err != nil {
		t.Fatal(err)
	}
	if len(wf.ended) != 1 || len(wf.restarts) != 1 {
		t.Fatalf("ended %v, restarts %v, want one of each", wf.ended, wf.restarts)
	}
}

// TestFR12AC5_RestartNeedsTheRecord (#717): when the recorded moves can't be
// read, nothing is ended and the project isn't told, whether or not the run is
// over.
func TestFR12AC5_RestartNeedsTheRecord(t *testing.T) {
	s, wf := stuckService(t)
	if err := s.Projection.(*projection.DB).Close(); err != nil {
		t.Fatal(err)
	}
	wantErr(t, restart(s, "item/p/42"), codes.Internal, "refused move")
	wf.runs["item/p/42"] = Run{RunID: "run-item/p/42", Terminated: true}
	wantErr(t, restart(s, "item/p/42"), codes.Internal, "refused move")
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
