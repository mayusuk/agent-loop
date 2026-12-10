package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mayusuk/agent-loop/internal/profile"
	"github.com/mayusuk/agent-loop/internal/releasegate"
	"github.com/mayusuk/agent-loop/internal/secrets"
)

// Issue #317: no agent-loop command the gate runs may use the owner's own
// deployment, so each one carries --config.
func TestI317_EveryAgentLoopCallCarriesConfig(t *testing.T) {
	accounts(t, "me", "me")
	g := fakeGateBin(t, false)
	work := t.TempDir()
	cfg := filepath.Join(work, "deployment.toml")
	if err := initRepo(context.Background(), os.Stderr, os.Stderr, work, "agent-loop", cfg, "o/agent-loop-sandbox"); err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, l := range strings.Split(g.log(t), "\n") {
		if !strings.HasPrefix(l, "agent-loop ") {
			continue
		}
		n++
		if !strings.Contains(l, " --config "+cfg) {
			t.Errorf("agent-loop call without the gate's --config: %q", l)
		}
	}
	if n == 0 {
		t.Fatal("no agent-loop call was made")
	}
}

func TestI317_InitRepoRefusesWithoutAConfig(t *testing.T) {
	accounts(t, "me", "me")
	g := fakeGateBin(t, false)
	err := initRepo(context.Background(), os.Stderr, os.Stderr, t.TempDir(), "agent-loop", "", "o/agent-loop-sandbox")
	if err == nil {
		t.Fatal("init ran without --config")
	}
	if strings.Contains(g.log(t), "agent-loop init") {
		t.Errorf("agent-loop was run:\n%s", g.log(t))
	}
}

func TestI317_GateDeploymentIsItsOwn(t *testing.T) {
	work := t.TempDir()
	env := filepath.Join(work, "gate.secrets.env")
	path, err := gateDeployment(work, "env-file", env)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Dir(path) != work {
		t.Errorf("config %s is not under the work dir %s", path, work)
	}
	d, err := profile.LoadDeployment(path)
	if err != nil {
		t.Fatal(err)
	}
	if d.Secrets.Backend != profile.SecretsEnvFile || d.Secrets.Path != env {
		t.Errorf("secrets = %+v", d.Secrets)
	}
	for _, p := range []string{d.Projection.Path, d.API.Socket} {
		if !strings.HasPrefix(p, work+string(filepath.Separator)) {
			t.Errorf("%s is outside the work dir", p)
		}
	}
	if len(d.ProjectNames()) != 0 {
		t.Errorf("projects registered up front: %v", d.ProjectNames())
	}
	if _, err := gateDeployment(work, "env-file", ""); err == nil {
		t.Error("env-file without --secrets-file was accepted")
	}
}

// init must never fall back to creating apps: setup stops first when the
// gate's shared apps are missing from its secrets.
func TestI317_SetupRefusesToLetInitCreateApps(t *testing.T) {
	env := filepath.Join(t.TempDir(), "s.env")
	b, err := secrets.Open(profile.Secrets{Backend: profile.SecretsEnvFile, Path: env})
	if err != nil {
		t.Fatal(err)
	}
	err = requireSharedApps(context.Background(), b)
	if err == nil || !strings.Contains(err.Error(), "github-app/coder") {
		t.Fatalf("err = %v", err)
	}
	w := b.(secrets.WritableBackend)
	for _, r := range []string{"coder", "reviewer", "loop"} {
		for _, f := range []string{secrets.FieldAppID, secrets.FieldPrivateKey} {
			if err := w.Set(context.Background(), "github-app/"+r+"/"+f, "x"); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := requireSharedApps(context.Background(), b); err != nil {
		t.Fatal(err)
	}
}

// envBackend opens an env-file secrets backend, holding the shared apps when
// withApps is set.
func envBackend(t *testing.T, withApps bool) (string, secrets.Backend) {
	t.Helper()
	env := filepath.Join(t.TempDir(), "s.env")
	b, err := secrets.Open(profile.Secrets{Backend: profile.SecretsEnvFile, Path: env})
	if err != nil {
		t.Fatal(err)
	}
	if withApps {
		w := b.(secrets.WritableBackend)
		for _, r := range []string{"coder", "reviewer", "loop"} {
			for _, f := range []string{secrets.FieldAppID, secrets.FieldPrivateKey} {
				if err := w.Set(context.Background(), "github-app/"+r+"/"+f, "x"); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	return env, b
}

// Review R1: setup's own wiring (the default --config and the apps check),
// not only the helpers it calls.
func TestI317_SetupInitRunsInitWithTheGatesConfig(t *testing.T) {
	accounts(t, "me", "me")
	g := fakeGateBin(t, false)
	work := t.TempDir()
	env, b := envBackend(t, true)
	init, err := setupInit(os.Stderr, os.Stderr, work, "env-file", env, "", "agent-loop", b)
	if err != nil {
		t.Fatal(err)
	}
	if err := init(context.Background(), "o/agent-loop-sandbox"); err != nil {
		t.Fatal(err)
	}
	cfg := filepath.Join(work, "deployment.toml")
	want := "agent-loop init --yes --repo-dir " + filepath.Join(work, "o_agent-loop-sandbox") + " --config " + cfg
	if !strings.Contains(g.log(t), want) {
		t.Errorf("want %q in:\n%s", want, g.log(t))
	}
	text, err := os.ReadFile(cfg)
	if err != nil || !strings.Contains(string(text), env) {
		t.Errorf("deployment.toml %v does not name %s:\n%s", err, env, text)
	}
}

func TestI317_SetupInitStopsBeforeInitWhenAppsAreMissing(t *testing.T) {
	accounts(t, "me", "me")
	g := fakeGateBin(t, false)
	env, b := envBackend(t, false)
	init, err := setupInit(os.Stderr, os.Stderr, t.TempDir(), "env-file", env, "", "agent-loop", b)
	if err != nil {
		t.Fatal(err)
	}
	err = init(context.Background(), "o/agent-loop-sandbox")
	if err == nil || !strings.Contains(err.Error(), "github-app/loop/private_key") {
		t.Fatalf("err = %v", err)
	}
	if strings.Contains(g.log(t), "agent-loop init") {
		t.Errorf("init ran:\n%s", g.log(t))
	}
}

// Review R3: a relative --work-dir must not double up in the config's paths.
func TestI317_RelativeWorkDirIsMadeAbsolute(t *testing.T) {
	accounts(t, "me", "me")
	g := fakeGateBin(t, false)
	cwd := t.TempDir()
	t.Chdir(cwd)
	cwd, _ = os.Getwd()
	env, b := envBackend(t, true)
	init, err := setupInit(os.Stderr, os.Stderr, "gw", "env-file", env, "", "agent-loop", b)
	if err != nil {
		t.Fatal(err)
	}
	if err := init(context.Background(), "o/agent-loop-sandbox"); err != nil {
		t.Fatal(err)
	}
	d, err := profile.LoadDeployment(filepath.Join(cwd, "gw", "deployment.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if d.Projection.Path != filepath.Join(cwd, "gw", "projection.db") || d.API.Socket != filepath.Join(cwd, "gw", "api.sock") {
		t.Errorf("projection %s, socket %s", d.Projection.Path, d.API.Socket)
	}
	if !strings.Contains(g.log(t), "--repo-dir "+filepath.Join(cwd, "gw", "o_agent-loop-sandbox")+" ") {
		t.Errorf("repo dir not absolute:\n%s", g.log(t))
	}
}

// Review R7: with an explicit --config the apps are checked in the secrets
// that config names, not the --secrets ones.
func TestI317_ExplicitConfigChecksItsOwnSecrets(t *testing.T) {
	accounts(t, "me", "me")
	fakeGateBin(t, false)
	work := t.TempDir()
	for _, c := range []struct {
		name              string
		cfgHasApps, sbHas bool
		wantErr           bool
	}{
		{"flags have apps, config's store does not", false, true, true},
		{"config's store has apps, flags do not", true, false, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			cfgEnv, _ := envBackend(t, c.cfgHasApps)
			_, sb := envBackend(t, c.sbHas)
			cfg, err := gateDeployment(t.TempDir(), "env-file", cfgEnv)
			if err != nil {
				t.Fatal(err)
			}
			init, err := setupInit(os.Stderr, os.Stderr, work, "env-file", "ignored", cfg, "agent-loop", sb)
			if err != nil {
				t.Fatal(err)
			}
			err = init(context.Background(), "o/agent-loop-sandbox")
			if (err != nil) != c.wantErr {
				t.Fatalf("err = %v, want error %v", err, c.wantErr)
			}
		})
	}
}

// Review R2: tier 0's agent-loop checks carry the run's --config too.
func TestI317_PreflightAgentLoopChecksCarryConfig(t *testing.T) {
	g := fakeGateBin(t, false)
	work := t.TempDir()
	cfg := releasegate.Config{Owner: "o", Sandbox: "agent-loop-sandbox", E2E: "agent-loop-e2e-project", API: "https://api.github.com"}
	dir := cloneDir(work, "o/agent-loop-sandbox")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	base := filepath.Join(dir, ".agent-loop.toml")
	if err := os.WriteFile(base, []byte(perProjectRefs), 0o600); err != nil {
		t.Fatal(err)
	}
	r := &releasegate.Runner{Dir: filepath.Join(t.TempDir(), "w"), Base: base,
		Secrets: releasegate.SecretsSource{Backend: "envfile", Path: filepath.Join(work, "s.env")}}
	var out bytes.Buffer
	n := 0
	for _, c := range preflightChecks(context.Background(), runOptions{cfg: cfg}, r, nil, nil, nil, "agent-loop", work, &out, &out) {
		if !strings.HasPrefix(c.Name, "agent-loop ") || !strings.HasSuffix(c.Name, "o/agent-loop-sandbox") {
			continue
		}
		n++
		if err := c.Do(context.Background()); err != nil {
			t.Fatalf("%s: %v", c.Name, err)
		}
	}
	if n != 2 {
		t.Fatalf("ran %d agent-loop checks, want 2", n)
	}
	calls := 0
	for _, l := range strings.Split(g.log(t), "\n") {
		if !strings.HasPrefix(l, "agent-loop ") {
			continue
		}
		calls++
		if !strings.Contains(l, " --config "+r.Dir) {
			t.Errorf("agent-loop call without the run's --config: %q", l)
		}
	}
	if calls != 2 {
		t.Errorf("%d agent-loop calls, want 2:\n%s", calls, g.log(t))
	}
}
