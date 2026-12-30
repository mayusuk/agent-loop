package workflows

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/mock"
	"go.temporal.io/sdk/activity"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/internal/ports"
)

// TECHNICAL-SPEC §6.3, §6.4: a run that was handed back keeps its slot while
// it is queued again, and gives it back when no worker takes the record of its
// new set, or the run on the Docker queue, in time.
func TestFR15AC2_AHandedBackRunThatNoWorkerTakesGivesItsSlotBack(t *testing.T) {
	for _, name := range []string{"RunHandedBack", "RunStage"} {
		t.Run(name, func(t *testing.T) {
			w, item := oneItem(t)
			sc := w.a.Stages[contract.StageImplement]
			sc.Runner, sc.Image = "docker", "ghcr.io/o/r-agent:1"
			w.a.Stages[contract.StageImplement] = sc
			h := &hosts{linux: w.a, mac: withoutDocker(w.a, "mac")}
			skip := map[string]int{name: 1}
			var waits, stages []string
			w.env.OnActivity("RunStage", mock.Anything, mock.Anything).Return(func(ctx context.Context, req StageRequest) (StageReport, error) {
				q, on := activity.GetInfo(ctx).TaskQueue, h.mac
				if strings.Contains(q, dockerCap) {
					if on = h.linux; skip["RunStage"] > 0 {
						skip["RunStage"]--
						return StageReport{}, untakenErr()
					}
				}
				stages = append(stages, req.Run.RunID)
				return on.RunStage(ctx, req)
			})
			w.env.OnActivity("RunHandedBack", mock.Anything, mock.Anything).Return(func(ctx context.Context, c RunCaps) error {
				if skip["RunHandedBack"] > 0 {
					skip["RunHandedBack"]--
					return untakenErr()
				}
				return w.a.RunHandedBack(ctx, c)
			})
			w.env.OnActivity("WaitForHost", mock.Anything).After(20 * time.Minute).Return(func(ctx context.Context) error {
				if w.slotsHeld() != 0 {
					t.Error("the run holds a slot while it waits for a host")
				}
				waits = append(waits, activity.GetInfo(ctx).TaskQueue)
				return nil
			})
			st := w.runProject()
			if w.itemState(item).CloseReason != ports.CloseCompleted {
				t.Fatal("the item didn't merge")
			}
			want := map[string]string{"RunHandedBack": "project/p/core", "RunStage": "project/p/cap:agent+docker"}[name]
			if !slices.Equal(waits, []string{want}) || stages[0] != stages[1] {
				t.Errorf("waited on %v, want %s; runs %v, want the same run twice", waits, want, stages)
			}
			if st.Daily.Runs != 2 || w.dep.requests != 3 {
				t.Errorf("units %d, slot requests %d; want 2 and 3", st.Daily.Runs, w.dep.requests)
			}
			noSlotLeak(t, st)
			w.dep.idle(t)
		})
	}
}
