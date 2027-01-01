package main

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/mayusuk/agent-loop/internal/api"
	"github.com/mayusuk/agent-loop/internal/projection"
)

type pinnedFunc func(context.Context) ([]api.PinnedWorkflow, error)

func (f pinnedFunc) Pinned(ctx context.Context) ([]api.PinnedWorkflow, error) { return f(ctx) }

// TestFR11AC4_HostCheckListsWorkflowsWaitingForABuild: host check lists the
// workflows pinned to another build than the server's, sorted by workflow ID,
// with what gets each going, and exits 1. A healthy worker of the old build
// doesn't hide them, since it can't help (#704). With none listed it says so
// and exits 0 (TECHNICAL-SPEC §11, work plan #529 D7).
func TestFR11AC4_HostCheckListsWorkflowsWaitingForABuild(t *testing.T) {
	_, _, db := testServer(t, "p")
	ctx := context.Background()
	if err := db.UpsertHost(ctx, projection.Host{Name: "old", Capabilities: []string{"agent"}, BuildID: "0.4.0", LastSeen: testNow}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.RecordMove(ctx, projection.Move{WorkflowID: "item/p/42", RunID: "r", From: "0.4.0", To: "0.5.0", At: testNow, Outcome: projection.MoveReplayFailed, Event: "e"}); err != nil {
		t.Fatal(err)
	}
	pinned := []api.PinnedWorkflow{
		{WorkflowID: "plan/p/003-auth", Type: "MaterialiseWorkflow", BuildID: "0.4.0", RunID: "r"},
		{WorkflowID: "item/p/7", Type: "ItemWorkflow", BuildID: "0.5.0", RunID: "r"},
		{WorkflowID: "item/p/42", Type: "ItemWorkflow", BuildID: "0.4.0", RunID: "r"},
	}
	list := pinnedFunc(func(context.Context) ([]api.PinnedWorkflow, error) { return pinned, nil })
	var out bytes.Buffer
	code, err := hostCheck(ctx, list, db, "0.5.0", &out)
	if err != nil || code != 1 {
		t.Fatalf("code %d, err %v, want 1", code, err)
	}
	want := "Waiting for another build than 0.5.0, which no worker can help with:\n" +
		"  item/p/42        ItemWorkflow         build 0.4.0  run agent-loop restart item/p/42\n" +
		"  plan/p/003-auth  MaterialiseWorkflow  build 0.4.0  start the server: it moves it, or says that it can't\n"
	if out.String() != want {
		t.Fatalf("output:\n%s\nwant:\n%s", out.String(), want)
	}

	pinned = pinned[1:2]
	out.Reset()
	code, err = hostCheck(ctx, list, db, "0.5.0", &out)
	if err != nil || code != 0 || out.String() != "No workflow waits for a build.\n" {
		t.Fatalf("code %d, err %v, output %q, want 0 and none waiting", code, err, out.String())
	}
}

// TestFR11AC4_HostCheckFailsWhenTemporalFails: host check doesn't say
// "none" when it couldn't list the workflows (work plan #529 D5).
func TestFR11AC4_HostCheckFailsWhenTemporalFails(t *testing.T) {
	_, _, db := testServer(t, "p")
	list := pinnedFunc(func(context.Context) ([]api.PinnedWorkflow, error) { return nil, errors.New("unavailable") })
	var out bytes.Buffer
	if _, err := hostCheck(context.Background(), list, db, "0.5.0", &out); err == nil || !strings.Contains(err.Error(), "unavailable") {
		t.Fatalf("err %v, want the Temporal error", err)
	}
	if out.Len() != 0 {
		t.Fatalf("output %q, want none", out.String())
	}
}

// TestFR11AC4_HostCheckUsage: host check takes only check and --config.
func TestFR11AC4_HostCheckUsage(t *testing.T) {
	for _, args := range [][]string{{"host"}, {"host", "list"}, {"host", "check", "extra"}} {
		code, _, errOut := runCLI(args...)
		if code != 2 || !strings.Contains(errOut, "usage: agent-loop host check") {
			t.Errorf("%v: code %d, stderr %q, want usage error", args, code, errOut)
		}
	}
}
