package main

import (
	"bytes"
	"os"
	"strings"
	"testing"
)

func TestT3_CLIResetRefusesARepositoryNotInTheConfig(t *testing.T) {
	t.Setenv("AGENT_LOOP_GITHUB_OWNER_TOKEN", "unused")
	t.Setenv("AGENT_LOOP_GITHUB_API", "http://127.0.0.1:1") // nothing may be called
	var out, errb bytes.Buffer
	code := run([]string{"reset", "--owner", "me", "me/real-project"}, &out, &errb)
	if code != 1 || !strings.Contains(errb.String(), "refusing to reset me/real-project") {
		t.Fatalf("code %d, stderr %q", code, errb.String())
	}
}

func TestT3_CLIUsage(t *testing.T) {
	var out, errb bytes.Buffer
	if run(nil, &out, &errb) != 2 || run([]string{"bogus"}, &out, &errb) != 2 {
		t.Fatal("want exit 2")
	}
	if run([]string{"setup"}, &out, &errb) != 2 || !strings.Contains(errb.String(), "no owner") {
		t.Fatalf("setup without an owner: %q", errb.String())
	}
}

// TestLiveSetup runs setup against real GitHub with the owner's gh login. It
// needs the three apps and the accounts of docs/LIVE-SCENARIO.md.
func TestLiveSetup(t *testing.T) {
	if os.Getenv("AGENT_LOOP_LIVE") != "1" {
		t.Skip("set AGENT_LOOP_LIVE=1 (and AGENT_LOOP_GATE_OWNER, _HUMAN, _BOT) to run setup for real")
	}
	var out, errb bytes.Buffer
	args := []string{"setup", "--seed-dir", "../../testdata/e2e-project"}
	if code := run(args, &out, &errb); code != 0 {
		t.Fatalf("setup exited %d: %s", code, errb.String())
	}
}
