package main

import (
	"encoding/json"
	"errors"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

var workflowsDir = filepath.Join("..", "..", ".github", "workflows")

type workflowFile struct {
	On          yaml.Node         `yaml:"on"`
	Permissions map[string]string `yaml:"permissions"`
	Jobs        map[string]struct {
		If          string    `yaml:"if"`
		Permissions yaml.Node `yaml:"permissions"`
		Steps       []struct {
			If   string            `yaml:"if"`
			Uses string            `yaml:"uses"`
			Env  map[string]string `yaml:"env"`
			Run  string            `yaml:"run"`
		} `yaml:"steps"`
	} `yaml:"jobs"`
}

func readWorkflow(t *testing.T, path string) workflowFile {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var wf workflowFile
	if err := yaml.Unmarshal(b, &wf); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	return wf
}

// triggers returns the event names of a workflow's on: key, in any of its
// three forms (a name, a list or a map).
func (wf workflowFile) triggers() []string {
	switch wf.On.Kind {
	case yaml.ScalarNode:
		return []string{wf.On.Value}
	case yaml.SequenceNode, yaml.MappingNode:
		step := 1
		if wf.On.Kind == yaml.MappingNode {
			step = 2
		}
		var names []string
		for i := 0; i < len(wf.On.Content); i += step {
			names = append(names, wf.On.Content[i].Value)
		}
		return names
	}
	return nil
}

// TestIssue576_NoWorkflowUsesPullRequestTarget: GitHub blocks the event on
// public repositories, so such a workflow ends in startup_failure every time.
func TestIssue576_NoWorkflowUsesPullRequestTarget(t *testing.T) {
	files, err := filepath.Glob(filepath.Join(workflowsDir, "*.y*ml"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no workflows found: %v", err)
	}
	for _, f := range files {
		names := readWorkflow(t, f).triggers()
		if len(names) == 0 {
			t.Errorf("%s: no triggers read", f)
		}
		if slices.Contains(names, "pull_request_target") {
			t.Errorf("%s runs on pull_request_target", f)
		}
	}
}

// TestIssue576_IssueStatusRunsOnlyMainsCode: the job's token can edit issues,
// so it runs only on pushes to main, uses no action or checkout, and puts no
// expression into the script. It has no condition that could skip it silently,
// and its script gets the token and nothing else.
func TestIssue576_IssueStatusRunsOnlyMainsCode(t *testing.T) {
	wf := readWorkflow(t, filepath.Join(workflowsDir, "wf-issue-status.yml"))
	var on map[string]map[string][]string
	if err := wf.On.Decode(&on); err != nil {
		t.Fatal(err)
	}
	if len(on) != 1 || len(on["push"]) != 1 || !slices.Equal(on["push"]["branches"], []string{"main"}) {
		t.Errorf("on = %v, want only push to main", on)
	}
	if len(wf.Permissions) != 2 || wf.Permissions["issues"] != "write" || wf.Permissions["pull-requests"] != "read" {
		t.Errorf("permissions = %v, want issues: write and pull-requests: read only", wf.Permissions)
	}
	if len(wf.Jobs) != 1 {
		t.Errorf("%d jobs, want 1", len(wf.Jobs))
	}
	wantEnv := map[string]string{"GH_TOKEN": "${{ secrets.GITHUB_TOKEN }}", "GH_REPO": "${{ github.repository }}"}
	for name, job := range wf.Jobs {
		if job.If != "" {
			t.Errorf("job %s runs only if %q", name, job.If)
		}
		if !job.Permissions.IsZero() {
			t.Errorf("job %s sets its own permissions", name)
		}
		if len(job.Steps) != 1 {
			t.Errorf("job %s has %d steps, want 1", name, len(job.Steps))
		}
		for _, s := range job.Steps {
			if s.If != "" {
				t.Errorf("a step of job %s runs only if %q", name, s.If)
			}
			if !maps.Equal(s.Env, wantEnv) {
				t.Errorf("job %s: env = %v, want %v", name, s.Env, wantEnv)
			}
			if s.Uses != "" {
				t.Errorf("job %s uses %s", name, s.Uses)
			}
			if strings.Contains(s.Run, "${{") {
				t.Errorf("job %s puts an expression in its script", name)
			}
		}
	}
}

// fakeGH answers the workflow's gh calls from files in $FAKE and logs each
// call. pulls.<n> is the answer to the nth lookup of the commit's PRs, text the
// one to the query for the PR's body and closing issues, and issue.<n> what
// gh issue view finds under that number; a missing pulls or text file fails, as
// an API error does, and a missing issue gives gh's own message for it. A line
// "<command> <n>" in fail makes that gh issue command fail for that issue. The
// text is only given for a query that GitHub would accept and that asks for every
// field the script reads, and an issue only for the fields its filter needs.
const fakeGH = `#!/bin/bash
printf '%s\n' "$*" >>"$FAKE/log"
if [ "$1" = issue ] && grep -qx "$2 $3" "$FAKE/fail"; then
  echo "HTTP 502: Bad Gateway" >&2
  exit 1
fi
case "$1 $2" in
"api graphql")
  query=" $(printf '%s' "$*" | tr -s '[:space:]' ' ') "
  for want in "id=PR_1" "query=query(\$id: ID!) {" "node(id: \$id)" "... on PullRequest {" "body" "lastEditedAt" "mergedAt" \
    "closingIssuesReferences(first: 100) { nodes {" "number" "repository { nameWithOwner }"; do
    case "$query" in
    *" $want "*) ;;
    *) echo "fake gh: the query lacks $want" >&2; exit 1 ;;
    esac
  done
  cat "$FAKE/text" ;;
"api "*)
  n=$(($(cat "$FAKE/n" 2>/dev/null || echo 0) + 1)); echo "$n" >"$FAKE/n"
  cat "$FAKE/pulls.$n" ;;
"issue view")
  [ "$4 $5" = "--json state,url" ] || { echo "fake gh: issue view without state and url: $*" >&2; exit 1; }
  if [ ! -e "$FAKE/issue.$3" ]; then
    echo "GraphQL: Could not resolve to an issue or pull request with the number of $3. (repository.issue)" >&2
    exit 1
  fi
  jq -r "$7" "$FAKE/issue.$3" ;;
esac
`

// runIssueStatus runs the workflow's script for a push of commit "abc" with
// the given lookup answers, PR text and issue states; "PR" is an open pull
// request, which gh issue view also answers for. Each of fail, such as
// "edit 5", is a gh issue command that fails. It returns the gh calls that
// write, failed ones included, the output, and whether the script succeeded.
func runIssueStatus(t *testing.T, pulls []string, text string, issues map[string]string, fail ...string) (writes []string, out string, ok bool) {
	t.Helper()
	for _, tool := range []string{"bash", "jq"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("no %s", tool)
		}
	}
	job, found := readWorkflow(t, filepath.Join(workflowsDir, "wf-issue-status.yml")).Jobs["close-linked-issues"]
	if !found || len(job.Steps) != 1 {
		t.Fatal("want job close-linked-issues with one step")
	}
	dir := t.TempDir()
	write := func(name, text string, mode os.FileMode) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), mode); err != nil {
			t.Fatal(err)
		}
	}
	write("gh", fakeGH, 0o755)
	write("sleep", "#!/bin/sh\n", 0o755)
	write("fail", strings.Join(fail, "\n")+"\n", 0o644)
	for i, p := range pulls {
		if p != "" {
			write("pulls."+string(rune('1'+i)), p, 0o644)
		}
	}
	if text != "" {
		write("text", text, 0o644)
	}
	for n, state := range issues {
		kind := "issues"
		if state == "PR" {
			state, kind = "OPEN", "pull"
		}
		write("issue."+n, `{"state":"`+state+`","url":"https://github.com/o/r/`+kind+`/`+n+`"}`, 0o644)
	}
	cmd := exec.Command("bash", "-e", "-c", job.Steps[0].Run)
	cmd.Dir = dir
	cmd.Env = []string{"PATH=" + dir + ":" + os.Getenv("PATH"), "FAKE=" + dir, "GH_REPO=o/r", "GITHUB_SHA=abc"}
	b, err := cmd.CombinedOutput()
	var ee *exec.ExitError
	if err != nil && !errors.As(err, &ee) {
		t.Fatal(err)
	}
	log, _ := os.ReadFile(filepath.Join(dir, "log"))
	for _, l := range strings.Split(strings.TrimSpace(string(log)), "\n") {
		if strings.HasPrefix(l, "issue edit") || strings.HasPrefix(l, "issue close") {
			writes = append(writes, l)
		}
	}
	return writes, string(b), err == nil
}

const mergedAt = "2026-12-22T02:31:53Z"

// mergedPR is the commit lookup's entry for a PR that commit "abc" merged.
func mergedPR(head string) string {
	return `{"merged_at":"` + mergedAt + `","merge_commit_sha":"abc","base":{"ref":"main"},"head":{"ref":"` +
		head + `"},"node_id":"PR_1","html_url":"https://x/pull/9"}`
}

// prText is the GraphQL answer for that PR; editedAt "" means never edited.
// closing are the issues GitHub links to it, as "5" or "other/repo#5".
func prText(t *testing.T, body, editedAt string, closing ...string) string {
	t.Helper()
	nodes := []any{}
	for _, c := range closing {
		repo, n, found := strings.Cut(c, "#")
		if !found {
			repo, n = "o/r", c
		}
		nodes = append(nodes, map[string]any{"number": json.Number(n), "repository": map[string]any{"nameWithOwner": repo}})
	}
	node := map[string]any{"body": body, "mergedAt": mergedAt, "lastEditedAt": nil,
		"closingIssuesReferences": map[string]any{"nodes": nodes}}
	if editedAt != "" {
		node["lastEditedAt"] = editedAt
	}
	b, err := json.Marshal(map[string]any{"data": map[string]any{"node": node}})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func editIssue(n string) string {
	return "issue edit " + n + " --add-label status:done --remove-label status:ready,status:in-progress,status:in-review,status:blocked"
}

func closeIssue(n string) string {
	return "issue close " + n + " --comment Merged in https://x/pull/9."
}

// TestIssue576_IssueStatusMarksTheMergedPRsIssuesDone: closing is GitHub's own
// reading of each body, checked against real pull requests (#584).
func TestIssue576_IssueStatusMarksTheMergedPRsIssuesDone(t *testing.T) {
	issues := map[string]string{"5": "OPEN", "6": "OPEN", "7": "CLOSED", "8": "PR", "55": "OPEN"}
	five := []string{editIssue("5"), closeIssue("5")}
	six := []string{editIssue("6"), closeIssue("6")}
	cases := []struct {
		name, body, head string
		closing          []string
		lookups          []string // before the one that finds the PR
		want             []string
	}{
		{"every issue it closes", "Closes #5\nfixes #6, see #55", "b", []string{"5", "6"}, nil, slices.Concat(five, six)},
		{"closing issues win over the branch", "Closes #5", "issue/6-x", []string{"5"}, nil, five},
		{"a keyword wins over a mention", "Part of #5. Closes #5", "issue/5-x", []string{"5"}, nil, five},
		{"an issue GitHub already closed is only labelled", "Resolves #7", "b", []string{"7"}, nil, []string{editIssue("7")}},
		{"R5: a pull request after a keyword", "Closes #5. Option B: close #8 unmerged", "b", []string{"5"}, nil, five},
		{"R5: a pull request in the branch name", "", "issue/8-x", nil, nil, nil},
		{"R6: a keyword in a hidden comment", "<!-- closes #6 -->", "b", nil, nil, nil},
		{"R6: a keyword in code", "Example: `fixes #6`", "issue/5-x", nil, nil, five},
		{"R6: a keyword in a fenced block", "```\nfixes #6\n```", "issue/5-x", nil, nil, five},
		{"R7: a colon after the keyword", "Closes: #5", "issue/5-x", []string{"5"}, nil, five},
		{"R7: the repository before the number", "Closes o/r#5", "issue/5-x", []string{"5"}, nil, five},
		{"another repository's issue is left alone", "Closes other/repo#6", "issue/5-x", []string{"other/repo#6"}, nil, nil},
		{"another repository's issue beside its own", "Closes other/repo#6, closes #5", "b", []string{"other/repo#6", "5"}, nil, five},
		{"no body: the branch's issue", "", "issue/5-x", nil, nil, five},
		{"a body without the issue: the branch's issue", "Like #55 and #6", "issue/5-x", nil, nil, five},
		{"part of the branch's issue", "Part of #5", "issue/5-x", nil, nil, nil},
		{"any other mention of the branch's issue", "Step 1 of https://github.com/o/r/issues/5.", "issue/5-x", nil, nil, nil},
		{"no closing issue and no issue branch", "Like #5", "b", nil, nil, nil},
		{"an unknown issue is skipped", "", "issue/99-x", nil, nil, nil},
		{"shell text in the PR is data", "$(gh issue close 6) `gh issue close 6` \"; gh issue close 6; ", "issue/5-$(gh issue close 6)", nil, nil, five},
		{"the PR is linked late", "Closes #5", "b", []string{"5"}, []string{"[]", "[]"}, five},
		{"a lookup error is retried", "Closes #5", "b", []string{"5"}, []string{""}, five},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pulls := append(slices.Clone(tc.lookups), "["+mergedPR(tc.head)+"]")
			got, out, ok := runIssueStatus(t, pulls, prText(t, tc.body, "", tc.closing...), issues)
			if !ok || !slices.Equal(got, tc.want) {
				t.Errorf("ok %v, writes %q, want %q\n%s", ok, got, tc.want, out)
			}
		})
	}
}

// TestIssue576_IssueStatusIgnoresALaterEdit: a PR's author can still edit the
// body after the merge, and GitHub's list of closing issues follows the edit, so
// an edited one changes no issue and fails the run.
func TestIssue576_IssueStatusIgnoresALaterEdit(t *testing.T) {
	for editedAt, want := range map[string]bool{
		"2026-12-22T02:31:52Z": true,
		mergedAt:               true,
		"2026-12-22T02:31:54Z": false,
	} {
		got, out, ok := runIssueStatus(t, []string{"[" + mergedPR("b") + "]"}, prText(t, "Closes #5", editedAt, "5"), map[string]string{"5": "OPEN"})
		if ok != want || (len(got) != 0) != want {
			t.Errorf("edited at %s: ok %v, writes %q, want done: %v\n%s", editedAt, ok, got, want, out)
		}
	}
}

// TestIssue576_IssueStatusIgnoresOtherPushes: a direct push, an open PR that
// contains the commit, and a PR merged elsewhere or by another commit change
// no issue.
func TestIssue576_IssueStatusIgnoresOtherPushes(t *testing.T) {
	pr := mergedPR("issue/5-x")
	for name, list := range map[string]string{
		"direct push":    "[]",
		"open PR":        "[" + strings.Replace(pr, `"2026-12-22T02:31:53Z"`, "null", 1) + "]",
		"other base":     "[" + strings.Replace(pr, `"ref":"main"`, `"ref":"dev"`, 1) + "]",
		"another commit": "[" + strings.Replace(pr, `"abc"`, `"def"`, 1) + "]",
	} {
		t.Run(name, func(t *testing.T) {
			got, out, ok := runIssueStatus(t, []string{list, list, list, list}, prText(t, "Closes #5", "", "5"), map[string]string{"5": "OPEN"})
			if !ok || len(got) != 0 {
				t.Errorf("ok %v, writes %q, want none\n%s", ok, got, out)
			}
		})
	}
}

// TestIssue576_IssueStatusFailsWhenALookupFails: an API failure must show as a
// failed run, not as a push without a PR or a PR without a body.
func TestIssue576_IssueStatusFailsWhenALookupFails(t *testing.T) {
	for name, pulls := range map[string][]string{"commit": nil, "body": {"[" + mergedPR("issue/5-x") + "]"}} {
		if got, out, ok := runIssueStatus(t, pulls, "", map[string]string{"5": "OPEN"}); ok || len(got) != 0 {
			t.Errorf("%s: ok %v, writes %q, want a failure\n%s", name, ok, got, out)
		}
	}
}

// TestIssue594_IssueStatusFailsWhenAnIssueCallFails: an issue that could not be
// read, labelled or closed fails the run by name, after the other issues.
func TestIssue594_IssueStatusFailsWhenAnIssueCallFails(t *testing.T) {
	issues := map[string]string{"5": "OPEN", "6": "OPEN"}
	five := []string{editIssue("5"), closeIssue("5")}
	six := []string{editIssue("6"), closeIssue("6")}
	cases := []struct {
		name   string
		fail   []string
		want   []string // calls tried
		failed string
	}{
		{"view", []string{"view 5"}, six, " #5"},
		{"label edit", []string{"edit 5"}, slices.Concat(five, six), " #5"},
		{"close", []string{"close 5"}, slices.Concat(five, six), " #5"},
		{"the last issue", []string{"edit 6"}, slices.Concat(five, six), " #6"},
		{"both issues", []string{"view 5", "close 6"}, six, " #5 #6"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, out, ok := runIssueStatus(t, []string{"[" + mergedPR("b") + "]"}, prText(t, "Closes #5, closes #6", "", "5", "6"), issues, tc.fail...)
			if ok || !slices.Equal(got, tc.want) {
				t.Errorf("ok %v, writes %q, want a failure and %q\n%s", ok, got, tc.want, out)
			}
			if !strings.HasSuffix(out, "run this job again:"+tc.failed+"\n") {
				t.Errorf("the output does not end by naming%s:\n%s", tc.failed, out)
			}
			for _, n := range strings.Fields(tc.failed) {
				if strings.Contains(out, n+" done") || strings.Contains(out, n+" is not an issue") {
					t.Errorf("the output hides that %s failed:\n%s", n, out)
				}
			}
		})
	}
}

// TestIssue594_IssueStatusFailsWithoutTheClosingList: an answer without the
// list of closing issues is not a PR that closes none.
func TestIssue594_IssueStatusFailsWithoutTheClosingList(t *testing.T) {
	for name, text := range map[string]string{
		"null list":  strings.Replace(prText(t, "", ""), `{"nodes":[]}`, "null", 1),
		"null nodes": strings.Replace(prText(t, "", ""), `"nodes":[]`, `"nodes":null`, 1),
	} {
		if !strings.Contains(text, "null") || strings.Contains(text, "[]") {
			t.Fatalf("%s: not in the answer %s", name, text)
		}
		got, out, ok := runIssueStatus(t, []string{"[" + mergedPR("issue/5-x") + "]"}, text, map[string]string{"5": "OPEN"})
		if ok || len(got) != 0 {
			t.Errorf("%s: ok %v, writes %q, want a failure\n%s", name, ok, got, out)
		}
	}
}
