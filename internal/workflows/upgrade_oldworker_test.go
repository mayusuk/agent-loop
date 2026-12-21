//go:build upgradeworker

package workflows

// The previous release's workflow worker for TestLiveTemporal_Upgrade
// (TECHNICAL-SPEC §14 "Upgrade compatibility", work plan #531 D7). The
// upgrade test copies this file into a tree of the previous release's tag
// when the tag lacks it, builds that tree's test binary with the
// upgradeworker tag, and runs it: the binary serves that release's
// workflow code, as its server would, until its stdin closes. It must
// compile at the previous release too, so it uses only RegisterWorkflows
// and WorkerOptions, which 0.4.0 has.

import (
	"fmt"
	"io"
	"os"
	"testing"

	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/worker"
)

// TestUpgradeOldWorker runs a versioned core-queue worker of this tree's
// workflows for build AGENT_LOOP_UPGRADE_BUILD on the server at
// AGENT_LOOP_UPGRADE_ADDRESS (namespace AGENT_LOOP_UPGRADE_NAMESPACE),
// prints "upgrade worker ready" once it polls, and stops when stdin closes.
func TestUpgradeOldWorker(t *testing.T) {
	addr, build := os.Getenv("AGENT_LOOP_UPGRADE_ADDRESS"), os.Getenv("AGENT_LOOP_UPGRADE_BUILD")
	if addr == "" || build == "" {
		t.Skip("run by TestLiveTemporal_Upgrade")
	}
	c, err := client.Dial(client.Options{HostPort: addr, Namespace: os.Getenv("AGENT_LOOP_UPGRADE_NAMESPACE"), Identity: "upgrade-previous-release"})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	opts := WorkerOptions(build)
	// Workflow tasks only: the activities run in the upgrade test's process.
	opts.LocalActivityWorkerOnly = true
	wk := worker.New(c, CoreQueue, opts)
	RegisterWorkflows(wk)
	if err := wk.Start(); err != nil {
		t.Fatal(err)
	}
	fmt.Println("upgrade worker ready")
	_, _ = io.Copy(io.Discard, os.Stdin)
	wk.Stop()
}
