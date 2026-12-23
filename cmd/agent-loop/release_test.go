package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// pinnedUse matches a workflow step that uses an action pinned to a full
// commit SHA, with the version it stands for in a trailing comment.
var pinnedUse = regexp.MustCompile(`^\s*-?\s*uses:\s*[\w.-]+/[\w./-]+@[0-9a-f]{40}\s+#\s*v\d+\.\d+\.\d+\s*$`)

// usesLines returns the lines of a workflow that use an action. A key that only
// ends in "uses:", such as the permission "statuses:", isn't one.
func usesLines(workflow string) []string {
	var lines []string
	for _, l := range strings.Split(workflow, "\n") {
		t := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(l), "-"))
		if strings.HasPrefix(t, "uses:") {
			lines = append(lines, l)
		}
	}
	return lines
}

// unpinnedUses returns the uses: lines of a workflow that are not pinned to
// a commit SHA with a version comment.
func unpinnedUses(workflow string) []string {
	var bad []string
	for _, l := range usesLines(workflow) {
		if !pinnedUse.MatchString(l) {
			bad = append(bad, strings.TrimSpace(l))
		}
	}
	return bad
}

// TestIssue124_ReleaseWorkflowPinsActionsToCommitSHAs: the release job holds
// a token that writes the Homebrew tap, so a moved upstream tag must not
// reach it (PR #137 review R2).
func TestIssue124_ReleaseWorkflowPinsActionsToCommitSHAs(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", "release.yml"))
	if err != nil {
		t.Fatal(err)
	}
	wf := string(b)
	if n := len(usesLines(wf)); n < 3 {
		t.Fatalf("release.yml has %d uses: steps, want at least 3 (checkout, setup-go, goreleaser)", n)
	}
	if bad := unpinnedUses(wf); len(bad) > 0 {
		t.Fatalf("actions not pinned to a commit SHA with a version comment: %q", bad)
	}
}

// TestIssue577_EveryWorkflowPinsActionsToCommitSHAs: ci.yml used tags while
// the other workflows were pinned.
func TestIssue577_EveryWorkflowPinsActionsToCommitSHAs(t *testing.T) {
	dir := filepath.Join("..", "..", ".github", "workflows")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	uses := map[string]int{}
	for _, e := range entries {
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		uses[e.Name()] = len(usesLines(string(b)))
		if bad := unpinnedUses(string(b)); len(bad) > 0 {
			t.Errorf("%s: actions not pinned to a commit SHA with a version comment: %q", e.Name(), bad)
		}
	}
	for _, name := range []string{"ci.yml", "release.yml", "release-gate.yml", "base-image.yml"} {
		if uses[name] == 0 {
			t.Errorf("%s uses no action: the check is vacuous", name)
		}
	}
}

func TestIssue577_UsesLinesCountsOnlyActionSteps(t *testing.T) {
	wf := "permissions:\n  statuses: read\nsteps:\n  - uses: a/b@v1\n  - name: x\n    uses: c/d@v1\n"
	if got := usesLines(wf); len(got) != 2 {
		t.Errorf("got %q, want the two action steps", got)
	}
}

func TestIssue124_UnpinnedUsesRejectsTagsAndShortSHAs(t *testing.T) {
	cases := map[string]bool{
		"      - uses: actions/checkout@v4":                                                            false,
		"      - uses: goreleaser/goreleaser-action@v6.4.0":                                            false,
		"      - uses: actions/checkout@11d5960":                                                       false,
		"      - uses: actions/checkout@11d5960a326750d5838078e36cf38b85af677262":                      false, // no version comment
		"      - uses: actions/checkout@11d5960a326750d5838078e36cf38b85af677262 # v4.4.0":             true,
		"        uses: goreleaser/goreleaser-action@e435ccd777264be153ace6237001ef4d979d3a7a # v6.4.0": true,
	}
	for line, ok := range cases {
		bad := unpinnedUses(line)
		if ok && len(bad) != 0 {
			t.Errorf("%q: reported as unpinned", line)
		}
		if !ok && len(bad) != 1 {
			t.Errorf("%q: not reported as unpinned", line)
		}
	}
}

// releaseNotes runs scripts/release-notes.sh with args and returns its exit
// code, stdout and stderr.
func releaseNotes(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	script := filepath.Join("..", "..", "scripts", "release-notes.sh")
	cmd := exec.Command(sh, append([]string{script}, args...)...)
	var out, errOut strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &errOut
	err = cmd.Run()
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	return code, out.String(), errOut.String()
}

func writeChangelog(t *testing.T, text string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "CHANGELOG.md")
	if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

const sampleChangelog = `# Changelog

Intro.

## 0.2.0


Second release.

### Added

- b
  ` + "```" + `
  # a comment, not a heading
  ` + "```" + `


## 0.1.0

First release.

## 0.0.9

## 0.0.1
Last.
`

// TestIssue141_ReleaseNotesAreTheChangelogSection: a v-tag's release notes
// are the body of its CHANGELOG section, without the heading, the next
// section, or the blank lines at either end (work plan #141, D1).
func TestIssue141_ReleaseNotesAreTheChangelogSection(t *testing.T) {
	p := writeChangelog(t, sampleChangelog)
	cases := []struct{ arg, want string }{
		{"v0.2.0", "Second release.\n\n### Added\n\n- b\n  ```\n  # a comment, not a heading\n  ```\n"},
		{"0.2.0", "Second release.\n\n### Added\n\n- b\n  ```\n  # a comment, not a heading\n  ```\n"},
		{"v0.1.0", "First release.\n"},
		{"v0.0.1", "Last.\n"},
	}
	for _, tc := range cases {
		code, out, errOut := releaseNotes(t, tc.arg, p)
		if code != 0 || out != tc.want || errOut != "" {
			t.Errorf("%s: code %d, stdout %q, stderr %q, want %q", tc.arg, code, out, errOut, tc.want)
		}
	}
}

// TestIssue141_ReleaseNotesFailWithoutASection: a tag with no section, or an
// empty one, fails, so the release stops before it publishes (D1).
func TestIssue141_ReleaseNotesFailWithoutASection(t *testing.T) {
	p := writeChangelog(t, sampleChangelog)
	for _, arg := range []string{"v0.3.0", "v0.1", "v0.0.9", "v0.1.0.1"} {
		code, out, errOut := releaseNotes(t, arg, p)
		if code != 1 || out != "" || !strings.Contains(errOut, "no \"## "+strings.TrimPrefix(arg, "v")+"\" section") {
			t.Errorf("%s: code %d, stdout %q, stderr %q", arg, code, out, errOut)
		}
	}
	if code, out, errOut := releaseNotes(t, "v0.1.0", filepath.Join(t.TempDir(), "missing.md")); code != 1 || out != "" || !strings.Contains(errOut, "can't read") {
		t.Errorf("missing changelog: code %d, stdout %q, stderr %q", code, out, errOut)
	}
	for _, args := range [][]string{{}, {""}, {"v0.1.0", p, "extra"}} {
		if code, out, errOut := releaseNotes(t, args...); code != 2 || out != "" || !strings.Contains(errOut, "usage:") {
			t.Errorf("%q: code %d, stdout %q, stderr %q", args, code, out, errOut)
		}
	}
}

// TestIssue141_ChangelogHas010Section: the v0.1.0 release has notes, and
// they cover what the issue asks for.
func TestIssue141_ChangelogHas010Section(t *testing.T) {
	code, out, errOut := releaseNotes(t, "v0.1.0", filepath.Join("..", "..", "CHANGELOG.md"))
	if code != 0 {
		t.Fatalf("code %d, stderr %q", code, errOut)
	}
	for _, want := range []string{
		"brew install mayusuk/tap/agent-loop",
		"agent-loop sign",
		"Contract versions: 1.0",
		"macOS (arm64, amd64) and Linux (amd64, arm64)",
		"### Known issues",
		"#138",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("0.1.0 notes don't mention %q", want)
		}
	}
}

// TestIssue141_ReleaseWorkflowUsesChangelogNotes: the release workflow builds
// the notes from the tag and passes them to GoReleaser, which stays pinned.
func TestIssue141_ReleaseWorkflowUsesChangelogNotes(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", "release.yml"))
	if err != nil {
		t.Fatal(err)
	}
	wf := string(b)
	for _, want := range []string{
		`scripts/release-notes.sh "$GITHUB_REF_NAME" > "$RUNNER_TEMP/release-notes.md"`,
		"args: release --clean --release-notes ${{ runner.temp }}/release-notes.md",
		"version: v2.20.3",
	} {
		if !strings.Contains(wf, want) {
			t.Errorf("release.yml lacks %q", want)
		}
	}
	if strings.Index(wf, "scripts/release-notes.sh") > strings.Index(wf, "goreleaser/goreleaser-action@") {
		t.Error("release.yml runs GoReleaser before it writes the release notes")
	}
}

// goreleaserSection returns the top-level key's block of .goreleaser.yaml:
// the "key:" line and the indented or blank lines after it.
func goreleaserSection(cfg, key string) string {
	var b strings.Builder
	in := false
	for _, l := range strings.Split(cfg, "\n") {
		switch {
		case l == key+":":
			in = true
		case in && l != "" && !strings.HasPrefix(l, " ") && !strings.HasPrefix(l, "#"):
			return b.String()
		}
		if in {
			b.WriteString(l + "\n")
		}
	}
	return b.String()
}

// TestIssue141_GoreleaserKeepsBrewsFooterAndArchiveChangelog: the brews
// formula to the tap stays (#141), the release footer links to the tag's
// CHANGELOG (D1), and the archives carry CHANGELOG.md (D3).
func TestIssue141_GoreleaserKeepsBrewsFooterAndArchiveChangelog(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", ".goreleaser.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	cfg := string(b)
	checks := []struct{ key, want string }{
		{"brews", "  - name: agent-loop\n"},
		{"brews", "    repository:\n      owner: mayusuk\n      name: homebrew-tap\n"},
		{"brews", `token: "{{ .Env.HOMEBREW_TAP_GITHUB_TOKEN }}"`},
		{"archives", "    files:\n      - CHANGELOG.md\n"},
		{"archives", "      - docs/GETTING-STARTED.md\n"},
		{"release", "  footer: |\n"},
		{"release", "(https://github.com/mayusuk/agent-loop/blob/{{ .Tag }}/CHANGELOG.md)"},
	}
	for _, c := range checks {
		sec := goreleaserSection(cfg, c.key)
		if sec == "" {
			t.Errorf(".goreleaser.yaml has no top-level %s:", c.key)
			continue
		}
		if !strings.Contains(sec, c.want) {
			t.Errorf(".goreleaser.yaml %s: lacks %q", c.key, c.want)
		}
	}
}

func TestIssue141_GoreleaserSectionStopsAtTheNextKey(t *testing.T) {
	cfg := "a:\n  x: 1\n\n  # c\nb:\n  y: 2\n"
	if got := goreleaserSection(cfg, "a"); got != "a:\n  x: 1\n\n  # c\n" {
		t.Errorf("a: %q", got)
	}
	if got := goreleaserSection(cfg, "b"); got != "b:\n  y: 2\n\n" {
		t.Errorf("b: %q", got)
	}
	if got := goreleaserSection(cfg, "c"); got != "" {
		t.Errorf("c: %q", got)
	}
}

// TestIssue141_ReleaseNotesIgnoreHeadingsInCodeFences: a "## " line inside a
// ``` or ~~~ fence neither ends a section nor starts one (D6, PR #145 R3).
func TestIssue141_ReleaseNotesIgnoreHeadingsInCodeFences(t *testing.T) {
	fence := "```"
	p := writeChangelog(t, "# Changelog\n\n"+
		fence+"md\n## 0.1.0\nnot this one\n"+fence+"\n\n"+
		"## 0.2.0\n\nShell:\n\n  "+fence+"sh\n## a shell comment\n  "+fence+"\n\n~~~\n## 0.1.0\n~~~\n\nAfter.\n\n"+
		"## 0.1.0\n\nFirst.\n")
	cases := []struct{ arg, want string }{
		{"v0.2.0", "Shell:\n\n  " + fence + "sh\n## a shell comment\n  " + fence + "\n\n~~~\n## 0.1.0\n~~~\n\nAfter.\n"},
		{"v0.1.0", "First.\n"},
	}
	for _, tc := range cases {
		code, out, errOut := releaseNotes(t, tc.arg, p)
		if code != 0 || out != tc.want || errOut != "" {
			t.Errorf("%s: code %d, stdout %q, stderr %q, want %q", tc.arg, code, out, errOut, tc.want)
		}
	}
}

// TestIssue150_ReleaseNotesFencesFollowCommonMark: a fence closes only on a
// run of its own character, at least as long as the opener, with nothing but
// spaces or tabs after it; a fence is indented at most three spaces (work
// plan #150, D1). Each changelog's 0.2.0 section ends at "## 0.1.0" only if
// the fence before it was closed.
func TestIssue150_ReleaseNotesFencesFollowCommonMark(t *testing.T) {
	const tick3, tick4 = "```", "````"
	cases := []struct {
		name, body string
		closed     bool // whether the fence (if any) is closed before "## 0.1.0"
	}{
		{"a heading after a three-backtick line in a four-backtick block (#150)", tick4 + "md\n" + tick3 + "sh\n## not a heading\n" + tick3 + "\n" + tick4 + "\n", true},
		{"four backticks hold a three-backtick line", tick4 + "md\n" + tick3 + "sh\n" + tick3 + "\n", false},
		{"four backticks closed by four", tick4 + "md\n" + tick3 + "\n" + tick4 + "\n", true},
		{"three backticks closed by a longer run", tick3 + "\nx\n" + tick4 + "\n", true},
		{"backticks are not closed by tildes", tick3 + "\n~~~\n", false},
		{"tildes are not closed by backticks", "~~~\n" + tick3 + "\n", false},
		{"four tildes hold three", "~~~~\n~~~\n", false},
		{"tildes closed by a longer run", "~~~\n~~~~~\n", true},
		{"a closer with an info string does not close", tick3 + "\n" + tick3 + "sh\n", false},
		{"a closer may have trailing spaces and tabs", tick3 + "\n" + tick3 + "  \t\n", true},
		{"three-space indents count", "   " + tick3 + "\n   " + tick3 + "\n", true},
		{"a closer indented four spaces does not close", tick3 + "\n    " + tick3 + "\n", false},
		{"a tab-indented closer does not close", tick3 + "\n\t" + tick3 + "\n", false},
		{"a closer followed by a tab closes", tick3 + "\n" + tick3 + "\t\n", true},
		{"a tilde closer followed by a tab closes", "~~~\n~~~\t\n", true},
		{"a closer followed by a tab and text does not close", tick3 + "\n" + tick3 + "\tx\n", false},
		{"a tilde closer indented four spaces does not close", "~~~\n    ~~~\n", false},
		{"a tab-indented tilde closer does not close", "~~~\n\t~~~\n", false},
		{"an opener indented four spaces is not a fence", "    " + tick3 + "\n", true},
		{"a tab-indented opener is not a fence", "\t" + tick3 + "\n", true},
		{"a backtick in a backtick info string is not a fence", tick3 + " a`b\n", true},
		{"a backtick in a tilde info string is a fence", "~~~ a`b\n", false},
		{"two backticks are not a fence", "``\n", true},
	}
	for _, tc := range cases {
		text := "# Changelog\n\n## 0.2.0\n\nSecond.\n\n" + tc.body + "\n## 0.1.0\n\nFirst.\n"
		p := writeChangelog(t, text)
		want := "Second.\n\n" + strings.TrimSuffix(tc.body, "\n") + "\n"
		if !tc.closed {
			want += "\n## 0.1.0\n\nFirst.\n"
		}
		code, out, errOut := releaseNotes(t, "v0.2.0", p)
		if code != 0 || out != want || errOut != "" {
			t.Errorf("%s: code %d, stdout %q, stderr %q, want %q", tc.name, code, out, errOut, want)
		}
		// Inside an unclosed fence "## 0.1.0" is not a heading, so the
		// section doesn't exist.
		code, _, _ = releaseNotes(t, "v0.1.0", p)
		if wantCode := map[bool]int{true: 0, false: 1}[tc.closed]; code != wantCode {
			t.Errorf("%s: v0.1.0 exit %d, want %d", tc.name, code, wantCode)
		}
	}
}

// releaseNotesIn runs the full release-notes mode in a fake repository root.
func releaseNotesIn(t *testing.T, core string) (int, string) {
	t.Helper()
	code, out, _ := releaseNotesAt(t, "0.3.0", core, nil)
	return code, out
}

// releaseNotesAt runs the full release-notes mode for version in a fake
// repository root with core as CHANGELOG.md, plus files, and returns its
// exit code, stdout and stderr.
func releaseNotesAt(t *testing.T, version, core string, files map[string]string) (int, string, string) {
	t.Helper()
	root := t.TempDir()
	all := map[string]string{
		"CHANGELOG.md":                           core,
		"handlers/CHANGELOG.md":                  "## " + version + "\n\nHandlers.\n",
		"handlers/cmd/agent-loop-claude/main.go": "package main\n\nconst Release = \"" + version + "\"\n",
	}
	for p, c := range files {
		all[p] = c
	}
	for p, c := range all {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(root, p)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, p), []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	script, _ := filepath.Abs(filepath.Join("..", "..", "scripts", "release-notes.sh"))
	cmd := exec.Command("sh", script, "v"+version)
	cmd.Dir = root
	var out, errOut strings.Builder
	cmd.Stdout = &out
	cmd.Stderr = &errOut
	err := cmd.Run()
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			return ee.ExitCode(), out.String(), errOut.String()
		}
		t.Fatal(err)
	}
	return 0, out.String(), errOut.String()
}

// TestFR12AC5_ReleaseNeedsThePreviousReleaseCorpus: from 0.5.0 on, the
// release fails before publishing when the previous release in CHANGELOG.md
// has no history corpus (TECHNICAL-SPEC §14 "Upgrade compatibility", work
// plan #531 D6); with it, the notes print. Releases before 0.5.0, and a
// first release with no previous section, aren't checked.
func TestFR12AC5_ReleaseNeedsThePreviousReleaseCorpus(t *testing.T) {
	const changelog = "# Changelog\n\n## 0.6.0\n\nCore.\n\n## 0.5.1\n\nFix.\n\n## 0.5.0\n\nOld.\n"
	corpus := func(v string) map[string]string {
		return map[string]string{"internal/workflows/testdata/histories/" + v + "/corpus.json": "[]\n"}
	}
	code, out, errOut := releaseNotesAt(t, "0.6.0", changelog, nil)
	if code != 1 || out != "" || !strings.Contains(errOut, "no history corpus for the previous release 0.5.1") {
		t.Fatalf("without a corpus: code %d, stdout %q, stderr %q", code, out, errOut)
	}
	// Another version's corpus doesn't count.
	if code, _, errOut := releaseNotesAt(t, "0.6.0", changelog, corpus("0.5.0")); code != 1 || !strings.Contains(errOut, "0.5.1") {
		t.Fatalf("with 0.5.0's corpus: code %d, stderr %q", code, errOut)
	}
	if code, out, errOut := releaseNotesAt(t, "0.6.0", changelog, corpus("0.5.1")); code != 0 || !strings.Contains(out, "Core.") {
		t.Fatalf("with 0.5.1's corpus: code %d, stdout %q, stderr %q", code, out, errOut)
	}
	// 0.5.1's previous is 0.5.0.
	if code, _, errOut := releaseNotesAt(t, "0.5.1", changelog, corpus("0.5.1")); code != 1 || !strings.Contains(errOut, "previous release 0.5.0") {
		t.Fatalf("0.5.1: code %d, stderr %q", code, errOut)
	}
	// A first release has nothing to carry.
	if code, _, errOut := releaseNotesAt(t, "0.5.0", changelog, nil); code != 0 {
		t.Fatalf("0.5.0 with no previous section: code %d, stderr %q", code, errOut)
	}
	// Before 0.5.0 there was no corpus to carry.
	if code, _, errOut := releaseNotesAt(t, "0.4.0", "## 0.4.0\n\nCore.\n\n## 0.3.0\n\nOld.\n", nil); code != 0 {
		t.Fatalf("0.4.0: code %d, stderr %q", code, errOut)
	}
	if code, _, errOut := releaseNotesAt(t, "1.0.0", "## 1.0.0\n\nCore.\n\n## 0.9.0\n\nOld.\n", nil); code != 1 || !strings.Contains(errOut, "0.9.0") {
		t.Fatalf("1.0.0: code %d, stderr %q", code, errOut)
	}
	// A version heading in a fenced example isn't the previous release
	// (review R7).
	fenced := "## 0.6.0\n\nCore.\n\n```md\n## 0.5.9\n```\n\n~~~\n## 0.5.8\n~~~\n\n## 0.5.1\n\nFix.\n"
	if code, _, errOut := releaseNotesAt(t, "0.6.0", fenced, corpus("0.5.1")); code != 0 {
		t.Fatalf("fenced heading: code %d, stderr %q", code, errOut)
	}
	if code, _, errOut := releaseNotesAt(t, "0.6.0", fenced, nil); code != 1 || !strings.Contains(errOut, "previous release 0.5.1") {
		t.Fatalf("fenced heading, no corpus: code %d, stderr %q", code, errOut)
	}
}

// TestFR12AC5_ThisReleaseCarriesThePreviousCorpus: the repository's own
// CHANGELOG.md names a previous release whose corpus is committed.
func TestFR12AC5_ThisReleaseCarriesThePreviousCorpus(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", "CHANGELOG.md"))
	if err != nil {
		t.Fatal(err)
	}
	vs := regexp.MustCompile(`(?m)^## (\d+\.\d+\.\d+)`).FindAllStringSubmatch(string(b), 2)
	if len(vs) < 2 {
		t.Fatalf("CHANGELOG.md versions %v", vs)
	}
	if _, err := os.Stat(filepath.Join("..", "..", "internal", "workflows", "testdata", "histories", vs[1][1], "corpus.json")); err != nil {
		t.Fatalf("no corpus for the previous release %s: %v", vs[1][1], err)
	}
}

// TestT6_ReleaseNotesShowTheGateWaiver: a waiver appears under a "Release
// gate" heading; an empty one, or none, adds nothing (release-gate plan T6).
func TestT6_ReleaseNotesShowTheGateWaiver(t *testing.T) {
	code, out := releaseNotesIn(t, "## 0.3.0\n\nCore.\n\nrelease-gate-waived: the gate was down  \n")
	if code != 0 || !strings.Contains(out, "\n## Release gate\n\nThe release gate was waived: the gate was down\n") {
		t.Fatalf("code %d, notes %q", code, out)
	}
	for _, core := range []string{"## 0.3.0\n\nCore.\n", "## 0.3.0\n\nCore.\n\nrelease-gate-waived:\n"} {
		code, out := releaseNotesIn(t, core)
		if code != 0 || strings.Contains(out, "## Release gate") || !strings.Contains(out, "Handlers.") {
			t.Fatalf("%q: code %d, notes %q", core, code, out)
		}
	}
}

// TestT6_WaiverOnlyInHandlersChangelogDoesNotCount: the waiver is
// CHANGELOG.md's alone (work plan #275 D2): the notes do not show one in
// handlers/CHANGELOG.md, and the check does not read it.
func TestT6_WaiverOnlyInHandlersChangelogDoesNotCount(t *testing.T) {
	root := t.TempDir()
	for p, c := range map[string]string{
		"CHANGELOG.md":                           "## 0.3.0\n\nCore.\n",
		"handlers/CHANGELOG.md":                  "## 0.3.0\n\nrelease-gate-waived: x\n",
		"handlers/cmd/agent-loop-claude/main.go": "package main\n\nconst Release = \"0.3.0\"\n",
	} {
		os.MkdirAll(filepath.Dir(filepath.Join(root, p)), 0o755)
		if err := os.WriteFile(filepath.Join(root, p), []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	script, _ := filepath.Abs(filepath.Join("..", "..", "scripts", "release-notes.sh"))
	cmd := exec.Command("sh", script, "v0.3.0")
	cmd.Dir = root
	out, err := cmd.Output()
	if err != nil || strings.Contains(string(out), "## Release gate") {
		t.Fatalf("err %v, notes %q", err, out)
	}
}

// TestT6_ReleaseWorkflowChecksTheGateBeforeGoReleaser: the check step runs
// before anything is published, with the owner variable and a token.
func TestT6_ReleaseWorkflowChecksTheGateBeforeGoReleaser(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", "release.yml"))
	if err != nil {
		t.Fatal(err)
	}
	wf := string(b)
	gate := strings.Index(wf, "scripts/check-release-gate.sh \"$GITHUB_REF_NAME\"")
	goreleaser := strings.Index(wf, "goreleaser/goreleaser-action@")
	if gate < 0 || goreleaser < 0 || gate > goreleaser {
		t.Fatalf("the gate check (%d) must come before GoReleaser (%d)", gate, goreleaser)
	}
	for _, want := range []string{"statuses: read", "vars.AGENT_LOOP_GATE_OWNER", "secrets.GITHUB_TOKEN"} {
		if !strings.Contains(wf, want) {
			t.Errorf("release.yml lacks %q", want)
		}
	}
}

// latestRelease returns the first "## <version>" heading of a CHANGELOG:
// the newest release.
func latestRelease(changelog string) string {
	m := regexp.MustCompile(`(?m)^## (\d+\.\d+\.\d+)\s*$`).FindStringSubmatch(changelog)
	if m == nil {
		return ""
	}
	return m[1]
}

// baseImageVersions returns every version of the base image a document names.
func baseImageVersions(doc string) []string {
	var out []string
	for _, m := range regexp.MustCompile(`ghcr\.io/mayusuk/agent-loop-base:(\d+\.\d+\.\d+)`).FindAllStringSubmatch(doc, -1) {
		out = append(out, m[1])
	}
	return out
}

// TestIssue451_GuideNamesTheCurrentReleaseBaseImage: the guide's Docker
// runner example extends the base image of the newest release in
// CHANGELOG.md, so a release can't leave it naming an older or missing image
// (TECHNICAL-SPEC T10; #451 D4).
func TestIssue451_GuideNamesTheCurrentReleaseBaseImage(t *testing.T) {
	changelog, err := os.ReadFile(filepath.Join("..", "..", "CHANGELOG.md"))
	if err != nil {
		t.Fatal(err)
	}
	guide, err := os.ReadFile(filepath.Join("..", "..", "docs", "GETTING-STARTED.md"))
	if err != nil {
		t.Fatal(err)
	}
	want := latestRelease(string(changelog))
	if want == "" {
		t.Fatal("CHANGELOG.md has no release section")
	}
	got := baseImageVersions(string(guide))
	if len(got) == 0 {
		t.Fatal("GETTING-STARTED.md names no ghcr.io/mayusuk/agent-loop-base:<version> image")
	}
	for _, v := range got {
		if v != want {
			t.Errorf("GETTING-STARTED.md names agent-loop-base:%s, want the current release %s", v, want)
		}
	}
}

func TestIssue451_LatestReleaseAndBaseImageVersions(t *testing.T) {
	if got := latestRelease(sampleChangelog); got != "0.2.0" {
		t.Errorf("latest release %q, want 0.2.0", got)
	}
	if got := latestRelease("# Changelog\n\n### 1.0.0\n"); got != "" {
		t.Errorf("latest release %q from a ### heading, want none", got)
	}
	doc := "FROM ghcr.io/mayusuk/agent-loop-base:0.2.0\nghcr.io/mayusuk/agent-loop-base:<version>\nFROM ghcr.io/mayusuk/agent-loop-base:0.1.9 AS x\n"
	if got := baseImageVersions(doc); strings.Join(got, ",") != "0.2.0,0.1.9" {
		t.Errorf("base image versions %q, want 0.2.0 and 0.1.9", got)
	}
}

// TestFR12AC5_RecordHistoriesRefusesBadArguments: scripts/record-histories.sh
// without a tag prints its usage and exits 2, and with a tag the
// repository doesn't have it exits 1 naming the tag, before it adds a
// worktree or touches the corpus (work plan #531 D3, review R6).
func TestFR12AC5_RecordHistoriesRefusesBadArguments(t *testing.T) {
	script, _ := filepath.Abs(filepath.Join("..", "..", "scripts", "record-histories.sh"))
	run := func(args ...string) (int, string) {
		cmd := exec.Command("sh", append([]string{script}, args...)...)
		cmd.Dir = filepath.Join("..", "..")
		out, err := cmd.CombinedOutput()
		if ee, ok := err.(*exec.ExitError); ok {
			return ee.ExitCode(), string(out)
		}
		if err != nil {
			t.Fatal(err)
		}
		return 0, string(out)
	}
	if code, out := run(); code != 2 || !strings.Contains(out, "usage:") {
		t.Fatalf("no tag: exit %d, output %q", code, out)
	}
	if code, out := run("a", "b"); code != 2 || !strings.Contains(out, "usage:") {
		t.Fatalf("two tags: exit %d, output %q", code, out)
	}
	if code, out := run("v9.9.9-no-such-tag"); code != 1 || !strings.Contains(out, "no tag v9.9.9-no-such-tag") {
		t.Fatalf("missing tag: exit %d, output %q", code, out)
	}
	if _, err := os.Stat(filepath.Join("..", "..", "internal", "workflows", "testdata", "histories", "9.9.9-no-such-tag")); !os.IsNotExist(err) {
		t.Fatalf("a refused run left a corpus directory: %v", err)
	}
}
