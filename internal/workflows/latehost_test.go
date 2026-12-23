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

// lateHost is a run whose tree is at a pushed commit that the code host
// doesn't show for the first n checks. shown is the head it shows. It is an
// address run, or with noChange an implement run whose branch has commits and
// no change. what names the change or the branch.
func lateHost(t *testing.T, n int, noChange bool) (h *harness, req StageRequest, what, tip, shown string) {
	h = newHarness(t)
	h.a.RetryDelay = time.Millisecond
	item := h.item()
	run := core.RunStage{RunID: "r", Attempt: 1, Stage: contract.StageImplement, Trust: &core.TrustCheck{}}
	branch := "agent/" + string(item)
	var old ports.Commit
	if what = branch; noChange {
		old = h.pushFiles(fake.Owner, branch, map[string]string{"x": "x"})
	} else {
		ch := h.implemented(item)
		what, old = string(ch.Ref), ch.Head
		run.Stage, run.Change, run.Head, run.Address = contract.StageAddress, what, string(old), &core.AddressSpec{Mode: contract.ModeFindings}
	}
	pushed := h.pushFiles(fake.Owner, branch, map[string]string{"x": "y"})
	h.a.Host = &trustHost{CodeHost: h.a.Host, reps: append(slices.Repeat([]ports.TrustReport{{Head: old}}, n), ports.TrustReport{Head: pushed})}
	return h, h.req(item, run), what, string(pushed), string(old)
}

// TestFR13AC5_ALateCodeHostIsLoggedOnce: the first late check logs a warning
// that names the change, or a branch with none, and both commits, and the run's log says it too.
func TestFR13AC5_ALateCodeHostIsLoggedOnce(t *testing.T) {
	for _, c := range []struct {
		late     int
		noChange bool
	}{{0, false}, {4, false}, {4, true}} {
		late := c.late
		h, req, what, tip, shown := lateHost(t, late, c.noChange)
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
		for _, w := range []string{"level=WARN", "change=" + what, "commit=" + tip, "shown=" + shown} {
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
	for _, noChange := range []bool{false, true} {
		h, req, what, tip, shown := lateHost(t, 1<<12, noChange)
		const limit = time.Second
		sc := h.a.Stages[req.Run.Stage]
		sc.TimeLimit = limit
		h.a.Stages[req.Run.Stage] = sc
		h.next = refuseToReview
		ctx, cancel := context.WithTimeout(context.Background(), limit)
		defer cancel()
		rep, err := h.a.RunStage(ctx, req)
		if err != nil || rep.TimedOut == nil {
			t.Fatalf("%s: report = %+v, err = %v; want the time limit", what, rep, err)
		}
		if l := rep.TimedOut.LateHost; l == nil || l.Commit != tip || l.Shown != shown {
			t.Errorf("%s: late host = %+v, want %s and %s", what, l, tip, shown)
		}
		if b, err := os.ReadFile(rep.LogPath); err != nil || !strings.Contains(string(b), what+" is at "+tip) {
			t.Errorf("%s: run log %q, err %v", what, b, err)
		}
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
