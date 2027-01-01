package workflows

import (
	"bytes"
	"context"
	stdlog "log"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/mock"
	historypb "go.temporal.io/api/history/v1"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/log"
	"go.temporal.io/sdk/mocks"
)

// captureLogs makes slog's default logger write to the buffer it returns,
// every level included, until the test ends. SetDefault also points the log
// package at the buffer, and setting the old default again doesn't undo that.
func captureLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var logs bytes.Buffer
	old, out, flags := slog.Default(), stdlog.Writer(), stdlog.Flags()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() {
		slog.SetDefault(old)
		stdlog.SetOutput(out)
		stdlog.SetFlags(flags)
	})
	return &logs
}

// processStdout is what f writes to the process's own stdout, where the
// Temporal SDK's default logger writes.
func processStdout(t *testing.T, f func()) string {
	t.Helper()
	file, err := os.Create(filepath.Join(t.TempDir(), "stdout"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	old := os.Stdout
	os.Stdout = file
	defer func() { os.Stdout = old }()
	f()
	b, err := os.ReadFile(file.Name())
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// oneListed is the Temporal mover with a fixed list.
type oneListed struct {
	TemporalMover
	w PinnedWorkflow
}

func (o oneListed) ListPinned(context.Context) ([]PinnedWorkflow, []PinnedFailure, error) {
	return []PinnedWorkflow{o.w}, nil, nil
}

// renamedActivity is a recorded history whose activity scheduled at event id
// has another name, so this code doesn't replay it.
func renamedActivity(t *testing.T, name string, id int64) []*historypb.HistoryEvent {
	t.Helper()
	h := loadHistory(t, name)
	at := h.Events[id-1].GetActivityTaskScheduledEventAttributes()
	if at == nil {
		t.Fatalf("event %d of %s is %v, want an activity scheduled", id, name, h.Events[id-1].GetEventType())
	}
	at.ActivityType.Name = "Renamed"
	return h.Events
}

// TestFR12AC5_AMovePrintsOnlyItsOwnMessage (#720): server start's message
// about an item, mint or plan is all that reaches the terminal, whether it
// moves or its history doesn't replay. The Temporal SDK's report of a failed
// replay, with its stack trace, is a debug message in agent-loop's log.
func TestFR12AC5_AMovePrintsOnlyItsOwnMessage(t *testing.T) {
	whole := loadHistory(t, "item_claim_to_merge.json")
	for _, c := range []struct {
		name   string
		id     string
		typ    string
		events []*historypb.HistoryEvent
		out    string
		logged []string // at debug level
	}{
		{"another command", "item/p/42", "ItemWorkflow", renamedActivity(t, "item_claim_to_merge.json", 11),
			"can't move item/p/42 from build 0.4.0 to 0.5.0: its history doesn't replay on 0.5.0: history event ActivityTaskScheduled (activity Renamed), replay command ScheduleActivityTask (activity RecordDecision). ",
			[]string{"Workflow panic", "item/p/42", "nondeterministic workflow"}},
		{"an event with no command", "item/p/42", "ItemWorkflow", missingGateCheck(t).Events,
			"can't move item/p/42 from build 0.4.0 to 0.5.0: its history doesn't replay on 0.5.0: history event ActivityTaskScheduled (activity CheckGates), event 64, which the replay doesn't produce. ",
			[]string{"Workflow panic", "item/p/42", "lookup failed for scheduledEventID", "StackTrace", "ReplayCheck"}},
		{"a mint", "mint/p", "MintWorkflow", renamedActivity(t, "mint_run_id_per_execution.json", 5),
			"can't move mint/p from build 0.4.0 to 0.5.0: its history doesn't replay on 0.5.0: history event ActivityTaskScheduled (activity RunStarted), event 30, which the replay doesn't produce. To end the mint, ",
			[]string{"Workflow panic", "mint/p", "lookup failed for scheduledEventID", "StackTrace"}},
		{"a plan", "plan/p/003-auth", "MaterialiseWorkflow", renamedActivity(t, "plan_fix_to_done.json", 12),
			"can't move plan/p/003-auth from build 0.4.0 to 0.5.0: its history doesn't replay on 0.5.0: history event ActivityTaskScheduled (activity Renamed), replay command ScheduleActivityTask (activity PlanTasks). To continue the plan ",
			[]string{"Workflow panic", "plan/p/003-auth", "nondeterministic workflow"}},
		{"replays", "item/p/42", "ItemWorkflow", whole.Events[:cutAtTask(t, whole, 4)], "moved item/p/42 from 0.4.0 to 0.5.0\n", nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			logs := captureLogs(t)
			tc := &mocks.Client{}
			w := pinnedOn(c.id, c.typ, "0.4.0")
			last := c.events[len(c.events)-1].GetEventId()
			tc.On("GetWorkflowHistory", mock.Anything, w.WorkflowID, w.RunID, false, mock.Anything).Return(iterator(c.events)).Once()
			tc.On("UpdateWorkflowExecutionOptions", mock.Anything, mock.Anything).Return(client.WorkflowExecutionOptions{}, nil).Maybe()
			tc.On("GetWorkflowHistory", mock.Anything, w.WorkflowID, w.RunID, false, mock.Anything).
				Return(iterator(append(append([]*historypb.HistoryEvent{}, c.events...), optionsUpdated(last+1)))).Maybe()
			var out, errOut bytes.Buffer
			printed := processStdout(t, func() {
				if err := MovePinned(context.Background(), oneListed{TemporalMover{Client: tc}, w}, openMoveDB(t), &recordingNotifier{}, "0.5.0",
					func() time.Time { return moveNow }, &out, &errOut); err != nil {
					t.Error(err)
				}
			})
			if printed != "" {
				t.Errorf("the replay check printed on the process's stdout:\n%s", printed)
			}
			if got := out.String(); !strings.HasPrefix(got, c.out) || strings.Count(got, "\n") != 1 || errOut.Len() != 0 {
				t.Errorf("stdout %q, want one line starting with %q; stderr %q, want none", got, c.out, errOut.String())
			}
			for _, line := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
				if line != "" && !strings.Contains(line, "level=DEBUG") {
					t.Errorf("logged above debug level: %s", line)
				}
			}
			for _, want := range c.logged {
				if !strings.Contains(logs.String(), want) {
					t.Errorf("the log doesn't have %q:\n%s", want, logs)
				}
			}
		})
	}
}

// TestFR12AC5_AReplayChecksOtherErrorsAreLogged (#720): of what the SDK logs
// during a replay check, only the failed replay and info messages are
// lowered to debug. Warnings and other errors keep their level, also from a
// logger that the SDK added fields to.
func TestFR12AC5_AReplayChecksOtherErrorsAreLogged(t *testing.T) {
	for _, c := range []struct {
		name string
		log  func(l log.Logger)
		want string
	}{
		{"a failed replay", func(l log.Logger) { l.Error("Workflow panic", "k", "v") }, "level=DEBUG"},
		{"another error", func(l log.Logger) { l.Error("unknown event type", "k", "v") }, "level=ERROR"},
		{"a warning", func(l log.Logger) { l.Warn("Workflow has unhandled signals", "k", "v") }, "level=WARN"},
		{"info", func(l log.Logger) { l.Info("Use default one.", "k", "v") }, "level=DEBUG"},
		{"debug", func(l log.Logger) { l.Debug("Cached state staled", "k", "v") }, "level=DEBUG"},
	} {
		t.Run(c.name, func(t *testing.T) {
			logs := captureLogs(t)
			c.log(newReplayLogger())
			c.log(log.With(newReplayLogger(), "WorkflowID", "item/p/42"))
			lines := strings.Split(strings.TrimSpace(logs.String()), "\n")
			if len(lines) != 2 || !strings.Contains(lines[1], "WorkflowID=item/p/42") {
				t.Fatalf("logged %q, want two lines, the second with the workflow", lines)
			}
			for _, line := range lines {
				if !strings.Contains(line, c.want) || !strings.Contains(line, "k=v") {
					t.Errorf("logged %q, want %s and the fields", line, c.want)
				}
			}
		})
	}
}
