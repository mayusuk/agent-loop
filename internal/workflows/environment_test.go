package workflows

import (
	"context"
	"errors"
	"strings"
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
	if rep.LogPath == "" || len(h.sec.issued) != 0 || len(h.coder) != 0 {
		t.Errorf("log %q, %d tokens, coder runs %v", rep.LogPath, len(h.sec.issued), h.coder)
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
	review := core.RunStage{Stage: contract.StageReview, Change: string(ch.Ref), Head: string(ch.Head), Trust: &core.TrustCheck{},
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

// TestFR13AC5_NothingIsBuiltFromAnUncheckedCommit: a tree is built only when
// its commit passed the trust check.
func TestFR13AC5_NothingIsBuiltFromAnUncheckedCommit(t *testing.T) {
	h, b, _ := envHarness(t)
	item := h.item()
	h.pushFiles(fake.Owner, "agent/"+string(item), map[string]string{"x": "y"}) // commits, but no change
	branch := &trustHost{CodeHost: h.a.Host, rep: ports.TrustReport{Causes: []ports.TrustCause{ports.TrustRulesetChanged}, Commits: []ports.Commit{h.head("agent/" + string(item))}}}
	h.a.Host = branch
	rep := h.run(h.req(item, core.RunStage{Stage: contract.StageImplement}), nil)
	failedWith(t, h, rep, 0, "branch agent/"+string(item)+" has untrusted commits")
	if len(b.asked) != 0 {
		t.Fatalf("builds = %+v", b.asked)
	}

	branch.rep = ports.TrustReport{}
	h.run(h.req(item, core.RunStage{Stage: contract.StageImplement}), implementer("agent/"+string(item)))
	if len(b.asked) != 1 || branch.asked != 2 {
		t.Fatalf("%d builds, %d checks of a trusted branch", len(b.asked), branch.asked)
	}

	ch := h.implemented(h.item())
	runs := len(h.runs)
	host := &trustHost{CodeHost: h.a.Host}
	h.a.Host = host
	review := func(tc *core.TrustCheck, head ports.Commit) core.RunStage {
		return core.RunStage{Stage: contract.StageReview, Change: string(ch.Ref), Head: string(head), Trust: tc,
			Review: &core.ReviewSpec{Round: 1, Kind: contract.KindRound, Commit: string(ch.Head)}}
	}
	refuse := func(*harness, contract.Input, string) string { return "" }
	for _, c := range []struct {
		name          string
		rs            core.RunStage
		untrusted     bool
		checked, runs int
	}{
		{"checked by the workflow", review(&core.TrustCheck{}, ch.Head), true, 0, 1},
		{"checked for another head", review(&core.TrustCheck{}, "other"), true, 1, 0},
		{"not checked, untrusted", review(nil, ch.Head), true, 1, 0},
		{"not checked, trusted", review(nil, ch.Head), false, 1, 1},
		{"approved by the owner", review(&core.TrustCheck{Approved: []string{string(ch.Head)}}, "other"), true, 1, 1},
	} {
		host.asked, host.rep = 0, ports.TrustReport{}
		if c.untrusted {
			host.rep = ports.TrustReport{Causes: []ports.TrustCause{ports.TrustCause(core.CauseRulesetChanged)}, Commits: []ports.Commit{ch.Head}}
		}
		b.asked = nil
		rep := h.run(h.req("1", c.rs), refuse)
		if host.asked != c.checked || len(b.asked) != c.runs {
			t.Errorf("%s: %d checks, %d builds", c.name, host.asked, len(b.asked))
		}
		runs += c.runs
		if c.runs == 0 {
			failedWith(t, h, rep, runs, "untrusted commits")
		}
	}
}

type trustHost struct {
	ports.CodeHost
	asked int
	rep   ports.TrustReport
}

func (h *trustHost) Trust(context.Context, ports.ChangeRef) (ports.TrustReport, error) {
	h.asked++
	return h.rep, nil
}

func (h *trustHost) TrustBranch(context.Context, string, ports.Commit, time.Time) (ports.TrustReport, error) {
	h.asked++
	return h.rep, nil
}
