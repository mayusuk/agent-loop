package main

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/mayusuk/agent-loop/internal/api"
	"github.com/mayusuk/agent-loop/internal/core"
	"github.com/mayusuk/agent-loop/internal/projection"
	"github.com/mayusuk/agent-loop/internal/workflows"
)

// stuckOn makes the workflows of projects p and q stuck: server start
// recorded that it couldn't move them to the test server's build.
func stuckOn(t *testing.T, wf *fakeWorkflows, db *projection.DB, ids ...string) {
	t.Helper()
	wf.runs = map[string]api.Run{"project/p": {RunID: "r", Running: true}, "project/q": {RunID: "r", Running: true}}
	for _, id := range ids {
		wf.runs[id] = api.Run{RunID: "run1", Running: true, BuildID: "0.6.0"}
		if _, err := db.RecordMove(context.Background(), projection.Move{WorkflowID: id, RunID: "run1", From: "0.6.0", To: testBuild,
			At: testNow, Outcome: projection.MoveReplayFailed, Event: "e"}); err != nil {
			t.Fatal(err)
		}
	}
}

// TestFR12AC5_RestartCommand (#704): restart takes the workflow that the
// server's message names, ends its run, tells its own project only, and says
// what happens next. Any other workflow is refused with exit 1.
func TestFR12AC5_RestartCommand(t *testing.T) {
	cfg, wf, db := testServer(t, "p", "q")
	stuckOn(t, wf, db, "item/p/42", "item/q/42", "mint/p", "plan/p/003-auth")
	for _, tc := range []struct{ id, says string }{
		{"item/p/42", "Ended the stuck run of item/p/42. If the loop still has the item, it starts again now, and continues in about 2 minutes, once no agent of that run can still act.\n"},
		{"plan/p/003-auth", "Ended the stuck run of plan/p/003-auth. If the plan isn't finished, it starts again now, and continues in about 2 minutes, once no agent of that run can still act.\n"},
		{"mint/p", "Ended the stuck run of mint/p. To mint again, wait 2 minutes, close its plan proposal if it opened one, and run agent-loop mint p.\n"},
	} {
		code, out, errOut := cli(t, "restart", "--config", cfg, tc.id)
		if code != 0 || out != tc.says {
			t.Errorf("%s: code %d, stdout %q, stderr %q", tc.id, code, out, errOut)
		}
		if want := []signalled{{"project/p", workflows.SignalRestart, workflows.RestartSignal{WorkflowID: tc.id, RunID: "run1"}}}; !reflect.DeepEqual(wf.take(), want) {
			t.Errorf("%s: wrong signals, want %+v", tc.id, want)
		}
	}
	if want := []string{"item/p/42@run1", "plan/p/003-auth@run1", "mint/p@run1"}; !reflect.DeepEqual(wf.ended, want) {
		t.Errorf("ended %v, want %v", wf.ended, want)
	}
	code, out, errOut := cli(t, "restart", "--config", cfg, "item/p/7")
	if code != 1 || out != "" || errOut != "agent-loop restart: item/p/7 isn't running, so there is nothing to restart\n" {
		t.Errorf("no such workflow: code %d, stdout %q, stderr %q", code, out, errOut)
	}
	wf.runs["item/p/8"] = api.Run{RunID: "run8", Terminated: true}
	wf.reasons = map[string]string{"run8": removeReason}
	code, out, errOut = cli(t, "restart", "--config", cfg, "item/p/8")
	if code != 1 || out != "" || errOut != "agent-loop restart: item/p/8 isn't running, so there is nothing to restart\n" {
		t.Errorf("never stuck: code %d, stdout %q, stderr %q", code, out, errOut)
	}
	if s := wf.take(); len(s) != 0 {
		t.Errorf("signals %+v, want none", s)
	}
	for _, args := range [][]string{{"restart"}, {"restart", "item/p/42", "item/p/43"}} {
		if code, _, errOut := cli(t, args...); code != 2 || !strings.Contains(errOut, "usage: agent-loop restart") {
			t.Errorf("%v: code %d, stderr %q, want a usage error", args, code, errOut)
		}
	}
}

// TestFR12AC5_RestartSaysThatTheRunHadEnded (#717 D2): when the run was over
// before the command, because something else stopped a plan or an earlier
// command stopped halfway, restart and abort never say that they ended it.
func TestFR12AC5_RestartSaysThatTheRunHadEnded(t *testing.T) {
	cfg, wf, db := testServer(t, "p")
	onBoard(t, db, "p", "42", testNow, projection.ItemRow{State: core.StateImplementing})
	over := api.Run{RunID: "run1", Terminated: true}
	wf.runs = map[string]api.Run{"project/p": {RunID: "r", Running: true}, "item/p/42": over, "mint/p": over, "plan/p/003-auth": {RunID: "by hand", Terminated: true}}
	wf.reasons = map[string]string{"run1": "agent-loop restart"}
	for _, tc := range []struct {
		args []string
		id   string
		says string
	}{
		{[]string{"restart"}, "plan/p/003-auth", "The run of plan/p/003-auth had already ended. If the plan isn't finished, it starts again now, and continues in about 2 minutes, once no agent of that run can still act.\n"},
		{[]string{"restart"}, "item/p/42", "The run of item/p/42 had already ended. If the loop still has the item, it starts again now, and continues in about 2 minutes, once no agent of that run can still act.\n"},
		{[]string{"restart"}, "mint/p", "The run of mint/p had already ended. To mint again, wait 2 minutes, close its plan proposal if it opened one, and run agent-loop mint p.\n"},
		{[]string{"item", "abort"}, "42", "The run of item/p/42 had already ended. If the loop still has the item, it is set to aborted in about 2 minutes, once no agent of that run can still act.\n"},
	} {
		code, out, errOut := cli(t, append(tc.args, "--config", cfg, tc.id)...)
		if code != 0 || out != tc.says {
			t.Errorf("%v %s: code %d, stdout %q, stderr %q", tc.args, tc.id, code, out, errOut)
		}
		if got := wf.take(); len(got) != 1 {
			t.Errorf("%v %s: signals %+v, want one", tc.args, tc.id, got)
		}
	}
	if len(wf.ended) != 0 {
		t.Errorf("ended %v, want none", wf.ended)
	}
}

// TestFR10AC7_AbortCommandOnAStuckItem (#704): item abort ends a stuck item's
// run. With the key on two boards, --project picks the one, as the server's
// message writes it.
func TestFR10AC7_AbortCommandOnAStuckItem(t *testing.T) {
	cfg, wf, db := testServer(t, "p", "q")
	for _, p := range []string{"p", "q"} {
		onBoard(t, db, p, "42", testNow, projection.ItemRow{State: core.StateImplementing})
	}
	stuckOn(t, wf, db, "item/p/42", "item/q/42")
	code, out, errOut := cli(t, "item", "abort", "--config", cfg, "--project", "q", "42")
	if want := "Ended the stuck run of item/q/42. If the loop still has the item, it is set to aborted in about 2 minutes, once no agent of that run can still act.\n"; code != 0 || out != want {
		t.Fatalf("code %d, stdout %q, stderr %q", code, out, errOut)
	}
	if want := []signalled{{"project/q", workflows.SignalRestart, workflows.RestartSignal{WorkflowID: "item/q/42", RunID: "run1", Abort: true}}}; !reflect.DeepEqual(wf.take(), want) {
		t.Fatalf("wrong signals, want %+v", want)
	}
	if want := []string{"item/q/42@run1"}; !reflect.DeepEqual(wf.ended, want) {
		t.Fatalf("ended %v, want %v", wf.ended, want)
	}
}

// TestFR9AC3_MintNamesTheProposalOfARestartedMint (#704).
func TestFR9AC3_MintNamesTheProposalOfARestartedMint(t *testing.T) {
	cfg, wf, _ := testServer(t, "p")
	wf.mints = map[string]workflows.MintReply{"p": {WorkflowID: "mint/p", Refused: core.ReasonOpenProposal, Proposal: "12"}}
	code, _, errOut := cli(t, "mint", "--config", cfg, "p")
	if want := "agent-loop mint: mint refused (open_proposal): the mint that was stopped had already opened plan proposal 12: close it first\n"; code != 1 || errOut != want {
		t.Fatalf("code %d, stderr %q", code, errOut)
	}
}
