package workflows

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/internal/adapters/fake"
	"github.com/mayusuk/agent-loop/internal/core"
	"github.com/mayusuk/agent-loop/internal/ports"
)

// TestTECH85_APushBeforeTheProviderLimitIsCheckedFirst (#640): an address run
// in findings mode pushes and then reports its provider's limit. The pushed
// head is checked before its gates and its review.
func TestTECH85_APushBeforeTheProviderLimitIsCheckedFirst(t *testing.T) {
	w, item, _ := envWF(t)
	branch := "agent/" + string(item)
	w.handle(contract.StageReview, findingThenAddressed())
	w.handle(contract.StageAddress, pushThenLimited(branch))
	w.runProject()
	w.wantStates(core.StateImplementing, core.StateVerifying, core.StateChecking, core.StateInReview, core.StateAddressing,
		core.StateWaitingLimit, core.StateVerifying, core.StateChecking, core.StateInReview, core.StateMerging, core.StateMerged)
	if n := w.runs(contract.StageAddress); n != 1 || len(w.checks) != 2 || w.checks[1].Dir.Head != w.head(branch) {
		t.Errorf("%d address runs, %d checks; want 1 and 2, the last on the pushed head", n, len(w.checks))
	}
}

// TestTECH85_APushBeforeACrashIsCheckedFirst (#640): the worker loses an
// address run that pushed, under a pause. No report says so: the workflow
// reads the branch.
func TestTECH85_APushBeforeACrashIsCheckedFirst(t *testing.T) {
	w, item, _ := envWF(t)
	branch := "agent/" + string(item)
	w.handle(contract.StageReview, findingThenAddressed())
	w.a.Runner = lostAddress{w.a.Runner, w, item}
	w.ownerAt(30*time.Minute, item, core.CommandResume)
	w.handle(contract.StageAddress, func(h *harness, in contract.Input, _ string) string {
		if err := h.f.SetGate(h.push(branch), "ci", ports.GatePass); err != nil {
			t.Errorf("gate: %v", err)
		}
		return resultJSON(in, "failed", map[string]any{"reason": "no"})
	})
	w.runProject()
	want := []core.State{core.StateImplementing, core.StateVerifying, core.StateChecking, core.StateInReview, core.StateAddressing,
		core.StatePaused, core.StateVerifying, core.StateChecking, core.StateInReview, core.StateMerging, core.StateMerged}
	if got := w.rec.states(); !slices.Equal(got, want) {
		t.Fatalf("states %v, want %v", got, want)
	}
	if _, results := w.rec.stages(); results[3] != contract.ReasonWorkerLost {
		t.Errorf("results %v, want the address run lost", results)
	}
	if len(w.checks) != 2 || w.checks[1].Dir.Head != w.head(branch) {
		t.Errorf("%d checks, want the last on the pushed head", len(w.checks))
	}
}

// TestTECH85_APushAfterTheReadIsCheckedFirst (#640 D14): an address run ended at
// its provider's limit with nothing pushed, and its push landed later, while
// the item waited. The feed names it, and it is checked before its review.
func TestTECH85_APushAfterTheReadIsCheckedFirst(t *testing.T) {
	w, item, _ := envWF(t)
	branch := "agent/" + string(item)
	w.handle(contract.StageReview, findingThenAddressed())
	w.handle(contract.StageAddress, limitedThen(1, time.Hour, "claude:me", nil))
	w.env.RegisterDelayedCallback(func() {
		// The event names no account: when it lands says whose it is (D47).
		if err := w.f.SetGate(w.pushFiles(fake.Owner, branch, nil), "ci", ports.GatePass); err != nil {
			t.Errorf("gate: %v", err)
		}
	}, 30*time.Minute)
	w.runProject()
	w.wantStates(core.StateImplementing, core.StateVerifying, core.StateChecking, core.StateInReview, core.StateAddressing,
		core.StateWaitingLimit, core.StateVerifying, core.StateChecking, core.StateInReview, core.StateMerging, core.StateMerged)
	if n := w.runs(contract.StageAddress); n != 1 || len(w.checks) != 2 || w.checks[1].Dir.Head != w.head(branch) {
		t.Errorf("%d address runs, %d checks; want 1 and 2, the last on the pushed head", n, len(w.checks))
	}
}

// lostAddress loses every address run once its handler ended, with the item
// paused meanwhile.
type lostAddress struct {
	ports.Runner
	w    *wfHarness
	item ports.ItemRef
}

func (l lostAddress) Run(ctx context.Context, s ports.RunSpec) (ports.RunOutcome, error) {
	n := l.w.runs(contract.StageAddress)
	out, err := l.Runner.Run(ctx, s)
	if l.w.runs(contract.StageAddress) == n {
		return out, err
	}
	if err := l.w.env.SignalWorkflowByID("item/p/"+string(l.item), SignalEvent,
		MustSignal(core.OwnerCommand{At: core.At{Time: l.w.env.Now()}, Command: core.CommandPause})); err != nil {
		l.w.t.Error(err)
	}
	return ports.RunOutcome{Started: l.w.env.Now()}, errors.New("the worker is gone")
}

// TestTECH85_ACutShortRunThatPushedNothing: the item goes on as before, with no
// other check.
func TestTECH85_ACutShortRunThatPushedNothing(t *testing.T) {
	w, item, _ := envWF(t)
	branch := "agent/" + string(item)
	w.handle(contract.StageReview, findingThenAddressed())
	address := addresser(contract.ReplyFixed, "", branch)
	w.handle(contract.StageAddress, limitedThen(1, time.Second, "claude:me", func(h *harness, in contract.Input, out string) string {
		res := address(h, in, out)
		h.f.SetGate(h.head(branch), "ci", ports.GatePass)
		return res
	}))
	w.runProject()
	if n := w.runs(contract.StageAddress); n != 2 || len(w.checks) != 2 || len(w.replies()) != 1 {
		t.Errorf("%d address runs, %d checks, %d replies; want 2, 2 and 1", n, len(w.checks), len(w.replies()))
	}
	if st := w.rec.states(); st[len(st)-1] != core.StateMerged {
		t.Errorf("states %v", st)
	}
}

func TestTECH85_PushedHead(t *testing.T) {
	h := newHarness(t)
	item := h.item()
	req := BranchHeadRequest{Item: string(item), Branch: 1}
	if head, err := h.a.PushedHead(t.Context(), req); err != nil || head != "" {
		t.Errorf("no branch: %q, %v", head, err)
	}
	ch := h.implemented(item)
	want := string(h.head("agent/" + string(item)))
	for _, r := range []BranchHeadRequest{req, {Item: string(item), Change: string(ch.Ref)}} {
		if head, err := h.a.PushedHead(t.Context(), r); err != nil || head != want {
			t.Errorf("%+v: %q, %v; want %s", r, head, err, want)
		}
	}
	// A fork's branch has the same name here; its head is no coder's.
	h.a.Host = &headsHost{CodeHost: h.a.Host, pr: "forked", fork: true}
	if head, err := h.a.PushedHead(t.Context(), BranchHeadRequest{Item: string(item), Change: string(ch.Ref)}); err != nil || head != "" {
		t.Errorf("a change from a fork: %q, %v; want no head", head, err)
	}
	if _, err := h.a.PushedHead(t.Context(), BranchHeadRequest{Item: string(item), Change: "404"}); !errors.Is(err, ports.ErrNotFound) {
		t.Errorf("a missing change: %v", err)
	}
}

// TestTECH85_APushTheReadMissed (#640 D14): a later implement run finds the
// commit on its branch when it starts. On the claim's first run nobody of the
// loop can have pushed it. An address run can start on a head that the core
// doesn't know, h1 being the one it knows.
func TestTECH85_APushTheReadMissed(t *testing.T) {
	implement, address := core.RunStage{Stage: contract.StageImplement, Branch: 1}, core.RunStage{Stage: contract.StageAddress, Change: "57", Head: "h1"}
	for _, c := range []struct {
		name          string
		run           core.RunStage
		started, head string
		first, want   bool
	}{
		{"the run pushed", implement, "", "h1", true, true},
		{"there at the claim", implement, "h1", "h1", true, false},
		{"there at a later run", implement, "h1", "h1", false, true},
		{"an address run pushed", address, "h1", "h2", false, true},
		{"an address run pushed nothing", address, "h1", "h1", false, false},
		{"an address run started on a late push", address, "h2", "h2", false, true},
	} {
		if got := pushedByCoder(c.run, c.started, c.head, c.first); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

// forcePush replaces the branch by one new commit of the owner on top of onto,
// whose gate passes.
func (h *harness) forcePush(branch string, onto ports.Commit) {
	h.t.Helper()
	c, err := h.f.ForcePush(fake.Owner, branch, onto)
	if err != nil {
		h.t.Error(err)
		return
	}
	h.mu.Lock()
	h.heads[branch] = c
	h.mu.Unlock()
	h.passGate(c)
}

func (h *harness) passGate(c ports.Commit) {
	h.t.Helper()
	if err := h.f.SetGate(c, "ci", ports.GatePass); err != nil {
		h.t.Errorf("gate: %v", err)
	}
}

// markAt sets or removes the owner's marker on the item at d.
func (w *wfHarness) markAt(d time.Duration, item ports.ItemRef, m ports.Marker, on bool) {
	w.env.RegisterDelayedCallback(func() {
		if err := w.f.SetMarker(fake.Owner, item, m, on); err != nil {
			w.t.Error(err)
		}
	}, d)
}

// quietFeed lists nothing while quiet: a push can be listed late.
type quietFeed struct {
	ports.CodeHost
	quiet *bool
}

func (q quietFeed) Changes(ctx context.Context, since ports.Cursor) ([]ports.ChangeEvent, ports.Cursor, error) {
	if *q.quiet {
		return nil, since, nil
	}
	return q.CodeHost.Changes(ctx, since)
}

// slowFeed gives one head move at a time, each in a poll of its own, like a
// code host that lists a push late and in parts.
type slowFeed struct {
	ports.CodeHost
	held *[]ports.ChangeEvent
}

func (s slowFeed) Changes(ctx context.Context, since ports.Cursor) ([]ports.ChangeEvent, ports.Cursor, error) {
	evs, cur, err := s.CodeHost.Changes(ctx, since)
	if err != nil {
		return nil, cur, err
	}
	*s.held = append(*s.held, evs...)
	n := min(1, len(*s.held))
	out := slices.Clone((*s.held)[:n])
	*s.held = (*s.held)[n:]
	return out, cur, nil
}

// TestTECH85_AnOwnersPushOfSeveralCommitsGetsNoCheck (#640 D16): the owner pauses
// an item in checking, pushes two commits and resumes at once, so the feed names
// both only after the resume.
func TestTECH85_AnOwnersPushOfSeveralCommitsGetsNoCheck(t *testing.T) {
	for _, slow := range []bool{false, true} {
		w, item, _ := envWF(t)
		branch := "agent/" + string(item)
		w.handle(contract.StageImplement, implementer(branch)) // its gate has no result
		if slow {
			w.a.Host = slowFeed{w.a.Host, new([]ports.ChangeEvent)}
		}
		w.markAt(10*time.Minute, item, ports.MarkerPaused, true)
		w.env.RegisterDelayedCallback(func() {
			w.passGate(w.pushFiles(fake.Owner, branch, map[string]string{"a": "1"}))
			w.passGate(w.pushFiles(fake.Owner, branch, map[string]string{"a": "2"}))
		}, 20*time.Minute)
		w.markAt(20*time.Minute, item, ports.MarkerPaused, false)
		w.runProject()
		if len(w.checks) != 1 {
			t.Errorf("slow feed %t: %d checks, want only the implement run's", slow, len(w.checks))
		}
		if slow {
			if st := w.rec.states(); st[len(st)-1] != core.StateMerged {
				t.Errorf("states %v", st)
			}
			continue
		}
		w.wantStates(core.StateImplementing, core.StateVerifying, core.StateChecking, core.StatePaused, core.StateChecking,
			core.StateInReview, core.StateMerging, core.StateMerged)
	}
}

// TestTECH85_TheLoopsBaseMergeListedLateGetsNoCheck (#640 D16): the feed names the
// commits before the loop's own base merge after the merge.
func TestTECH85_TheLoopsBaseMergeListedLateGetsNoCheck(t *testing.T) {
	w, item, _ := envWF(t)
	branch := "agent/" + string(item)
	w.a.Host = slowFeed{w.a.Host, new([]ports.ChangeEvent)}
	w.a.Git = scenGit{w.f}
	w.handle(contract.StageImplement, implementer(branch))
	w.env.RegisterDelayedCallback(func() {
		for range 2 { // two commits while it is paused, then a moved base
			w.passGate(w.pushFiles(fake.Owner, branch, nil))
		}
		if _, err := w.f.PushFiles(fake.Owner, "main", map[string]string{"base": "moved"}); err != nil {
			t.Error(err)
		}
	}, 11*time.Minute)
	w.ownerAt(10*time.Minute, item, core.CommandPause)
	w.ownerAt(11*time.Minute+time.Second, item, core.CommandResume)
	w.env.RegisterDelayedCallback(func() { w.passGate(w.openChange(item).Head) }, 20*time.Minute)
	w.runProject()
	if st := w.rec.states(); len(w.checks) != 1 || !slices.Contains(st, core.StateAddressing) || st[len(st)-1] != core.StateMerged {
		t.Errorf("%d checks, states %v; want one check, a base merge and the merge", len(w.checks), st)
	}
}

// pushAfterRead lands a coder's push right after the item workflow's read of the
// branch that follows a lost address run, and the feed doesn't list it yet. The
// lost run reads the branch once itself, as it ends.
type pushAfterRead struct {
	GitOps
	w           *wfHarness
	item        ports.ItemRef
	lost, quiet *bool
	reads       *int
}

func (p pushAfterRead) RemoteHead(ctx context.Context, repo ports.RepoRef, branch string) (ports.Commit, error) {
	head, err := p.GitOps.RemoteHead(ctx, repo, branch)
	if *p.lost {
		if *p.reads++; *p.reads == 2 {
			*p.quiet = true
			p.w.passGate(p.w.coderPush(p.item))
		}
	}
	return head, err
}

// loseFirst loses the first address run.
type loseFirst struct {
	ports.Runner
	w    *wfHarness
	lost *bool
}

func (l loseFirst) Run(ctx context.Context, s ports.RunSpec) (ports.RunOutcome, error) {
	out, err := l.Runner.Run(ctx, s)
	if !s.Check && l.w.runs(contract.StageAddress) == 1 && !*l.lost {
		*l.lost = true
		return ports.RunOutcome{Started: l.w.env.Now()}, errors.New("the worker is gone")
	}
	return out, err
}

// TestTECH85_ARerunThatStartsOnALatePush (#640 D14): the lost run's push lands
// between the read after it and its rerun's trust check. The rerun starts on it
// and pushes nothing, or is refused before it starts, and the item stops before
// the feed names the commit.
func TestTECH85_ARerunThatStartsOnALatePush(t *testing.T) {
	for _, limited := range []bool{false, true} {
		w, item, _ := envWF(t)
		branch, lost, quiet, reads := "agent/"+string(item), false, false, 0
		w.handle(contract.StageReview, findingThenAddressed())
		w.handle(contract.StageAddress, func(h *harness, in contract.Input, out string) string {
			return resultJSON(in, "needs_owner", map[string]any{"question_file": write(h.t, out, "q.md", "What now?")})
		})
		w.a.Runner = loseFirst{w.a.Runner, w, &lost}
		w.a.Git = pushAfterRead{w.a.Git, w, item, &lost, &quiet, &reads}
		w.a.Host = quietFeed{w.a.Host, &quiet}
		stop, resume := core.StateEscalated, 40*time.Minute
		if limited { // the rerun is the fourth run, and starts once the limit is raised
			stop, resume = core.StateWaitingLimit, 4*time.Hour
			w.cfg.SupervisorInterval = 20 * time.Hour
			raised := w.cfg
			w.cfg.DailyRuns, raised.DailyRuns = 3, 9
			w.markAt(20*time.Minute, item, ports.MarkerPaused, true)
			w.markAt(40*time.Minute, item, ports.MarkerPaused, false)
			w.signalAt(3*time.Hour, SignalConfig, ConfigSignal{Config: raised})
		}
		w.env.RegisterDelayedCallback(func() { quiet = false }, 30*time.Minute)
		w.markAt(resume, item, ports.MarkerNeedsOwner, false)
		w.runProject()
		if st := w.rec.states(); reads < 2 || !slices.Contains(st, stop) || st[len(st)-1] != core.StateMerged {
			t.Errorf("limited %t: %d reads, states %v; want %s and the merge", limited, reads, st, stop)
		}
		if len(w.checks) != 2 || w.checks[1].Dir.Head != w.head(branch) {
			t.Errorf("limited %t: %d checks, want the last on the late push", limited, len(w.checks))
		}
	}
}

// TestTECH85_AnOwnersPushOnTopOfACodersIsChecked (#640 D3): a lost address run
// pushed two commits, and the owner pushes while the item is paused. The
// branch's head is checked only while it has one of the coder's commits.
func TestTECH85_AnOwnersPushOnTopOfACodersIsChecked(t *testing.T) {
	for _, c := range []struct {
		name   string
		push   func(w *wfHarness, branch string, before, first ports.Commit)
		checks int
	}{
		{"on top", func(w *wfHarness, branch string, _, _ ports.Commit) {
			w.passGate(w.pushFiles(fake.Owner, branch, nil))
		}, 2},
		{"in place of both", func(w *wfHarness, branch string, before, _ ports.Commit) { w.forcePush(branch, before) }, 1},
		{"in place of the last", func(w *wfHarness, branch string, _, first ports.Commit) { w.forcePush(branch, first) }, 2},
	} {
		t.Run(c.name, func(t *testing.T) {
			w, item, _ := envWF(t)
			branch := "agent/" + string(item)
			var before, first ports.Commit
			w.handle(contract.StageReview, findingThenAddressed())
			w.a.Runner = lostAddress{w.a.Runner, w, item}
			w.handle(contract.StageAddress, func(h *harness, in contract.Input, _ string) string {
				before, first = h.head(branch), h.push(branch)
				h.push(branch)
				return resultJSON(in, "failed", map[string]any{"reason": "no"})
			})
			w.env.RegisterDelayedCallback(func() { c.push(w, branch, before, first) }, 20*time.Minute)
			w.ownerAt(30*time.Minute, item, core.CommandResume)
			w.runProject()
			w.wantStates(core.StateImplementing, core.StateVerifying, core.StateChecking, core.StateInReview, core.StateAddressing,
				core.StatePaused, core.StateVerifying, core.StateChecking, core.StateInReview, core.StateMerging, core.StateMerged)
			if len(w.checks) != c.checks || c.checks == 2 && w.checks[1].Dir.Head != w.head(branch) {
				t.Errorf("%d checks, want %d, the last on the owner's head", len(w.checks), c.checks)
			}
		})
	}
}

// TestTECH85_AReleasedItemsPushIsCheckedWhenItIsClaimedAgain (#640 D7).
func TestTECH85_AReleasedItemsPushIsCheckedWhenItIsClaimedAgain(t *testing.T) {
	w, item, _ := envWF(t)
	branch := "agent/" + string(item)
	w.handle(contract.StageReview, findingThenAddressed())
	w.handle(contract.StageAddress, func(h *harness, in contract.Input, out string) string {
		h.passGate(h.push(branch))
		return limitedThen(1, time.Hour, "claude:me", nil)(h, in, out)
	})
	w.markAt(10*time.Minute, item, ports.MarkerInProgress, false)
	w.markAt(20*time.Minute, item, ports.MarkerReady, true)
	w.runProject()
	w.wantStates(core.StateImplementing, core.StateVerifying, core.StateChecking, core.StateInReview, core.StateAddressing,
		core.StateWaitingLimit, core.StateReleased, core.StateVerifying, core.StateChecking, core.StateInReview, core.StateMerging, core.StateMerged)
	if len(w.checks) != 2 || w.checks[1].Dir.Head != w.head(branch) {
		t.Errorf("%d checks, want the last on the pushed head", len(w.checks))
	}
}

// goneCommit is a repository that no longer gives one commit.
type goneCommit struct {
	GitOps
	c ports.Commit
}

func (g goneCommit) FetchCommit(ctx context.Context, d ports.Dir, repo ports.RepoRef, c ports.Commit) error {
	if c == g.c {
		return ports.ErrNotFound
	}
	return g.GitOps.FetchCommit(ctx, d, repo, c)
}

func TestTECH85_CoderCommits(t *testing.T) {
	h := newHarness(t)
	item := h.item()
	branch := "agent/" + string(item)
	o1 := h.pushFiles(fake.Owner, branch, nil)
	c1, c2 := h.coderPush(item), h.coderPush(item)
	top := h.pushFiles(fake.Owner, branch, nil)
	force := func(onto ports.Commit) ports.Commit { h.forcePush(branch, onto); return h.head(branch) }
	kept, replaced := force(c1), force(o1)
	push := func(c ports.Commit, after ...string) core.CoderPush {
		return core.CoderPush{Head: string(c), After: after}
	}
	list := func(cs ...ports.Commit) (out []string) {
		for _, c := range cs {
			out = append(out, string(c))
		}
		return out
	}
	git := h.a.Git
	for _, c := range []struct {
		name         string
		head, passed ports.Commit
		gone         ports.Commit
		push         core.CoderPush
		want         CoderCommitsReport
	}{
		{"the coder's own head", c2, "", "", push(c2, string(o1)), CoderCommitsReport{Contains: list(c2), Needs: true}},
		{"the owner's on top", top, "", "", push(c2, string(o1)), CoderCommitsReport{Contains: list(c2), Needs: true}},
		{"the first commit of the push is left", kept, "", "", push(c2, string(o1)), CoderCommitsReport{Needs: true}},
		{"that one passed", kept, c1, "", push(c2, string(o1)), CoderCommitsReport{}},
		{"the push was replaced", replaced, "", "", push(c2, string(o1)), CoderCommitsReport{}},
		{"the owner's earlier commit isn't the coder's", o1, "", "", push(c2, string(o1)), CoderCommitsReport{}},
		{"a later head passed", top, top, "", push(c2, string(o1)), CoderCommitsReport{Settled: list(c2)}},
		{"no new push", top, "", "", push(o1, string(top)), CoderCommitsReport{Settled: list(o1)}},
		{"nobody can tell", replaced, "", c2, push(c2, string(o1)), CoderCommitsReport{Contains: list(c2), Needs: true}},
		{"an earlier head is gone", top, "", o1, push(c2, string(o1)), CoderCommitsReport{Contains: list(c2), Needs: true}},
	} {
		h.a.Git = goneCommit{git, c.gone}
		got, err := h.a.CoderCommits(t.Context(), CoderCommitsRequest{Head: string(c.head), Passed: string(c.passed), Unchecked: []core.CoderPush{c.push}})
		if err != nil || !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %+v, %v; want %+v", c.name, got, err, c.want)
		}
	}
	h.a.Workspace = goneTree{h.a.Workspace}
	if got, err := h.a.CoderCommits(t.Context(), CoderCommitsRequest{Head: string(top), Unchecked: []core.CoderPush{push(c2)}}); err != nil || !got.Gone {
		t.Errorf("the head is gone: %+v, %v", got, err)
	}
}

type goneTree struct{ ports.Workspace }

func (goneTree) Prepare(context.Context, ports.RepoRef, ports.Branch) (ports.Dir, error) {
	return ports.Dir{}, ports.ErrNotFound
}

// TestFR13AC5_AForksHeadMovesWhileItIsChecking (#640, review R15): the item
// adopted a change from a fork, and a commit is pushed to the fork while the
// gates are pending. The repository doesn't have that commit. The escalation
// still names the fork.
func TestFR13AC5_AForksHeadMovesWhileItIsChecking(t *testing.T) {
	w, item, _ := envWF(t)
	w.a.Workspace = goneTree{w.a.Workspace} // the only commits asked for are the fork's
	branch := fake.Owner.Login + ":patch"
	w.pushFiles(fake.Owner, branch, nil) // its gate has no result
	if _, err := w.f.OpenChange(fake.Owner, item, branch); err != nil {
		t.Fatal(err)
	}
	w.env.RegisterDelayedCallback(func() { w.pushFiles(fake.Owner, branch, nil) }, 10*time.Minute)
	w.closedLater(item)
	w.runProject()
	w.wantStates(core.StateChecking, core.StateVerifying, core.StateEscalated, core.StateClosed)
	esc := eventsOf(statusRecords(t, w.harness, item), contract.EventEscalate)
	if len(esc) != 1 || string(esc[0].Reason) != core.ReasonForkChange || !slices.Equal(esc[0].TrustCauses, []string{core.CauseFork}) || len(w.checks) != 0 {
		t.Errorf("escalations %+v, %d checks; want one with fork_change and no check", esc, len(w.checks))
	}
}
