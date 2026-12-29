package main

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/internal/workflows"
)

// failingShared is a projection that can't be read, or only not written.
type failingShared struct{ readable bool }

func (f failingShared) SharedQueues(context.Context) (string, bool, error) {
	if f.readable {
		return "", false, nil
	}
	return "", false, errors.New("disk")
}

func (failingShared) RecordSharedQueues(context.Context, string, time.Time) error {
	return errors.New("disk")
}

// TestTECH64_TheFirstServerRecordsWhoOwnsTheSharedQueues (0.7.0 plan D2, #665
// D1): the owner is the one project whose workflow runs. With none there is no
// owner, and with several there is none and a warning. Only the first server
// start records it.
func TestTECH64_TheFirstServerRecordsWhoOwnsTheSharedQueues(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		name    string
		running []string
		owner   string
		warns   bool
	}{
		{"a new deployment", nil, "", false},
		{"0.6.0 ran one", []string{"deployment", "item/p/7", "project/p", "mint/p"}, "p", false},
		{"a name with a slash", []string{"item/a/b/7", "project/a/b"}, "a/b", false},
		{"items alone name no owner", []string{"item/p/7", "plan/p/003"}, "", false},
		{"several", []string{"project/q", "item/p/7", "project/p"}, "", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, _, db := testServer(t, "p")
			var errOut strings.Builder
			f := &fakeTemporal{running: c.running}
			if err := recordSharedQueues(ctx, f, db, testNow, &errOut); err != nil {
				t.Fatal(err)
			}
			if p, ok, err := db.SharedQueues(ctx); p != c.owner || !ok || err != nil {
				t.Errorf("owner %q, %v, %v; want %q", p, ok, err, c.owner)
			}
			if got := errOut.String(); (got != "") != c.warns || c.warns && !strings.Contains(got, "the workflows of p, q run") {
				t.Errorf("stderr %q", got)
			}
			// Later starts change nothing and don't list the workflows.
			f = &fakeTemporal{running: []string{"project/new"}, listErr: errors.New("listed again")}
			if err := recordSharedQueues(ctx, f, db, testNow, &errOut); err != nil {
				t.Error(err)
			}
			if p, _, _ := db.SharedQueues(ctx); p != c.owner {
				t.Errorf("a second start changed the owner to %q", p)
			}
		})
	}
}

// TestTECH64_AnOwnerThatCantBeRecordedStopsTheStart: nothing is recorded, so
// the next start decides again before any workflow runs.
func TestTECH64_AnOwnerThatCantBeRecordedStopsTheStart(t *testing.T) {
	ctx := context.Background()
	_, _, db := testServer(t, "p")
	down := &fakeTemporal{listErr: errors.New("temporal is down")}
	if err := recordSharedQueues(ctx, down, db, testNow, &strings.Builder{}); err == nil || !strings.Contains(err.Error(), "temporal is down") {
		t.Errorf("a failed list: %v", err)
	}
	if _, ok, _ := db.SharedQueues(ctx); ok {
		t.Error("a failed list left a record")
	}
	for _, s := range []failingShared{{}, {readable: true}} {
		if err := recordSharedQueues(ctx, &fakeTemporal{}, s, testNow, &strings.Builder{}); err == nil {
			t.Errorf("%+v: no error", s)
		}
	}
}

// TestTECH64_OnlyTheOwnersWorkerPollsTheSharedQueues (0.7.0 plan D2): a worker
// waits for the server's record, then polls the queues of 0.6.0 beside its
// project's own, once. A worker of another project never does.
func TestTECH64_OnlyTheOwnersWorkerPollsTheSharedQueues(t *testing.T) {
	ctx := context.Background()
	_, _, db := testServer(t, "p")
	stages := map[contract.Stage][]string{contract.StageImplement: nil, contract.StageReview: {"agent", "x"}}
	var fail error
	polls := func(project string) (*sharedQueues, *[]string, *strings.Builder) {
		var started []string
		var log strings.Builder
		return &sharedQueues{project: project, profile: workflows.WorkerQueues(project, []string{"agent", "x"}, stages, false), store: db,
			start: func(q string) error {
				if fail != nil && q == "cap:agent" {
					return fail
				}
				started = append(started, q)
				return nil
			}, stdout: &log, stderr: &log}, &started, &log
	}
	owner, ownerQueues, ownerLog := polls("p")
	other, otherQueues, _ := polls("q")
	if owner.poll(ctx) || other.poll(ctx) || len(*ownerQueues) != 0 {
		t.Fatalf("polls %v before a server recorded the owner", *ownerQueues)
	}
	if err := db.RecordSharedQueues(ctx, "p", testNow); err != nil {
		t.Fatal(err)
	}
	fail = errors.New("no namespace")
	if !owner.poll(ctx) || !strings.Contains(ownerLog.String(), "no namespace") {
		t.Errorf("log %q, want the failed queue", ownerLog)
	}
	fail = nil
	owner.poll(ctx)
	owner.poll(ctx)
	if want := []string{"core", "cap:agent+x", "cap:agent"}; !slices.Equal(*ownerQueues, want) {
		t.Errorf("the owner's worker started %v, want %v", *ownerQueues, want)
	}
	if n := strings.Count(ownerLog.String(), "also polls cap:agent, for work that agent-loop 0.6.0 queued"); n != 1 {
		t.Errorf("said %d times that it polls cap:agent: %q", n, ownerLog)
	}
	if other.poll(ctx) || len(*otherQueues) != 0 {
		t.Errorf("another project's worker polls %v", *otherQueues)
	}

	unread, queues, log := polls("p")
	unread.store = failingShared{}
	if unread.poll(ctx) || len(*queues) != 0 || !strings.Contains(log.String(), "disk") {
		t.Errorf("a failed read: started %v, log %q", *queues, log)
	}
	unread.store = db
	if !unread.poll(ctx) || len(*queues) != 3 {
		t.Errorf("the next heartbeat started %v", *queues)
	}
}

// TestTECH64_TheOwnerPollsTheSharedQueueOfAWaitingRun (#639, 0.7.0 plan D2): a
// run that 0.6.0 queued for capabilities that no stage has any more waits on
// the shared queue, so the owner's worker polls that one too, until no run
// waits. While the profile on disk is another than the worker's, it polls
// neither (#640 D9, review R4 of #682).
func TestTECH64_TheOwnerPollsTheSharedQueueOfAWaitingRun(t *testing.T) {
	var waiting waitingSets
	stages := map[contract.Stage][]string{contract.StageReview: {"agent", "docker"}}
	caps := []string{"agent", "docker"}
	var log []string
	var changed error
	var out strings.Builder
	q := &queueSet{caps: caps, stages: stages, project: "p", runs: &waiting, profile: workflows.WorkerQueues("p", caps, stages, false), added: map[string]func(){},
		start: func(q string) (func(), error) {
			log = append(log, "start "+q)
			return func() { log = append(log, "stop "+q) }, nil
		},
		shared: func(context.Context) bool { return true }, outdated: func() error { return changed }, stdout: &out, stderr: &out}
	start := []string{"start project/p/cap:agent", "start cap:agent"}
	stop := []string{"stop cap:agent", "stop project/p/cap:agent"}
	for _, step := range []struct {
		name    string
		waiting waitingSets
		changed error
		want    []string // what the first of two polls does; the second does nothing
	}{
		{"a run waits", waitingSets{{"agent"}}, nil, start},
		{"the profile changed", waitingSets{{"agent"}}, errors.New("the stages changed"), stop},
		{"the profile is the worker's again", waitingSets{{"agent"}}, nil, start},
		{"no run waits", nil, nil, stop},
	} {
		waiting, changed, log = step.waiting, step.changed, nil
		q.poll(context.Background())
		q.poll(context.Background())
		if !slices.Equal(log, step.want) {
			t.Errorf("%s: %v, want %v", step.name, log, step.want)
		}
	}
}
