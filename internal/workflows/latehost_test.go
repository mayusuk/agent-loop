package workflows

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"go.temporal.io/sdk/log"
	"go.temporal.io/sdk/testsuite"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/internal/adapters/fake"
	"github.com/mayusuk/agent-loop/internal/core"
	"github.com/mayusuk/agent-loop/internal/ports"
)

// lateHost is an address run whose tree is at a pushed commit that the code
// host doesn't show for the first n checks. shown is the head it shows.
func lateHost(t *testing.T, n int) (h *harness, req StageRequest, tip, shown string) {
	h = newHarness(t)
	ch := h.implemented(h.item())
	pushed := h.pushFiles(fake.Owner, ch.Branch, map[string]string{"x": "y"})
	h.a.Host = &trustHost{CodeHost: h.a.Host, reps: append(slices.Repeat([]ports.TrustReport{{Head: ch.Head}}, n), ports.TrustReport{Head: pushed})}
	h.a.RetryDelay = time.Millisecond
	return h, h.req("1", core.RunStage{RunID: "r", Attempt: 1, Stage: contract.StageAddress, Change: string(ch.Ref), Head: string(ch.Head),
		Trust: &core.TrustCheck{}, Address: &core.AddressSpec{Mode: contract.ModeFindings}}), string(pushed), string(ch.Head)
}

// TestFR13AC5_ALateCodeHostIsLoggedOnce: the first late check logs a warning
// that names the change and both commits, and the run's log says it too.
func TestFR13AC5_ALateCodeHostIsLoggedOnce(t *testing.T) {
	for _, late := range []int{0, 4} {
		h, req, tip, shown := lateHost(t, late)
		h.next = func(_ *harness, in contract.Input, _ string) string {
			return resultJSON(in, "failed", map[string]any{"reason": "no"})
		}
		var logs bytes.Buffer
		var s testsuite.WorkflowTestSuite
		s.SetLogger(log.NewStructuredLogger(slog.New(slog.NewTextHandler(&logs, nil))))
		env := s.NewTestActivityEnvironment()
		env.RegisterActivity(h.a.RunStage)
		v, err := env.ExecuteActivity(h.a.RunStage, req)
		if err != nil {
			t.Fatal(err)
		}
		var rep StageReport
		if err := v.Get(&rep); err != nil {
			t.Fatal(err)
		}
		runLog, err := os.ReadFile(rep.LogPath)
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		const line = "the code host is late"
		want := min(late, 1)
		if a, b := strings.Count(logs.String(), line), strings.Count(string(runLog), line); a != want || b != want {
			t.Errorf("%d late checks: %d warnings and %d lines in the run's log, want %d:\n%s\n%s", late, a, b, want, logs.String(), runLog)
		}
		if late == 0 {
			continue
		}
		for _, w := range []string{"level=WARN", "change=" + req.Run.Change, "commit=" + tip, "shown=" + shown} {
			if !strings.Contains(logs.String(), w) {
				t.Errorf("the warning lacks %q:\n%s", w, logs.String())
			}
		}
		if !strings.Contains(string(runLog), tip) || !strings.Contains(string(runLog), shown) {
			t.Errorf("the run's log lacks a commit:\n%s", runLog)
		}
	}
}

// TestFR10AC1_AWaitToTheTimeLimitSaysWhy: the report of a wait that reaches
// the time limit names the commits and the run's log. It comes before the
// activity's own deadline, which on a worker is a little before the run's and
// would end the activity with no report.
func TestFR10AC1_AWaitToTheTimeLimitSaysWhy(t *testing.T) {
	h, req, tip, shown := lateHost(t, 1<<12)
	const limit = time.Second
	sc := h.a.Stages[contract.StageAddress]
	sc.TimeLimit = limit
	h.a.Stages[contract.StageAddress] = sc
	h.next = refuseToReview
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	rep, err := h.a.RunStage(ctx, req)
	if err != nil || rep.TimedOut == nil {
		t.Fatalf("report = %+v, err = %v; want the time limit", rep, err)
	}
	if l := rep.TimedOut.LateHost; l == nil || l.Commit != tip || l.Shown != shown {
		t.Errorf("late host = %+v, want %s and %s", l, tip, shown)
	}
	if b, err := os.ReadFile(rep.LogPath); err != nil || !strings.Contains(string(b), tip) {
		t.Errorf("run log %q, err %v", b, err)
	}
}

// TestFR10AC1_ALateHostEscalationSaysWhatToDo: the comment says that no
// handler ran, and that a longer limit doesn't help.
func TestFR10AC1_ALateHostEscalationSaysWhatToDo(t *testing.T) {
	act := core.PostStatus{Event: contract.EventEscalate, Reason: core.ReasonTimeLimit, Stage: contract.StageAddress, LateHost: &core.LateHost{Commit: "c2", Shown: "c1"}}
	got := (&Activities{}).statusText("42", act)
	for _, want := range []string{"time limit", "No handler ran", "code host", "c2", "c1", "`agent-loop log 42`", "longer time limit doesn't help", "remove `needs-owner`"} {
		if !strings.Contains(got, want) {
			t.Errorf("text lacks %q:\n%s", want, got)
		}
	}
	act.LateHost = nil
	if got := (&Activities{}).statusText("42", act); strings.Contains(got, "code host") {
		t.Errorf("a plain time limit names the code host:\n%s", got)
	}
}
