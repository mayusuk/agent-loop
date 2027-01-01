package workflows

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"go.temporal.io/sdk/activity"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/internal/adapters/fake"
	"github.com/mayusuk/agent-loop/internal/core"
	"github.com/mayusuk/agent-loop/internal/ports"
)

// envWF is a project with a container environment on the workflow harness.
// Its stages run locally and its handlers speak contract 1.2. Each check
// answers the next of codes, then 0.
func envWF(t *testing.T, codes ...int) (*wfHarness, ports.ItemRef, *fakeBuilder) {
	w := newWF(t)
	for n, s := range w.a.Stages {
		s.Contract = "1.2"
		w.a.Stages[n] = s
	}
	w.a.Environment = &contract.Environment{Dockerfile: "agent/Dockerfile", Context: "agent", Check: []string{"make", "check"}}
	b := &fakeBuilder{h: w.harness}
	w.a.Environments = b
	w.cfg.Item.Policy = core.Policy{Environment: true, MaxEnvironmentFixes: 2,
		EnvironmentFixStages: []contract.Stage{contract.StageImplement, contract.StageAddress}}
	w.check = func(ctx context.Context, s ports.RunSpec) (ports.RunOutcome, error) {
		w.mu.Lock()
		defer w.mu.Unlock()
		code := 0
		if len(codes) > 0 {
			code, codes = codes[0], codes[1:]
		}
		appendLine(s.LogPath, "output of the check")
		return ports.RunOutcome{ExitCode: code}, nil
	}
	w.a.Host = replyTap{w.a.Host, w.harness}
	item := w.item()
	w.handle(contract.StageImplement, passing("agent/"+string(item)))
	w.handle(contract.StageReview, approving())
	return w, item, b
}

func (w *wfHarness) openChange(item ports.ItemRef) *ports.Change {
	w.t.Helper()
	ch, err := w.f.Host().ChangeForItem(context.Background(), item)
	if err != nil {
		w.t.Fatal(err)
	}
	return ch
}

// closedLater closes the item once the test's escalation stands, so the
// workflows end.
func (w *wfHarness) closedLater(item ports.ItemRef) {
	w.env.RegisterDelayedCallback(func() {
		if err := w.f.CloseItem(fake.Owner, item, ports.CloseNotDone); err != nil {
			w.t.Error(err)
		}
	}, time.Hour)
}

func (w *wfHarness) wantStates(want ...core.State) {
	w.t.Helper()
	if got := w.rec.states(); !slices.Equal(got, want) {
		w.t.Fatalf("states %v, want %v", got, want)
	}
}

// coderPush pushes a commit to the item's branch in a coder run of its own.
func (h *harness) coderPush(item ports.ItemRef) ports.Commit {
	h.t.Helper()
	end, err := h.f.StartCoderRun(item)
	if err != nil {
		h.t.Fatal(err)
	}
	defer end()
	return h.push("agent/" + string(item))
}

func eventsOf(recs []contract.Record, e contract.StatusEvent) (out []contract.Record) {
	for _, r := range recs {
		if r.Event == e {
			out = append(out, r)
		}
	}
	return out
}

func TestFR3AC4_TheChangeOpensOnlyAfterTheEnvironmentCheckPasses(t *testing.T) {
	w, item, b := envWF(t)
	pass := w.check
	w.check = func(ctx context.Context, s ports.RunSpec) (ports.RunOutcome, error) {
		if ch := w.openChange(item); ch != nil {
			t.Errorf("change %s is open during the check", ch.Ref)
		}
		if live := w.sec.live(); len(live) != 0 {
			t.Errorf("%d tokens live during the check", len(live))
		}
		if !s.Check || s.Read != nil || s.Push != nil || len(s.AgentEnv)+len(s.Env) != 0 || s.InputPath != "" || s.Runner != "docker" ||
			s.Image != "agent-loop-env/p:0123" || !slices.Equal(s.Command, []string{"make", "check"}) || s.Dir.Branch != "" || s.Dir.Head != w.head("agent/"+string(item)) {
			t.Errorf("check spec %+v", s)
		}
		return pass(ctx, s)
	}
	w.runProject()
	w.wantStates(core.StateImplementing, core.StateVerifying, core.StateChecking, core.StateInReview, core.StateMerging, core.StateMerged)
	if len(w.checks) != 1 || len(b.asked) != 1 {
		t.Fatalf("%d checks, %d builds", len(w.checks), len(b.asked))
	}
	stages, results := w.rec.stages()
	if !slices.Equal(stages, []contract.Stage{"implement", "environment_check", "review"}) || results[1] != "passed" {
		t.Errorf("runs %v, results %v", stages, results)
	}
	if s := w.rec.starts[1]; !slices.Equal(s.Caps, []string{"agent", "docker"}) || !strings.Contains(s.RunID, ":environment_check:1:") {
		t.Errorf("row %+v", s)
	}
}

func TestFR3AC5_AFailedCheckGoesBackToTheCoder(t *testing.T) {
	w, item, _ := envWF(t, 7)
	var fixes []contract.Input
	var log string
	impl := passing("agent/" + string(item))
	w.handle(contract.StageImplement, func(h *harness, in contract.Input, out string) string {
		if in.EnvironmentCheck != nil {
			fixes = append(fixes, in)
			b, _ := os.ReadFile(filepath.Join(filepath.Dir(h.runs[len(h.runs)-1].InputPath), in.EnvironmentCheck.Log))
			log = string(b)
		}
		return impl(h, in, out)
	})
	w.runProject()
	w.wantStates(core.StateImplementing, core.StateVerifying, core.StateImplementing, core.StateVerifying, core.StateChecking,
		core.StateInReview, core.StateMerging, core.StateMerged)
	if len(fixes) != 1 {
		t.Fatalf("%d fixes", len(fixes))
	}
	in := fixes[0]
	c := in.EnvironmentCheck
	if in.Implement == nil || in.Implement.Mode != contract.ImplementEnvironmentFailed || in.Environment == nil || c.Step != contract.StepCheck ||
		c.ExitCode != 7 || !slices.Equal(c.Command, []string{"make", "check"}) || c.Head != in.Workspace.Head {
		t.Errorf("fix input %+v, check %+v", in, c)
	}
	if log != "output of the check\n" {
		t.Errorf("log %q", log)
	}
	recs := eventsOf(statusRecords(t, w.harness, item), contract.EventEnvironmentFix)
	if len(recs) != 1 || recs[0].Attempt != 1 || !slices.Equal(recs[0].Commits, []string{c.Head}) {
		t.Errorf("records %+v", recs)
	}
}

func TestFR3AC6_FixesUsedUpEscalateAndAResumeStartsAgain(t *testing.T) {
	w, item, _ := envWF(t, 1, 1, 1, 1)
	w.env.RegisterDelayedCallback(func() {
		if err := w.f.SetMarker(fake.Owner, item, ports.MarkerNeedsOwner, false); err != nil {
			t.Error(err)
		}
	}, 20*time.Minute)
	w.runProject()
	recs := statusRecords(t, w.harness, item)
	esc := eventsOf(recs, contract.EventEscalate)
	if len(esc) != 1 || esc[0].Reason != contract.ReasonEnvironmentCheckFailed || esc[0].Attempt != 2 || len(esc[0].Commits) != 1 {
		t.Fatalf("escalations %+v", esc)
	}
	var attempts []int
	for _, r := range eventsOf(recs, contract.EventEnvironmentFix) {
		attempts = append(attempts, r.Attempt)
	}
	if !slices.Equal(attempts, []int{1, 2, 1}) {
		t.Errorf("fix attempts %v, want 1 2, then 1 after the resume", attempts)
	}
	if st := w.rec.states(); st[len(st)-1] != core.StateMerged {
		t.Errorf("states %v", st)
	}
}

func TestFR3AC5_AnOlderHandlerIsNotRunAgain(t *testing.T) {
	w, item, _ := envWF(t, 1)
	w.cfg.Item.Policy.EnvironmentFixStages = nil
	w.closedLater(item)
	w.runProject()
	w.wantStates(core.StateImplementing, core.StateVerifying, core.StateEscalated, core.StateClosed)
	if esc := eventsOf(statusRecords(t, w.harness, item), contract.EventEscalate); len(esc) != 1 || esc[0].Attempt != 0 || esc[0].Reason != contract.ReasonEnvironmentCheckFailed {
		t.Errorf("escalations %+v", esc)
	}
	if w.runs(contract.StageImplement) != 1 || w.openChange(item) != nil {
		t.Error("the coder ran again, or the change is open")
	}
}

// TestFR3AC6_ARestartKeepsTheFixCount: a new workflow counts the records of
// the one before it.
func TestFR3AC6_ARestartKeepsTheFixCount(t *testing.T) {
	h := newHarness(t)
	item := h.item()
	post := func(e contract.StatusEvent, n int) {
		_, err := h.a.PostStatus(context.Background(), StatusRequest{Item: string(item), Claim: 1, Action: core.PostStatus{
			Key: string(e) + string(rune('0'+n)), Event: e, Attempt: n, Commits: []string{"c1"}, Stage: contract.StageImplement}})
		if err != nil {
			t.Fatal(err)
		}
	}
	post(contract.EventEnvironmentFix, 1)
	post(contract.EventResume, 9)
	post(contract.EventEnvironmentFix, 2)
	st, err := h.a.LoadItem(context.Background(), LoadRequest{WorkflowID: "item/p/1", Item: string(item), Claim: 1})
	if err != nil || st.EnvironmentFixes != 1 {
		t.Errorf("fixes = %d, %v; want 1", st.EnvironmentFixes, err)
	}
}

func TestFR5AC9_HeldRepliesArePostedAfterTheFix(t *testing.T) {
	w, item, _ := envWF(t, 0, 5)
	branch := "agent/" + string(item)
	reviews := 0
	w.handle(contract.StageReview, func(h *harness, in contract.Input, out string) string {
		reviews++
		if reviews == 1 {
			return reviewer(nil, []newF{{score: 4}})(h, in, out)
		}
		st := map[string]contract.FindingStatus{}
		for _, id := range in.Review.RuleFindings {
			st[id] = contract.StatusAddressed
		}
		return reviewer(st, nil)(h, in, out)
	})
	var modes []contract.AddressMode
	w.handle(contract.StageAddress, func(h *harness, in contract.Input, out string) string {
		modes = append(modes, in.Address.Mode)
		if n := len(w.replies()); n != 0 {
			t.Errorf("%d replies posted before the check passed", n)
		}
		res := addresser(contract.ReplyFixed, "", branch)(h, in, out)
		h.f.SetGate(h.head(branch), "ci", ports.GatePass)
		return res
	})
	w.runProject()
	if !slices.Equal(modes, []contract.AddressMode{contract.ModeFindings, contract.ModeEnvironmentFailed}) {
		t.Fatalf("address runs %v", modes)
	}
	rs := w.replies()
	if len(rs) != 1 || rs[0].Head != string(w.head(branch)) || !strings.Contains(rs[0].Key, ":reply:findings:after1:") {
		t.Errorf("replies %+v, head %s", rs, w.head(branch))
	}
	if st := w.rec.states(); st[len(st)-1] != core.StateMerged {
		t.Errorf("states %v", st)
	}
}

// TestFR5AC9_APassedHeadIsNotCheckedAgain: an address run that only replies
// leaves the head that passed, so its replies are posted at once.
func TestFR5AC9_APassedHeadIsNotCheckedAgain(t *testing.T) {
	w, item, b := envWF(t)
	reviews := 0
	w.handle(contract.StageReview, func(h *harness, in contract.Input, out string) string {
		if reviews++; reviews == 1 {
			return reviewer(nil, []newF{{score: 4}})(h, in, out)
		}
		st := map[string]contract.FindingStatus{}
		for _, id := range in.Review.RuleFindings {
			st[id] = contract.StatusWithdrawn
		}
		return reviewer(st, nil)(h, in, out)
	})
	w.handle(contract.StageAddress, addresser(contract.ReplyExplained, "", ""))
	w.runProject()
	if len(w.checks) != 1 || len(b.asked) != 1 {
		t.Errorf("%d checks, %d builds, want one of each", len(w.checks), len(b.asked))
	}
	if stages, _ := w.rec.stages(); !slices.Equal(stages, []contract.Stage{"implement", "environment_check", "review", "address", "review"}) {
		t.Errorf("rows %v", stages)
	}
	if rs := w.replies(); len(rs) != 1 || rs[0].Head != string(w.head("agent/"+string(item))) {
		t.Errorf("replies %+v", rs)
	}
	w.wantStates(core.StateImplementing, core.StateVerifying, core.StateChecking, core.StateInReview, core.StateAddressing,
		core.StateVerifying, core.StateChecking, core.StateInReview, core.StateMerging, core.StateMerged)
}

// goneGit is a remote on which one branch is gone.
type goneGit struct {
	GitOps
	branch string
}

func (g goneGit) RemoteHead(ctx context.Context, r ports.RepoRef, branch string) (ports.Commit, error) {
	if branch == g.branch {
		return "", fmt.Errorf("branch %s: %w", branch, ports.ErrNotFound)
	}
	return g.GitOps.RemoteHead(ctx, r, branch)
}

// TestTECH85_ACheckThatFindsNoBranchGivesNoAnswer (D5).
func TestTECH85_ACheckThatFindsNoBranchGivesNoAnswer(t *testing.T) {
	w, item, _ := envWF(t)
	branch := "agent/" + string(item)
	pass := w.check
	w.check = func(ctx context.Context, s ports.RunSpec) (ports.RunOutcome, error) {
		w.a.Git = goneGit{w.a.Git, branch} // deleted while the check runs
		return pass(ctx, s)
	}
	w.closedLater(item)
	w.runProject()
	esc := eventsOf(statusRecords(t, w.harness, item), contract.EventEscalate)
	if len(esc) != 1 || esc[0].Reason != contract.ReasonWorkerLost || len(w.checks) != 1 || w.runs(contract.StageImplement) != 1 || w.openChange(item) != nil {
		t.Errorf("escalations %+v, %d checks, change %v", esc, len(w.checks), w.openChange(item))
	}
}

// replyTap keeps the records of the replies posted.
type replyTap struct {
	ports.CodeHost
	h *harness
}

func (x replyTap) PostReply(ctx context.Context, ref ports.ChangeRef, to ports.ThreadRef, rec ports.Record, body ports.UntrustedText, key ports.IdemKey) error {
	err := x.CodeHost.PostReply(ctx, ref, to, rec, body, key)
	if err == nil {
		var c contract.Record
		json.Unmarshal(rec.Data, &c)
		x.h.replyMu.Lock()
		x.h.replied = append(x.h.replied, c)
		x.h.replyMu.Unlock()
	}
	return err
}

func (w *wfHarness) replies() []contract.Record {
	w.replyMu.Lock()
	defer w.replyMu.Unlock()
	return slices.Clone(w.replied)
}

func TestTECH85_AMovedHeadIsCheckedAgain(t *testing.T) {
	w, item, _ := envWF(t)
	branch := "agent/" + string(item)
	pass, first := w.check, true
	w.check = func(ctx context.Context, s ports.RunSpec) (ports.RunOutcome, error) {
		if first {
			first = false
			w.f.SetGate(w.coderPush(item), "ci", ports.GatePass) // by a coder run thought lost
		}
		return pass(ctx, s)
	}
	w.runProject()
	if len(w.checks) != 2 || w.checks[0].Dir.Head == w.checks[1].Dir.Head || w.checks[1].Dir.Head != w.head(branch) {
		t.Fatalf("checks %+v", w.checks)
	}
	if st := w.rec.states(); st[len(st)-1] != core.StateMerged {
		t.Errorf("states %v", st)
	}
}

func TestFR16AC1_ACheckWithNoAnswerIsRerunThenEscalates(t *testing.T) {
	w, item, _ := envWF(t)
	w.check = func(context.Context, ports.RunSpec) (ports.RunOutcome, error) {
		return ports.RunOutcome{}, errors.New("the tunnel didn't start")
	}
	w.closedLater(item)
	w.runProject()
	if len(w.checks) != core.MaxCrashReruns+1 {
		t.Errorf("%d checks", len(w.checks))
	}
	if esc := eventsOf(statusRecords(t, w.harness, item), contract.EventEscalate); len(esc) != 1 || esc[0].Reason != contract.ReasonWorkerLost {
		t.Errorf("escalations %+v", esc)
	}
	if len(eventsOf(statusRecords(t, w.harness, item), contract.EventEnvironmentFix)) != 0 {
		t.Error("a host fault counts as a failed check")
	}
}

func TestTECH85_ACheckTimesOutOnce(t *testing.T) {
	w, item, _ := envWF(t)
	w.check = func(context.Context, ports.RunSpec) (ports.RunOutcome, error) {
		return ports.RunOutcome{TimedOut: true}, nil
	}
	w.closedLater(item)
	w.runProject()
	esc := eventsOf(statusRecords(t, w.harness, item), contract.EventEscalate)
	if _, results := w.rec.stages(); len(w.checks) != 1 || len(esc) != 1 || esc[0].Reason != core.ReasonTimeLimit || results[1] != "timed_out" {
		t.Errorf("%d checks, escalations %+v, results %v", len(w.checks), esc, results)
	}
}

// duringCheck gives the owner's command while the first check runs.
func (w *wfHarness) duringCheck(item ports.ItemRef, c core.Command) {
	pass, first := w.check, true
	w.check = func(ctx context.Context, s ports.RunSpec) (ports.RunOutcome, error) {
		if first {
			first = false
			if err := w.env.SignalWorkflowByID("item/p/"+string(item), SignalEvent,
				MustSignal(core.OwnerCommand{At: core.At{Time: w.env.Now()}, Command: c})); err != nil {
				w.t.Error(err)
			}
		}
		return pass(ctx, s)
	}
}

// TestFR3AC7_AnAbortDuringTheCheck: the check ends; a pass opens the change
// and marks it aborted, a failure drops the result.
func TestFR3AC7_AnAbortDuringTheCheck(t *testing.T) {
	for _, code := range []int{0, 1} {
		w, item, _ := envWF(t, code)
		w.duringCheck(item, core.CommandAbort)
		w.closedLater(item)
		w.runProject()
		if st := w.rec.states(); !slices.Contains(st, core.StateAborted) {
			t.Fatalf("code %d: states %v", code, st)
		}
		if ch := w.openChange(item); (ch != nil) != (code == 0) {
			t.Errorf("code %d: change %+v", code, ch)
		}
		if w.runs(contract.StageImplement) != 1 || w.runs(contract.StageReview) != 0 || len(w.checks) != 1 {
			t.Errorf("code %d: something started after the abort", code)
		}
		if n := len(eventsOf(statusRecords(t, w.harness, item), contract.EventEscalate)); n != 0 {
			t.Errorf("code %d: %d escalations", code, n)
		}
	}
}

// TestFR12AC4_AClosedItemStopsItsCheck: the check's context ends, so the
// runner removes the container, and nothing is posted.
//
// An activity hears that it is cancelled from the answer to a heartbeat, and
// the SDK holds every heartbeat for 60 s after one it has sent. So one sent
// before the cancel would hide it: the test sends none until then (#694).
func TestFR12AC4_AClosedItemStopsItsCheck(t *testing.T) {
	w, item, _ := envWF(t)
	var cancelled atomic.Bool
	w.env.SetOnActivityCanceledListener(func(*activity.Info) { cancelled.Store(true) })
	beats := make(chan struct{})
	send := w.a.Heartbeat
	w.a.HeartbeatEvery, w.a.Heartbeat = time.Millisecond, func(ctx context.Context) {
		if cancelled.Load() {
			send(ctx)
		}
		select {
		case beats <- struct{}{}:
		default:
		}
	}
	stopped := make(chan struct{}, 1)
	w.check = func(ctx context.Context, _ ports.RunSpec) (ports.RunOutcome, error) {
		<-beats // one was due before the close
		if err := w.env.SignalWorkflowByID("item/p/"+string(item), SignalEvent, MustSignal(core.ItemClosed{At: core.At{Time: w.env.Now()}})); err != nil {
			t.Error(err)
		}
		<-ctx.Done() // a check that goes on ends the test at its time-out
		stopped <- struct{}{}
		return ports.RunOutcome{}, ctx.Err()
	}
	w.runProject()
	if len(stopped) != 1 {
		t.Error("no check was stopped")
	}
	if st := w.rec.states(); st[len(st)-1] != core.StateClosed || w.openChange(item) != nil {
		t.Errorf("states %v", st)
	}
	if _, results := w.rec.stages(); !slices.Equal(results, []string{"done", "stopped"}) {
		t.Errorf("results %v", results)
	}
}

// TestTECH85_APassUnderAPauseIsPosted: the check that runs goes on, its pass
// opens the change, and the review waits for the resume.
func TestTECH85_APassUnderAPauseIsPosted(t *testing.T) {
	w, item, _ := envWF(t)
	w.duringCheck(item, core.CommandPause)
	w.env.RegisterDelayedCallback(func() {
		if w.openChange(item) == nil || w.runs(contract.StageReview) != 0 {
			t.Error("want the change open and no review under the pause")
		}
		if err := w.env.SignalWorkflowByID("item/p/"+string(item), SignalEvent,
			MustSignal(core.OwnerCommand{At: core.At{Time: w.env.Now()}, Command: core.CommandResume})); err != nil {
			t.Error(err)
		}
	}, 30*time.Minute)
	w.runProject()
	if st := w.rec.states(); st[len(st)-1] != core.StateMerged || len(w.checks) != 1 {
		t.Errorf("states %v, %d checks", st, len(w.checks))
	}
}

// TestTECH85_AFixRunsOnlyOnTheHeadItsCheckFailedOn: the fix's first attempt
// pushes and then fails, so the second would start on a head nobody checked.
func TestTECH85_AFixRunsOnlyOnTheHeadItsCheckFailedOn(t *testing.T) {
	for _, code := range []int{0, 7} { // of the check of the pushed head
		w, item, _ := envWF(t, 1, code)
		branch := "agent/" + string(item)
		impl := passing(branch)
		var heads, checked []string
		w.handle(contract.StageImplement, func(h *harness, in contract.Input, out string) string {
			if c := in.EnvironmentCheck; c != nil {
				heads, checked = append(heads, in.Workspace.Head), append(checked, c.Head)
				if len(heads) == 1 {
					impl(h, in, out)
					return resultJSON(in, "failed", map[string]any{"reason": "no"})
				}
			}
			return impl(h, in, out)
		})
		w.runProject()
		if want := 1 + min(code, 1); len(heads) != want || !slices.Equal(heads, checked) {
			t.Errorf("code %d: fixes on %v with the checks of %v, want %d", code, heads, checked, want)
		}
		if want := 2 + min(code, 1); len(w.checks) != want {
			t.Errorf("code %d: %d checks, want %d", code, len(w.checks), want)
		}
		if n := len(eventsOf(statusRecords(t, w.harness, item), contract.EventEnvironmentFix)); n != 1 {
			t.Errorf("code %d: %d records", code, n)
		}
		if st := w.rec.states(); st[len(st)-1] != core.StateMerged {
			t.Errorf("code %d: states %v", code, st)
		}
	}
}

// TestTECH85_AFixOnAnotherTreeStartsNothing: the worker compares the tree
// with the checked head before it builds or runs anything, with any runner.
func TestTECH85_AFixOnAnotherTreeStartsNothing(t *testing.T) {
	for _, runner := range []string{"local", "docker"} {
		h, b, _ := envHarness(t)
		for n, s := range h.a.Stages {
			s.Runner = runner
			h.a.Stages[n] = s
		}
		item := h.item()
		old, tip := h.coderPush(item), h.coderPush(item)
		rep := h.run(h.req(item, core.RunStage{Stage: contract.StageImplement, Hold: true, Trust: &core.TrustCheck{}, Head: string(tip),
			EnvironmentCheck: &core.FailedCheck{RunID: "c1", Head: string(old), Step: contract.StepBuild, ExitCode: 1}}), implementer("agent/"+string(item)))
		if rep.Moved == nil || rep.Moved.Head != string(tip) || len(h.ins)+len(b.asked) != 0 {
			t.Errorf("%s: report %+v, %d runs, %d builds", runner, rep, len(h.ins), len(b.asked))
		}
	}
}

// TestFR5AC9_AGateFixThatPushedAndFailedIsCheckedFirst: with an environment, a
// gate fix pushes and reports failed. The retry doesn't start with the old
// head's failed gate, and the new head passes the environment check before
// its gates are read.
func TestFR5AC9_AGateFixThatPushedAndFailedIsCheckedFirst(t *testing.T) {
	w, item, _ := envWF(t)
	branch := "agent/" + string(item)
	w.handle(contract.StageImplement, failingCI(branch))
	w.handle(contract.StageAddress, func(h *harness, in contract.Input, _ string) string {
		if err := h.f.SetGate(h.push(branch), "ci", ports.GatePass); err != nil {
			t.Errorf("gate: %v", err)
		}
		return resultJSON(in, "failed", map[string]any{"reason": "no"})
	})
	w.runProject()
	want := []core.State{core.StateImplementing, core.StateVerifying, core.StateChecking, core.StateAddressing, core.StateVerifying,
		core.StateChecking, core.StateInReview, core.StateMerging, core.StateMerged}
	if got := slices.Compact(w.rec.states()); !slices.Equal(got, want) {
		t.Errorf("states %v, want %v", got, want)
	}
	if n := w.runs(contract.StageAddress); n != 1 || len(w.checks) != 2 {
		t.Errorf("%d gate fixes, %d checks; want 1 and 2", n, len(w.checks))
	}
}

// TestFR13AC5_ARunWithNoChangeStartsOnlyOnACheckedCommit: the worker checks
// the branch's commit itself when the workflow's check wasn't made on it,
// also for the fix of an environment that didn't build, whose image doesn't
// come from that commit.
func TestFR13AC5_ARunWithNoChangeStartsOnlyOnACheckedCommit(t *testing.T) {
	for _, tc := range []struct {
		name, runner       string
		fix                bool
		checked, untrusted bool
		asked              int
	}{
		{name: "fix of a build, unchecked", runner: "docker", fix: true, untrusted: true, asked: 1},
		{name: "fix of a build, trusted by the worker", runner: "docker", fix: true, asked: 1},
		{name: "fix of a build, checked by the workflow", runner: "docker", fix: true, checked: true},
		{name: "local run, unchecked", runner: "local", untrusted: true, asked: 1},
		{name: "local run, checked by the workflow", runner: "local", checked: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _, _ := envHarness(t)
			for n, s := range h.a.Stages {
				s.Runner = tc.runner
				h.a.Stages[n] = s
			}
			item := h.item()
			head := h.coderPush(item)
			host := &trustHost{CodeHost: h.a.Host, reps: []ports.TrustReport{{Head: head}}}
			if tc.untrusted {
				host.reps[0] = changedRuleset(head)
			}
			h.a.Host = host
			rs := core.RunStage{Stage: contract.StageImplement, Hold: true, Trust: &core.TrustCheck{}, Head: string(head)}
			if tc.fix {
				rs.EnvironmentCheck = &core.FailedCheck{RunID: "c1", Head: string(head), Step: contract.StepBuild, ExitCode: 1}
			}
			req := h.req(item, rs)
			if tc.checked {
				req.Checked = string(head)
			}
			rep := h.run(req, implementer("agent/"+string(item)))
			if (rep.Refused != nil) != tc.untrusted || (len(h.runs) == 0) != tc.untrusted || host.asked != tc.asked {
				t.Errorf("report %+v, %d runs, %d checks; want untrusted %t after %d", rep, len(h.runs), host.asked, tc.untrusted, tc.asked)
			}
		})
	}
}

// ownerAt gives the owner's command on the item at d.
func (w *wfHarness) ownerAt(d time.Duration, item ports.ItemRef, c core.Command) {
	w.env.RegisterDelayedCallback(func() {
		if err := w.env.SignalWorkflowByID("item/p/"+string(item), SignalEvent,
			MustSignal(core.OwnerCommand{At: core.At{Time: w.env.Now()}, Command: c})); err != nil {
			w.t.Error(err)
		}
	}, d)
}

// TestFR16AC5_AnOwnerResumeLetsTheEnvironmentFixStart: the resume of a
// provider wait is for the fix, not for the environment check before it, and
// for that fix only.
func TestFR16AC5_AnOwnerResumeLetsTheEnvironmentFixStart(t *testing.T) {
	for _, c := range []struct {
		name  string
		codes []int
		limit int // the fixes that hit the limit
		old   bool
		want  []contract.Stage
	}{
		{"the check fails again", []int{1, 1, 0}, 1, false, []contract.Stage{"implement", "environment_check", "implement", "environment_check", "implement", "environment_check"}},
		{"on code before #637", []int{1, 1, 0}, 1, true, []contract.Stage{"implement", "environment_check", "implement", "environment_check", "implement", "environment_check"}},
		{"the fix is limited again", []int{1, 1, 1, 0}, 2, false, []contract.Stage{"implement", "environment_check", "implement", "environment_check", "implement"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			w, item, _ := envWF(t, c.codes...)
			if c.old {
				w.beforeBypassAtStage()
			}
			w.cfg.SupervisorInterval = 12 * time.Hour
			impl := passing("agent/" + string(item))
			fix := limitedThen(c.limit, 3*time.Hour, "claude:me", impl)
			w.handle(contract.StageImplement, func(h *harness, in contract.Input, out string) string {
				if in.EnvironmentCheck == nil {
					return impl(h, in, out)
				}
				return fix(h, in, out)
			})
			w.ownerAt(30*time.Minute, item, core.CommandResume)
			var early []contract.Stage
			w.env.RegisterDelayedCallback(func() { early, _ = w.rec.stages() }, time.Hour)
			w.runProject()
			if len(early) > len(c.want) {
				early = early[:len(c.want)] // the review follows a pass
			}
			if !slices.Equal(early, c.want) {
				t.Errorf("runs an hour in: %v, want %v", early, c.want)
			}
			if n := len(eventsOf(statusRecords(t, w.harness, item), contract.EventEnvironmentFix)); n != 1 {
				t.Errorf("%d environment_fix records", n)
			}
			if st := w.rec.states(); st[len(st)-1] != core.StateMerged {
				t.Errorf("states %v", st)
			}
		})
	}
}

// TestFR3AC7_AHoldBeforeTheCheckStartsIsNoLostWorker: the fourth check waits
// for admission when the owner holds the item, so it never starts. The result
// stays held, and an abort still owes it a check.
func TestFR3AC7_AHoldBeforeTheCheckStartsIsNoLostWorker(t *testing.T) {
	for name, hold := range map[string]func(*wfHarness, ports.ItemRef){
		"pause": func(w *wfHarness, item ports.ItemRef) { w.ownerAt(10*time.Minute, item, core.CommandPause) },
		"escalation": func(w *wfHarness, item ports.ItemRef) {
			w.env.RegisterDelayedCallback(func() {
				if err := w.f.SetMarker(fake.Owner, item, ports.MarkerNeedsOwner, true); err != nil {
					t.Error(err)
				}
			}, 10*time.Minute)
		},
	} {
		t.Run(name, func(t *testing.T) {
			w, item, _ := envWF(t)
			pass, n := w.check, 0
			w.check = func(ctx context.Context, s ports.RunSpec) (ports.RunOutcome, error) {
				if n++; n > core.MaxCrashReruns {
					return pass(ctx, s)
				}
				if n == core.MaxCrashReruns {
					w.env.SignalWorkflow(SignalPause, PauseSignal{Paused: true})
				}
				return ports.RunOutcome{}, errors.New("the tunnel didn't start")
			}
			hold(w, item)
			w.signalAt(20*time.Minute, SignalPause, PauseSignal{})
			w.env.RegisterDelayedCallback(func() {
				if n != core.MaxCrashReruns {
					t.Errorf("%d checks under the hold", n)
				}
			}, 25*time.Minute)
			w.ownerAt(30*time.Minute, item, core.CommandAbort)
			w.closedLater(item)
			w.runProject()
			for _, e := range eventsOf(statusRecords(t, w.harness, item), contract.EventEscalate) {
				if e.Reason == contract.ReasonWorkerLost {
					t.Errorf("escalated: %+v", e)
				}
			}
			if n != core.MaxCrashReruns+1 || w.openChange(item) == nil {
				t.Errorf("%d checks, change %v; want one more check, and its pass posted", n, w.openChange(item))
			}
		})
	}
}

// TestFR13AC5_AnUntrustedBranchIsNeitherBuiltNorRun: a run that pushed and
// then failed leaves a branch with commits and no change. The next run waits
// for the trust check of that branch.
func TestFR13AC5_AnUntrustedBranchIsNeitherBuiltNorRun(t *testing.T) {
	w, item, b := envWF(t)
	var head ports.Commit
	w.handle(contract.StageImplement, func(h *harness, in contract.Input, _ string) string {
		head = h.push("agent/" + string(item))
		if err := h.f.SetRuleset(fake.RulesetLoopBranches, fake.RulesetRemove); err != nil {
			t.Error(err)
		}
		return resultJSON(in, "failed", map[string]any{"reason": "no"})
	})
	w.closedLater(item)
	w.runProject()
	esc := eventsOf(statusRecords(t, w.harness, item), contract.EventEscalate)
	if len(esc) != 1 || esc[0].Reason != contract.ReasonUntrustedCommit || !slices.Equal(esc[0].Commits, []string{string(head)}) {
		t.Fatalf("escalations %+v", esc)
	}
	if len(b.asked)+len(w.checks) != 0 || w.runs(contract.StageImplement) != 1 {
		t.Error("something of the branch was built or run")
	}
}

// The activities.

func heldImplement(t *testing.T, h *harness, item ports.ItemRef) (StageRequest, StageReport) {
	t.Helper()
	req := h.req(item, core.RunStage{Stage: contract.StageImplement, Hold: true, Branch: 1})
	rep := h.run(req, implementer("agent/"+string(item)))
	if rep.Result == nil || !rep.Result.Held || rep.Result.Implement.Change != "" {
		t.Fatalf("report %+v", rep.Result)
	}
	return req, rep
}

func TestTECH85_PostHeldPostsOnceAndOnlyTheCheckedHead(t *testing.T) {
	h := newHarness(t)
	item := h.item()
	req, rep := heldImplement(t, h, item)
	ph := PostHeldRequest{WorkflowID: req.WorkflowID, Item: req.Item, Claim: 1,
		Action: core.PostHeld{Key: "k", Stage: contract.StageImplement, RunID: req.Run.RunID, Branch: 1, Head: "other"}}
	post := func(edit func(*core.PostHeld)) core.HeldPosted {
		t.Helper()
		if edit != nil {
			edit(&ph.Action)
		}
		got, err := h.a.PostHeld(context.Background(), ph)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if got := post(nil); got.Moved != rep.Result.Implement.Head {
		t.Fatalf("another head: %+v", got)
	}
	run := ph.Action.RunID
	if got := post(func(p *core.PostHeld) { p.Head, p.RunID = rep.Result.Implement.Head, "gone" }); !got.Lost {
		t.Fatalf("no run directory: %+v", got)
	}
	if _, err := os.Stat(h.a.runPath("gone")); err == nil {
		t.Error("reading a lost result makes its directory")
	}
	first := post(func(p *core.PostHeld) { p.RunID = run })
	if again := post(nil); first.Change == "" || again.Change != first.Change {
		t.Errorf("posted %+v, then %+v", first, again)
	}
}

// TestTECH85_AMissingBranchIsReportedAndRefused (D5).
func TestTECH85_AMissingBranchIsReportedAndRefused(t *testing.T) {
	h := newHarness(t)
	item := h.item()
	req, rep := heldImplement(t, h, item)
	h.a.Git = goneGit{h.a.Git, "agent/" + string(item)}
	got, err := h.a.TrustedHead(context.Background(), BranchHeadRequest{Item: string(item), Branch: 1})
	if err != nil || got.Head != "" || got.Branch != "agent/"+string(item) {
		t.Errorf("head %+v, %v", got, err)
	}
	posted, err := h.a.PostHeld(context.Background(), PostHeldRequest{WorkflowID: req.WorkflowID, Item: req.Item, Claim: 1,
		Action: core.PostHeld{Key: "k", Stage: contract.StageImplement, RunID: req.Run.RunID, Branch: 1, Head: rep.Result.Implement.Head}})
	if err != nil || posted.Refused != "the branch is gone" || posted.Change != "" {
		t.Errorf("posted %+v, %v", posted, err)
	}
}

// TestTECH85_AHeldResultAdoptsTheItemsOpenChange (D12): the item got a change
// on another branch while its result was held.
func TestTECH85_AHeldResultAdoptsTheItemsOpenChange(t *testing.T) {
	h := newHarness(t)
	item := h.item()
	req, rep := heldImplement(t, h, item)
	other, err := h.f.Push(fake.Owner, "by-hand")
	if err != nil {
		t.Fatal(err)
	}
	ref, err := h.f.OpenChange(fake.Owner, item, "by-hand")
	if err != nil {
		t.Fatal(err)
	}
	h.a.Host = noCommitsHost{h.a.Host} // opening one would be refused
	got, err := h.a.PostHeld(context.Background(), PostHeldRequest{WorkflowID: req.WorkflowID, Item: req.Item, Claim: 1,
		Action: core.PostHeld{Key: "k", Stage: contract.StageImplement, RunID: req.Run.RunID, Branch: 1, Head: rep.Result.Implement.Head}})
	if err != nil || got.Change != string(ref) || got.Head != string(other) || got.Refused != "" {
		t.Errorf("posted %+v, %v; want change %s at %s", got, err, ref, other)
	}
}

func TestTECH85_ARefusedPostSaysWhy(t *testing.T) {
	h := newHarness(t)
	item := h.item()
	req, rep := heldImplement(t, h, item)
	h.a.Host = noCommitsHost{h.a.Host}
	got, err := h.a.PostHeld(context.Background(), PostHeldRequest{WorkflowID: req.WorkflowID, Item: req.Item, Claim: 1,
		Action: core.PostHeld{Key: "k", Stage: contract.StageImplement, RunID: req.Run.RunID, Branch: 1, Head: rep.Result.Implement.Head}})
	if err != nil || !strings.Contains(got.Refused, "no commits") {
		t.Errorf("posted %+v, %v", got, err)
	}
}

type noCommitsHost struct{ ports.CodeHost }

func (noCommitsHost) OpenChange(context.Context, ports.NewChange, ports.Identity, ports.IdemKey) (ports.ChangeRef, error) {
	return "", errors.Join(errors.New("no commits"), ports.ErrConflict)
}

// TestNFR4_HeldTextIsRedactedOnDisk: the worker that posts it may not know
// the run's tokens any more.
func TestNFR4_HeldTextIsRedactedOnDisk(t *testing.T) {
	h := newHarness(t)
	item := h.item()
	req := h.req(item, core.RunStage{Stage: contract.StageImplement, Hold: true})
	h.run(req, func(h *harness, in contract.Input, out string) string {
		head := h.push("agent/" + string(item))
		write(h.t, out, "change.md", "token "+h.sec.issued[0].Secret())
		return resultJSON(in, "done", map[string]any{"head": head, "change": map[string]any{"title": "T", "body_file": "change.md"}})
	})
	b, err := os.ReadFile(filepath.Join(h.a.runPath(req.Run.RunID), heldName))
	if err != nil || strings.Contains(string(b), h.sec.issued[0].Secret()) || !strings.Contains(string(b), "token ") {
		t.Errorf("held file %s, %v", b, err)
	}
}

func TestINT36_TheFixOfAFailedBuildRunsInTheBaseTipsEnvironment(t *testing.T) {
	h, b, trees := envHarness(t)
	item := h.item()
	head := h.coderPush(item)
	h.run(h.req(item, core.RunStage{Stage: contract.StageImplement, Hold: true, Trust: &core.TrustCheck{}, Head: string(head),
		EnvironmentCheck: &core.FailedCheck{RunID: "gone", Head: string(head), Step: contract.StepBuild, ExitCode: contract.NoExitCode, Reason: "no Dockerfile"}}),
		implementer("agent/"+string(item)))
	if len(b.asked) != 1 || trees[b.asked[0].Tree] != h.head("main") || !strings.Contains(b.asked[0].Note, "didn't build") {
		t.Fatalf("builds %+v", b.asked)
	}
	in := h.ins[0]
	if in.EnvironmentCheck == nil || in.EnvironmentCheck.ExitCode != contract.NoExitCode || in.EnvironmentCheck.Step != contract.StepBuild {
		t.Errorf("input %+v", in.EnvironmentCheck)
	}
	if f := h.runs[0].InputFiles; len(f) != 1 || filepath.Base(f[0]) != "environment-check.log" {
		t.Errorf("input files %v", f)
	}
}

func TestTECH85_WhatACheckAnswers(t *testing.T) {
	setup := func(t *testing.T) (*harness, *fakeBuilder) {
		h, b, _ := envHarness(t)
		h.check = func(context.Context, ports.RunSpec) (ports.RunOutcome, error) { return ports.RunOutcome{}, nil }
		return h, b
	}
	ask := func(h *harness) EnvironmentReport {
		rep, err := h.a.CheckEnvironment(context.Background(), EnvironmentRequest{RunID: "c1", Head: string(h.head("main")), Stage: contract.StageImplement})
		if err != nil {
			t.Fatal(err)
		}
		return rep
	}
	t.Run("docker build failed", func(t *testing.T) {
		h, b := setup(t)
		b.next = func(_ context.Context, e ports.EnvironmentBuild) (string, error) {
			appendLine(e.LogPath, "ERROR: no such package")
			return "", &ports.EnvironmentError{Reason: "docker build failed: exit status 17", ExitCode: 17}
		}
		rep := ask(h)
		if rep.Answer != core.EnvironmentFailed || rep.Step != contract.StepBuild || rep.ExitCode != 17 || rep.Reason != "" || len(h.checks) != 0 {
			t.Errorf("report %+v", rep)
		}
		if l, _ := os.ReadFile(filepath.Join(h.a.runPath("c1"), checkLogName)); string(l) != "ERROR: no such package\n" {
			t.Errorf("log %q", l)
		}
	})
	t.Run("no Dockerfile doesn't fall back", func(t *testing.T) {
		h, b := setup(t)
		b.next = func(ctx context.Context, e ports.EnvironmentBuild) (string, error) {
			appendLine(e.LogPath, "agent-loop: no Dockerfile")
			return "", &ports.EnvironmentError{Reason: "agent/Dockerfile doesn't exist", NoDockerfile: true, ExitCode: contract.NoExitCode}
		}
		if rep := ask(h); rep.Answer != core.EnvironmentFailed || rep.ExitCode != contract.NoExitCode || rep.Reason != "agent/Dockerfile doesn't exist" || len(b.asked) != 1 {
			t.Errorf("report %+v", rep)
		}
	})
	t.Run("host fault", func(t *testing.T) {
		h, b := setup(t)
		b.next = func(context.Context, ports.EnvironmentBuild) (string, error) { return "", errors.New("daemon down") }
		rep := ask(h)
		if l, _ := os.ReadFile(rep.LogPath); rep.Answer != core.EnvironmentNoAnswer || !strings.Contains(string(l), "daemon down") {
			t.Errorf("report %+v, log %q", rep, l)
		}
	})
	t.Run("worker without the environment", func(t *testing.T) {
		h, _ := setup(t)
		h.a.Environment = nil
		rep := ask(h)
		if l, _ := os.ReadFile(rep.LogPath); rep.Answer != core.EnvironmentNoAnswer || !strings.Contains(string(l), "restart the worker") {
			t.Errorf("report %+v, log %q", rep, l)
		}
	})
	t.Run("the check's log starts at the check", func(t *testing.T) {
		h, b := setup(t)
		b.next = func(_ context.Context, e ports.EnvironmentBuild) (string, error) {
			appendLine(e.LogPath, "build output")
			return "image", nil
		}
		h.check = func(_ context.Context, s ports.RunSpec) (ports.RunOutcome, error) {
			appendLine(s.LogPath, "check output")
			return ports.RunOutcome{ExitCode: 127}, nil
		}
		rep := ask(h)
		if l, _ := os.ReadFile(filepath.Join(h.a.runPath("c1"), checkLogName)); rep.ExitCode != 127 || rep.Step != contract.StepCheck || string(l) != "check output\n" {
			t.Errorf("report %+v, log %q", rep, l)
		}
	})
}

func TestINT36_TheCheckLogIsCutAtALineAndIsUTF8(t *testing.T) {
	dir := t.TempDir()
	run, to := filepath.Join(dir, "run.log"), filepath.Join(dir, "out.log")
	line := strings.Repeat("x", 99) + "\n"
	big := "build\n" + strings.Repeat(line, 3000) + "bad \xff\xfe byte\n"
	if err := os.WriteFile(run, []byte(big), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeCheckLog(run, int64(len("build\n")), to); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(to)
	head, rest, _ := strings.Cut(string(b), "\n")
	if len(rest) > maxCheckLog || !strings.HasPrefix(rest, line) || !strings.HasSuffix(rest, "bad ? byte\n") {
		t.Errorf("%d bytes kept, ending %q", len(rest), rest[len(rest)-20:])
	}
	cut := len(big) - len("build\n") - len(rest) - 1 // two invalid bytes became one
	if want := "[agent-loop: the first " + json.Number(itoa(cut)).String() + " bytes were cut]"; head != want {
		t.Errorf("first line %q, want %q", head, want)
	}
}

func itoa(n int) string { b, _ := json.Marshal(n); return string(b) }

func TestINT65_EnvironmentStatusTexts(t *testing.T) {
	a := &Activities{Config: Config{Environment: &contract.Environment{Check: []string{"make", "check"}}}}
	failed := &core.FailedCheck{Step: contract.StepCheck, ExitCode: 2}
	broken := &core.FailedCheck{Step: contract.StepBuild, ExitCode: contract.NoExitCode, Reason: "no `FROM`\n@someone"}
	for _, c := range []struct {
		act  core.PostStatus
		want []string
	}{
		{core.PostStatus{Event: contract.EventEnvironmentFix, Attempt: 1, Commits: []string{"c1"}, EnvironmentCheck: failed},
			[]string{"environment fix 1", "coder is fixing it", "`make check` failed with exit code 2", "Commits: c1", "agent-loop log 42"}},
		{core.PostStatus{Event: contract.EventEnvironmentFix, Attempt: 1, EnvironmentCheck: broken}, []string{"`no 'FROM' @someone`"}},
		{core.PostStatus{Event: contract.EventEscalate, Reason: core.ReasonEnvironmentCheckFailed, Attempt: 2, EnvironmentCheck: failed},
			[]string{"environment check failed", "Environment fixes tried: 2.", "Resuming runs the check again", "agent-loop log 42"}},
		{core.PostStatus{Event: contract.EventEscalate, Reason: core.ReasonEnvironmentCheckFailed, Stage: contract.StageAddress, EnvironmentCheck: failed, NoEnvironmentFixes: true},
			[]string{"address handler doesn't support environment fixes"}},
	} {
		got := a.statusText("42", c.act)
		for _, want := range c.want {
			if !strings.Contains(got, want) {
				t.Errorf("text lacks %q:\n%s", want, got)
			}
		}
	}
}

func TestTECH64_WorkersPollTheEnvironmentChecksQueue(t *testing.T) {
	stages := map[contract.Stage][]string{contract.StageImplement: nil, contract.StageAddress: {"agent", "gpu"}, contract.StageReview: nil}
	if q := WorkerQueues("p", []string{"agent", "docker"}, stages, true); !slices.Equal(q, []string{"project/p/core", "project/p/cap:agent", "project/p/cap:agent+docker"}) {
		t.Errorf("queues %v", q)
	}
	if q := WorkerQueues("p", []string{"agent"}, stages, true); !slices.Equal(q, []string{"project/p/core", "project/p/cap:agent"}) {
		t.Errorf("a worker without docker polls %v", q)
	}
}
