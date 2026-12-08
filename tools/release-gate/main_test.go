package main

import (
	"bytes"
	"context"
	"os"
	"strings"
	"testing"

	"github.com/mayusuk/agent-loop/internal/releasegate"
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

func TestT3_CLIResetChecksEveryArgumentBeforeResettingAny(t *testing.T) {
	t.Setenv("AGENT_LOOP_GITHUB_OWNER_TOKEN", "unused")
	t.Setenv("AGENT_LOOP_GITHUB_API", "http://127.0.0.1:1") // a call would fail with a connection error
	var out, errb bytes.Buffer
	code := run([]string{"reset", "--owner", "me", "me/agent-loop-sandbox", "me/typo"}, &out, &errb)
	if code != 1 || !strings.Contains(errb.String(), "refusing to reset me/typo") || strings.Contains(errb.String(), "127.0.0.1") {
		t.Fatalf("code %d, stderr %q", code, errb.String())
	}
}

func TestT3_CLIResetWithoutArgumentsResetsBothRepositories(t *testing.T) {
	t.Setenv("AGENT_LOOP_GITHUB_OWNER_TOKEN", "unused")
	t.Setenv("AGENT_LOOP_GITHUB_API", "http://127.0.0.1:1")
	old := ownerAccount
	ownerAccount = func(context.Context) (string, string, error) { return "me", "1", nil }
	defer func() { ownerAccount = old }()
	var out, errb bytes.Buffer
	code := run([]string{"reset", "--owner", "me"}, &out, &errb)
	// The dead API fails each repository's first call, naming it.
	if code != 1 || !strings.Contains(errb.String(), "me/agent-loop-sandbox") || !strings.Contains(errb.String(), "me/agent-loop-e2e-project") {
		t.Fatalf("code %d, stderr %q", code, errb.String())
	}
}

func TestT3_CLIRefusesBadAndRealRepositoryNames(t *testing.T) {
	t.Setenv("AGENT_LOOP_GITHUB_OWNER_TOKEN", "unused")
	t.Setenv("AGENT_LOOP_GITHUB_API", "http://127.0.0.1:1")
	for _, args := range [][]string{
		{"reset", "--owner", "me", "--sandbox", "agent-loop"},
		{"reset", "--owner", "me", "--sandbox", "agent-loop-x/../../other/real"},
		{"setup", "--owner", "me", "--human", "h", "--bot", "b", "--e2e", "real-project"},
	} {
		var out, errb bytes.Buffer
		if code := run(args, &out, &errb); code != 2 || strings.Contains(errb.String(), "127.0.0.1") {
			t.Fatalf("%v: code %d, stderr %q", args, code, errb.String())
		}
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
	// Reset's force move of main must pass the protection setup added: merge
	// something to the e2e project's main, reset, and main is at the seed.
	ctx := context.Background()
	token, err := ownerToken(ctx)
	if err != nil {
		t.Fatal(err)
	}
	e := &releasegate.Repo{API: envOr("AGENT_LOOP_GITHUB_API", "https://api.github.com"), Full: os.Getenv("AGENT_LOOP_GATE_OWNER") + "/agent-loop-e2e-project", Token: token}
	seed, err := e.Ref(ctx, "tags/"+releasegate.SeedTag)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.PutFile(ctx, "live-reset-probe.txt", "probe\n", ""); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errb.Reset()
	if code := run([]string{"reset", "--seed-dir", "../../testdata/e2e-project"}, &out, &errb); code != 0 {
		t.Fatalf("reset exited %d: %s", code, errb.String())
	}
	if head, err := e.Ref(ctx, "heads/main"); err != nil || head != seed {
		t.Fatalf("after reset main is %s (err %v), want the seed %s", head, err, seed)
	}
}
