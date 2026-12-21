package stage

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/handlers/internal/claude"
	"github.com/mayusuk/agent-loop/handlers/internal/prompt"
)

// TestTS7_2_AgentFlagsReachClaudeFirst: a stage's agent flags reach claude
// in order, before the handler's fixed arguments and the prompt, under the
// Claude sandbox and in the docker runner's container, and the run log
// records them (TECHNICAL-SPEC §7.2, work plan #479 D3).
func TestTS7_2_AgentFlagsReachClaudeFirst(t *testing.T) {
	agent := []string{"--model", "opus", "--effort=high", "--append-system-prompt", "Be terse."}
	for _, docker := range []bool{false, true} {
		f := newFixture(t, false)
		f.flags = prompt.Flags{Agent: agent}
		extra := []string{}
		if docker {
			f.inContainer = inDocker
			extra = []string{claude.EnvSettings, "", claude.EnvSandbox, claude.SandboxDocker}
		}
		rec := filepath.Join(t.TempDir(), "rec.json")
		o := f.implement(commitAndDraft, doneDraft, append([]string{"FAKECLAUDE_RECORD", rec}, extra...)...)
		if o.res.Result != contract.OutcomeDone {
			t.Fatalf("docker %v: result = %s: %+v\n%s", docker, o.res.Result, o.res.Failed, o.stderr)
		}
		args := recordedArgs(t, rec)
		if len(args) < len(agent) || !slices.Equal(args[:len(agent)], agent) {
			t.Errorf("docker %v: claude args = %q, want them to start with %q", docker, args, agent)
		}
		if !slices.Contains(args, "-p") || args[len(args)-2] != "--" {
			t.Errorf("docker %v: the fixed arguments and the prompt are missing: %q", docker, args)
		}
		if want := `agent flags: ["--model" "opus" "--effort=high" "--append-system-prompt" "Be terse."]`; !strings.Contains(o.stderr, want) {
			t.Errorf("docker %v: run log lacks %q:\n%s", docker, want, o.stderr)
		}
	}

	// Without agent flags nothing is logged and claude starts with -p.
	f := newFixture(t, false)
	rec := filepath.Join(t.TempDir(), "rec.json")
	o := f.implement(commitAndDraft, doneDraft, "FAKECLAUDE_RECORD", rec)
	if o.res.Result != contract.OutcomeDone {
		t.Fatalf("result = %s: %+v\n%s", o.res.Result, o.res.Failed, o.stderr)
	}
	if args := recordedArgs(t, rec); args[0] != "-p" || strings.Contains(o.stderr, "agent flags:") {
		t.Errorf("args %q\n%s", args, o.stderr)
	}
}
