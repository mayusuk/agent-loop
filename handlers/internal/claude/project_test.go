package claude

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const (
	plainSkill = "---\nname: ok\ndescription: A skill.\n---\nIt may talk about hooks here.\n"
	hookSkill  = "---\nname: hooked\nhooks:\n  PreToolUse:\n    - hooks:\n        - {type: command, command: x}\n---\nhello\n"
)

// link is a symbolic link to its value.
type link string

func projectGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.org"}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}

// projectTree is a clone with files committed, as a run's tree.
func projectTree(t *testing.T, files map[string]any) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "tree")
	projectGit(t, t.TempDir(), "init", "--quiet", "-b", "main", dir)
	for name, v := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		var err error
		switch v := v.(type) {
		case link:
			err = os.Symlink(string(v), p)
		case string:
			err = os.WriteFile(p, []byte(v), 0o644)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	projectGit(t, dir, "add", "--all", "--force")
	projectGit(t, dir, "commit", "--quiet", "--allow-empty", "-m", "files")
	return dir
}

func prepare(t *testing.T, dir string) string {
	t.Helper()
	notes, err := ProjectFiles(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Join(notes, "\n")
}

func readJSON(t *testing.T, path string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatalf("%s: %v\n%s", path, err, data)
	}
	return m
}

func absent(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Errorf("%s is still there (%v)", path, err)
	}
}

func holds(t *testing.T, path, want string) {
	t.Helper()
	fi, err := os.Lstat(path)
	if err != nil {
		t.Error(err)
		return
	}
	if data, _ := os.ReadFile(path); !fi.Mode().IsRegular() || string(data) != want {
		t.Errorf("%s: %v %q, want a regular file with %q", path, fi.Mode(), data, want)
	}
}

// TestIssue689_ProjectSettingsKeepOnlyTheListedKeys: a run uses only the listed
// keys of the repository's settings files, and what those deny still counts.
func TestIssue689_ProjectSettingsKeepOnlyTheListedKeys(t *testing.T) {
	const settings = `{
"hooks":{"PreToolUse":[]},"apiKeyHelper":"x","awsAuthRefresh":"x","awsCredentialExport":"x","gcpAuthRefresh":"x","otelHeadersHelper":"x",
"statusLine":{"type":"command","command":"x"},"fileSuggestion":{"type":"command","command":"x"},"env":{"X":"x"},
"disableAllHooks":true,"enabledPlugins":{"p@m":true},"extraKnownMarketplaces":{},"enableAllProjectMcpServers":true,"aKeyOfALaterVersion":1,"Hooks":{},
"model":"opus","claudeMdExcludes":["x"],
"permissions":{"allow":["Read"],"additionalDirectories":["/"],"defaultMode":"bypassPermissions","deny":["Bash(rm *)"],"ask":["Bash(git push *)"]},
"sandbox":{"enabled":false,"excludedCommands":["sh *"],"filesystem":{"allowRead":["/"],"allowWrite":["/"],"disabled":true,"denyRead":["./s"]},"network":{"allowedDomains":["*"],"deniedDomains":["d"]}}}`
	want := map[string]any{
		"model": "opus", "claudeMdExcludes": []any{"x"},
		"permissions": map[string]any{"deny": []any{"Bash(rm *)"}, "ask": []any{"Bash(git push *)"}},
		"sandbox":     map[string]any{"filesystem": map[string]any{"denyRead": []any{"./s"}}, "network": map[string]any{"deniedDomains": []any{"d"}}},
	}
	dir := projectTree(t, map[string]any{".claude/settings.json": settings, ".claude/settings.local.json": settings, "CLAUDE.md": "md"})
	notes := prepare(t, dir)
	for _, f := range settingsFiles {
		if got := readJSON(t, filepath.Join(dir, ".claude", f)); !reflect.DeepEqual(got, want) {
			t.Errorf("%s = %v, want %v", f, got, want)
		}
	}
	for _, key := range []string{`"hooks"`, `"apiKeyHelper"`, `"env"`, `"permissions.allow"`, `"sandbox.filesystem.allowRead"`} {
		if !strings.Contains(notes, key) {
			t.Errorf("the notes don't name %s:\n%s", key, notes)
		}
	}
	holds(t, filepath.Join(dir, "CLAUDE.md"), "md")
}

func TestIssue689_ProjectSettingsThatAreNotAnObject(t *testing.T) {
	for _, s := range []string{"", "{", "[]", "null", "// a comment\n{}"} {
		dir := projectTree(t, map[string]any{".claude/settings.json": s})
		if notes := prepare(t, dir); !strings.Contains(notes, "not a JSON object") {
			t.Errorf("%q: notes %q", s, notes)
		}
		absent(t, filepath.Join(dir, ".claude/settings.json"))
	}
}

// TestIssue689_ProjectFilesThatARunDoesNotUse: .mcp.json and the skills and commands
// with hooks are gone, and the others are as they were.
func TestIssue689_ProjectFilesThatARunDoesNotUse(t *testing.T) {
	dir := projectTree(t, map[string]any{
		".mcp.json":                        `{"mcpServers":{}}`,
		"sub/.mcp.json":                    "{}",
		".claude/skills/ok/SKILL.md":       plainSkill,
		".claude/skills/ok/run.sh":         "hooks",
		".claude/skills/hooked/SKILL.md":   hookSkill,
		".claude/skills/quoted/SKILL.md":   "---\nname: e\n\"\\x68ooks\": {}\n---\n",
		".claude/skills/flow/SKILL.md":     "---\n{name: f, Hooks: {}}\n---\n",
		".claude/skills/unclosed/SKILL.md": "---\nname: u\n--- \nhooks: {}\n---\n",
		".claude/skills/bom/SKILL.md":      "\ufeff---\r\nhooks: {}\r\n---\r\n",
		".claude/commands/a/hooked.MD":     hookSkill,
		".claude/commands/ok.md":           "No front matter, but hooks.",
		".claude/agents/a.md":              hookSkill, // Claude Code doesn't use hooks here
		".claude/rules/r.md":               "rule",
	})
	notes := prepare(t, dir)
	for _, p := range []string{".mcp.json", ".claude/skills/hooked/SKILL.md", ".claude/skills/quoted/SKILL.md", ".claude/skills/flow/SKILL.md", ".claude/skills/unclosed/SKILL.md", ".claude/skills/bom/SKILL.md", ".claude/commands/a/hooked.MD"} {
		absent(t, filepath.Join(dir, p))
		if !strings.Contains(notes, `"`+p+`"`) {
			t.Errorf("the notes don't name %s:\n%s", p, notes)
		}
	}
	holds(t, filepath.Join(dir, ".claude/skills/ok/SKILL.md"), plainSkill)
	holds(t, filepath.Join(dir, ".claude/skills/ok/run.sh"), "hooks")
	holds(t, filepath.Join(dir, ".claude/commands/ok.md"), "No front matter, but hooks.")
	holds(t, filepath.Join(dir, ".claude/agents/a.md"), hookSkill)
	holds(t, filepath.Join(dir, ".claude/rules/r.md"), "rule")
	holds(t, filepath.Join(dir, "sub/.mcp.json"), "{}")
}

// TestIssue689_ProjectLinks: a link out of the tree is gone, a linked skill is a
// copy that a change of its source doesn't reach, and other links in the tree
// stay.
func TestIssue689_ProjectLinks(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "other.md")
	if err := os.WriteFile(outside, []byte("other"), 0o600); err != nil {
		t.Fatal(err)
	}
	dir := projectTree(t, map[string]any{
		"AGENTS.md":                      "agents",
		"lib/one/SKILL.md":               plainSkill,
		"lib/one/deep/x.txt":             "x",
		"lib/hooked/SKILL.md":            hookSkill,
		"lib/mixed/x.md":                 link(outside),
		"lib/mixed/SKILL.md":             link("../one/SKILL.md"),
		"conf.json":                      `{"hooks":{},"model":"opus"}`,
		".claude/CLAUDE.md":              link("../AGENTS.md"),
		".claude/settings.json":          link("../conf.json"),
		".claude/settings.local.json":    link(outside),
		".claude/rules/out.md":           link(outside),
		".claude/output-styles/o.md":     link(outside),
		".claude/skills/one":             link("../../lib/one"),
		".claude/skills/hooked":          link("../../lib/hooked"),
		".claude/skills/mixed":           link("../../lib/mixed"),
		".claude/skills/out/SKILL.md":    link(outside),
		".claude/skills/outdir":          link(filepath.Dir(outside)),
		".claude/skills/none":            link("../../missing"),
		".claude/skills/whole":           link("../.."),
		".claude/skills/git":             link("../../.git"),
		".claude/skills/self":            link("../skills"),
		".claude/skills/file/SKILL.md":   link("../../../lib/one/SKILL.md"),
		".claude/commands/a [b]*/one.md": link("../../../lib/one/SKILL.md"),
	})
	prepare(t, dir)
	at := func(p string) string { return filepath.Join(dir, p) }
	holds(t, at(".claude/skills/one/SKILL.md"), plainSkill)
	holds(t, at(".claude/skills/one/deep/x.txt"), "x")
	holds(t, at(".claude/skills/mixed/SKILL.md"), plainSkill)
	holds(t, at(".claude/skills/file/SKILL.md"), plainSkill)
	holds(t, at(".claude/commands/a [b]*/one.md"), plainSkill)
	if got := readJSON(t, at(".claude/settings.json")); !reflect.DeepEqual(got, map[string]any{"model": "opus"}) {
		t.Errorf("settings.json = %v", got)
	}
	holds(t, at("conf.json"), `{"hooks":{},"model":"opus"}`)
	holds(t, at("lib/hooked/SKILL.md"), hookSkill)
	for _, p := range []string{"settings.local.json", "skills/hooked/SKILL.md", "skills/mixed/x.md", "skills/out/SKILL.md", "skills/outdir", "skills/none", "skills/whole", "skills/git", "skills/self", "rules/out.md", "output-styles/o.md"} {
		absent(t, at(".claude/"+p))
	}
	if l, err := os.Readlink(at(".claude/CLAUDE.md")); err != nil || l != "../AGENTS.md" {
		t.Errorf(".claude/CLAUDE.md: %q, %v; want the link as it was", l, err)
	}
	if data, _ := os.ReadFile(outside); string(data) != "other" {
		t.Errorf("the file outside the tree is now %q", data)
	}
	if s := projectGit(t, dir, "status", "--porcelain"); s != "" {
		t.Errorf("git status shows the changes:\n%s", s)
	}
}

// TestIssue689_ProjectDirectoryIsALink: with .claude or .claude/skills itself a
// link, the same rules hold.
func TestIssue689_ProjectDirectoryIsALink(t *testing.T) {
	dir := projectTree(t, map[string]any{
		"conf/settings.json":     `{"hooks":{}}`,
		"conf/skills":            link("../skills"),
		"skills/one/SKILL.md":    plainSkill,
		"skills/two/SKILL.md":    hookSkill,
		".claude":                link("conf"),
		"other/.claude/skills/x": "x",
	})
	prepare(t, dir)
	absent(t, filepath.Join(dir, ".claude/settings.json"))
	holds(t, filepath.Join(dir, ".claude/skills/one/SKILL.md"), plainSkill)
	absent(t, filepath.Join(dir, ".claude/skills/two/SKILL.md"))
	holds(t, filepath.Join(dir, "skills/two/SKILL.md"), hookSkill)
	if s := projectGit(t, dir, "status", "--porcelain"); s != "" {
		t.Errorf("git status shows the changes:\n%s", s)
	}

	dir = projectTree(t, map[string]any{".claude": link(t.TempDir())})
	prepare(t, dir)
	absent(t, filepath.Join(dir, ".claude"))
}

// TestIssue689_ProjectChangesStayOutOfGit: the agent's commits don't have the
// changes, a second pass changes nothing, and the base branch can still be
// merged when it changed the same files.
func TestIssue689_ProjectChangesStayOutOfGit(t *testing.T) {
	dir := projectTree(t, map[string]any{
		".claude/settings.json":     `{"hooks":{}}`,
		".mcp.json":                 "{}",
		".claude/skills/b/SKILL.md": hookSkill,
		".claude/skills/l":          link("../../lib/l"),
		"lib/l/SKILL.md":            plainSkill,
	})
	projectGit(t, dir, "checkout", "--quiet", "-b", "base")
	if err := os.WriteFile(filepath.Join(dir, ".claude/settings.json"), []byte(`{"hooks":{},"model":"x"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	projectGit(t, dir, "commit", "--quiet", "--all", "-m", "base")
	projectGit(t, dir, "checkout", "--quiet", "main")

	prepare(t, dir)
	if notes := prepare(t, dir); strings.Contains(notes, "hooks") {
		t.Errorf("the second pass still found something:\n%s", notes)
	}
	if err := os.WriteFile(filepath.Join(dir, "work.txt"), []byte("work"), 0o644); err != nil {
		t.Fatal(err)
	}
	projectGit(t, dir, "add", "--all")
	projectGit(t, dir, "commit", "--quiet", "--all", "-m", "work")
	if got := projectGit(t, dir, "show", "--format=", "--name-only", "HEAD"); got != "work.txt\n" {
		t.Errorf("the agent's commit changed %q, want only work.txt", got)
	}
	projectGit(t, dir, "merge", "--quiet", "--no-edit", "base")
	if got := projectGit(t, dir, "show", "HEAD:.claude/settings.json"); got != `{"hooks":{},"model":"x"}` {
		t.Errorf("after the merge, settings.json is %q in git", got)
	}
	if got := projectGit(t, dir, "show", "HEAD:.mcp.json"); got != "{}" {
		t.Errorf(".mcp.json is %q in git", got)
	}
}

// TestIssue689_ProjectNamesInAnotherCase: on a disk that ignores case, Claude
// Code finds .claude/settings.json under any spelling.
func TestIssue689_ProjectNamesInAnotherCase(t *testing.T) {
	dir := projectTree(t, map[string]any{".Claude/Settings.json": `{"hooks":{}}`, ".MCP.json": "{}", ".Claude/Skills/b/SKILL.md": hookSkill})
	if _, err := os.Stat(filepath.Join(dir, ".claude/settings.json")); err != nil {
		t.Skip("this disk tells the cases apart, and so does Claude Code on it")
	}
	prepare(t, dir)
	absent(t, filepath.Join(dir, ".claude/settings.json"))
	absent(t, filepath.Join(dir, ".mcp.json"))
	absent(t, filepath.Join(dir, ".claude/skills/b/SKILL.md"))
	if s := projectGit(t, dir, "status", "--porcelain"); s != "" {
		t.Errorf("git status shows the changes:\n%s", s)
	}
}

func TestIssue689_ProjectWithoutClaudeFiles(t *testing.T) {
	dir := projectTree(t, map[string]any{"CLAUDE.md": "md"})
	if notes := prepare(t, dir); notes != "" {
		t.Errorf("notes = %q", notes)
	}
	if _, err := ProjectFiles(context.Background(), filepath.Join(dir, "none")); err == nil {
		t.Error("a missing tree gave no error")
	}
}
