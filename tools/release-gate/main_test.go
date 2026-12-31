package main

import (
	"bytes"
	"context"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/mayusuk/agent-loop/internal/releasegate"
)

// accounts replaces the two account lookups: the token's and gh's login.
func accounts(t *testing.T, tokenLogin, ghLogin string) {
	t.Helper()
	oldT, oldG := tokenAccount, ownerAccount
	tokenAccount = func(context.Context, string, string) (string, error) { return tokenLogin, nil }
	ownerAccount = func(context.Context) (string, string, error) { return ghLogin, "1", nil }
	t.Cleanup(func() { tokenAccount, ownerAccount = oldT, oldG })
}

func TestR10_CLIRefusesWhenTokenGhAndOwnerDiffer(t *testing.T) {
	t.Setenv("AGENT_LOOP_GITHUB_OWNER_TOKEN", "unused")
	t.Setenv("AGENT_LOOP_GITHUB_API", "http://127.0.0.1:1") // a write or read would show as a connection error
	for _, c := range []struct{ token, gh string }{{"me", "other"}, {"other", "me"}, {"x", "y"}} {
		accounts(t, c.token, c.gh)
		for _, args := range [][]string{
			{"setup", "--owner", "me", "--human", "h", "--bot", "b"},
			{"reset", "--owner", "me"},
		} {
			var out, errb bytes.Buffer
			code := run(args, &out, &errb)
			if code != 1 || !strings.Contains(errb.String(), "all three must be the same account") || strings.Contains(errb.String(), "127.0.0.1") {
				t.Fatalf("%v with token %q, gh %q: code %d, stderr %q", args, c.token, c.gh, code, errb.String())
			}
		}
	}
}

func TestR10_CLIAccountsMatchIgnoringCase(t *testing.T) {
	accounts(t, "Me", "me")
	if err := checkAccounts(context.Background(), releasegate.Config{Owner: "ME", API: "http://127.0.0.1:1"}, "t"); err != nil {
		t.Fatal(err)
	}
}

func TestR11_CLIRefusesANonHTTPSNonLoopbackAPI(t *testing.T) {
	t.Setenv("AGENT_LOOP_GITHUB_OWNER_TOKEN", "unused")
	for _, args := range [][]string{
		{"reset", "--owner", "me", "--api", "http://api.github.com"},
		{"setup", "--owner", "me", "--human", "h", "--bot", "b", "--api", "http://example.com"},
	} {
		var out, errb bytes.Buffer
		if code := run(args, &out, &errb); code != 2 || !strings.Contains(errb.String(), "must be https") {
			t.Fatalf("%v: code %d, stderr %q", args, code, errb.String())
		}
	}
}

func TestR9_CLIAdoptMustNameAGateRepository(t *testing.T) {
	t.Setenv("AGENT_LOOP_GITHUB_OWNER_TOKEN", "unused")
	var out, errb bytes.Buffer
	args := []string{"setup", "--owner", "me", "--human", "h", "--bot", "b", "--adopt", "me/agent-loop"}
	if code := run(args, &out, &errb); code != 2 || !strings.Contains(errb.String(), "--adopt") {
		t.Fatalf("code %d, stderr %q", code, errb.String())
	}
}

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
	accounts(t, "me", "me")
	var out, errb bytes.Buffer
	code := run([]string{"reset", "--owner", "me"}, &out, &errb)
	// The dead API fails each repository's first call, naming it.
	if code != 1 || !strings.Contains(errb.String(), "me/agent-loop-sandbox") || !strings.Contains(errb.String(), "me/agent-loop-e2e-project") {
		t.Fatalf("code %d, stderr %q", code, errb.String())
	}
}

func TestT3_CLIRefusesBadAndRealRepositoryNames(t *testing.T) {
	hermetic(t)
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
	hermetic(t)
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

func TestT4_CLIParsesTheTierSubset(t *testing.T) {
	got, subs, err := parseTiers("0, 2")
	if err != nil || len(got) != 2 || got[0] != 0 || got[1] != 2 || subs != nil {
		t.Fatalf("%v %v %v", got, subs, err)
	}
	if got, _, err := parseTiers(""); err != nil || got != nil {
		t.Fatalf("empty: %v %v", got, err)
	}
	for _, bad := range []string{"5", "x", "-1", "4gpu", "3local", "4gatefix", "2gatefix"} {
		if _, _, err := parseTiers(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

// Work plan #274 D12: tier 4's runners are selectable on their own.
func TestT4_CLIParsesTier4SubTiers(t *testing.T) {
	got, subs, err := parseTiers("4local,4docker")
	if err != nil || len(got) != 1 || got[0] != 4 || len(subs) != 2 {
		t.Fatalf("%v %v %v", got, subs, err)
	}
	got, subs, err = parseTiers("4docker")
	if err != nil || len(got) != 1 || len(subs) != 1 || subs[0] != "docker" {
		t.Fatalf("%v %v %v", got, subs, err)
	}
	if _, subs, err = parseTiers("4,4local"); err != nil || subs != nil {
		t.Fatalf("a bare 4 runs every run: %v %v", subs, err)
	}
}

// #430 D1: the real mint (§11.2 step 10) is tier 4's third sub-tier.
func TestIssue430_CLIParsesTheMintSubTier(t *testing.T) {
	got, subs, err := parseTiers("4mint")
	if err != nil || len(got) != 1 || got[0] != 4 || len(subs) != 1 || subs[0] != "mint" {
		t.Fatalf("%v %v %v", got, subs, err)
	}
	if _, _, err := parseTiers("3mint"); err == nil {
		t.Error("3mint accepted: only tier 4 has sub-tiers")
	}
}

// #671 D1: several projects (§11.3 step 12) is tier 4's fourth sub-tier.
func TestScenario11_3_Step12_CLIParsesTheProjectsSubTier(t *testing.T) {
	got, subs, err := parseTiers("4projects")
	if err != nil || !slices.Equal(got, []int{4}) || !slices.Equal(subs, []string{"projects"}) {
		t.Fatalf("%v %v %v", got, subs, err)
	}
	if _, subs, err := parseTiers("4mint,4projects"); err != nil || !slices.Equal(subs, []string{"mint", "projects"}) {
		t.Errorf("4mint,4projects: %v %v", subs, err)
	}
	for _, bad := range []string{"3projects", "4project"} {
		if _, _, err := parseTiers(bad); err == nil || !strings.Contains(err.Error(), "4projects)") {
			t.Errorf("%s: %v, want an error that lists 4projects", bad, err)
		}
	}
}

func TestT4_CLIRunRefusesAnUnknownSecretsBackend(t *testing.T) {
	var out, errb bytes.Buffer
	code := run([]string{"run", "--owner", "me", "--human", "h", "--bot", "b", "--secrets", "vault"}, &out, &errb)
	if code != 1 || !strings.Contains(errb.String(), "keychain or env-file") {
		t.Fatalf("code %d, stderr %q", code, errb.String())
	}
}

func TestT7D7_GateExitCodes(t *testing.T) {
	cases := []struct {
		name    string
		res     releasegate.Result
		wantErr string
		partial bool
	}{
		{"passing subset exits 0", releasegate.Result{Complete: false}, "", true},
		{"full pass exits 0", releasegate.Result{Complete: true, Passed: true}, "", false},
		{"failed subset exits non-zero", releasegate.Result{FirstFailure: "tier 1 (x): boom"}, "the gate failed: tier 1", false},
		{"dirty subset exits non-zero", releasegate.Result{Dirty: true}, "dirty", false},
		{"dirty full run exits non-zero", releasegate.Result{Complete: true, Dirty: true}, "dirty", false},
	}
	for _, c := range cases {
		var out bytes.Buffer
		err := gateExit(c.res, &out)
		if c.wantErr == "" && err != nil {
			t.Errorf("%s: %v", c.name, err)
		}
		if c.wantErr != "" && (err == nil || !strings.Contains(err.Error(), c.wantErr)) {
			t.Errorf("%s: err = %v, want %q", c.name, err, c.wantErr)
		}
		if got := strings.Contains(out.String(), "partial run"); got != c.partial {
			t.Errorf("%s: partial message = %v, want %v", c.name, got, c.partial)
		}
	}
}

// Work plan #489 D5: tier 3's gate fix run is selectable on its own, and a
// bare 3 runs all of tier 3 without dropping another tier's sub-tiers.
func TestI489_CLIParsesTheGateFixSubTier(t *testing.T) {
	got, subs, err := parseTiers("3gatefix")
	if err != nil || !slices.Equal(got, []int{3}) || !slices.Equal(subs, []string{"gatefix"}) {
		t.Fatalf("%v %v %v", got, subs, err)
	}
	if got, subs, err = parseTiers("3gatefix,4local"); err != nil || !slices.Equal(got, []int{3, 4}) || !slices.Equal(subs, []string{"gatefix", "local"}) {
		t.Fatalf("%v %v %v", got, subs, err)
	}
	if _, subs, err = parseTiers("3,3gatefix,4mint"); err != nil || !slices.Equal(subs, []string{"mint"}) {
		t.Fatalf("a bare 3 runs all of tier 3: %v %v", subs, err)
	}
}
