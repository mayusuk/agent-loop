package main

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/mayusuk/agent-loop/internal/api"
	"github.com/mayusuk/agent-loop/internal/projection"
)

type pinnedFunc func(context.Context) ([]api.PinnedWorkflow, error)

func (f pinnedFunc) Pinned(ctx context.Context) ([]api.PinnedWorkflow, error) { return f(ctx) }

// TestFR11AC4_HostCheckListsWorkflowsWaitingForABuild: with item 42 and a
// plan pinned to 0.4.0 and only 0.5.0 hosts healthy, host check lists them,
// sorted by workflow ID, and exits 1. A workflow on the current build or
// on a build a healthy host runs isn't listed, and with none listed it
// says so and exits 0 (TECHNICAL-SPEC §11, work plan #529 D7).
func TestFR11AC4_HostCheckListsWorkflowsWaitingForABuild(t *testing.T) {
	_, _, db := testServer(t, "p")
	ctx := context.Background()
	if err := db.UpsertHost(ctx, projection.Host{Name: "mac", Capabilities: []string{"agent"}, BuildID: "0.5.0", LastSeen: testNow}); err != nil {
		t.Fatal(err)
	}
	pinned := []api.PinnedWorkflow{
		{WorkflowID: "plan/p/003-auth", Type: "MaterialiseWorkflow", BuildID: "0.4.0"},
		{WorkflowID: "item/p/7", Type: "ItemWorkflow", BuildID: "0.5.0"},
		{WorkflowID: "item/p/42", Type: "ItemWorkflow", BuildID: "0.4.0"},
	}
	list := pinnedFunc(func(context.Context) ([]api.PinnedWorkflow, error) { return pinned, nil })
	var out bytes.Buffer
	code, err := hostCheck(ctx, list, db, "0.5.0", testNow, &out)
	if err != nil || code != 1 {
		t.Fatalf("code %d, err %v, want 1", code, err)
	}
	want := "Waiting for a build no healthy host runs:\n" +
		"  item/p/42        ItemWorkflow         build 0.4.0\n" +
		"  plan/p/003-auth  MaterialiseWorkflow  build 0.4.0\n"
	if out.String() != want {
		t.Fatalf("output:\n%s\nwant:\n%s", out.String(), want)
	}

	if err := db.UpsertHost(ctx, projection.Host{Name: "old", Capabilities: []string{"agent"}, BuildID: "0.4.0", LastSeen: testNow}); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	code, err = hostCheck(ctx, list, db, "0.5.0", testNow, &out)
	if err != nil || code != 0 {
		t.Fatalf("code %d, err %v, want 0", code, err)
	}
	if want := "No workflow waits for a build: every pinned workflow's build has a healthy host.\n"; out.String() != want {
		t.Fatalf("output %q, want %q", out.String(), want)
	}
}

// TestFR11AC4_HostCheckFailsWhenTemporalFails: host check doesn't say
// "none" when it couldn't list the workflows (work plan #529 D5).
func TestFR11AC4_HostCheckFailsWhenTemporalFails(t *testing.T) {
	_, _, db := testServer(t, "p")
	list := pinnedFunc(func(context.Context) ([]api.PinnedWorkflow, error) { return nil, errors.New("unavailable") })
	var out bytes.Buffer
	if _, err := hostCheck(context.Background(), list, db, "0.5.0", time.Now(), &out); err == nil || !strings.Contains(err.Error(), "unavailable") {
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
