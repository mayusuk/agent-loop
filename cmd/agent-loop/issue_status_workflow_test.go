package main

import (
	"errors"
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
		If    string `yaml:"if"`
		Steps []struct {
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
// expression into the script.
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
	for name, job := range wf.Jobs {
		for _, s := range job.Steps {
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
// call. pulls.<n> is the answer to the nth lookup; a missing one fails, as an
// API error does.
const fakeGH = `#!/bin/bash
printf '%s\n' "$*" >>"$FAKE/log"
case "$1 $2" in
"api "*)
  n=$(($(cat "$FAKE/n" 2>/dev/null || echo 0) + 1)); echo "$n" >"$FAKE/n"
  cat "$FAKE/pulls.$n" ;;
"issue view") cat "$FAKE/issue.$3" 2>/dev/null ;;
esac
`

// runIssueStatus runs the workflow's script for a push of commit "abc" with
// the given lookup answers and issue states. It returns the gh calls that
// write, the output, and whether the script succeeded.
func runIssueStatus(t *testing.T, pulls []string, issues map[string]string) (writes []string, out string, ok bool) {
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

func mergedPR(body, head string) string {
	return `{"merged_at":"2026-12-22T02:31:53Z","merge_commit_sha":"abc","base":{"ref":"main"},"head":{"ref":"` +
		head + `"},"html_url":"https://x/pull/9","body":` + body + `}`
}

func TestIssue576_IssueStatusMarksTheMergedPRsIssuesDone(t *testing.T) {
	const labels = " --add-label status:done --remove-label status:ready,status:in-progress,status:in-review,status:blocked"
	edit := func(n string) string { return "issue edit " + n + labels }
	closed := func(n string) string { return "issue close " + n + " --comment Merged in https://x/pull/9." }
	open := map[string]string{"5": "OPEN", "6": "OPEN", "7": "CLOSED"}
	cases := []struct {
		name  string
		pulls []string
		want  []string
	}{
		{"body and branch, each issue once", []string{"[" + mergedPR(`"Closes #5\nfixes #6, part of #7"`, "issue/5-x") + "]"},
			[]string{edit("5"), closed("5"), edit("6"), closed("6")}},
		{"an issue GitHub already closed is only labelled", []string{"[" + mergedPR(`"Resolves #7"`, "b") + "]"}, []string{edit("7")}},
		{"no body, branch only", []string{"[" + mergedPR("null", "issue/5-x") + "]"}, []string{edit("5"), closed("5")}},
		{"an unknown issue is skipped", []string{"[" + mergedPR(`"Closes #99, closes #5"`, "b") + "]"}, []string{edit("5"), closed("5")}},
		{"shell text in the PR is data", []string{"[" + mergedPR(`"$(gh issue close 6) `+"`gh issue close 6`"+` \"; gh issue close 6; closes #5"`, "issue/$(gh issue close 6)-x") + "]"},
			[]string{edit("5"), closed("5")}},
		{"the PR is linked late", []string{"[]", "[]", "[" + mergedPR(`"Closes #5"`, "b") + "]"}, []string{edit("5"), closed("5")}},
		{"a lookup error is retried", []string{"", "[" + mergedPR(`"Closes #5"`, "b") + "]"}, []string{edit("5"), closed("5")}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, out, ok := runIssueStatus(t, tc.pulls, open)
			if !ok || !slices.Equal(got, tc.want) {
				t.Errorf("ok %v, writes %q, want %q\n%s", ok, got, tc.want, out)
			}
		})
	}
}

// TestIssue576_IssueStatusIgnoresOtherPushes: a direct push, an open PR that
// contains the commit, and a PR merged elsewhere or by another commit change
// no issue.
func TestIssue576_IssueStatusIgnoresOtherPushes(t *testing.T) {
	pr := mergedPR(`"Closes #5"`, "issue/5-x")
	for name, list := range map[string]string{
		"direct push":    "[]",
		"open PR":        "[" + strings.Replace(pr, `"2026-12-22T02:31:53Z"`, "null", 1) + "]",
		"other base":     "[" + strings.Replace(pr, `"ref":"main"`, `"ref":"dev"`, 1) + "]",
		"another commit": "[" + strings.Replace(pr, `"abc"`, `"def"`, 1) + "]",
	} {
		t.Run(name, func(t *testing.T) {
			got, out, ok := runIssueStatus(t, []string{list, list, list, list}, map[string]string{"5": "OPEN"})
			if !ok || len(got) != 0 {
				t.Errorf("ok %v, writes %q, want none\n%s", ok, got, out)
			}
		})
	}
}

// TestIssue576_IssueStatusFailsWhenTheLookupFails: an API failure must show as
// a failed run, not as a push without a PR.
func TestIssue576_IssueStatusFailsWhenTheLookupFails(t *testing.T) {
	if got, out, ok := runIssueStatus(t, nil, nil); ok || len(got) != 0 {
		t.Errorf("ok %v, writes %q, want a failure\n%s", ok, got, out)
	}
}
