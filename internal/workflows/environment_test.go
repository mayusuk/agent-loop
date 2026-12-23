package workflows

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/internal/adapters/fake"
	"github.com/mayusuk/agent-loop/internal/core"
	"github.com/mayusuk/agent-loop/internal/ports"
)

// fakeBuilder records the builds asked for, and the tokens live at each.
type fakeBuilder struct {
	h     *harness
	asked []ports.EnvironmentBuild
	live  int
	next  func(ctx context.Context, b ports.EnvironmentBuild) (string, error)
}

func (f *fakeBuilder) BuildEnvironment(ctx context.Context, b ports.EnvironmentBuild) (string, error) {
	f.asked = append(f.asked, b)
	f.live += len(f.h.sec.live())
	if f.next != nil {
		return f.next(ctx, b)
	}
	return "agent-loop-env/p:0123", nil
}

// envHarness is a harness whose stages run in the project's environment. The
// trees records each prepared tree's commit.
func envHarness(t *testing.T) (*harness, *fakeBuilder, map[string]ports.Commit) {
	h := mintHarness(t)
	for n, s := range h.a.Stages {
		s.Runner = "docker"
		h.a.Stages[n] = s
	}
	h.a.Environment = &contract.Environment{Dockerfile: "agent/Dockerfile", Context: "agent", Check: []string{"true"}}
	b := &fakeBuilder{h: h}
	h.a.Environments = b
	trees := map[string]ports.Commit{}
	h.a.Workspace = treeWS{h.a.Workspace, trees}
	return h, b, trees
}

type treeWS struct {
	ports.Workspace
	trees map[string]ports.Commit
}

func (w treeWS) Prepare(ctx context.Context, repo ports.RepoRef, b ports.Branch) (ports.Dir, error) {
	d, err := w.Workspace.Prepare(ctx, repo, b)
	w.trees[d.Path] = d.Head
	return d, err
}

func noDockerfile(context.Context, ports.EnvironmentBuild) (string, error) {
	return "", &ports.EnvironmentError{Reason: "agent/Dockerfile doesn't exist in the repository", NoDockerfile: true}
}

// failedWith checks that the run failed without its handler, and why.
func failedWith(t *testing.T, h *harness, rep StageReport, runs int, want string) {
	t.Helper()
	if rep.Result == nil || rep.Result.Outcome != contract.OutcomeFailed || !strings.Contains(rep.Result.Reason, want) {
		t.Fatalf("report = %+v, want failed with %q", rep.Result, want)
	}
	if len(h.runs) != runs {
		t.Error("the handler ran")
	}
}

func TestD53_ADockerStageWithNoImageRunsInTheProjectsEnvironment(t *testing.T) {
	h, b, trees := envHarness(t)
	h.implemented(h.item())
	if len(b.asked) != 1 || len(h.runs) != 1 || h.runs[0].Image != "agent-loop-env/p:0123" {
		t.Fatalf("builds %+v, runs %+v", b.asked, h.runs)
	}
	got := b.asked[0]
	if got.Project != "p" || got.Dockerfile != "agent/Dockerfile" || got.Context != "agent" || got.RunID != h.runs[0].RunID ||
		got.LogPath != h.runs[0].LogPath || got.Tree != h.runs[0].Dir.Path || trees[got.Tree] != h.head("main") {
		t.Errorf("build = %+v", got)
	}
	if b.live != 0 {
		t.Errorf("%d tokens were live during the build", b.live)
	}
}

func TestD53_AStageWithItsOwnImageBuildsNothing(t *testing.T) {
	h, b, _ := envHarness(t)
	s := h.a.Stages[contract.StageImplement]
	s.Image = "ghcr.io/o/r:1"
	h.a.Stages[contract.StageImplement] = s
	h.implemented(h.item())
	if len(b.asked) != 0 || h.runs[0].Image != "ghcr.io/o/r:1" {
		t.Errorf("builds %+v, image %q", b.asked, h.runs[0].Image)
	}
}

// TestD53_AFailedBuildFailsTheRun: the handler doesn't start and no token is
// issued. A fault of the host is an error instead, which uses no attempt.
func TestD53_AFailedBuildFailsTheRun(t *testing.T) {
	h, b, _ := envHarness(t)
	b.next = func(context.Context, ports.EnvironmentBuild) (string, error) {
		return "", &ports.EnvironmentError{Reason: "docker build failed: exit status 1"}
	}
	rep := h.run(h.req(h.item(), core.RunStage{Stage: contract.StageImplement}), nil)
	failedWith(t, h, rep, 0, "the project environment didn't build: docker build failed: exit status 1")
	if rep.LogPath == "" || len(h.sec.issued) != 0 || len(h.coder) != 0 || !rep.Result.NotStarted {
		t.Errorf("log %q, %d tokens, coder runs %v, result %+v", rep.LogPath, len(h.sec.issued), h.coder, rep.Result)
	}

	b.next = func(context.Context, ports.EnvironmentBuild) (string, error) { return "", errors.New("daemon too old") }
	if rep, err := h.a.RunStage(context.Background(), h.req(h.item(), core.RunStage{Stage: contract.StageImplement})); err == nil || !strings.Contains(err.Error(), "daemon too old") {
		t.Errorf("report %+v, err %v; want an error", rep, err)
	}
}

func TestD53_ABuildCountsAgainstTheTimeLimit(t *testing.T) {
	h, b, _ := envHarness(t)
	s := h.a.Stages[contract.StageImplement]
	s.TimeLimit = 30 * time.Millisecond
	h.a.Stages[contract.StageImplement] = s
	beats := make(chan struct{}, 100)
	h.a.HeartbeatEvery, h.a.Heartbeat = time.Millisecond, func(context.Context) {
		select {
		case beats <- struct{}{}:
		default:
		}
	}
	b.next = func(ctx context.Context, _ ports.EnvironmentBuild) (string, error) {
		<-beats // the activity stays alive during the build
		<-ctx.Done()
		return "", ctx.Err()
	}
	if rep := h.run(h.req(h.item(), core.RunStage{Stage: contract.StageImplement}), nil); rep.TimedOut == nil || rep.LogPath == "" {
		t.Fatalf("report = %+v, want timed out", rep)
	}

	// The end of the activity itself is no time limit.
	s.TimeLimit = time.Hour
	h.a.Stages[contract.StageImplement] = s
	ctx, cancel := context.WithCancel(context.Background())
	b.next = func(ctx context.Context, _ ports.EnvironmentBuild) (string, error) {
		cancel()
		<-ctx.Done()
		return "", ctx.Err()
	}
	if _, err := h.a.RunStage(ctx, h.req(h.item(), core.RunStage{Stage: contract.StageImplement})); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want context.Canceled", err)
	}
}

func TestD53_AMintUsesTheBaseTipsEnvironment(t *testing.T) {
	h, b, trees := envHarness(t)
	h.pushFiles(fake.Owner, "agent/plan/mint-1", map[string]string{"x": "y"}) // left by an earlier attempt
	h.run(h.mintReq("mint-1"), func(_ *harness, in contract.Input, _ string) string {
		return resultJSON(in, "failed", map[string]any{"reason": "no"})
	})
	if len(b.asked) != 1 || trees[b.asked[0].Tree] != h.head("main") || h.head("main") == h.head("agent/plan/mint-1") {
		t.Fatalf("builds = %+v", b.asked)
	}
	if len(h.runs) != 1 || h.runs[0].Dir.Path == b.asked[0].Tree {
		t.Error("the mint must run in its own branch's tree")
	}
}

// TestD53_ACommitWithNoDockerfileUsesTheBaseTips: only a missing Dockerfile
// falls back, once, and the log is told.
func TestD53_ACommitWithNoDockerfileUsesTheBaseTips(t *testing.T) {
	h, b, trees := envHarness(t)
	ch := h.implemented(h.item())
	b.asked = nil
	review := core.RunStage{Stage: contract.StageReview, Change: string(ch.Ref), Head: string(ch.Head),
		Review: &core.ReviewSpec{Round: 1, Kind: contract.KindRound, Commit: string(ch.Head)}}
	b.next = func(ctx context.Context, e ports.EnvironmentBuild) (string, error) {
		if trees[e.Tree] == ch.Head {
			return noDockerfile(ctx, e)
		}
		return "agent-loop-env/p:base", nil
	}
	h.run(h.req("1", review), func(_ *harness, in contract.Input, _ string) string {
		return resultJSON(in, "failed", map[string]any{"reason": "no"})
	})
	if len(b.asked) != 2 || trees[b.asked[0].Tree] != ch.Head || trees[b.asked[1].Tree] != h.head("main") || !strings.Contains(b.asked[1].Note, "uses the environment of main") {
		t.Fatalf("builds = %+v", b.asked)
	}
	if got := h.runs[len(h.runs)-1].Image; got != "agent-loop-env/p:base" {
		t.Errorf("image = %q", got)
	}

	runs := len(h.runs)
	b.asked, b.next = nil, noDockerfile
	failedWith(t, h, h.run(h.req("1", review), nil), runs, "agent/Dockerfile doesn't exist")
	b.asked, b.next = nil, func(context.Context, ports.EnvironmentBuild) (string, error) {
		return "", &ports.EnvironmentError{Reason: "bad"}
	}
	failedWith(t, h, h.run(h.req("1", review), nil), runs, "bad")
	if len(b.asked) != 1 {
		t.Errorf("%d builds: only a missing Dockerfile falls back", len(b.asked))
	}
}

// TestFR13AC5_ABranchWithNoChangeIsCheckedToo: an implement run whose branch
// has commits and no change builds from them only when they are trusted.
func TestFR13AC5_ABranchWithNoChangeIsCheckedToo(t *testing.T) {
	h, b, _ := envHarness(t)
	item := h.item()
	head := h.pushFiles(fake.Owner, "agent/"+string(item), map[string]string{"x": "y"})
	host := &trustHost{CodeHost: h.a.Host, reps: []ports.TrustReport{changedRuleset(head)}}
	h.a.Host = host
	req := h.req(item, core.RunStage{Stage: contract.StageImplement})
	if rep := h.run(req, nil); rep.Refused == nil || !slices.Equal(rep.Refused.Report.Commits, []string{string(head)}) || len(b.asked) != 0 {
		t.Fatalf("report = %+v, builds %+v; want refused", rep, b.asked)
	}
	req.Run.Head = "h0" // the workflow checked another head
	if rep := h.run(req, nil); rep.Moved == nil || rep.Moved.Head != string(head) || len(b.asked) != 0 {
		t.Fatalf("report = %+v, builds %+v; want moved", rep, b.asked)
	}
	host.reps, req.Run.Head = []ports.TrustReport{{Head: head}}, string(head)
	h.run(req, implementer("agent/"+string(item)))
	if len(b.asked) != 1 || len(h.runs) != 1 {
		t.Fatalf("%d builds, %d runs of a trusted branch", len(b.asked), len(h.runs))
	}
}

// envReview is a harness with an open change to review in the environment,
// and a code host whose trust reports the test sets.
func envReview(t *testing.T) (*harness, *fakeBuilder, *trustHost, ports.Change, StageRequest) {
	h, b, _ := envHarness(t)
	ch := h.implemented(h.item())
	b.asked = nil
	host := &trustHost{CodeHost: h.a.Host}
	h.a.Host = host
	return h, b, host, ch, h.req("1", core.RunStage{Stage: contract.StageReview, Change: string(ch.Ref), Head: string(ch.Head),
		Review: &core.ReviewSpec{Round: 1, Kind: contract.KindRound, Commit: string(ch.Head)}})
}

func refuseToReview(*harness, contract.Input, string) string { return "" }

// notStarted checks that nothing was built and no handler ran after the
// implement run's.
func notStarted(t *testing.T, h *harness, b *fakeBuilder) {
	t.Helper()
	if len(b.asked) != 0 || len(h.runs) != 1 {
		t.Errorf("builds %+v, %d runs; want none", b.asked, len(h.runs)-1)
	}
}

// TestFR13AC5_AnUntrustedCommitIsRefusedNotFailed: the worker checks the
// tree's commit before every build, also for a run the workflow asked no
// check for, and an untrusted one goes back to the core as TrustRefused, so
// it escalates instead of using attempts (TECHNICAL-SPEC §8.3).
func TestFR13AC5_AnUntrustedCommitIsRefusedNotFailed(t *testing.T) {
	h, b, host, ch, req := envReview(t)
	host.reps = []ports.TrustReport{changedRuleset(ch.Head)}
	rep := h.run(req, refuseToReview)
	if rep.Result != nil || rep.Refused == nil || rep.Event().Name() != "trust_refused" {
		t.Fatalf("report = %+v, want refused", rep)
	}
	if r := rep.Refused; r.RunID != req.Run.RunID || !slices.Equal(r.Report.Commits, []string{string(ch.Head)}) || !slices.Equal(r.Report.Causes, []string{core.CauseRulesetChanged}) {
		t.Errorf("refused = %+v", r)
	}
	notStarted(t, h, b)

	// The owner's approval lets the same commit be built, whether or not the
	// workflow made a check of its own.
	req.Run.Approved = []string{string(ch.Head)}
	h.run(req, refuseToReview)
	if len(b.asked) != 1 || len(h.runs) != 2 {
		t.Errorf("%d builds, %d runs after the approval", len(b.asked), len(h.runs)-1)
	}
	// It covers only that commit.
	b.asked, h.runs = nil, h.runs[:1]
	host.reps = []ports.TrustReport{changedRuleset(ch.Head, "other")}
	if rep := h.run(req, refuseToReview); rep.Refused == nil {
		t.Errorf("report = %+v", rep)
	}
	notStarted(t, h, b)

	// A fork is refused on any head: its branch isn't in the repository.
	host.reps = []ports.TrustReport{{Head: "forkhead", Causes: []ports.TrustCause{ports.TrustFork}, Commits: []ports.Commit{"forkhead"}}}
	if rep := h.run(req, refuseToReview); rep.Refused == nil {
		t.Errorf("fork: report = %+v", rep)
	}
	notStarted(t, h, b)
}

// TestFR13AC5_OnlyTheCheckedCommitIsBuilt: a report about another commit than
// the tree's never lets the tree be built, whatever it says.
func TestFR13AC5_OnlyTheCheckedCommitIsBuilt(t *testing.T) {
	t.Run("the branch was forced back", func(t *testing.T) {
		// The tree is at h2, and the check reads the clean h1.
		h, b, host, ch, req := envReview(t)
		h.heads[ch.Branch] = "h1"
		host.reps = []ports.TrustReport{{Head: "h1"}}
		rep := h.run(req, refuseToReview)
		if rep.Moved == nil || rep.Moved.Head != "h1" || rep.Moved.RunID != req.Run.RunID || rep.Event().Name() != "run_moved" || rep.Result != nil {
			t.Fatalf("report = %+v, want moved to h1", rep)
		}
		notStarted(t, h, b)
	})
	t.Run("a push after the workflow's check", func(t *testing.T) {
		// An address run's tree is at the branch's tip, later than the head
		// the run was started for.
		h, b, host, ch, req := envReview(t)
		tip := h.pushFiles(fake.Owner, ch.Branch, map[string]string{"x": "y"})
		req.Run = core.RunStage{RunID: "r", Attempt: 1, Stage: contract.StageAddress, Change: string(ch.Ref), Head: string(ch.Head), Trust: &core.TrustCheck{},
			Address: &core.AddressSpec{Mode: contract.ModeFindings}}
		rep := h.run(req, refuseToReview)
		if rep.Moved == nil || rep.Moved.Head != string(tip) || host.asked != 0 {
			t.Fatalf("report = %+v, want moved to %s", rep, tip)
		}
		notStarted(t, h, b)
	})
	t.Run("a code host that lags", func(t *testing.T) {
		h, b, host, ch, req := envReview(t)
		host.reps = []ports.TrustReport{{Head: "before"}, {Head: ch.Head}}
		h.run(req, refuseToReview)
		if host.asked != 2 || len(b.asked) != 1 {
			t.Errorf("%d checks, %d builds; want the second report to count", host.asked, len(b.asked))
		}
	})
	t.Run("a code host that goes on lagging", func(t *testing.T) {
		h, b, host, _, req := envReview(t)
		host.reps = []ports.TrustReport{{Head: "before"}}
		shortLimit(h, contract.StageReview)
		if rep := h.run(req, refuseToReview); rep.TimedOut == nil {
			t.Errorf("report = %+v; want the run's time limit", rep)
		}
		notStarted(t, h, b)
	})
	t.Run("a check that fails", func(t *testing.T) {
		h, b, host, _, req := envReview(t)
		host.err = ports.ErrPermission
		if _, err := h.a.RunStage(context.Background(), req); !errors.Is(err, ports.ErrPermission) {
			t.Errorf("err = %v", err)
		}
		notStarted(t, h, b)
	})
	t.Run("a branch that is gone", func(t *testing.T) {
		h, b, host, ch, req := envReview(t)
		host.reps = []ports.TrustReport{{Head: "before"}}
		delete(h.heads, ch.Branch)
		if _, err := h.a.RunStage(context.Background(), req); !errors.Is(err, ports.ErrNotFound) {
			t.Errorf("err = %v", err)
		}
		notStarted(t, h, b)
	})
}

// TestFR13AC5_AHandlerRunsOnlyOnTheCheckedCommit: a run that the core asked
// the trust check for starts only when a report is about its own tree's
// commit, also outside an environment.
func TestFR13AC5_AHandlerRunsOnlyOnTheCheckedCommit(t *testing.T) {
	setup := func(t *testing.T) (*harness, *trustHost, ports.Change, StageRequest) {
		h := newHarness(t)
		ch := h.implemented(h.item())
		host := &trustHost{CodeHost: h.a.Host}
		h.a.Host = host
		return h, host, ch, h.req("1", core.RunStage{RunID: "r", Attempt: 1, Stage: contract.StageAddress, Change: string(ch.Ref), Head: string(ch.Head),
			Trust: &core.TrustCheck{}, Address: &core.AddressSpec{Mode: contract.ModeFindings}})
	}
	failed := func(_ *harness, in contract.Input, _ string) string {
		return resultJSON(in, "failed", map[string]any{"reason": "no"})
	}
	t.Run("checked", func(t *testing.T) {
		h, host, ch, req := setup(t)
		host.reps = []ports.TrustReport{{Head: "before"}, {Head: ch.Head}}
		if h.run(req, failed); len(h.runs) != 2 || host.asked != 2 {
			t.Errorf("%d runs, %d checks; want the second report to count", len(h.runs)-1, host.asked)
		}
	})
	t.Run("checked by the workflow", func(t *testing.T) {
		h, host, ch, req := setup(t)
		req.Checked = string(ch.Head)
		if h.run(req, failed); len(h.runs) != 2 || host.asked != 0 {
			t.Errorf("%d runs, %d checks; want no second check", len(h.runs)-1, host.asked)
		}
	})
	t.Run("untrusted", func(t *testing.T) {
		h, host, ch, req := setup(t)
		req.Checked = string(ch.Head)
		// The workflow's check saw a trusted head, and this one came after.
		tip := h.pushFiles(fake.Owner, ch.Branch, map[string]string{"x": "y"})
		host.reps = []ports.TrustReport{changedRuleset(tip)}
		if rep := h.run(req, refuseToReview); rep.Refused == nil || !slices.Equal(rep.Refused.Report.Commits, []string{string(tip)}) {
			t.Errorf("report = %+v, want refused", rep)
		}
		if len(h.runs) != 1 || len(h.sec.live()) != 0 {
			t.Error("the handler ran, or a token is live")
		}
	})
	t.Run("a crash rerun finds its own push", func(t *testing.T) {
		// It goes on from there, as before.
		h, host, ch, req := setup(t)
		host.reps = []ports.TrustReport{{Head: h.pushFiles(fake.Owner, ch.Branch, map[string]string{"x": "y"})}}
		if rep := h.run(req, failed); rep.Moved != nil || len(h.runs) != 2 {
			t.Errorf("report = %+v, %d runs", rep, len(h.runs)-1)
		}
	})
	t.Run("a code host that lags a push for a while", func(t *testing.T) {
		// More reads than a.retry makes: a push is no fault of the host, so
		// it must not count as a crash.
		h, host, ch, req := setup(t)
		tip := h.pushFiles(fake.Owner, ch.Branch, map[string]string{"x": "y"})
		req.Checked = string(ch.Head)
		host.reps = append(slices.Repeat([]ports.TrustReport{{Head: ch.Head}}, 6), ports.TrustReport{Head: tip})
		if rep := h.run(req, failed); rep.Result == nil || len(h.runs) != 2 || host.asked != 7 {
			t.Errorf("report = %+v, %d runs, %d checks; want one run after the seventh", rep, len(h.runs)-1, host.asked)
		}
	})
	t.Run("a code host that lags to the time limit", func(t *testing.T) {
		h, host, ch, req := setup(t)
		h.pushFiles(fake.Owner, ch.Branch, map[string]string{"x": "y"})
		req.Checked = string(ch.Head)
		host.reps = []ports.TrustReport{{Head: ch.Head}}
		shortLimit(h, contract.StageAddress)
		beats := make(chan struct{}, 1)
		h.a.HeartbeatEvery = time.Millisecond
		h.a.Heartbeat = func(context.Context) {
			select {
			case beats <- struct{}{}:
			default:
			}
		}
		if rep := h.run(req, refuseToReview); rep.TimedOut == nil || rep.TimedOut.RunID != "r" || len(h.runs) != 1 {
			t.Errorf("report = %+v, %d runs; want the time limit and no handler", rep, len(h.runs)-1)
		}
		if len(beats) == 0 {
			t.Error("the wait sent no heartbeat, so it would end as a lost worker")
		}
	})
	t.Run("a stopped run", func(t *testing.T) {
		h, host, ch, req := setup(t)
		host.reps = []ports.TrustReport{{Head: "before"}}
		ctx, cancel := context.WithCancel(context.Background())
		h.a.Host = &pushedBeforeTrust{CodeHost: host, push: cancel}
		h.next = refuseToReview
		if rep, err := h.a.RunStage(ctx, req); !errors.Is(err, context.Canceled) || len(h.runs) != 1 {
			t.Errorf("report = %+v, err = %v on %s", rep, err, ch.Head)
		}
	})
	t.Run("a check that fails", func(t *testing.T) {
		h, host, _, req := setup(t)
		host.err = ports.ErrTransient
		if _, err := h.a.RunStage(context.Background(), req); !errors.Is(err, ports.ErrTransient) || host.asked != 3 || len(h.runs) != 1 {
			t.Errorf("err = %v after %d checks; want a fault of the host after 3", err, host.asked)
		}
	})
	t.Run("the head moved again", func(t *testing.T) {
		h, host, ch, req := setup(t)
		host.reps = []ports.TrustReport{{Head: "h1"}}
		// After the tree was made at ch.Head.
		h.a.Host = &pushedBeforeTrust{CodeHost: host, push: func() { h.heads[ch.Branch] = "h1" }}
		if rep := h.run(req, refuseToReview); rep.Moved == nil || rep.Moved.Head != "h1" || len(h.runs) != 1 {
			t.Errorf("report = %+v, want moved to h1", rep)
		}
	})
}

// shortLimit gives the stage a time limit that a test can wait for.
func shortLimit(h *harness, st contract.Stage) {
	sc := h.a.Stages[st]
	sc.TimeLimit = 50 * time.Millisecond
	h.a.Stages[st] = sc
}

// TestFR5AC8_AGateFixRunsOnlyOnTheHeadItsGatesFailedOn: whatever commit was
// checked and whatever the runner, a gate fix whose tree is at another head
// goes back to the core with no handler started.
func TestFR5AC8_AGateFixRunsOnlyOnTheHeadItsGatesFailedOn(t *testing.T) {
	for _, tc := range []struct {
		name                                 string
		runner, image                        string
		push                                 bool
		gatesOnOld, startedOnNew, checkedNew bool
		moved                                bool
	}{
		{name: "the same head", gatesOnOld: true},
		{name: "a push after the workflow's check", push: true, gatesOnOld: true, moved: true},
		{name: "a push before the workflow's check", push: true, gatesOnOld: true, checkedNew: true, moved: true},
		{name: "a rerun that starts on the pushed head", push: true, gatesOnOld: true, startedOnNew: true, checkedNew: true, moved: true},
		{name: "a stage with its own image", runner: "docker", image: "own", push: true, gatesOnOld: true, checkedNew: true, moved: true},
		{name: "no recorded head of the gates", push: true, checkedNew: true, moved: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			ch := h.implemented(h.item())
			sc := h.a.Stages[contract.StageAddress]
			sc.Runner, sc.Image = tc.runner, tc.image
			h.a.Stages[contract.StageAddress] = sc
			tip := ch.Head
			if tc.push {
				tip = h.pushFiles(fake.Owner, ch.Branch, map[string]string{"x": "y"})
			}
			pick := func(newer bool) string {
				if newer {
					return string(tip)
				}
				return string(ch.Head)
			}
			ad := &core.AddressSpec{Mode: contract.ModeGateFailed, FailedGates: []contract.FailedGate{{Name: "ci"}}}
			if tc.gatesOnOld {
				ad.GatesHead = string(ch.Head)
			}
			req := h.req("1", core.RunStage{Stage: contract.StageAddress, Change: string(ch.Ref), Head: pick(tc.startedOnNew), Trust: &core.TrustCheck{}, Address: ad})
			req.Checked = pick(tc.checkedNew)
			rep := h.run(req, func(_ *harness, in contract.Input, _ string) string {
				return resultJSON(in, "failed", map[string]any{"reason": "no"})
			})
			if !tc.moved {
				if rep.Moved != nil || len(h.runs) != 2 {
					t.Fatalf("report = %+v, %d runs; want the handler to run", rep, len(h.runs)-1)
				}
				return
			}
			if rep.Moved == nil || rep.Moved.Head != string(tip) || rep.Moved.RunID != req.Run.RunID || len(h.runs) != 1 {
				t.Fatalf("report = %+v, %d runs; want moved to %s and no handler", rep, len(h.runs)-1, tip)
			}
		})
	}
}

// TestFR5AC8_AGateFixThatPushedAndFailedReadsTheNewGates: with no
// environment, a gate fix pushes and reports failed. The retry doesn't start
// with the old head's failed gate: the new head's gates pass, so the review
// comes next.
func TestFR5AC8_AGateFixThatPushedAndFailedReadsTheNewGates(t *testing.T) {
	w := newWF(t)
	item := w.item()
	branch := "agent/" + string(item)
	w.handle(contract.StageImplement, failingCI(branch))
	w.handle(contract.StageAddress, func(h *harness, in contract.Input, out string) string {
		if err := h.f.SetGate(h.push(branch), "ci", ports.GatePass); err != nil {
			h.t.Errorf("gate: %v", err)
		}
		return resultJSON(in, "failed", map[string]any{"reason": "no"})
	})
	w.handle(contract.StageReview, approving())
	w.runProject()
	want := []core.State{core.StateImplementing, core.StateChecking, core.StateAddressing, core.StateChecking, core.StateInReview, core.StateMerging, core.StateMerged}
	if states := slices.Compact(w.rec.states()); !slices.Equal(states, want) {
		t.Errorf("states %v, want %v", states, want)
	}
	if w.ran[contract.StageAddress] != 1 {
		t.Errorf("%d gate fixes ran, want 1", w.ran[contract.StageAddress])
	}
}

// pushedAfterTrust pushes once, right after a trust report was made.
type pushedAfterTrust struct {
	ports.CodeHost
	once sync.Once
	push func()
}

func (h *pushedAfterTrust) Trust(ctx context.Context, ref ports.ChangeRef) (ports.TrustReport, error) {
	r, err := h.CodeHost.Trust(ctx, ref)
	h.once.Do(h.push)
	return r, err
}

// TestFR13AC5_APushAfterTheWorkflowsCheckIsCheckedToo: an outside push lands
// between the workflow's trust check and the address run's tree. The run is
// refused before its handler starts, and the item escalates.
func TestFR13AC5_APushAfterTheWorkflowsCheckIsCheckedToo(t *testing.T) {
	s := newScenario(t)
	it := s.newItem("A")
	s.a.Host = &pushedAfterTrust{CodeHost: s.a.Host, push: func() { s.outsidePush(branchOf(it)) }}
	s.on(it, contract.StageImplement, s.impl())
	s.on(it, contract.StageReview, s.rev(review{add: []newF{{score: 4}}}))
	s.on(it, contract.StageAddress, s.addr(address{push: true, finding: func(string) contract.ReplyKind { return contract.ReplyFixed }}))
	s.on(it, contract.StageReview, s.rev(review{findings: map[string]contract.FindingStatus{"F1": contract.StatusAddressed}}))
	s.at(30*time.Minute, func() {
		if row := s.lastRow(it); row.State != core.StateEscalated || slices.Contains(s.stagesOf(it), contract.StageAddress) {
			t.Errorf("A is %s after %v, want escalated with no address run", row.State, s.stagesOf(it))
		}
		s.must(s.f.SetMarker(fake.Owner, it, ports.MarkerNeedsOwner, false))
	})
	s.runProject()
	if states := s.itemStates(it); states[len(states)-1] != core.StateMerged {
		t.Fatalf("states %v, want merged after the owner's resume", states)
	}
	if _, results := s.rec.stages(); !slices.Contains(results, "untrusted") {
		t.Errorf("results %v", results)
	}
}

// TestFR13AC6_AnOlderItemInAnEnvironment runs an item whose policy has no
// environment, as one that started before the project had one: its review is
// refused by the worker, the item escalates from in_review without using an
// attempt, and the owner's resume approves the commit, so the review runs and
// the item merges (TECHNICAL-SPEC §8.3, §8.5 "Older items").
func TestFR13AC6_AnOlderItemInAnEnvironment(t *testing.T) {
	s := envScenario(t)
	s.a.Host = untrustedChanges{s.a.Host}
	it := s.newItem("A")
	s.on(it, contract.StageImplement, s.impl())
	s.on(it, contract.StageReview, s.clean())
	s.at(30*time.Minute, func() {
		if row := s.lastRow(it); row.State != core.StateEscalated {
			t.Errorf("A is %s, want escalated", row.State)
		}
		if n := len(s.stagesOf(it)); n != 1 {
			t.Errorf("%d handlers ran, want the implement only", n)
		}
		s.must(s.f.SetMarker(fake.Owner, it, ports.MarkerNeedsOwner, false))
	})
	s.runProject()
	if states := s.itemStates(it); states[len(states)-1] != core.StateMerged {
		t.Fatalf("states %v, want merged", states)
	}
	if got, want := s.stagesOf(it), []contract.Stage{contract.StageImplement, contract.StageReview}; !slices.Equal(got, want) {
		t.Errorf("stages %v, want %v", got, want)
	}
	if _, results := s.rec.stages(); !slices.Equal(results, []string{"done", "untrusted", "done"}) {
		t.Errorf("results %v", results)
	}
	if n := len(s.rec.starts); n != 3 || s.rec.starts[1].Attempt != 1 || s.rec.starts[2].Attempt != 1 {
		t.Errorf("starts %+v", s.rec.starts)
	}
}

// TestD53_AHeadThatMovedBeforeTheBuildIsReviewed: a push lands between the
// review's start and the worker's check, so the review starts again on the
// new head, with the same attempt and no build of the old one.
func TestD53_AHeadThatMovedBeforeTheBuildIsReviewed(t *testing.T) {
	s := envScenario(t)
	it := s.newItem("A")
	host := &pushedBeforeTrust{CodeHost: s.a.Host, push: func() {
		_, err := s.f.Push(fake.Owner, branchOf(it))
		s.must(err)
	}}
	s.a.Host = host
	s.on(it, contract.StageImplement, s.impl())
	s.on(it, contract.StageReview, s.clean())
	s.runProject()
	if states := s.itemStates(it); states[len(states)-1] != core.StateMerged {
		t.Fatalf("states %v, want merged", states)
	}
	if _, results := s.rec.stages(); !slices.Equal(results, []string{"done", "head_moved", "done"}) {
		t.Errorf("results %v", results)
	}
	if n := len(s.rec.starts); n != 3 || s.rec.starts[2].Attempt != 1 {
		t.Errorf("starts %+v", s.rec.starts)
	}
	tip, err := s.f.BranchHead(branchOf(it))
	s.must(err)
	if got := s.ins[len(s.ins)-1].Review.Commit; got != string(tip) {
		t.Errorf("reviewed %s, want the new head %s", got, tip)
	}
}

// envScenario is a scenario whose stages run in the project's environment,
// with a policy that has none.
func envScenario(t *testing.T) *scen {
	s := newScenario(t)
	for n, c := range s.a.Stages {
		c.Runner = "docker"
		s.a.Stages[n] = c
	}
	s.a.Environment = &contract.Environment{Dockerfile: "Dockerfile", Context: ".", Check: []string{"true"}}
	s.a.Environments = &fakeBuilder{h: s.harness}
	return s
}

// pushedBeforeTrust pushes once, just before the first check.
type pushedBeforeTrust struct {
	ports.CodeHost
	once sync.Once
	push func()
}

func (h *pushedBeforeTrust) Trust(ctx context.Context, ref ports.ChangeRef) (ports.TrustReport, error) {
	h.once.Do(h.push)
	return h.CodeHost.Trust(ctx, ref)
}

// changedRuleset is an untrusted report on head that names it and more.
func changedRuleset(head ports.Commit, more ...ports.Commit) ports.TrustReport {
	return ports.TrustReport{Head: head, Causes: []ports.TrustCause{ports.TrustRulesetChanged}, Commits: append([]ports.Commit{head}, more...)}
}

// untrustedChanges reports each change's head untrusted.
type untrustedChanges struct{ ports.CodeHost }

func (h untrustedChanges) Trust(ctx context.Context, ref ports.ChangeRef) (ports.TrustReport, error) {
	r, err := h.CodeHost.Trust(ctx, ref)
	return changedRuleset(r.Head), err
}

// trustHost answers Trust with reps in turn, the last one from then on.
type trustHost struct {
	ports.CodeHost
	asked int
	reps  []ports.TrustReport
	err   error
}

func (h *trustHost) Trust(context.Context, ports.ChangeRef) (ports.TrustReport, error) {
	h.asked++
	if h.err != nil {
		return ports.TrustReport{}, h.err
	}
	return h.reps[min(h.asked, len(h.reps))-1], nil
}

func (h *trustHost) TrustBranch(ctx context.Context, _ string, _ ports.Commit, _ time.Time) (ports.TrustReport, error) {
	return h.Trust(ctx, "")
}
