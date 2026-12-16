package releasegate

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Issue #359 part 2: the run directory is removed when the gate ends, so
// each run's logs are copied out, scrubbed, and the report names them.
func TestIssue359_EveryLiveRunsLogsAreKeptScrubbedAndNamedInTheReport(t *testing.T) {
	f := passing(t)
	r := f.runner()
	inner := r.StartServer
	r.StartServer = func(ctx context.Context, s ServerSpec) (func() error, error) {
		dir := filepath.Dir(s.Config)
		os.WriteFile(filepath.Join(dir, "server.log"), []byte("server line with s3cret\n"), 0o600)
		os.WriteFile(filepath.Join(dir, "worker-1.log"), []byte("worker line\n"), 0o600)
		os.WriteFile(filepath.Join(dir, "deployment.toml.bak"), []byte("not a log"), 0o600)
		return inner(ctx, s)
	}
	r.Scrub = []string{"s3cret"}
	out := t.TempDir()
	r.LogDir, r.LogRel = filepath.Join(out, "release-gate-logs"), "release-gate-logs"
	res := r.Execute(context.Background(), []int{3}, "c", nil)
	if res.FirstFailure != "" {
		t.Fatalf("%+v", res)
	}
	tier := res.Tiers[len(res.Tiers)-1]
	for _, name := range []string{"tier3-0", "tier3-1", "tier3-2"} {
		for _, file := range []string{"server.log", "worker-1.log", "go-test.json"} {
			want := "release-gate-logs/" + name + "/" + file
			if !slices.Contains(tier.Logs, want) {
				t.Errorf("tier logs %v lack %s", tier.Logs, want)
			}
			if _, err := os.Stat(filepath.Join(out, filepath.FromSlash(want))); err != nil {
				t.Errorf("%s not kept: %v", want, err)
			}
		}
		if _, err := os.Stat(filepath.Join(r.LogDir, name, "deployment.toml.bak")); err == nil {
			t.Errorf("%s: a file that is not a log was kept", name)
		}
	}
	b, err := os.ReadFile(filepath.Join(r.LogDir, "tier3-0", "server.log"))
	if err != nil || strings.Contains(string(b), "s3cret") || !strings.Contains(string(b), "server line") {
		t.Errorf("server.log = %q, %v: want the line with the secret scrubbed", b, err)
	}
	if md := Report(res); !strings.Contains(md, "`release-gate-logs/tier3-0/server.log`") {
		t.Errorf("the report does not name the logs:\n%s", md)
	}
}

func TestIssue359_NoLogDirKeepsNothing(t *testing.T) {
	f := passing(t)
	r := f.runner()
	res := r.Execute(context.Background(), []int{3}, "c", nil)
	for _, tr := range res.Tiers {
		if len(tr.Logs) != 0 {
			t.Fatalf("logs %v with no LogDir", tr.Logs)
		}
	}
}

// Issue #359 part 3: a failed scenario run stops the tier. The runs after
// it would start from what it left behind and cost hours each. Since #392
// the failed run is retried once first.
func TestIssue359_AFailedScenarioRunStopsTheTier(t *testing.T) {
	f := passing(t)
	f.results["^TestScenario11_1_Live$"] = [][2]string{{"TestScenario11_1_Live", "fail"}}
	r := f.runner()
	res := r.Execute(context.Background(), []int{3}, "c", nil)
	if res.FirstFailure == "" || !strings.Contains(res.FirstFailure, "TestScenario11_1_Live") {
		t.Fatalf("first failure %q", res.FirstFailure)
	}
	if !slices.Equal(f.ran, []string{"11.1 steps 1-8", "11.1 steps 1-8"}) {
		t.Fatalf("ran %v, want only the failed run and its retry", f.ran)
	}
}

// Issue #359 part 2: a run that fails keeps its logs, whether it fails on
// the server start or in its tests; they say why it failed.
func TestIssue359_AFailedRunKeepsItsLogs(t *testing.T) {
	for _, tc := range []struct {
		name string
		fail func(f *fakeGate)
	}{
		{"server does not start", func(f *fakeGate) { f.startErr = errors.New("boom") }},
		{"test fails", func(f *fakeGate) {
			f.results["^TestScenario11_1_Live$"] = [][2]string{{"TestScenario11_1_Live", "fail"}}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := passing(t)
			tc.fail(f)
			r := f.runner()
			inner := r.StartServer
			r.StartServer = func(ctx context.Context, s ServerSpec) (func() error, error) {
				dir := filepath.Dir(s.Config)
				os.WriteFile(filepath.Join(dir, "server.log"), []byte("why it failed s3cret\n"), 0o600)
				return inner(ctx, s)
			}
			r.Scrub = []string{"s3cret"}
			out := t.TempDir()
			r.LogDir, r.LogRel = filepath.Join(out, "release-gate-logs"), "release-gate-logs"
			res := r.Execute(context.Background(), []int{3}, "c", nil)
			if res.FirstFailure == "" {
				t.Fatalf("no failure: %+v", res)
			}
			tier := res.Tiers[len(res.Tiers)-1]
			want := "release-gate-logs/tier3-0/server.log"
			if !slices.Contains(tier.Logs, want) {
				t.Fatalf("tier logs %v lack %s", tier.Logs, want)
			}
			b, err := os.ReadFile(filepath.Join(out, filepath.FromSlash(want)))
			if err != nil || strings.Contains(string(b), "s3cret") || !strings.Contains(string(b), "why it failed") {
				t.Errorf("server.log = %q, %v: want it kept and scrubbed", b, err)
			}
		})
	}
}

func TestIssue365_AKeptLogIsNotTruncated(t *testing.T) {
	f := passing(t)
	r := f.runner()
	long := strings.Repeat("first line\n", 1000) + "last s3cret line\n"
	inner := r.StartServer
	r.StartServer = func(ctx context.Context, s ServerSpec) (func() error, error) {
		os.WriteFile(filepath.Join(filepath.Dir(s.Config), "server.log"), []byte(long), 0o600)
		return inner(ctx, s)
	}
	r.Scrub = []string{"s3cret"}
	out := t.TempDir()
	r.LogDir, r.LogRel = filepath.Join(out, "release-gate-logs"), "release-gate-logs"
	r.Execute(context.Background(), []int{3}, "c", nil)
	b, err := os.ReadFile(filepath.Join(r.LogDir, "tier3-0", "server.log"))
	if err != nil || !strings.HasPrefix(string(b), "first line\n") || strings.Contains(string(b), "s3cret") || len(b) < len(long)-20 {
		t.Errorf("server.log has %d bytes (want about %d, head intact, secret gone), %v", len(b), len(long), err)
	}
}

// Issue #365 R4: a kept log over the cap keeps its tail, not its head.
func TestIssue365_AKeptLogOverTheCapKeepsItsTail(t *testing.T) {
	defer func(c int) { keptLogCap = c }(keptLogCap)
	keptLogCap = 100
	f := passing(t)
	r := f.runner()
	long := strings.Repeat("early line\n", 50) + "the failure s3cret\n"
	inner := r.StartServer
	r.StartServer = func(ctx context.Context, s ServerSpec) (func() error, error) {
		os.WriteFile(filepath.Join(filepath.Dir(s.Config), "server.log"), []byte(long), 0o600)
		return inner(ctx, s)
	}
	r.Scrub = []string{"s3cret"}
	out := t.TempDir()
	r.LogDir, r.LogRel = filepath.Join(out, "release-gate-logs"), "release-gate-logs"
	r.Execute(context.Background(), []int{3}, "c", nil)
	b, err := os.ReadFile(filepath.Join(r.LogDir, "tier3-0", "server.log"))
	if err != nil || len(b) > 100+len(redacted) || !strings.HasSuffix(string(b), "the failure "+redacted+"\n") {
		t.Errorf("server.log = %q (%d bytes), %v: want the last 100 bytes (before scrubbing), scrubbed", b, len(b), err)
	}
}

// Issue #365 R5: the tail is redacted before it is cut, so a secret that
// straddles either cut leaves nothing behind.
func TestIssue365R5_ACutInsideASecretLeavesNothingSecret(t *testing.T) {
	value := "hunter2-super-secret-value"
	token := "ghp_" + strings.Repeat("A1b2C3d4", 5)
	pem := "-----BEGIN RSA PRIVATE KEY-----\nMIIBOgIBAAJBAKj34GkxFhD90vcNLYLInFEX6Ppy1tPf9Cnzj4p4WGeKLs1Pt8Qu\nKUpRKfFLfRYC9AIKjbJTWit+CqvjWYzvQwECAwEAAQJAIJLixBy2qpFoS4DSmoEm\n-----END RSA PRIVATE KEY-----\n"
	cases := []struct {
		name, secret string
		leaks        []string
	}{
		{"known value", "key=" + value + " end\n", []string{value, "super-secret", "r2-super"}},
		{"token", "auth " + token + " end\n", []string{token, "A1b2C3d4A1b2", "C3d4A1b2C3d4"}},
		{"pem block", pem, []string{"MIIBOg", "KUpRKf", "Kjbj", "CqvjWY", "END RSA PRIVATE"}},
	}
	for _, c := range cases {
		log := "head line\n" + c.secret + "tail line\n"
		start, end := len("head line\n"), len("head line\n")+len(c.secret)
		// The head is cut at every offset inside the secret.
		for off := start; off < end; off++ {
			got := redactTail(log[off:], 1<<20, true, []string{value})
			for _, l := range c.leaks {
				if strings.Contains(got, l) {
					t.Fatalf("%s: head cut at %d leaves %q in %q", c.name, off, l, got)
				}
			}
			if !strings.HasSuffix(got, "tail line\n") {
				t.Fatalf("%s: head cut at %d lost the tail: %q", c.name, off, got)
			}
		}
		// The cap cut lands at every offset inside the secret.
		for keep := len(log) - start - 1; keep > len(log)-end; keep-- {
			got := redactTail(log, keep, false, []string{value})
			for _, l := range c.leaks {
				if strings.Contains(got, l) {
					t.Fatalf("%s: cap %d leaves %q in %q", c.name, keep, l, got)
				}
			}
			if len(got) > keep {
				t.Fatalf("%s: cap %d kept %d bytes", c.name, keep, len(got))
			}
		}
	}
}
