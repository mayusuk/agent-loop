package workflows

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/mock"
	enumspb "go.temporal.io/api/enums/v1"
	historypb "go.temporal.io/api/history/v1"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/mocks"
	"go.temporal.io/sdk/worker"
	"go.temporal.io/sdk/workflow"
)

func loadHistory(t *testing.T, name string) *historypb.History {
	t.Helper()
	f, err := os.Open(filepath.Join("testdata", "histories", name))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	h, err := client.HistoryFromJSON(f, client.HistoryJSONOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// TestFR12AC5_ReplayCheckPassesARecordedHistory: a history this build's
// code recorded replays, also when it stops part way, as a running
// workflow's does (TECHNICAL-SPEC §6.3 "Upgrades").
func TestFR12AC5_ReplayCheckPassesARecordedHistory(t *testing.T) {
	h := loadHistory(t, "item_claim_to_merge.json")
	if err := ReplayCheck(h, workflow.Execution{ID: "item/p/42"}); err != nil {
		t.Fatalf("full history: %v", err)
	}
	h.Events = h.Events[:cutAtTask(t, h, 4)]
	if err := ReplayCheck(h, workflow.Execution{ID: "item/p/42"}); err != nil {
		t.Fatalf("history cut at its fourth workflow task: %v", err)
	}
}

// cutAtTask is the length of h up to and including its n-th scheduled
// workflow task, where a running workflow's history can end.
func cutAtTask(t *testing.T, h *historypb.History, n int) int {
	t.Helper()
	for i, e := range h.Events {
		if e.GetEventType() == enumspb.EVENT_TYPE_WORKFLOW_TASK_SCHEDULED {
			if n--; n == 0 {
				return i + 1
			}
		}
	}
	t.Fatalf("history has fewer workflow tasks")
	return 0
}

// TestFR12AC5_ReplayCheckNamesTheDivergingEvent: a history this code
// can't take over fails the check with a ReplayError naming the history
// event and the replay command it met (work plan #530 D3). Another replay
// error is named by its first line.
func TestFR12AC5_ReplayCheckNamesTheDivergingEvent(t *testing.T) {
	h := loadHistory(t, "item_claim_to_merge.json")
	h.Events = h.Events[:40]
	at := h.Events[10].GetActivityTaskScheduledEventAttributes()
	if at == nil {
		t.Fatalf("event 11 is %v, want an activity scheduled", h.Events[10].GetEventType())
	}
	at.ActivityType.Name = "Renamed"
	err := ReplayCheck(h, workflow.Execution{ID: "item/p/42"})
	var re *ReplayError
	if !errors.As(err, &re) {
		t.Fatalf("err %v (%T), want a *ReplayError", err, err)
	}
	want := "history event ActivityTaskScheduled (activity Renamed), replay command ScheduleActivityTask (activity RecordDecision)"
	if re.Event != want {
		t.Fatalf("event %q, want %q", re.Event, want)
	}
	if !strings.Contains(re.Error(), want) {
		t.Fatalf("error %q doesn't name the event", re.Error())
	}

	h = loadHistory(t, "item_claim_to_merge.json")
	h.Events[0].GetWorkflowExecutionStartedEventAttributes().WorkflowType.Name = "NoSuchWorkflow"
	err = ReplayCheck(h, workflow.Execution{ID: "item/p/42"})
	if !errors.As(err, &re) || re.Event == "" || strings.Contains(re.Event, "\n") {
		t.Fatalf("unknown type: err %v, want a ReplayError with a one-line event", err)
	}
}

// TestFR12AC5_ReplayCheckUsesThisBuildsRegistrations: the replayer has
// every workflow the server's worker registers, so mint and plan histories
// replay as items do.
func TestFR12AC5_ReplayCheckUsesThisBuildsRegistrations(t *testing.T) {
	for _, name := range []string{"mint_run_id_per_execution.json", "plan_fix_to_done.json"} {
		if err := ReplayCheck(loadHistory(t, name), workflow.Execution{ID: "x"}); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	var _ worker.WorkflowRegistry = worker.NewWorkflowReplayer()
}

// TestFR12AC5_FetchHistoryReadsTheWholeRun: FetchHistory reads every event
// of the named run, and returns an iterator error.
func TestFR12AC5_FetchHistoryReadsTheWholeRun(t *testing.T) {
	h := loadHistory(t, "item_claim_to_merge.json")
	it := &mocks.HistoryEventIterator{}
	for _, e := range h.Events {
		it.On("HasNext").Return(true).Once()
		it.On("Next").Return(e, nil).Once()
	}
	it.On("HasNext").Return(false).Once()
	c := &mocks.Client{}
	c.On("GetWorkflowHistory", mock.Anything, "item/p/42", "run1", false, enumspb.HISTORY_EVENT_FILTER_TYPE_ALL_EVENT).Return(it).Once()
	got, err := FetchHistory(context.Background(), c, "item/p/42", "run1")
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Events) != len(h.Events) {
		t.Fatalf("%d events, want %d", len(got.Events), len(h.Events))
	}
	bad := &mocks.HistoryEventIterator{}
	bad.On("HasNext").Return(true).Once()
	bad.On("Next").Return(nil, errors.New("unavailable")).Once()
	c = &mocks.Client{}
	c.On("GetWorkflowHistory", mock.Anything, "item/p/42", "run1", false, enumspb.HISTORY_EVENT_FILTER_TYPE_ALL_EVENT).Return(bad).Once()
	if _, err := FetchHistory(context.Background(), c, "item/p/42", "run1"); err == nil || !strings.Contains(err.Error(), "unavailable") {
		t.Fatalf("err %v, want the iterator's", err)
	}
}

// TestFR12AC5_MoveToBuildSetsAPinnedOverride: the move is a pinned
// versioning override of that run to the build in deployment agent-loop
// (TECHNICAL-SPEC §6.3).
func TestFR12AC5_MoveToBuildSetsAPinnedOverride(t *testing.T) {
	c := &mocks.Client{}
	c.On("UpdateWorkflowExecutionOptions", mock.Anything, mock.MatchedBy(func(r client.UpdateWorkflowExecutionOptionsRequest) bool {
		o, ok := r.WorkflowExecutionOptionsChanges.VersioningOverride.Value.(*client.PinnedVersioningOverride)
		return r.WorkflowId == "item/p/42" && r.RunId == "run1" && ok &&
			o.Version == worker.WorkerDeploymentVersion{DeploymentName: DeploymentName, BuildID: "0.5.0"}
	})).Return(client.WorkflowExecutionOptions{}, nil).Once()
	if err := MoveToBuild(context.Background(), c, "item/p/42", "run1", "0.5.0"); err != nil {
		t.Fatal(err)
	}
	c.AssertExpectations(t)
	c = &mocks.Client{}
	c.On("UpdateWorkflowExecutionOptions", mock.Anything, mock.Anything).Return(client.WorkflowExecutionOptions{}, errors.New("denied")).Once()
	if err := MoveToBuild(context.Background(), c, "item/p/42", "run1", "0.5.0"); err == nil {
		t.Fatal("want the override's error")
	}
}

// TestFR12AC5_ReplayCheckNamesAnEventGivenByID: an SDK error that names
// the diverging event only by its ID or position is named by the event's
// type and activity from the history (work plan #531 D10).
func TestFR12AC5_ReplayCheckNamesAnEventGivenByID(t *testing.T) {
	h := loadHistory(t, "item_claim_to_merge.json")
	var id int64
	for _, e := range h.Events {
		if e.GetActivityTaskScheduledEventAttributes() != nil {
			id = e.GetEventId()
			break
		}
	}
	for _, msg := range []string{
		fmt.Sprintf("[TMPRL1100] lookup failed for scheduledEventID to activityID: scheduleEventID: %d, activityID: %d", id, id),
		fmt.Sprintf("[TMPRL1100] During replay, a matching Signal command was expected in history event position %d. However, the replayed code did not produce that.", id),
	} {
		want := fmt.Sprintf("history event ActivityTaskScheduled (activity LoadItem), event %d, which the replay doesn't produce", id)
		if ev := divergedEventIn(h, msg); ev != want {
			t.Errorf("%q: event %q, want %q", msg, ev, want)
		}
	}
	if ev := divergedEventIn(h, "something else\nmore"); ev != "something else" {
		t.Errorf("other error: event %q, want its first line", ev)
	}
}

// missingGateCheck is a 0.4.0 item history whose gates-before-review marker
// says the old version, though it scheduled the gate check.
func missingGateCheck(t *testing.T) *historypb.History {
	t.Helper()
	h := loadHistory(t, filepath.Join("0.4.0", "item_checking.json"))
	found := false
	for _, e := range h.Events {
		d := e.GetMarkerRecordedEventAttributes().GetDetails()
		if id := d["change-id"]; id != nil && string(id.GetPayloads()[0].GetData()) == `"`+gatesBeforeReviewVersion+`"` {
			d["version"].GetPayloads()[0].Data = []byte("-1")
			found = true
		}
	}
	if !found {
		t.Fatal("no gates-before-review marker in the history")
	}
	return h
}

// TestFR12AC5_ReplayCheckRefusesAHistoryMissingAGuardedActivity: a 0.4.0
// item history whose gates-before-review version marker says the old
// version makes this code skip the gate check the history scheduled, as a
// change that loses its guard does. The SDK's replayer meets the scheduled
// activity it has no command for (a workflow panic it reports as an
// error). ReplayCheck, as server start's move calls it, returns a
// *ReplayError naming the event (work plan #531 D10, review R5).
func TestFR12AC5_ReplayCheckRefusesAHistoryMissingAGuardedActivity(t *testing.T) {
	h := missingGateCheck(t)
	err := ReplayCheck(h, workflow.Execution{ID: "item/p/3"})
	var re *ReplayError
	if !errors.As(err, &re) {
		t.Fatalf("err %v (%T), want a *ReplayError", err, err)
	}
	if !strings.Contains(re.Err.Error(), "lookup failed for scheduledEventID") {
		t.Fatalf("err %v, want the replayer's lookup failure", re.Err)
	}
	if want := "history event ActivityTaskScheduled (activity CheckGates), event "; !strings.HasPrefix(re.Event, want) {
		t.Fatalf("event %q, want %q...", re.Event, want)
	}
}
