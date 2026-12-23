package workflows

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/workflow"
)

// TestIssue651_NoWorkflowTaskReadsTheTestBinary: a workflow's first
// activity doesn't make the SDK hash the test binary, which on a busy
// machine takes longer than the deadlock detector's second (see TestMain).
// The SDK hashes it once per process, so the test runs a copy of the binary
// that deletes itself first: a read of it then fails the workflow.
func TestIssue651_NoWorkflowTaskReadsTheTestBinary(t *testing.T) {
	const child = "AGENT_LOOP_TEST_DELETED_BINARY"
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if os.Getenv(child) == "" {
		bin := filepath.Join(t.TempDir(), "workflows.test")
		copyExecutable(t, exe, bin)
		cmd := exec.Command(bin, "-test.run=^"+t.Name()+"$")
		cmd.Env = append(os.Environ(), child+"="+bin)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		if _, err := os.Stat(bin); !os.IsNotExist(err) {
			t.Fatalf("the copy didn't delete itself, so this proves nothing: %v", err)
		}
		return
	}

	// Only ever the copy, never the binary that go test built.
	if err := os.Remove(os.Getenv(child)); err != nil {
		t.Fatal(err)
	}
	var s testsuite.WorkflowTestSuite
	env := s.NewTestWorkflowEnvironment()
	act := func(context.Context) error { return nil }
	env.RegisterActivity(act)
	env.ExecuteWorkflow(func(ctx workflow.Context) error {
		ctx = workflow.WithActivityOptions(ctx, workflow.ActivityOptions{StartToCloseTimeout: time.Minute})
		return workflow.ExecuteActivity(ctx, act).Get(ctx, nil)
	})
	if err := env.GetWorkflowError(); err != nil {
		t.Fatal(err)
	}
}

func copyExecutable(t *testing.T, from, to string) {
	t.Helper()
	in, err := os.Open(from)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	out, err := os.OpenFile(to, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o700)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(out, in); err != nil {
		t.Fatal(err)
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
}
