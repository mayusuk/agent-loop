package claude

import (
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// denied reports whether one of rules covers p: the rule's pattern matches p or
// a directory that holds it, without regard to case.
func denied(t *testing.T, rules []string, p string) bool {
	t.Helper()
	for _, r := range rules {
		pat, ok := strings.CutPrefix(r, "Read(/")
		if pat, ok = strings.CutSuffix(pat, ")"); !ok {
			t.Fatalf("rule %q", r)
		}
		pat = strings.ReplaceAll(pat, "-]", `\-]`) // path.Match wants it escaped
		for d := p; d != "/"; d = path.Dir(d) {
			m, err := path.Match(strings.ToLower(pat), strings.ToLower(d))
			if err != nil {
				t.Fatalf("rule %q: %v", r, err)
			}
			if m {
				return true
			}
		}
	}
	return false
}

// TestIssue689_HiddenPaths: Claude's own reads get a deny rule for everything in
// the work area but the run's own paths.
func TestIssue689_HiddenPaths(t *testing.T) {
	p := writeFile(t, t.TempDir(), "s.json", `{"sandbox":{"enabled":true,"failIfUnavailable":true,"allowUnsandboxedCommands":false,"filesystem":{
"denyRead":["/home/o/.ssh","/c [x]/ws"],
"allowRead":["/c [x]/ws/runs/issue-7-ab12","/c [x]/ws/results/item_a_42_1_implement_1_12/out","/c [x]/ws/results/item_a_42_1_implement_1_12/input.json","/c [x]/ws/repos/github.com-o-a-1f.git","/c [x]/ws/repos/github.com-o-b-2f.git","/elsewhere"]}}}`)
	rules, err := HiddenPaths(p)
	if err != nil {
		t.Fatal(err)
	}
	for _, own := range []string{
		"runs", "runs/issue-7-ab12", "runs/issue-7-ab12/x/CLAUDE.md", "results/item_a_42_1_implement_1_12/out/draft.json",
		"results/item_a_42_1_implement_1_12/input.json", "repos/github.com-o-a-1f.git/HEAD", "repos/github.com-o-b-2f.git/HEAD",
	} {
		if denied(t, rules, "/c [x]/ws/"+own) {
			t.Errorf("the run's own %s is denied", own)
		}
	}
	for _, other := range []string{
		"runs/issue-7-ab13/x", "runs/issue-7-ab1", "runs/issue-7-ab12c/x", "runs/z", "runs/main-00/CLAUDE.md",
		"results/item_b_42_1_implement_1_12/run.log", "results/item_a_42_1_implement_1_1/run.log", "results/item_a_42_1_implement_1_123/run.log",
		"repos/github.com-o-c-1f.git/config", "repos/github.com-o-a-1f.lock", "new/x", "r/x",
	} {
		if !denied(t, rules, "/c [x]/ws/"+other) {
			t.Errorf("%s is not denied", other)
		}
	}
	for _, r := range rules {
		if strings.Contains(r, ".ssh") || strings.Contains(r, "elsewhere") {
			t.Errorf("rule %q isn't about the work area", r)
		}
	}

	// They go to claude as --disallowedTools, before the prompt.
	m, err := SandboxMode(func(k string) string { return map[string]string{EnvSettings: p}[k] }, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	args := m.Args(nil, "-go")
	i := slices.Index(args, "--disallowedTools")
	if i < 0 || !slices.Equal(args[i+1:i+1+len(rules)], rules) || args[i+1+len(rules)] != "--managed-settings" || !slices.Equal(args[len(args)-2:], []string{"--", "-go"}) {
		t.Errorf("args = %q", args)
	}
}

func TestIssue689_HiddenPathsWithoutAWorkArea(t *testing.T) {
	dir := t.TempDir()
	for name, settings := range map[string]string{
		"no lists":          `{"sandbox":{}}`,
		"nothing allowed":   `{"sandbox":{"filesystem":{"denyRead":["/ws"],"allowRead":[]}}}`,
		"allowed elsewhere": `{"sandbox":{"filesystem":{"denyRead":["/ws"],"allowRead":["/ws2/a","/ws"]}}}`,
	} {
		if r, err := HiddenPaths(writeFile(t, dir, "s.json", settings)); err != nil || len(r) != 0 {
			t.Errorf("%s: %q, %v; want no rules", name, r, err)
		}
	}
	for _, p := range []string{filepath.Join(dir, "none.json"), writeFile(t, dir, "bad.json", "{")} {
		if _, err := HiddenPaths(p); err == nil || !strings.Contains(err.Error(), p) {
			t.Errorf("%s: %v, want an error that names the file", p, err)
		}
	}
}
