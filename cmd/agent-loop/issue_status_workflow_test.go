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
// call. pulls.<n> is the answer to the nth lookup of the commit's PRs and text
// the one to the query for the PR's body; a missing file fails, as an API error
// does.
const fakeGH = `#!/bin/bash
printf '%s\n' "$*" >>"$FAKE/log"
case "$1 $2" in
"api graphql") cat "$FAKE/text" ;;
"api "*)
  n=$(($(cat "$FAKE/n" 2>/dev/null || echo 0) + 1)); echo "$n" >"$FAKE/n"
  cat "$FAKE/pulls.$n" ;;
"issue view") cat "$FAKE/issue.$3" 2>/dev/null ;;
esac
`

// runIssueStatus runs the workflow's script for a push of commit "abc" with
// the given lookup answers, PR text and issue states. It returns the gh calls
// that write, the output, and whether the script succeeded.
func runIssueStatus(t *testing.T, pulls []string, text string, issues map[string]string) (writes []string, out string, ok bool) {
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
	for i, p := range pulls {
		if p != "" {
			write("pulls."+string(rune('1'+i)), p, 0o644)
		}
	}
	if text != "" {
		write("text", text, 0o644)
	}
	for n, state := range issues {
		write("issue."+n, state+"\n", 0o644)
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
func prText(t *testing.T, body, editedAt string) string {
	t.Helper()
	node := map[string]any{"body": body, "mergedAt": mergedAt, "lastEditedAt": nil}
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

func TestIssue576_IssueStatusMarksTheMergedPRsIssuesDone(t *testing.T) {
	open := map[string]string{"5": "OPEN", "6": "OPEN", "7": "CLOSED", "55": "OPEN"}
	five := []string{editIssue("5"), closeIssue("5")}
	cases := []struct {
		name, body, head string
		lookups          []string // before the one that finds the PR
		want             []string
	}{
		{"each keyword once", "Closes #5\nfixes #6, closes #5, see #55", "b", nil, append(slices.Clone(five), editIssue("6"), closeIssue("6"))},
		{"keywords win over the branch", "Closes #5", "issue/6-x", nil, five},
		{"a keyword wins over a mention", "Part of #5. Closes #5", "issue/5-x", nil, five},
		{"an issue GitHub already closed is only labelled", "Resolves #7", "b", nil, []string{editIssue("7")}},
		{"no body: the branch's issue", "", "issue/5-x", nil, five},
		{"a body without the issue: the branch's issue", "Like #55 and #6", "issue/5-x", nil, five},
		{"part of the branch's issue", "Part of #5", "issue/5-x", nil, nil},
		{"any other mention of the branch's issue", "Step 1 of https://github.com/o/r/issues/5.", "issue/5-x", nil, nil},
		{"no keyword and no issue branch", "Like #5", "b", nil, nil},
		{"an unknown issue is skipped", "Closes #99, closes #5", "b", nil, five},
		{"shell text in the PR is data", "$(gh issue close 6) `gh issue close 6` \"; gh issue close 6; closes #5", "issue/$(gh issue close 6)-x", nil, five},
		{"the PR is linked late", "Closes #5", "b", []string{"[]", "[]"}, five},
		{"a lookup error is retried", "Closes #5", "b", []string{""}, five},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pulls := append(slices.Clone(tc.lookups), "["+mergedPR(tc.head)+"]")
			got, out, ok := runIssueStatus(t, pulls, prText(t, tc.body, ""), open)
			if !ok || !slices.Equal(got, tc.want) {
				t.Errorf("ok %v, writes %q, want %q\n%s", ok, got, tc.want, out)
			}
		})
	}
}

// TestIssue576_IssueStatusIgnoresALaterEdit: a PR's author can still edit the
// body after the merge, so an edited one changes no issue and fails the run.
func TestIssue576_IssueStatusIgnoresALaterEdit(t *testing.T) {
	for editedAt, want := range map[string]bool{
		"2026-12-22T02:31:52Z": true,
		mergedAt:               true,
		"2026-12-22T02:31:54Z": false,
	} {
		got, out, ok := runIssueStatus(t, []string{"[" + mergedPR("b") + "]"}, prText(t, "Closes #5", editedAt), map[string]string{"5": "OPEN"})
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
			got, out, ok := runIssueStatus(t, []string{list, list, list, list}, prText(t, "Closes #5", ""), map[string]string{"5": "OPEN"})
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
