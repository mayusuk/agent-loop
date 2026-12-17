package e2e

import (
	"fmt"
	"sort"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/contract/tasklist"
)

// The mint smoke's plan branch and provisional key (work plan #429 D2).
const (
	mintBranch = "agent/plan/mint-1"
	mintKey    = "mint-1"
	plansDir   = "plans/"
)

// mintSeed is the mint smoke's repository: two tiny specs and an empty
// plans directory, so a real mint is cheap (real-mint plan T5).
var mintSeed = map[string]string{
	"CLAUDE.md": `# greet

A tiny Go module used by agent-loop-claude's mint smoke test. The specs in ` + "`specs/`" + ` are the
source of truth; plans go in ` + "`plans/`" + `. There is no GitHub here: ` + "`gh issue list`" + ` is the only
gh command that works, and never ` + "`git push`" + ` (the handler pushes).
`,
	"specs/01-greet.md": `# Greet

Package greet has ` + "`func Hello(name string) string`" + `, which returns "Hello, <name>!".
An empty name returns "Hello, world!". A table test covers both.
`,
	"specs/02-farewell.md": `# Farewell

Package greet has ` + "`func Bye(name string) string`" + `, which returns "Bye, <name>.",
built after Hello and in the same style. A table test covers it.
`,
	"plans/.gitkeep": "",
}

// mintFlow runs mint on a new plan branch from origin/main, as the worker
// would, and checks the result is done, its head is on the remote, and the
// branch holds exactly one plan directory, which passes ValidateTasks as
// pushed (real-mint plan T5).
func (s *smoke) mintFlow() {
	t := s.t
	t.Helper()
	for _, p := range s.mintPlanProblems(s.mint()) {
		t.Error(p)
	}
}

// mint runs mint on a new plan branch from origin/main and checks the
// result is done and its head is on the remote.
func (s *smoke) mint() *contract.MintDone {
	t := s.t
	t.Helper()
	ws := s.workspace("mint", "--no-track", "-b", mintBranch, "origin/main")
	in := s.input(contract.StageMint, ws, s.base)
	in.Workspace.Branch = mintBranch
	in.Item = contract.ItemRef{Ref: mintKey, URL: "file://" + s.remote, Type: "plan"}
	in.Mint = &contract.MintInput{PlanKey: mintKey, SourceOfTruth: []string{"specs/01-greet.md", "specs/02-farewell.md"}, PlansDir: plansDir}
	r := s.run(in)
	mustDone(t, r, contract.StageMint)
	d := r.res.Done.Mint
	if u := r.res.Usage; u != nil && u.Cost != nil {
		t.Logf("mint: cost %.4f", *u.Cost)
	}
	if rh := s.branchHead(mintBranch); rh != d.Head {
		t.Fatalf("mint head %s is not on the bare remote (%s = %q)", d.Head, mintBranch, rh)
	}
	t.Logf("mint: plan %s, proposal %q", d.PlanKey, d.Proposal.Title)
	return d
}

// mintPlanProblems checks the pushed plan branch holds exactly one plan
// directory, d's, with a plan.md and a tasks.yaml that passes
// ValidateTasks. It returns what is wrong, so the dry run can show each
// check failing.
func (s *smoke) mintPlanProblems(d *contract.MintDone) []string {
	t := s.t
	t.Helper()
	var probs []string
	changed := strings.Fields(git(t, s.remote, "diff", "--name-only", "main..."+mintBranch))
	dirs := map[string]bool{}
	for _, p := range changed {
		rest, ok := strings.CutPrefix(p, plansDir)
		key, _, nested := strings.Cut(rest, "/")
		if !ok || !nested {
			probs = append(probs, fmt.Sprintf("the plan branch changes %s, outside a plan directory", p))
			continue
		}
		dirs[key] = true
	}
	if len(dirs) != 1 || !dirs[d.PlanKey] {
		return append(probs, fmt.Sprintf("the plan branch changes plan directories %v, want only %s (files: %v)", keys(dirs), d.PlanKey, changed))
	}

	dir := plansDir + d.PlanKey + "/"
	tree := fstest.MapFS{}
	for _, p := range changed {
		if !strings.HasPrefix(p, dir) {
			continue
		}
		data, err := command("git", "-C", s.remote, "show", d.Head+":"+p)
		if err != nil {
			t.Fatalf("git show %s:%s: %v\n%s", d.Head, p, err, data)
		}
		tree[strings.TrimPrefix(p, dir)] = &fstest.MapFile{Data: []byte(data)}
	}
	if _, ok := tree["plan.md"]; !ok {
		probs = append(probs, fmt.Sprintf("%s has no plan.md: %v", dir, changed))
	}
	tasks, ok := tree["tasks.yaml"]
	if !ok {
		return append(probs, fmt.Sprintf("%s has no tasks.yaml: %v", dir, changed))
	}
	list, tprobs := tasklist.ValidateTasks(d.PlanKey, tasks.Data, tree, []string{"feature", "bug"}, nil)
	for _, p := range tprobs {
		probs = append(probs, fmt.Sprintf("%stasks.yaml: %v", dir, p))
	}
	t.Logf("mint: %d task(s) in %s", len(list.Tasks), dir)
	return probs
}

// branchHead is the bare remote's branch name, or "".
func (s *smoke) branchHead(name string) string {
	out, err := command("git", "-C", s.remote, "rev-parse", "--verify", "-q", "refs/heads/"+name)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}

func keys(m map[string]bool) []string {
	var ks []string
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}

// dryMint is the fake claude's mint: a one-task plan, committed, and a
// done draft.
var dryMint = `gh issue list --state open >/dev/null &&
mkdir -p plans/greet/tasks &&
printf '# Greet\n' > plans/greet/plan.md &&
printf 'version: 1\nplan: greet\ntasks:\n  - key: hello\n    type: feature\n    title: Add Hello\n    body: tasks/hello.md\n    depends_on: []\n' > plans/greet/tasks.yaml &&
printf 'Add Hello.\n' > plans/greet/tasks/hello.md &&
git add plans && git commit -qm 'Plan greet' &&
printf '%s' '{"result":"done","done":{"plan_key":"greet","proposal":{"title":"Plan greet","body":"One task."}}}' > "$AGENT_LOOP_CLAUDE_DRAFT"`

// TestPlanT5_MintDryRun runs the live mint smoke's flow with the fake
// claude, so the harness is tested where the live test is skipped
// (real-mint plan T5).
func TestPlanT5_MintDryRun(t *testing.T) {
	s := newSmokeWith(t, mintSeed)
	s.claudeBin = fakeClaude
	s.sandbox = true
	s.stageEnv[contract.StageMint] = []string{"FAKECLAUDE_SHELL=" + dryMint}
	s.mintFlow()
	if calls := s.ghCalls(); !strings.Contains(calls, "issue list --state open") {
		t.Errorf("gh calls lack the issue list:\n%s", calls)
	}
}

// TestPlanT5_MintDryRunRejectsBadPlanBranch shows each of mintFlow's plan
// branch checks failing. The handler refuses to push such a branch, so each
// case runs the good dry-run mint and then breaks the pushed branch, as a
// handler regression would (real-mint plan T5, review R2).
func TestPlanT5_MintDryRunRejectsBadPlanBranch(t *testing.T) {
	cases := []struct {
		name, change, want string
	}{
		{"stray file", "printf 'x\\n' > notes.txt", "the plan branch changes notes.txt, outside a plan directory"},
		{"second plan directory", "mkdir -p plans/other && printf '# Other\\n' > plans/other/plan.md", "the plan branch changes plan directories [greet other], want only greet"},
		{"missing plan.md", "rm plans/greet/plan.md", "plans/greet/ has no plan.md"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := newSmokeWith(t, mintSeed)
			s.claudeBin = fakeClaude
			s.sandbox = true
			s.stageEnv[contract.StageMint] = []string{"FAKECLAUDE_SHELL=" + dryMint}
			d := s.mint()
			if probs := s.mintPlanProblems(d); len(probs) != 0 {
				t.Fatalf("the good dry-run plan has problems: %q", probs)
			}
			ws := s.workspace("break", mintBranch)
			if out, err := command("sh", "-c", "cd \"$1\" && "+c.change+" && git add -A && git commit -qm break", "sh", ws); err != nil {
				t.Fatalf("break the plan branch: %v\n%s", err, out)
			}
			git(t, ws, "push", "-q", "origin", mintBranch)
			broken := *d
			broken.Head = s.branchHead(mintBranch)
			probs := s.mintPlanProblems(&broken)
			if len(probs) != 1 || !strings.Contains(probs[0], c.want) {
				t.Errorf("problems = %q, want one containing %q", probs, c.want)
			}
		})
	}
}

// TestPlanT5_GhIssueListIsEmpty: the fake gh answers "gh issue list" with no
// issues, printing [] when JSON is asked for, as real gh does (work plan
// #429 D1, review R1).
func TestPlanT5_GhIssueListIsEmpty(t *testing.T) {
	s := newSmoke(t)
	gh := s.ghDir + "/gh"
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"issue", "list", "--state", "open"}, ""},
		{[]string{"issue", "list", "--state", "open", "--json", "number,title"}, "[]"},
		{[]string{"issue", "list", "--json=number"}, "[]"},
	} {
		out, err := command(gh, c.args...)
		if err != nil || strings.TrimSpace(out) != c.want {
			t.Errorf("gh %v = %q, %v; want %q", c.args, out, err, c.want)
		}
	}
}
