package api

import (
	"context"
	"errors"
	"testing"

	enumspb "go.temporal.io/api/enums/v1"
	historypb "go.temporal.io/api/history/v1"
	"go.temporal.io/sdk/client"
)

// closeEvents is a Temporal client whose runs have one close event each.
type closeEvents struct {
	client.Client
	t      *testing.T
	events []*historypb.HistoryEvent
	err    error
}

func (c *closeEvents) GetWorkflowHistory(_ context.Context, id, run string, longPoll bool, f enumspb.HistoryEventFilterType) client.HistoryEventIterator {
	if id != "item/p/42" || run != "r1" || longPoll || f != enumspb.HISTORY_EVENT_FILTER_TYPE_CLOSE_EVENT {
		c.t.Errorf("asked for %s %s, long poll %v, filter %s", id, run, longPoll, f)
	}
	return c
}

func (c *closeEvents) HasNext() bool { return c.err != nil || len(c.events) > 0 }

func (c *closeEvents) Next() (*historypb.HistoryEvent, error) {
	if c.err != nil {
		return nil, c.err
	}
	e := c.events[0]
	c.events = c.events[1:]
	return e, nil
}

// TestFR12AC5_TerminationReasonIsTheCloseEvents (#717): who terminated a run
// is read from its close event. One that ended in another way has no reason.
func TestFR12AC5_TerminationReasonIsTheCloseEvents(t *testing.T) {
	terminated := &historypb.HistoryEvent{Attributes: &historypb.HistoryEvent_WorkflowExecutionTerminatedEventAttributes{
		WorkflowExecutionTerminatedEventAttributes: &historypb.WorkflowExecutionTerminatedEventAttributes{Reason: endReason}}}
	completed := &historypb.HistoryEvent{Attributes: &historypb.HistoryEvent_WorkflowExecutionCompletedEventAttributes{
		WorkflowExecutionCompletedEventAttributes: &historypb.WorkflowExecutionCompletedEventAttributes{}}}
	for _, tc := range []struct {
		event *historypb.HistoryEvent
		want  string
	}{{terminated, "agent-loop restart"}, {completed, ""}} {
		c := &closeEvents{t: t, events: []*historypb.HistoryEvent{tc.event}}
		if got, err := (TemporalWorkflows{Client: c}).TerminationReason(context.Background(), "item/p/42", "r1"); err != nil || got != tc.want {
			t.Errorf("reason %q, %v, want %q", got, err, tc.want)
		}
	}
	gone := errors.New("gone")
	if _, err := (TemporalWorkflows{Client: &closeEvents{t: t, err: gone}}).TerminationReason(context.Background(), "item/p/42", "r1"); !errors.Is(err, gone) {
		t.Errorf("error %v, want %v", err, gone)
	}
}
