package workflows

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	enumspb "go.temporal.io/api/enums/v1"
	historypb "go.temporal.io/api/history/v1"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/worker"
	"go.temporal.io/sdk/workflow"
)

// ReplayError is a history this build's workflow code can't take over
// (TECHNICAL-SPEC §6.3 "Upgrades").
type ReplayError struct {
	// Event is the history event that diverged and the replay command it
	// met, or the replay error's first line (work plan #530 D3).
	Event string
	Err   error
}

func (e *ReplayError) Error() string { return "replay failed: " + e.Event }
func (e *ReplayError) Unwrap() error { return e.Err }

// ReplayCheck replays h, the history of the run exec, against the
// workflows this build registers (RegisterWorkflows), as a worker of this
// build would on its next workflow task. A history of a running workflow
// replays up to its last event. It returns nil when the replay passes, or a
// *ReplayError.
func ReplayCheck(h *historypb.History, exec workflow.Execution) error {
	r := worker.NewWorkflowReplayer()
	RegisterWorkflows(r)
	err := replayRecovering(h, func() error {
		return r.ReplayWorkflowHistoryWithOptions(nil, h, worker.ReplayWorkflowHistoryOptions{OriginalExecution: exec})
	})
	if err == nil {
		return nil
	}
	return &ReplayError{Event: divergedEventIn(h, err.Error()), Err: err}
}

// replayRecovering runs replay, and turns a panic of the SDK's replayer
// (some divergences, such as a scheduled activity the code doesn't
// schedule, panic rather than fail) into its error, so a history that
// can't be taken over is a refused move, not a crashed server start (work
// plan #531 D10).
func replayRecovering(h *historypb.History, replay func() error) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("replay panicked: %v", r)
		}
	}()
	return replay()
}

var scheduledIDRe = regexp.MustCompile(`(?:scheduleEventID: |history event position )(\d+)`)

// divergedEventIn is divergedEvent, naming an event the error gives only
// by its ID (a scheduled event, or a position) by its type (and activity)
// from h.
func divergedEventIn(h *historypb.History, msg string) string {
	ev := divergedEvent(msg)
	if strings.HasPrefix(ev, "history event") || strings.HasPrefix(ev, "replay command") {
		return ev
	}
	if m := scheduledIDRe.FindStringSubmatch(msg); m != nil {
		for _, e := range h.GetEvents() {
			if fmt.Sprint(e.GetEventId()) == m[1] {
				name := ""
				if a := e.GetActivityTaskScheduledEventAttributes(); a != nil {
					name = " (activity " + a.GetActivityType().GetName() + ")"
				}
				return fmt.Sprintf("history event %s%s, event %s, which the replay doesn't produce", e.GetEventType(), name, m[1])
			}
		}
	}
	return ev
}

var (
	mismatchRe = regexp.MustCompile(`history event is (\w+): (.*?), replay command is (\w+): (.*)`)
	extraRe    = regexp.MustCompile(`extra replay command for (\w+)(.*)`)
	missingRe  = regexp.MustCompile(`missing replay command for (\w+)(.*)`)
	eventRe    = regexp.MustCompile(`history event is (\w+)`)
	activityRe = regexp.MustCompile(`ActivityType:\(Name:([^)]*)\)`)
)

// divergedEvent names the event in the SDK's replay error: the history
// event's type and the replay command's, each with its activity type when
// it has one, or the error's first line.
func divergedEvent(msg string) string {
	if m := mismatchRe.FindStringSubmatch(msg); m != nil {
		return fmt.Sprintf("history event %s%s, replay command %s%s", m[1], activityOf(m[2]), m[3], activityOf(m[4]))
	}
	if m := extraRe.FindStringSubmatch(msg); m != nil {
		return fmt.Sprintf("replay command %s%s with no history event", m[1], activityOf(m[2]))
	}
	if m := missingRe.FindStringSubmatch(msg); m != nil {
		return fmt.Sprintf("history event %s%s with no replay command", m[1], activityOf(m[2]))
	}
	if m := eventRe.FindStringSubmatch(msg); m != nil {
		return "history event " + m[1]
	}
	first, _, _ := strings.Cut(msg, "\n")
	return first
}

func activityOf(attrs string) string {
	if m := activityRe.FindStringSubmatch(attrs); m != nil {
		return " (activity " + m[1] + ")"
	}
	return ""
}

// FetchHistory reads every event of a workflow run.
func FetchHistory(ctx context.Context, c client.Client, id, run string) (*historypb.History, error) {
	it := c.GetWorkflowHistory(ctx, id, run, false, enumspb.HISTORY_EVENT_FILTER_TYPE_ALL_EVENT)
	h := &historypb.History{}
	for it.HasNext() {
		e, err := it.Next()
		if err != nil {
			return nil, fmt.Errorf("reading the history of %s: %w", id, err)
		}
		h.Events = append(h.Events, e)
	}
	return h, nil
}

// MoveToBuild pins a workflow run to build in the agent-loop worker
// deployment with a versioning override, so workers of that build take its
// next workflow task (TECHNICAL-SPEC §6.3 "Upgrades").
func MoveToBuild(ctx context.Context, c client.Client, id, run, build string) error {
	_, err := c.UpdateWorkflowExecutionOptions(ctx, client.UpdateWorkflowExecutionOptionsRequest{
		WorkflowId: id,
		RunId:      run,
		WorkflowExecutionOptionsChanges: client.WorkflowExecutionOptionsChanges{
			VersioningOverride: &client.VersioningOverrideChange{Value: &client.PinnedVersioningOverride{
				Version: worker.WorkerDeploymentVersion{DeploymentName: DeploymentName, BuildID: build},
			}},
		},
	})
	if err != nil {
		return fmt.Errorf("moving %s to build %s: %w", id, build, err)
	}
	return nil
}
