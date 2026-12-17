package stage

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/handlers/internal/claude"
	"github.com/mayusuk/agent-loop/handlers/internal/prompt"
)

const (
	mintBranch = "agent/plan/mint-1"
	mintDone   = `{"result":"done","done":{"plan_key":"login-flow","proposal":{"title":"Plan: login flow","body":"Plans the login flow."}}}`
	// writePlan is the fake agent: write and commit a plan under
	// plans/login-flow/.
	writePlan = `mkdir -p plans/login-flow/tasks && echo plan > plans/login-flow/plan.md && echo body > plans/login-flow/tasks/a.md && ` +
		`printf '` + validTasks + `' > plans/login-flow/tasks.yaml && git add plans && git commit -qm plan && `
	// validTasks is a tasks.yaml that passes ValidateTasks, as printf
	// text.
	validTasks    = `version: 1\nplan: login-flow\ntasks:\n  - key: a\n    type: feature\n    title: A\n    body: tasks/a.md\n`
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

// invalidPlan writes and commits a plan whose one task has a type the
// handler doesn't check against (real-mint plan D1).
var invalidPlan = strings.Replace(writePlan, "type: feature", "type: chore", 1)

const (
	// fixPlan is a fix run that makes invalidPlan valid.
	fixPlan = `sed -i.bak 's/type: chore/type: feature/' plans/login-flow/tasks.yaml && rm plans/login-flow/tasks.yaml.bak && git commit -qam fix && `
	// choreProblem is invalidPlan's first problem.
	choreProblem = `plans/login-flow/tasks.yaml: tasks[0].type: type "chore" is not configured (configured: feature, bug)`
)

// twoRuns is a fake agent that runs first on its first run and second on
// any later one, and counts its runs in the file $RUNS. Both end by
// writing a draft: $DRAFT, or on a later run $DRAFT2 when it is set.
func twoRuns(first, second string) string {
	return `if [ -e "$RUNS" ]; then echo 2 >> "$RUNS" && ` + second + `printf '%s' "${DRAFT2:-$DRAFT}" > "$AGENT_LOOP_CLAUDE_DRAFT"; else echo 1 > "$RUNS" && ` + first + draftOnly + `; fi`
}

// mintRuns runs the mint stage with a twoRuns agent and returns the
// outcome and the number of claude runs.
func (f *fixture) mintRuns(first, second, draft string, extra ...string) (outcome, int) {
	f.t.Helper()
	runs := filepath.Join(f.t.TempDir(), "runs")
	o := f.mint(twoRuns(first, second), draft, append([]string{"RUNS", runs}, extra...)...)
	data, _ := os.ReadFile(runs)
	return o, strings.Count(string(data), "\n")
}

// oneRunUsage is the fake claude's usage for one run.
func oneRunUsage(t *testing.T) contract.Usage {
	t.Helper()
	f := newMintFixture(t)
	o := f.mint(writePlan+draftOnly, mintDone)
	if o.res.Usage == nil || o.res.Usage.Cost == nil || o.res.Usage.InputTokens == nil || o.res.Usage.OutputTokens == nil {
		t.Fatalf("usage = %+v", o.res.Usage)
	}
	return *o.res.Usage
}

func wantTwoRunsUsage(t *testing.T, got *contract.Usage, one contract.Usage) {
	t.Helper()
	if got == nil || got.Cost == nil || got.InputTokens == nil || got.OutputTokens == nil ||
		*got.Cost != 2**one.Cost || *got.InputTokens != 2**one.InputTokens || *got.OutputTokens != 2**one.OutputTokens {
		t.Errorf("usage = %+v, want twice one run's %+v", got, one)
	}
}

// TestT4_ValidPlanIsPushedAfterOneRun: a valid plan is pushed after one
// claude run (real-mint plan T4).
func TestT4_ValidPlanIsPushedAfterOneRun(t *testing.T) {
	f := newMintFixture(t)
	o, n := f.mintRuns(writePlan, writePlan, mintDone)
	if o.res.Result != contract.OutcomeDone || o.res.Done.Mint.Head != f.remoteMintHead() {
		t.Fatalf("result = %s: %+v\n%s", o.res.Result, o.res.Failed, o.stderr)
	}
	if n != 1 {
		t.Errorf("claude ran %d times, want 1", n)
	}
}

// TestT4_FixRunFixesThePlan: an invalid plan that the second run fixes is
// pushed, the second run's prompt lists the problems, and the result
// reports both runs' usage (real-mint plan D4, work plan D3, D5).
func TestT4_FixRunFixesThePlan(t *testing.T) {
	one := oneRunUsage(t)
	f := newMintFixture(t)
	rec := filepath.Join(t.TempDir(), "rec.json")
	o, n := f.mintRuns(invalidPlan, fixPlan, mintDone, "FAKECLAUDE_RECORD", rec)
	if o.res.Result != contract.OutcomeDone {
		t.Fatalf("result = %s: %+v\n%s", o.res.Result, o.res.Failed, o.stderr)
	}
	if n != 2 {
		t.Errorf("claude ran %d times, want 2", n)
	}
	head := git(t, f.ws, "rev-parse", "HEAD")
	if o.res.Done.Mint.Head != head || f.remoteMintHead() != head {
		t.Errorf("done.head = %s, remote = %s, want the fix run's HEAD %s", o.res.Done.Mint.Head, f.remoteMintHead(), head)
	}
	wantTwoRunsUsage(t, o.res.Usage, one)
	args := strings.Join(recordedArgs(t, rec), "\n")
	if !strings.Contains(args, "# Fix the plan") || !strings.Contains(args, "- "+choreProblem+"\n") {
		t.Errorf("the fix run's prompt lacks the problem list:\n%s", args)
	}
	if !strings.Contains(o.stderr, "running claude once more") {
		t.Errorf("no fix pass in the run log:\n%s", o.stderr)
	}
}

// TestT4_StillInvalidIsFailedWithTheFirstProblem: a plan still invalid
// after the fix run is failed naming the first problem, with both runs'
// usage and nothing pushed (real-mint plan D4, work plan D6).
func TestT4_StillInvalidIsFailedWithTheFirstProblem(t *testing.T) {
	one := oneRunUsage(t)
	f := newMintFixture(t)
	// The fix run adds a second problem after the first.
	worse := `printf '  - key: b\n    type: feature\n    title: B\n    body: tasks/none.md\n' >> plans/login-flow/tasks.yaml && git commit -qam worse && `
	o, n := f.mintRuns(invalidPlan, worse, mintDone)
	if r := failedReason(t, o); r != choreProblem+"; nothing was pushed" {
		t.Errorf("reason = %q", r)
	}
	if n != 2 {
		t.Errorf("claude ran %d times, want 2", n)
	}
	wantTwoRunsUsage(t, o.res.Usage, one)
	f.wantNothingPushed()
}

// TestT4_PlanMdMustBeACommittedRegularFile: a missing, symlinked,
// directory or uncommitted plan.md is a self-check problem (real-mint
// plan T4, work plan D1).
func TestT4_PlanMdMustBeACommittedRegularFile(t *testing.T) {
	const want = "plans/login-flow/plan.md is missing or not a regular file; nothing was pushed"
	for name, change := range map[string]string{
		"missing":     `git rm -q plans/login-flow/plan.md && git commit -qm rm && `,
		"symlink":     `git rm -q plans/login-flow/plan.md && ln -s tasks/a.md plans/login-flow/plan.md && git add plans && git commit -qm ln && `,
		"directory":   `git rm -q plans/login-flow/plan.md && mkdir plans/login-flow/plan.md && echo x > plans/login-flow/plan.md/x && git add plans && git commit -qm dir && `,
		"uncommitted": `git rm -q --cached plans/login-flow/plan.md && git commit -qm untrack && `,
	} {
		t.Run(name, func(t *testing.T) {
			f := newMintFixture(t)
			o, n := f.mintRuns(writePlan+change, "", mintDone)
			if r := failedReason(t, o); r != want {
				t.Errorf("reason = %q, want %q", r, want)
			}
			if n != 2 {
				t.Errorf("claude ran %d times, want 2 (one fix pass)", n)
			}
			f.wantNothingPushed()
		})
	}
}

// TestT4_TasksYamlFileProblems: a missing or symlinked tasks.yaml, or a
// task body that isn't committed, is a self-check problem (work plan D1,
// D2).
func TestT4_TasksYamlFileProblems(t *testing.T) {
	for name, tc := range map[string]struct{ change, want string }{
		"missing": {`git rm -q plans/login-flow/tasks.yaml && git commit -qm rm && `,
			"plans/login-flow/tasks.yaml is missing or not a regular file"},
		"symlink": {`git rm -q plans/login-flow/tasks.yaml && ln -s ../../specs/001.md plans/login-flow/tasks.yaml && git add plans && git commit -qm ln && `,
			"plans/login-flow/tasks.yaml is missing or not a regular file"},
		"body not committed": {`git rm -q --cached plans/login-flow/tasks/a.md && git commit -qm untrack && `,
			`plans/login-flow/tasks.yaml: tasks[0].body: body file "tasks/a.md" does not exist`},
	} {
		t.Run(name, func(t *testing.T) {
			f := newMintFixture(t)
			o, _ := f.mintRuns(writePlan+tc.change, "", mintDone)
			if r := failedReason(t, o); r != tc.want+"; nothing was pushed" {
				t.Errorf("reason = %q, want %q", r, tc.want)
			}
			f.wantNothingPushed()
		})
	}
}

// TestI12_4_BranchProblemsGetNoFixPass: a plan branch refused by the
// branch checks fails at once, without a fix run (INTEGRATION-SPEC §12.4).
func TestI12_4_BranchProblemsGetNoFixPass(t *testing.T) {
	f := newMintFixture(t)
	o, n := f.mintRuns(`echo x >> specs/001.md && git commit -qam x && `+invalidPlan, fixPlan, mintDone)
	if r := failedReason(t, o); !strings.HasPrefix(r, "the plan branch changes 1 path(s) outside plans/login-flow/") {
		t.Errorf("reason = %q", r)
	}
	if n != 1 {
		t.Errorf("claude ran %d times, want 1", n)
	}
	f.wantNothingPushed()
}

// TestPlanD4_FixRunIsCheckedLikeTheFirst: the fix run's branch is checked
// again and fails at once on a change outside the plan directory, a
// complete draft after commits (real-mint plan D6) or a taken plan key
// (D5); a fix run that isn't done is the result. Each has both runs'
// usage and pushes nothing (work plan D4).
func TestPlanD4_FixRunIsCheckedLikeTheFirst(t *testing.T) {
	one := oneRunUsage(t)
	for name, tc := range map[string]struct {
		second, draft2 string
		want           func(f *fixture) string
	}{
		"outside the plan directory": {`echo x >> specs/001.md && git commit -qam x && ` + fixPlan, "",
			func(*fixture) string {
				return "the plan branch changes 1 path(s) outside plans/login-flow/: specs/001.md; nothing was pushed"
			}},
		"complete after commits": {"", completeDraft,
			func(f *fixture) string {
				return "the draft is complete, but the plan branch has commits since the base tip " + f.head + "; nothing was pushed"
			}},
		"plan key taken": {fixPlan, strings.Replace(mintDone, `"login-flow"`, `"old"`, 1),
			func(f *fixture) string {
				return `plan key "old" is taken: plans/old/ exists at the base tip ` + f.head + "; nothing was pushed"
			}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newMintFixture(t)
			o, n := f.mintRuns(invalidPlan, tc.second, mintDone, "DRAFT2", tc.draft2)
			if r, want := failedReason(t, o), tc.want(f); r != want {
				t.Errorf("reason = %q, want %q", r, want)
			}
			if n != 2 {
				t.Errorf("claude ran %d times, want 2", n)
			}
			wantTwoRunsUsage(t, o.res.Usage, one)
			f.wantNothingPushed()
		})
	}

	t.Run("needs_owner", func(t *testing.T) {
		f := newMintFixture(t)
		o, n := f.mintRuns(invalidPlan, "", mintDone, "DRAFT2", needsOwnerDraft)
		if o.res.Result != contract.OutcomeNeedsOwner || n != 2 {
			t.Fatalf("result = %s after %d runs: %+v\n%s", o.res.Result, n, o.res.Failed, o.stderr)
		}
		wantTwoRunsUsage(t, o.res.Usage, one)
		f.wantNothingPushed()
	})
}

// TestPlan428D2_TasksYamlSizeLimit: a committed tasks.yaml of exactly
// 1 MiB is checked as usual and pushed; one byte more is a self-check
// problem with the worker's wording, failed after the fix run with
// nothing pushed (work plan D2).
func TestPlan428D2_TasksYamlSizeLimit(t *testing.T) {
	// pad pads tasks.yaml with a YAML comment to $SIZE bytes.
	const pad = `f=plans/login-flow/tasks.yaml && n=$(( SIZE - $(wc -c < $f) - 1 )) && { printf '#'; head -c $n /dev/zero | tr '\0' x; } >> $f && git commit -qam pad && `
	t.Run("at the limit", func(t *testing.T) {
		f := newMintFixture(t)
		o, n := f.mintRuns(writePlan+pad, "", mintDone, "SIZE", "1048576")
		if o.res.Result != contract.OutcomeDone || n != 1 {
			t.Fatalf("result = %s after %d runs: %+v\n%s", o.res.Result, n, o.res.Failed, o.stderr)
		}
		if size := git(t, f.ws, "cat-file", "-s", "HEAD:plans/login-flow/tasks.yaml"); size != "1048576" {
			t.Errorf("tasks.yaml is %s bytes, want 1048576", size)
		}
		if f.remoteMintHead() != o.res.Done.Mint.Head {
			t.Errorf("not pushed")
		}
	})
	t.Run("over the limit", func(t *testing.T) {
		f := newMintFixture(t)
		o, n := f.mintRuns(writePlan+pad, "", mintDone, "SIZE", "1048577")
		if r := failedReason(t, o); r != "plans/login-flow/tasks.yaml is larger than 1 MiB; nothing was pushed" {
			t.Errorf("reason = %q", r)
		}
		if n != 2 {
			t.Errorf("claude ran %d times, want 2", n)
		}
		if size := git(t, f.ws, "cat-file", "-s", "HEAD:plans/login-flow/tasks.yaml"); size != "1048577" {
			t.Errorf("tasks.yaml is %s bytes, want 1048577", size)
		}
		f.wantNothingPushed()
	})
}

// TestPlan428D8_FixRunGetsABoundedProblemList: with more problems than
// prompt.MaxProblems, the fix run's prompt and the run log list the
// first ones and "and K more problem(s)" (work plan #428 D8).
func TestPlan428D8_FixRunGetsABoundedProblemList(t *testing.T) {
	f := newMintFixture(t)
	rec := filepath.Join(t.TempDir(), "rec.json")
	many := `i=1; while [ $i -lt 60 ]; do printf '  - key: a%d\n    type: chore\n    title: A\n    body: tasks/a.md\n' $i >> plans/login-flow/tasks.yaml; i=$((i+1)); done && git commit -qam many && `
	o, n := f.mintRuns(invalidPlan+many, "", mintDone, "FAKECLAUDE_RECORD", rec)
	if r := failedReason(t, o); r != choreProblem+"; nothing was pushed" || n != 2 {
		t.Errorf("reason = %q after %d runs", r, n)
	}
	more := fmt.Sprintf("and %d more problem(s)", 60-prompt.MaxProblems)
	if args := strings.Join(recordedArgs(t, rec), "\n"); !strings.Contains(args, "- "+more+"\n") || strings.Contains(args, "tasks[50]") {
		t.Errorf("the fix run's prompt doesn't bound the list:\n%s", args)
	}
	if !strings.Contains(o.stderr, "the plan fails the self-check with 60 problem(s)") || !strings.Contains(o.stderr, "  "+more) || strings.Contains(o.stderr, "tasks[50]") {
		t.Errorf("the run log doesn't bound the list:\n%s", o.stderr)
	}
	f.wantNothingPushed()
}

func TestPlanD5_SumUsage(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	i := func(v int64) *int64 { return &v }
	s := func(v string) *string { return &v }
	a := &contract.Usage{Cost: f(1), InputTokens: i(10)}
	b := &contract.Usage{Cost: f(2), Currency: s("USD"), OutputTokens: i(5)}
	got := sumUsage(a, b)
	if *got.Cost != 3 || *got.Currency != "USD" || *got.InputTokens != 10 || *got.OutputTokens != 5 {
		t.Errorf("sum = %+v", got)
	}
	if sumUsage(nil, b) != b || sumUsage(a, nil) != a || sumUsage(nil, nil) != nil {
		t.Error("a missing usage is not the other run's")
	}
}
