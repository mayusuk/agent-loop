package stage

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/handlers/internal/claude"
	"github.com/mayusuk/agent-loop/handlers/internal/run"
)

// environmentFix is the stage's input for an environment_failed run
// (INTEGRATION-SPEC §3.6).
func (f *fixture) environmentFix(stage contract.Stage) contract.Input {
	var in contract.Input
	if stage == contract.StageAddress {
		in = f.addressInput(contract.ModeEnvironmentFailed)
		in.Address.AnswerFindings, in.Address.AnswerManual = []string{}, []string{}
	} else {
		in = f.input(stage)
		in.Implement = &contract.ImplementInput{Mode: contract.ImplementEnvironmentFailed}
	}
	in.Environment = &contract.Environment{Dockerfile: "agent/Dockerfile", Context: "agent", Check: []string{"scripts/check.sh"}}
	in.EnvironmentCheck = &contract.EnvironmentCheck{Head: f.head, Step: contract.StepCheck,
		Command: in.Environment.Check, ExitCode: 127, Log: "environment-check.log"}
	return in
}

// runFix runs an environment fix of the stage.
func (f *fixture) runFix(in contract.Input, shell string) outcome {
	if in.Stage == contract.StageAddress {
		return f.address(in, shell, noReplies)
	}
	return f.runStage(in, Implement, shell, doneDraft)
}

var coderStages = []contract.Stage{contract.StageImplement, contract.StageAddress}

// TestFR3AC5_EnvironmentFixIsPushedAsHead: an environment_failed run that
// commits a fix is done with the new head, pushed.
func TestFR3AC5_EnvironmentFixIsPushedAsHead(t *testing.T) {
	for _, stage := range coderStages {
		t.Run(string(stage), func(t *testing.T) {
			f := newFixture(t, true)
			o := f.runFix(f.environmentFix(stage), commitAndDraft)
			if o.res.Result != contract.OutcomeDone {
				t.Fatalf("result = %s: %+v\n%s", o.res.Result, o.res.Failed, o.stderr)
			}
			var head string
			if stage == contract.StageAddress {
				head = o.res.Done.Address.Head
			} else {
				head = o.res.Done.Implement.Head
				if o.res.Done.Implement.Change.Title != "Add a" {
					t.Errorf("change = %+v", o.res.Done.Implement.Change)
				}
			}
			if head == f.head || head != f.remoteHead() {
				t.Errorf("head = %s, remote %s, input %s", head, f.remoteHead(), f.head)
			}
		})
	}
}

// TestFR3AC5_EnvironmentFixThatPushedNothingIsFailed: with no new commit the
// run is failed, in the worker's words (INTEGRATION-SPEC §3.6).
func TestFR3AC5_EnvironmentFixThatPushedNothingIsFailed(t *testing.T) {
	for _, stage := range coderStages {
		t.Run(string(stage), func(t *testing.T) {
			f := newFixture(t, true)
			o := f.runFix(f.environmentFix(stage), draftOnly)
			if r := failedReason(t, o); r != "an environment_failed run pushed nothing (FR-3 AC5)" {
				t.Errorf("reason = %q", r)
			}
			f.unpushed(f.head)
		})
	}
}

// TestFR5AC9_EnvironmentFixRepliesAreFailed: an environment_failed address
// run answers nothing, so a draft with replies is failed and its commit
// isn't pushed.
func TestFR5AC9_EnvironmentFixRepliesAreFailed(t *testing.T) {
	f := newFixture(t, true)
	o := f.address(f.environmentFix(contract.StageAddress), commitAndDraft, repliesAll)
	if r := failedReason(t, o); r != "an environment_failed address run must not reply (FR-5 AC9); nothing was pushed" {
		t.Errorf("reason = %q", r)
	}
	f.unpushed(f.head)
}

// TestFR3AC5_EnvironmentFixNeedsOwnerPassesThrough: a failure that isn't the
// change's goes to the owner, and nothing is pushed.
func TestFR3AC5_EnvironmentFixNeedsOwnerPassesThrough(t *testing.T) {
	for _, stage := range coderStages {
		t.Run(string(stage), func(t *testing.T) {
			f := newFixture(t, true)
			body := Implement
			if stage == contract.StageAddress {
				body = Address
			}
			o := f.runStage(f.environmentFix(stage), body, commitAndDraft, needsOwnerDraft)
			if o.res.Result != contract.OutcomeNeedsOwner {
				t.Fatalf("result = %s\n%s", o.res.Result, o.stderr)
			}
			f.unpushed(f.head)
		})
	}
}

// TestI3_6_EnvironmentFixWithoutItsCheckNeverRunsClaude: an input the prompt
// can't be built from is failed before claude starts.
func TestI3_6_EnvironmentFixWithoutItsCheckNeverRunsClaude(t *testing.T) {
	f := newFixture(t, true)
	in := f.environmentFix(contract.StageImplement)
	in.EnvironmentCheck = nil
	o := f.runFix(in, commitAndDraft)
	if r := failedReason(t, o); !strings.Contains(r, "needs environment and environment_check") {
		t.Errorf("reason = %q", r)
	}
	if git(t, f.ws, "rev-parse", "HEAD") != f.head {
		t.Error("claude ran")
	}
}

// TestI3_6_InstallRuleFollowsTheRunner: the agent is told it may install
// tools when the runner says it is in the container, not because the input
// has environment, which an environment fix under the local runner has too.
func TestI3_6_InstallRuleFollowsTheRunner(t *testing.T) {
	const rule = "you may install whatever you need in it"
	for _, docker := range []bool{true, false} {
		f := newFixture(t, true)
		var extra []string
		if docker {
			f.inContainer = func() error { return nil }
			extra = []string{claude.EnvSandbox, "docker", claude.EnvSettings, ""}
		}
		rec := filepath.Join(t.TempDir(), "rec.json")
		extra = append(extra, "FAKECLAUDE_RECORD", rec)
		o := f.runStage(f.environmentFix(contract.StageImplement), Implement, commitAndDraft, doneDraft, extra...)
		if o.res.Result != contract.OutcomeDone {
			t.Fatalf("docker %t: %s %+v\n%s", docker, o.res.Result, o.res.Failed, o.stderr)
		}
		data, err := os.ReadFile(rec)
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(string(data), rule); got != docker {
			t.Errorf("docker %t: install rule in the prompt = %t", docker, got)
		}
	}
}

// TestI2_ResultFitsAnOlderCore: a worker that speaks an older 1.x gets a
// result in its own version, because it rejects a later minor
// (INTEGRATION-SPEC §2).
func TestI2_ResultFitsAnOlderCore(t *testing.T) {
	for worker, want := range map[string]string{"1.0": "1.0", "1.1": "1.1", "1.2": "1.2", "1.3": run.Version} {
		t.Run(worker, func(t *testing.T) {
			f := newFixture(t, false)
			in := f.input(contract.StageImplement)
			in.ContractVersion = worker
			o := f.runStage(in, Implement, commitAndDraft, doneDraft, run.EnvContract, worker)
			if o.res.Result != contract.OutcomeDone || o.res.ContractVersion != want {
				t.Errorf("%s with contract_version %q, want done with %q\n%s", o.res.Result, o.res.ContractVersion, want, o.stderr)
			}
		})
	}
}
