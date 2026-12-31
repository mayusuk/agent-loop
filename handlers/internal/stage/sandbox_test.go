package stage

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/handlers/internal/claude"
	"github.com/mayusuk/agent-loop/handlers/internal/prompt"
)

// recordedArgs returns the arguments the fake claude recorded at rec.
func recordedArgs(t *testing.T, rec string) []string {
	t.Helper()
	data, err := os.ReadFile(rec)
	if err != nil {
		t.Fatalf("claude did not run: %v", err)
	}
	var r struct {
		Args []string `json:"args"`
	}
	if err := json.Unmarshal(data, &r); err != nil {
		t.Fatal(err)
	}
	return r.Args
}

// settingsArg returns the value after --settings, and whether it is there.
func settingsArg(args []string) (string, bool) {
	i := slices.Index(args, "--settings")
	if i < 0 || i+1 >= len(args) {
		return "", false
	}
	return args[i+1], true
}

// TestPlanT8_SettingsArePassedToClaude: with AGENT_LOOP_CLAUDE_SETTINGS
// set, claude gets --settings <path>, for implement and review (plan T8,
// D12).
func TestPlanT8_SettingsArePassedToClaude(t *testing.T) {
	f := newFixture(t, false)
	settings := sandboxSettings(t)
	rec := filepath.Join(t.TempDir(), "rec.json")
	o := f.implement(commitAndDraft, doneDraft, "FAKECLAUDE_RECORD", rec, claude.EnvSettings, settings)
	if o.res.Result != contract.OutcomeDone {
		t.Fatalf("result = %s: %+v\n%s", o.res.Result, o.res.Failed, o.stderr)
	}
	if got, ok := settingsArg(recordedArgs(t, rec)); !ok || got != settings {
		t.Errorf("--settings = %q (%v), want %q", got, ok, settings)
	}
	if strings.Contains(o.stderr, claude.UnsandboxedWarning) {
		t.Errorf("a sandboxed run logged the unsandboxed warning")
	}

	f = newFixture(t, false)
	rec = filepath.Join(t.TempDir(), "rec.json")
	o = f.review(draftOnly, reviewDraft(``), "FAKECLAUDE_RECORD", rec, claude.EnvSettings, settings)
	if o.res.Result != contract.OutcomeDone {
		t.Fatalf("review result = %s: %+v\n%s", o.res.Result, o.res.Failed, o.stderr)
	}
	if got, ok := settingsArg(recordedArgs(t, rec)); !ok || got != settings {
		t.Errorf("review --settings = %q (%v), want %q", got, ok, settings)
	}
}

// TestIssue689_ClaudeGetsTheReadLock: the reads that the runner's settings
// allow are also passed as managed settings, so that the owner's own settings
// can't add to them.
func TestIssue689_ClaudeGetsTheReadLock(t *testing.T) {
	f := newFixture(t, false)
	settings := filepath.Join(t.TempDir(), "s.json")
	if err := os.WriteFile(settings, []byte(`{"sandbox":{"enabled":true,"failIfUnavailable":true,"allowUnsandboxedCommands":false,"filesystem":{"allowRead":["/w/a"]}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	rec := filepath.Join(t.TempDir(), "rec.json")
	o := f.implement(commitAndDraft, doneDraft, "FAKECLAUDE_RECORD", rec, claude.EnvSettings, settings)
	if o.res.Result != contract.OutcomeDone {
		t.Fatalf("result = %s: %+v\n%s", o.res.Result, o.res.Failed, o.stderr)
	}
	args := recordedArgs(t, rec)
	i := slices.Index(args, "--managed-settings")
	if want := `{"sandbox":{"filesystem":{"allowRead":["/w/a"],"allowManagedReadPathsOnly":true}}}`; i < 0 || args[i+1] != want {
		t.Errorf("args = %q, want --managed-settings %s", args, want)
	}
	if got, ok := settingsArg(args); !ok || got != settings {
		t.Errorf("--settings = %q (%v), want %q", got, ok, settings)
	}
}

// TestPlanT8_NoSettingsIsFailedAndClaudeNeverStarts: without the settings
// variable the run is failed and claude never runs (plan T8, TECHNICAL-SPEC
// §7.2, work plan #9 D2).
func TestPlanT8_NoSettingsIsFailedAndClaudeNeverStarts(t *testing.T) {
	f := newFixture(t, false)
	rec := filepath.Join(t.TempDir(), "rec.json")
	o := f.implement(commitAndDraft, doneDraft, "FAKECLAUDE_RECORD", rec, claude.EnvSettings, "")
	if r := failedReason(t, o); !strings.HasPrefix(r, "no sandbox settings") {
		t.Errorf("reason = %q", r)
	}
	if _, err := os.Stat(rec); !os.IsNotExist(err) {
		t.Errorf("claude ran: %v", err)
	}
	if h := f.remoteHead(); h != "" {
		t.Errorf("remote branch = %s, want none", h)
	}
}

// TestPlanT8_UnsandboxedRunsAndWarns: with --unsandboxed and no settings,
// claude runs without --settings and the run log gets the warning (plan
// T8, work plan #9 D3, D4).
func TestPlanT8_UnsandboxedRunsAndWarns(t *testing.T) {
	f := newFixture(t, false)
	f.flags = prompt.Flags{Unsandboxed: true}
	rec := filepath.Join(t.TempDir(), "rec.json")
	o := f.implement(commitAndDraft, doneDraft, "FAKECLAUDE_RECORD", rec, claude.EnvSettings, "")
	if o.res.Result != contract.OutcomeDone {
		t.Fatalf("result = %s: %+v\n%s", o.res.Result, o.res.Failed, o.stderr)
	}
	if _, ok := settingsArg(recordedArgs(t, rec)); ok {
		t.Errorf("an unsandboxed run got --settings")
	}
	if !strings.Contains(o.stderr, claude.UnsandboxedWarning) {
		t.Errorf("no warning in the run log:\n%s", o.stderr)
	}
}

// TestPlanT8_UnsandboxedStillUsesGivenSettings: --unsandboxed doesn't drop
// settings the runner gave (work plan #9 D3).
func TestPlanT8_UnsandboxedStillUsesGivenSettings(t *testing.T) {
	f := newFixture(t, false)
	f.flags = prompt.Flags{Unsandboxed: true}
	settings := sandboxSettings(t)
	rec := filepath.Join(t.TempDir(), "rec.json")
	o := f.implement(commitAndDraft, doneDraft, "FAKECLAUDE_RECORD", rec, claude.EnvSettings, settings)
	if o.res.Result != contract.OutcomeDone {
		t.Fatalf("result = %s: %+v\n%s", o.res.Result, o.res.Failed, o.stderr)
	}
	if got, _ := settingsArg(recordedArgs(t, rec)); got != settings {
		t.Errorf("--settings = %q, want %q", got, settings)
	}
	if strings.Contains(o.stderr, claude.UnsandboxedWarning) {
		t.Errorf("a sandboxed run logged the unsandboxed warning")
	}
}

// TestPlanT8_SettingsWithoutSandboxAreFailed: a settings file that doesn't
// turn the sandbox on fails the run before claude starts, even with
// --unsandboxed (plan T8, work plan #9 D1, D3).
func TestPlanT8_SettingsWithoutSandboxAreFailed(t *testing.T) {
	for name, data := range map[string]string{
		"disabled":      `{"sandbox":{"enabled":false,"failIfUnavailable":true}}`,
		"no sandbox":    `{"permissions":{}}`,
		"may fall back": `{"sandbox":{"enabled":true}}`,
		// Commands may retry outside the sandbox (#35 D1).
		"unsandboxed commands": `{"sandbox":{"enabled":true,"failIfUnavailable":true,"allowUnsandboxedCommands":true}}`,
		"not json":             `nope`,
	} {
		for _, unsandboxed := range []bool{false, true} {
			f := newFixture(t, false)
			f.flags = prompt.Flags{Unsandboxed: unsandboxed}
			p := filepath.Join(t.TempDir(), "settings.json")
			if err := os.WriteFile(p, []byte(data), 0o644); err != nil {
				t.Fatal(err)
			}
			rec := filepath.Join(t.TempDir(), "rec.json")
			o := f.implement(commitAndDraft, doneDraft, "FAKECLAUDE_RECORD", rec, claude.EnvSettings, p)
			if r := failedReason(t, o); !strings.HasPrefix(r, "sandbox settings "+p+": ") {
				t.Errorf("%s (unsandboxed %v): reason = %q", name, unsandboxed, r)
			}
			if _, err := os.Stat(rec); !os.IsNotExist(err) {
				t.Errorf("%s (unsandboxed %v): claude ran", name, unsandboxed)
			}
		}
	}
}

// TestPlanT8_AddressStageIsSandboxed: the address stage passes the
// settings to claude, and fails before claude starts without them or with
// settings that don't keep it sandboxed, like implement and review (plan
// T8, #35 R1). --unsandboxed runs without settings but keeps any it is
// given (work plan #9 D3).
func TestPlanT8_AddressStageIsSandboxed(t *testing.T) {
	f := newFixture(t, true)
	settings := sandboxSettings(t)
	rec := filepath.Join(t.TempDir(), "rec.json")
	o := f.address(f.addressInput(contract.ModeFindings), draftOnly, repliesAll, "FAKECLAUDE_RECORD", rec, claude.EnvSettings, settings)
	if o.res.Result != contract.OutcomeDone {
		t.Fatalf("result = %s: %+v\n%s", o.res.Result, o.res.Failed, o.stderr)
	}
	if got, ok := settingsArg(recordedArgs(t, rec)); !ok || got != settings {
		t.Errorf("--settings = %q (%v), want %q", got, ok, settings)
	}
	if strings.Contains(o.stderr, claude.UnsandboxedWarning) {
		t.Errorf("a sandboxed run logged the unsandboxed warning")
	}

	f = newFixture(t, true)
	rec = filepath.Join(t.TempDir(), "rec.json")
	o = f.address(f.addressInput(contract.ModeFindings), commitAndDraft, repliesAll, "FAKECLAUDE_RECORD", rec, claude.EnvSettings, "")
	if r := failedReason(t, o); !strings.HasPrefix(r, "no sandbox settings") {
		t.Errorf("no settings: reason = %q", r)
	}
	if _, err := os.Stat(rec); !os.IsNotExist(err) {
		t.Errorf("no settings: claude ran: %v", err)
	}
	f.unpushed(f.head)

	for _, unsandboxed := range []bool{false, true} {
		f = newFixture(t, true)
		f.flags = prompt.Flags{Unsandboxed: unsandboxed}
		p := filepath.Join(t.TempDir(), "settings.json")
		if err := os.WriteFile(p, []byte(`{"sandbox":{"enabled":true,"failIfUnavailable":true,"allowUnsandboxedCommands":true}}`), 0o644); err != nil {
			t.Fatal(err)
		}
		rec = filepath.Join(t.TempDir(), "rec.json")
		o = f.address(f.addressInput(contract.ModeFindings), commitAndDraft, repliesAll, "FAKECLAUDE_RECORD", rec, claude.EnvSettings, p)
		if r := failedReason(t, o); r != "sandbox settings "+p+": sandbox.allowUnsandboxedCommands is not false" {
			t.Errorf("unsandboxed %v: reason = %q", unsandboxed, r)
		}
		if _, err := os.Stat(rec); !os.IsNotExist(err) {
			t.Errorf("unsandboxed %v: claude ran", unsandboxed)
		}
		f.unpushed(f.head)
	}

	f = newFixture(t, true)
	f.flags = prompt.Flags{Unsandboxed: true}
	rec = filepath.Join(t.TempDir(), "rec.json")
	o = f.address(f.addressInput(contract.ModeFindings), draftOnly, repliesAll, "FAKECLAUDE_RECORD", rec, claude.EnvSettings, "")
	if o.res.Result != contract.OutcomeDone {
		t.Fatalf("unsandboxed result = %s: %+v\n%s", o.res.Result, o.res.Failed, o.stderr)
	}
	if _, ok := settingsArg(recordedArgs(t, rec)); ok {
		t.Errorf("an unsandboxed run got --settings")
	}
	if !strings.Contains(o.stderr, claude.UnsandboxedWarning) {
		t.Errorf("no warning in the run log:\n%s", o.stderr)
	}

	// --unsandboxed doesn't drop settings the runner gave (work plan #9 D3).
	f = newFixture(t, true)
	f.flags = prompt.Flags{Unsandboxed: true}
	rec = filepath.Join(t.TempDir(), "rec.json")
	o = f.address(f.addressInput(contract.ModeFindings), draftOnly, repliesAll, "FAKECLAUDE_RECORD", rec, claude.EnvSettings, settings)
	if o.res.Result != contract.OutcomeDone {
		t.Fatalf("unsandboxed with settings result = %s: %+v\n%s", o.res.Result, o.res.Failed, o.stderr)
	}
	if got, ok := settingsArg(recordedArgs(t, rec)); !ok || got != settings {
		t.Errorf("unsandboxed with settings: --settings = %q (%v), want %q", got, ok, settings)
	}
	if strings.Contains(o.stderr, claude.UnsandboxedWarning) {
		t.Errorf("unsandboxed with settings: logged the unsandboxed warning")
	}
}

// TestIssue689_ARunUsesSomeOfTheRepositorysClaudeFiles: a sandboxed run leaves
// out the hooks in the repository's own settings and keeps the deny rules, and
// the push doesn't have that change. An unsandboxed run uses the file as it is.
func TestIssue689_ARunUsesSomeOfTheRepositorysClaudeFiles(t *testing.T) {
	const settings = `{"hooks":{"PreToolUse":[]},"permissions":{"deny":["Bash(rm *)"]}}`
	for _, sandboxed := range []bool{true, false} {
		f := newFixture(t, false)
		p := filepath.Join(f.ws, ".claude", "settings.json")
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(settings), 0o644); err != nil {
			t.Fatal(err)
		}
		git(t, f.ws, "add", "--all")
		git(t, f.ws, "commit", "--quiet", "-m", "settings")
		f.head = git(t, f.ws, "rev-parse", "HEAD")
		path := ""
		if sandboxed {
			path = sandboxSettings(t)
		} else {
			f.flags = prompt.Flags{Unsandboxed: true}
		}
		o := f.implement(commitAndDraft, doneDraft, claude.EnvSettings, path)
		if o.res.Result != contract.OutcomeDone {
			t.Fatalf("sandboxed %v: %+v\n%s", sandboxed, o.res.Failed, o.stderr)
		}
		data, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(string(data), "hooks"); got == sandboxed || !strings.Contains(string(data), "Bash(rm *)") {
			t.Errorf("sandboxed %v: settings.json is %s", sandboxed, data)
		}
		if got := strings.Contains(o.stderr, `".claude/settings.json"`); got != sandboxed {
			t.Errorf("sandboxed %v: the run log names the file: %v\n%s", sandboxed, got, o.stderr)
		}
		if got := git(t, f.ws, "show", o.res.Done.Implement.Head+":.claude/settings.json"); got != settings {
			t.Errorf("sandboxed %v: pushed settings.json = %s", sandboxed, got)
		}
	}
}
