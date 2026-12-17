package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mayusuk/agent-loop/internal/releasegate"
)

// The release gate's use of init (issue #309): this test only drives init
// the way the gate does, and changes nothing in the CLI.
//
// A fresh clone gets the gate's starter profile first, so init stores the
// apps under the shared refs (review R2). Then init --check with the gate's
// check config, which registers the project under the clone's own profile,
// passes on a good clone and fails on real drift (review R1, R3).
func TestI309_InitCheckWithTheGatesCheckConfig(t *testing.T) {
	e := newInitEnv(t)
	prof := filepath.Join(e.repo, ".agent-loop.toml")
	if err := os.WriteFile(prof, []byte(releasegate.StarterProfile("acme/widgets", "owner", "1001")), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, out, errOut := e.run(t, "", "--yes"); code != 0 {
		t.Fatalf("init: %d\n%s\n%s", code, out, errOut)
	}
	sec, _ := os.ReadFile(e.secrets)
	if !strings.Contains(string(sec), "AGENT_LOOP_SECRET_GITHUB_APP_CODER_APP_ID=") || strings.Contains(string(sec), "WIDGETS") {
		t.Errorf("apps not stored under the shared refs:\n%s", sec)
	}
	if len(e.browser.created) != 3 {
		t.Errorf("created %v", e.browser.created)
	}

	r := &releasegate.Runner{Dir: filepath.Join(e.dir, "w"), Base: prof,
		Secrets: releasegate.SecretsSource{Backend: "envfile", Path: e.secrets}}
	dep, err := r.CheckConfig(context.Background(), "pre-x", prof)
	if err != nil {
		t.Fatal(err)
	}
	check := func() (int, string) {
		stdin = strings.NewReader("")
		code, out, _ := runCLI("init", "--check", "--config", dep, "--repo-dir", e.repo)
		return code, out
	}
	if code, out := check(); code != 0 || !strings.Contains(out, "nothing to change") {
		t.Fatalf("good clone: code %d\n%s", code, out)
	}
	e.srv.DeleteLabel("paused")
	if code, out := check(); code != 1 || !strings.Contains(out, `+ create label "paused"`) {
		t.Errorf("drift: code %d\n%s", code, out)
	}

	// Failure 2 as it was: a check config with no project registered is
	// itself drift.
	b, _ := os.ReadFile(dep)
	bare := filepath.Join(filepath.Dir(dep), "bare.toml")
	if err := os.WriteFile(bare, b[:strings.Index(string(b), "\n[projects.")], 0o600); err != nil {
		t.Fatal(err)
	}
	e.srv.CreateLabel("paused")
	stdin = strings.NewReader("")
	if code, out, _ := runCLI("init", "--check", "--config", bare, "--repo-dir", e.repo); code != 1 || !strings.Contains(out, "+ register project widgets") {
		t.Errorf("unregistered: code %d\n%s", code, out)
	}
}

// Issue #316 (review R6 of #315): with a relative --work-dir the gate passed
// tier 0 a relative clone path. The check config must still register the
// profile the way init resolves it, so init --check passes on a good clone
// instead of reporting the project as already registered.
func TestI316_InitCheckPassesWithARelativeWorkDir(t *testing.T) {
	e := newInitEnv(t)
	prof := filepath.Join(e.repo, ".agent-loop.toml")
	if err := os.WriteFile(prof, []byte(releasegate.StarterProfile("acme/widgets", "owner", "1001")), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, out, errOut := e.run(t, "", "--yes"); code != 0 {
		t.Fatalf("init: %d\n%s\n%s", code, out, errOut)
	}
	t.Chdir(e.dir)
	rel := filepath.Join(filepath.Base(e.repo), ".agent-loop.toml")
	r := &releasegate.Runner{Dir: filepath.Join(e.dir, "w"), Base: rel,
		Secrets: releasegate.SecretsSource{Backend: "envfile", Path: e.secrets}}
	dep, err := r.CheckConfig(context.Background(), "pre-x", rel)
	if err != nil {
		t.Fatal(err)
	}
	stdin = strings.NewReader("")
	code, out, errOut := runCLI("init", "--check", "--config", dep, "--repo-dir", filepath.Base(e.repo))
	if code != 0 || !strings.Contains(out, "nothing to change") {
		t.Fatalf("good clone, relative work dir: code %d\n%s\n%s", code, out, errOut)
	}
}
