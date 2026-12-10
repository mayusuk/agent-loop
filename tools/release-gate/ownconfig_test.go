package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mayusuk/agent-loop/internal/profile"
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
