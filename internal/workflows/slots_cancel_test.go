package workflows

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/mock"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/workflow"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/internal/core"
)

// FR-16 AC2, TECHNICAL-SPEC §6.3: an item's stage that is stopped gives its
// agent-run slot back, whether its activity was running or it was still
// waiting for a slot; the stage asked with Slots set.
func TestFR16AC2_StoppedStageReleasesItsSlot(t *testing.T) {
	for name, reply := range map[string]core.Admission{"running": core.AdmitGranted, "waiting": AdmitWaitSlot} {
		t.Run(name, func(t *testing.T) {
			w := newWF(t)
			const id = "item/p/x"
			w.env.SetStartWorkflowOptions(client.StartWorkflowOptions{ID: id})
			stage := func(ctx workflow.Context) error {
				iw := &itemWF{ctx: ctx, results: workflow.NewChannel(ctx), waiting: map[string]workflow.Channel{},
					in: ItemInput{WorkflowID: id, Item: "x", Claim: 1, Settings: ItemSettings{Project: "p", PollInterval: time.Minute}}}
				admissions := workflow.GetSignalChannel(ctx, SignalAdmission)
				workflow.Go(ctx, func(ctx workflow.Context) {
					for {
						var r AdmissionReply
						admissions.Receive(ctx, &r)
						if c := iw.waiting[r.RunID]; c != nil {
							c.SendAsync(r)
						}
					}
				})
				tctx, cancel := workflow.WithCancel(ctx)
				done := false
				workflow.Go(tctx, func(ctx workflow.Context) {
					iw.runStage(ctx, core.RunStage{RunID: "r1", Stage: contract.StageImplement, Attempt: 1}, nil, true)
					done = true
				})
				workflow.GetSignalChannel(ctx, "stop").Receive(ctx, nil)
				cancel()
				return workflow.Await(ctx, func() bool { return done })
			}
			w.env.RegisterWorkflowWithOptions(stage, workflow.RegisterOptions{Name: "stage"})
			var mu sync.Mutex
			var asked []AdmitRequest
			var released []SlotReleased
			w.env.OnSignalExternalWorkflow(mock.Anything, ProjectID("p"), "", SignalAdmit, mock.Anything).Return(
				func(_, _, _, _ string, arg any) error {
					r := arg.(AdmitRequest)
					mu.Lock()
					asked = append(asked, r)
					mu.Unlock()
					w.env.SignalWorkflow(SignalAdmission, AdmissionReply{RunID: r.RunID, Admission: reply})
					if reply == AdmitWaitSlot {
						w.env.SignalWorkflow("stop", nil)
					}
					return nil
				})
			w.env.OnSignalExternalWorkflow(mock.Anything, ProjectID("p"), "", SignalSlotReleased, mock.Anything).Return(
				func(_, _, _, _ string, arg any) error {
					mu.Lock()
					defer mu.Unlock()
					released = append(released, arg.(SlotReleased))
					return nil
				})
			over := make(chan struct{})
			defer close(over)
			w.env.OnActivity("RunStage", mock.Anything, mock.Anything).Return(func(ctx context.Context, _ StageRequest) (StageReport, error) {
				w.env.SignalWorkflow("stop", nil)
				// The test environment doesn't cancel a mock's context, so the
				// run goes on until the workflow has ended.
				select {
				case <-ctx.Done():
				case <-over:
				}
				return StageReport{}, ctx.Err()
			})
			w.env.ExecuteWorkflow("stage")
			if err := w.env.GetWorkflowError(); err != nil {
				t.Fatal(err)
			}
			mu.Lock()
			defer mu.Unlock()
			if len(asked) != 1 || !asked[0].Slots || !asked[0].Agent {
				t.Fatalf("admission requests %+v, want one agent request with slots", asked)
			}
			if want := []SlotReleased{{WorkflowID: id, RunID: "r1"}}; !slices.Equal(released, want) {
				t.Fatalf("released %+v, want %+v", released, want)
			}
		})
	}
}
