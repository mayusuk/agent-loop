package stage

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/handlers/internal/claude"
	"github.com/mayusuk/agent-loop/handlers/internal/prompt"
)

func inDocker() error { return nil }

// checkContainerArgs checks that claude ran with skip-permissions and no
// settings or permission mode (work plan #206 D2).
func checkContainerArgs(t *testing.T, args []string) {
	t.Helper()
	if !slices.Contains(args, "--dangerously-skip-permissions") {
		t.Errorf("args lack --dangerously-skip-permissions: %q", args)
	}
	if slices.Contains(args, "--settings") || slices.Contains(args, "--permission-mode") {
		t.Errorf("a container run got --settings or --permission-mode: %q", args)
	}
}

// TestT8_DockerSandboxSkipsPermissions: with AGENT_LOOP_SANDBOX=docker, no
// settings and the container check passing, every agent stage runs claude
// with skip-permissions and no settings, and logs why (TECHNICAL-SPEC §7.2,
// work plan #206 D1, D2). --unsandboxed changes nothing (D4).
func TestT8_DockerSandboxSkipsPermissions(t *testing.T) {
	for _, unsandboxed := range []bool{false, true} {
		f := newFixture(t, false)
		f.inContainer = inDocker
		f.flags = prompt.Flags{Unsandboxed: unsandboxed}
		rec := filepath.Join(t.TempDir(), "rec.json")
		o := f.implement(commitAndDraft, doneDraft, "FAKECLAUDE_RECORD", rec, claude.EnvSettings, "", claude.EnvSandbox, claude.SandboxDocker)
		if o.res.Result != contract.OutcomeDone {
			t.Fatalf("implement (unsandboxed %v) = %s: %+v\n%s", unsandboxed, o.res.Result, o.res.Failed, o.stderr)
		}
		checkContainerArgs(t, recordedArgs(t, rec))
		if !strings.Contains(o.stderr, claude.ContainerNote) {
			t.Errorf("no container note in the run log:\n%s", o.stderr)
		}
		if strings.Contains(o.stderr, claude.UnsandboxedWarning) {
			t.Errorf("a container run logged the unsandboxed warning")
		}
	}

	f := newFixture(t, false)
	f.inContainer = inDocker
	rec := filepath.Join(t.TempDir(), "rec.json")
	o := f.review(draftOnly, reviewDraft(``), "FAKECLAUDE_RECORD", rec, claude.EnvSettings, "", claude.EnvSandbox, claude.SandboxDocker)
	if o.res.Result != contract.OutcomeDone {
		t.Fatalf("review = %s: %+v\n%s", o.res.Result, o.res.Failed, o.stderr)
	}
	checkContainerArgs(t, recordedArgs(t, rec))

	f = newFixture(t, true)
	f.inContainer = inDocker
	rec = filepath.Join(t.TempDir(), "rec.json")
	o = f.address(f.addressInput(contract.ModeFindings), draftOnly, repliesAll, "FAKECLAUDE_RECORD", rec, claude.EnvSettings, "", claude.EnvSandbox, claude.SandboxDocker)
	if o.res.Result != contract.OutcomeDone {
		t.Fatalf("address = %s: %+v\n%s", o.res.Result, o.res.Failed, o.stderr)
	}
	checkContainerArgs(t, recordedArgs(t, rec))
}

// TestT8_DockerSandboxRefusals: the handler refuses AGENT_LOOP_SANDBOX
// when it isn't the docker runner's container as far as it can tell, when
// the Claude sandbox settings are set too, and for a value it doesn't
// know; claude never starts (work plan #206 D3). On the test's own host,
// the real check refuses.
func TestT8_DockerSandboxRefusals(t *testing.T) {
	notDocker := func() error { return errors.New("there is no /.dockerenv") }
	for name, tc := range map[string]struct {
		check    func() error
		settings bool
		value    string
		unsand   bool
		want     string
	}{
		"not in a container": {check: notDocker, value: "docker", want: "AGENT_LOOP_SANDBOX=docker, but this is not the docker runner's container: there is no /.dockerenv"},
		"not in a container, unsandboxed": {check: notDocker, value: "docker", unsand: true,
			want: "AGENT_LOOP_SANDBOX=docker, but this is not the docker runner's container: there is no /.dockerenv"},
		"this host":     {value: "docker", want: "AGENT_LOOP_SANDBOX=docker, but this is not the docker runner's container: "},
		"with settings": {check: inDocker, value: "docker", settings: true, want: "AGENT_LOOP_SANDBOX and AGENT_LOOP_CLAUDE_SETTINGS are both set; only one runner sets each"},
		"unknown value": {check: inDocker, value: "podman", want: `AGENT_LOOP_SANDBOX="podman" is not a sandbox this handler knows`},
	} {
		t.Run(name, func(t *testing.T) {
			if tc.check == nil && claude.InContainer() == nil {
				t.Skip("these tests are running inside the docker runner's container")
			}
			f := newFixture(t, false)
			f.inContainer = tc.check
			f.flags = prompt.Flags{Unsandboxed: tc.unsand}
			settings := ""
			if tc.settings {
				settings = sandboxSettings(t)
			}
			rec := filepath.Join(t.TempDir(), "rec.json")
			o := f.implement(commitAndDraft, doneDraft, "FAKECLAUDE_RECORD", rec, claude.EnvSettings, settings, claude.EnvSandbox, tc.value)
			if r := failedReason(t, o); !strings.HasPrefix(r, tc.want) {
				t.Errorf("reason = %q, want %q", r, tc.want)
			}
			if _, err := os.Stat(rec); !os.IsNotExist(err) {
				t.Errorf("claude ran: %v", err)
			}
			if h := f.remoteHead(); h != "" {
				t.Errorf("remote branch = %s, want none", h)
			}
		})
	}
}
