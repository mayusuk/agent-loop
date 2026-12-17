package stage

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/handlers/internal/claude"
)

const (
	mintBranch = "agent/plan/mint-1"
	mintDone   = `{"result":"done","done":{"plan_key":"login-flow","proposal":{"title":"Plan: login flow","body":"Plans the login flow."}}}`
	// writePlan is the fake agent: write and commit a plan under
	// plans/login-flow/.
	writePlan = `mkdir -p plans/login-flow/tasks && echo plan > plans/login-flow/plan.md && echo 'tasks: []' > plans/login-flow/tasks.yaml && ` +
		`git add plans && git commit -qm plan && `
	completeDraft = `{"result":"complete"}`
)

// newMintFixture makes a bare remote whose main holds specs/001.md and an
// existing plan plans/old/, and a workspace on the plan branch at main's
// tip, as the worker prepares it (INTEGRATION-SPEC §3.3).
func newMintFixture(t *testing.T) *fixture {
	t.Helper()
	root := t.TempDir()
	f := &fixture{t: t, root: root, remote: filepath.Join(root, "remote.git"), ws: filepath.Join(root, "ws")}
	git(t, root, "init", "-q", "--bare", "-b", "main", f.remote)
	seed := filepath.Join(root, "seed")
	git(t, root, "clone", "-q", f.remote, seed)
	f.identity(seed)
	os.MkdirAll(filepath.Join(seed, "specs"), 0o755)
	os.MkdirAll(filepath.Join(seed, "plans", "old"), 0o755)
	os.WriteFile(filepath.Join(seed, "specs", "001.md"), []byte("spec\n"), 0o644)
	os.WriteFile(filepath.Join(seed, "plans", "old", "plan.md"), []byte("old\n"), 0o644)
	git(t, seed, "add", ".")
	git(t, seed, "commit", "-q", "-m", "base")
	git(t, seed, "push", "-q", "origin", "HEAD:main")
	git(t, root, "clone", "-q", f.remote, f.ws)
	f.identity(f.ws)
	git(t, f.ws, "checkout", "-q", "--no-track", "-b", mintBranch, "origin/main")
	f.head = git(t, f.ws, "rev-parse", "HEAD")
	return f
}

func (f *fixture) mintInput() contract.Input {
	in := f.input(contract.StageMint)
	in.Workspace.Branch = mintBranch
	in.Item = contract.ItemRef{Ref: "mint-1", URL: "https://github.com/o/r", Type: "plan"}
	in.Mint = &contract.MintInput{PlanKey: "mint-1", SourceOfTruth: []string{"specs/001.md"}, PlansDir: "plans/"}
	return in
}

func (f *fixture) mint(shell, draft string, extra ...string) outcome {
	return f.runStage(f.mintInput(), Mint, shell, draft, extra...)
}

func (f *fixture) remoteMintHead() string {
	f.t.Helper()
	cmd := exec.Command("git", "rev-parse", "--verify", "-q", "refs/heads/"+mintBranch)
	cmd.Dir = f.remote
	out, _ := cmd.Output()
	return strings.TrimSpace(string(out))
}

func (f *fixture) wantNothingPushed() {
	f.t.Helper()
	if h := f.remoteMintHead(); h != "" {
		f.t.Errorf("remote plan branch = %s, want none", h)
	}
}

// TestI5_2_MintDonePushesAndSetsHead: a valid plan is pushed, and done
// carries the pushed head, the plan key, the proposal and usage
// (INTEGRATION-SPEC §5.2 mint, real-mint plan T3).
func TestI5_2_MintDonePushesAndSetsHead(t *testing.T) {
	f := newMintFixture(t)
	o := f.mint(writePlan+draftOnly, mintDone)
	if o.res.Result != contract.OutcomeDone {
		t.Fatalf("result = %s: %+v\n%s", o.res.Result, o.res.Failed, o.stderr)
	}
	d := o.res.Done.Mint
	if d.Head == "" || d.Head != f.remoteMintHead() || d.Head != git(t, f.ws, "rev-parse", "HEAD") {
		t.Fatalf("done.head = %q, remote head = %q", d.Head, f.remoteMintHead())
	}
	if d.PlanKey != "login-flow" || d.Proposal.Title != "Plan: login flow" {
		t.Errorf("done = %+v", d)
	}
	if body, _ := os.ReadFile(filepath.Join(o.out, d.Proposal.BodyFile)); string(body) != "Plans the login flow." {
		t.Errorf("body = %q", body)
	}
	if o.res.Usage == nil || o.res.Usage.Cost == nil {
		t.Errorf("usage = %+v, want the fake's", o.res.Usage)
	}
}

// TestFR9AC5_CompleteWithoutCommitsIsComplete: complete with no commits
// on the plan branch passes through, with nothing pushed (real-mint plan
// D6).
func TestFR9AC5_CompleteWithoutCommitsIsComplete(t *testing.T) {
	f := newMintFixture(t)
	o := f.mint(draftOnly, completeDraft)
	if o.res.Result != contract.OutcomeComplete {
		t.Fatalf("result = %s: %+v\n%s", o.res.Result, o.res.Failed, o.stderr)
	}
	if o.res.Usage == nil {
		t.Error("usage is missing")
	}
	f.wantNothingPushed()
}

// TestPlanD6_CompleteWithCommitsIsFailed: a complete draft that leaves
// commits on the plan branch is failed, with nothing pushed (real-mint
// plan D6).
func TestPlanD6_CompleteWithCommitsIsFailed(t *testing.T) {
	f := newMintFixture(t)
	o := f.mint(writePlan+draftOnly, completeDraft)
	if r := failedReason(t, o); !strings.HasPrefix(r, "the draft is complete, but the plan branch has commits since the base tip "+f.head) {
		t.Errorf("reason = %q", r)
	}
	if o.res.Usage == nil {
		t.Error("usage is missing")
	}
	f.wantNothingPushed()
}

// TestI5_2_MintNeedsOwnerPassesThrough: needs_owner passes through and
// pushes nothing, even with a commit.
func TestI5_2_MintNeedsOwnerPassesThrough(t *testing.T) {
	f := newMintFixture(t)
	o := f.mint(writePlan+draftOnly, needsOwnerDraft)
	if o.res.Result != contract.OutcomeNeedsOwner || o.res.NeedsOwner == nil {
		t.Fatalf("result = %s: %+v\n%s", o.res.Result, o.res.Failed, o.stderr)
	}
	f.wantNothingPushed()
}

// TestPlanD5_BadPlanBranchIsFailed: a plan key that doesn't match the
// pattern, a plan directory that exists at the base tip, a path changed
// outside the plan directory, or no commit is failed, with nothing pushed
// (INTEGRATION-SPEC §5.2 mint, §12.4, real-mint plan D5).
func TestPlanD5_BadPlanBranchIsFailed(t *testing.T) {
	for name, tc := range map[string]struct {
		shell, draft, want string
	}{
		"bad key": {writePlan + draftOnly, strings.Replace(mintDone, "login-flow", "Login_Flow", 1),
			"draft: done.plan_key: does not match [a-z0-9-]{1,64}"},
		"plan directory exists at the base tip": {`echo more >> plans/old/plan.md && git commit -qam more && ` + draftOnly, strings.Replace(mintDone, "login-flow", "old", 1),
			`plan key "old" is taken: plans/old/ exists at the base tip `},
		"path outside the plan directory": {`echo x >> specs/001.md && git commit -qam x && ` + writePlan + draftOnly, mintDone,
			"the plan branch changes 1 path(s) outside plans/login-flow/: specs/001.md; nothing was pushed"},
		"no commit": {draftOnly, mintDone, "no new commit on the plan branch since the base tip "},
	} {
		t.Run(name, func(t *testing.T) {
			f := newMintFixture(t)
			o := f.mint(tc.shell, tc.draft)
			if r := failedReason(t, o); !strings.HasPrefix(r, tc.want) {
				t.Errorf("reason = %q, want prefix %q", r, tc.want)
			}
			if o.res.Usage == nil {
				t.Error("usage is missing")
			}
			f.wantNothingPushed()
		})
	}
}

// TestPlanD5_ChangeOutsideUndoneLaterIsInside: the diff is base...HEAD,
// so a path changed and changed back in later commits is not outside.
func TestPlanD5_ChangeOutsideUndoneLaterIsInside(t *testing.T) {
	f := newMintFixture(t)
	o := f.mint(`echo x >> specs/001.md && git commit -qam x && git revert --no-edit HEAD >/dev/null && `+writePlan+draftOnly, mintDone)
	if o.res.Result != contract.OutcomeDone {
		t.Fatalf("result = %s: %+v\n%s", o.res.Result, o.res.Failed, o.stderr)
	}
}

// TestD1_MintWorkspaceMustStartFromTheBaseTip: a workspace not on the plan
// branch, or one whose head doesn't build on origin/<base>, is failed
// before claude runs (INTEGRATION-SPEC §3.3, work plan D1).
func TestD1_MintWorkspaceMustStartFromTheBaseTip(t *testing.T) {
	f := newMintFixture(t)
	git(t, f.ws, "checkout", "-q", "-b", "other")
	rec := filepath.Join(t.TempDir(), "ran")
	o := f.mint(`touch `+rec+` && `+writePlan+draftOnly, mintDone)
	if r := failedReason(t, o); r != "the workspace is on other, not "+mintBranch {
		t.Errorf("reason = %q", r)
	}

	// origin/main moved on past the plan branch's start (another clone
	// pushed and this one fetched): the branch no longer starts from it.
	f = newMintFixture(t)
	other := filepath.Join(f.root, "other")
	git(t, f.root, "clone", "-q", f.remote, other)
	f.identity(other)
	git(t, other, "commit", "-q", "--allow-empty", "-m", "moved")
	git(t, other, "push", "-q", "origin", "HEAD:main")
	git(t, f.ws, "fetch", "-q", "origin")
	git(t, f.ws, "reset", "-q", "--hard", "origin/main~1")
	git(t, f.ws, "commit", "-q", "--allow-empty", "-m", "elsewhere")
	f.head = git(t, f.ws, "rev-parse", "HEAD")
	o = f.mint(`touch `+rec+` && `+writePlan+draftOnly, mintDone)
	if r := failedReason(t, o); !strings.Contains(r, "does not start from the base tip") {
		t.Errorf("reason = %q", r)
	}
	if _, err := os.Stat(rec); !os.IsNotExist(err) {
		t.Errorf("claude ran: %v", err)
	}
	f.wantNothingPushed()
}

// TestI4_1_MintRerunBuildsOnInterruptedPushes: a rerun's plan branch holds
// the interrupted run's pushed plan; the base tip is still origin/main, so
// done without a new commit pushes that plan's head and complete is
// failed (work plan D1, D2).
func TestI4_1_MintRerunBuildsOnInterruptedPushes(t *testing.T) {
	setup := func(t *testing.T) *fixture {
		f := newMintFixture(t)
		mkdir := exec.Command("sh", "-c", writePlan+"git push -q origin HEAD:"+mintBranch)
		mkdir.Dir = f.ws
		if out, err := mkdir.CombinedOutput(); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		f.head = git(t, f.ws, "rev-parse", "HEAD")
		return f
	}
	f := setup(t)
	o := f.mint(draftOnly, mintDone)
	if o.res.Result != contract.OutcomeDone || o.res.Done.Mint.Head != f.head || f.remoteMintHead() != f.head {
		t.Fatalf("result = %s: %+v\n%s", o.res.Result, o.res.Failed, o.stderr)
	}

	f = setup(t)
	o = f.mint(draftOnly, completeDraft)
	if r := failedReason(t, o); !strings.HasPrefix(r, "the draft is complete, but the plan branch has commits") {
		t.Errorf("reason = %q", r)
	}
}

// TestD13_MintUsageLimitReportsRetryAt: a provider-limit run is failed
// with retry_at and scope, with nothing pushed (v0.2 plan D13).
func TestD13_MintUsageLimitReportsRetryAt(t *testing.T) {
	f := newMintFixture(t)
	limit := `{"type":"result","subtype":"success","is_error":true,"result":"Claude AI usage limit reached|1796140800","total_cost_usd":0}`
	o := f.mint(writePlan+draftOnly, mintDone, "FAKECLAUDE_OUTPUT", limit, "FAKECLAUDE_EXIT", "1", claude.EnvAccount, "work")
	failedReason(t, o)
	fl := o.res.Failed
	if fl.RetryAt == nil || *fl.RetryAt != "2026-12-01T16:00:00Z" || fl.Scope == nil || *fl.Scope != "claude:work" {
		t.Fatalf("failed = %+v", fl)
	}
	data, _ := json.Marshal(o.res)
	if _, err := contract.ValidateResult(o.in, data, o.out); err != nil {
		t.Fatalf("the limited result is invalid: %v", err)
	}
	f.wantNothingPushed()
}

// TestT8_MintDockerSandboxSkipsPermissions: with AGENT_LOOP_SANDBOX=docker
// in the docker runner's container, mint runs claude as implement does
// (work plan #206 D1, D2).
func TestT8_MintDockerSandboxSkipsPermissions(t *testing.T) {
	f := newMintFixture(t)
	f.inContainer = inDocker
	rec := filepath.Join(t.TempDir(), "rec.json")
	o := f.mint(writePlan+draftOnly, mintDone, "FAKECLAUDE_RECORD", rec, claude.EnvSettings, "", claude.EnvSandbox, claude.SandboxDocker)
	if o.res.Result != contract.OutcomeDone {
		t.Fatalf("mint = %s: %+v\n%s", o.res.Result, o.res.Failed, o.stderr)
	}
	checkContainerArgs(t, recordedArgs(t, rec))
	if !strings.Contains(o.stderr, claude.ContainerNote) {
		t.Errorf("no container note in the run log:\n%s", o.stderr)
	}
}

func TestPlanDir(t *testing.T) {
	for in, want := range map[string]string{"plans/": "plans/k/", "plans": "plans/k/", "": "plans/k/", "/docs/plans/": "docs/plans/k/"} {
		if got := planDir(in, "k"); got != want {
			t.Errorf("planDir(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestD1_MintWorkspaceWithoutBaseRefIsFailed: a workspace with no
// origin/<base> to read the base tip from is failed before claude runs,
// with nothing pushed (work plan D1).
func TestD1_MintWorkspaceWithoutBaseRefIsFailed(t *testing.T) {
	f := newMintFixture(t)
	git(t, f.ws, "update-ref", "-d", "refs/remotes/origin/main")
	rec := filepath.Join(t.TempDir(), "ran")
	o := f.mint(`touch `+rec+` && `+writePlan+draftOnly, mintDone)
	if r := failedReason(t, o); r != "the workspace has no origin/main to read the base tip from" {
		t.Errorf("reason = %q", r)
	}
	if _, err := os.Stat(rec); !os.IsNotExist(err) {
		t.Errorf("claude ran: %v", err)
	}
	f.wantNothingPushed()
}

// TestD3_MintHeadNotOnWorkspaceHeadIsFailed: on a rerun whose plan branch
// holds an interrupted run's pushes, claude resets to the base tip and
// commits a new plan; that HEAD doesn't build on the workspace head, so
// the run is failed and the remote branch is left as it was (work plan D3).
func TestD3_MintHeadNotOnWorkspaceHeadIsFailed(t *testing.T) {
	f := newMintFixture(t)
	push := exec.Command("sh", "-c", writePlan+"git push -q origin HEAD:"+mintBranch)
	push.Dir = f.ws
	if out, err := push.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	f.head = git(t, f.ws, "rev-parse", "HEAD")
	o := f.mint(`git reset -q --hard origin/main && `+
		strings.Replace(writePlan, "echo plan", "echo other", 1)+draftOnly, mintDone)
	if r := failedReason(t, o); !strings.HasPrefix(r, "HEAD ") || !strings.HasSuffix(r, " does not build on "+f.head+"; nothing was pushed") {
		t.Errorf("reason = %q", r)
	}
	if o.res.Usage == nil {
		t.Error("usage is missing")
	}
	if h := f.remoteMintHead(); h != f.head {
		t.Errorf("remote plan branch = %s, want the earlier push %s", h, f.head)
	}
}
