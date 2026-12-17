package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// testCache is the user cache dir every test in this package sees (issue
// #421): TestMain points userCacheDir at it, so no test can write the real
// gate work dir that a running gate reads.
var testCache string

func TestMain(m *testing.M) {
	os.Exit(runIsolated(m.Run))
}

// runIsolated runs the package's tests with a temporary user cache dir and
// fails the run if the real default work dir changed meanwhile.
func runIsolated(tests func() int) int {
	real, realErr := defaultWorkDir("")
	before := snapshotDir(real)
	dir, err := os.MkdirTemp("", "release-gate-cache")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer os.RemoveAll(dir)
	testCache = dir
	userCacheDir = func() (string, error) { return dir, nil }
	code := tests()
	if realErr == nil {
		if after := snapshotDir(real); after != before {
			fmt.Fprintf(os.Stderr, "FAIL: the tests changed the real gate work dir %s (issue #421)\nbefore:\n%s\nafter:\n%s\n", real, before, after)
			return 1
		}
	}
	return code
}

// snapshotDir lists a directory's entries with their size and modification
// time, one per line ("" when it doesn't exist).
func snapshotDir(dir string) string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	var lines []string
	for _, e := range entries {
		info, err := e.Info()
		if err != nil {
			continue
		}
		lines = append(lines, fmt.Sprintf("%s %d %s", e.Name(), info.Size(), info.ModTime().UTC().Format("2006-01-02T15:04:05.000000000")))
	}
	sort.Strings(lines)
	return strings.Join(lines, "\n")
}

func TestI421_TestsUseATemporaryCacheDir(t *testing.T) {
	wd, err := defaultWorkDir("")
	if err != nil {
		t.Fatal(err)
	}
	if testCache == "" || !strings.HasPrefix(wd, testCache+string(filepath.Separator)) {
		t.Fatalf("the default work dir %s is not under the tests' cache dir %q", wd, testCache)
	}
	if real, err := os.UserCacheDir(); err == nil && strings.HasPrefix(wd, real+string(filepath.Separator)) {
		t.Fatalf("the default work dir %s is the real one", wd)
	}
}

// The guard itself: a write under the watched dir changes its snapshot.
func TestI421_GuardSeesAWriteToTheWorkDir(t *testing.T) {
	dir := t.TempDir()
	before := snapshotDir(dir)
	if err := os.WriteFile(filepath.Join(dir, "deployment.toml"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if snapshotDir(dir) == before {
		t.Fatal("a new deployment.toml left the snapshot unchanged")
	}
	before = snapshotDir(dir)
	if err := os.WriteFile(filepath.Join(dir, "deployment.toml"), []byte("yy"), 0o600); err != nil {
		t.Fatal(err)
	}
	if snapshotDir(dir) == before {
		t.Fatal("a rewritten deployment.toml left the snapshot unchanged")
	}
}

// A refused or failed reset writes no deployment config: not for a name the
// config doesn't hold, and not when the reset fails at GitHub before init.
func TestI421_RefusedResetWritesNoDeploymentConfig(t *testing.T) {
	t.Setenv("AGENT_LOOP_GITHUB_OWNER_TOKEN", "unused")
	t.Setenv("AGENT_LOOP_GITHUB_API", "http://127.0.0.1:1") // the topic check fails at a dead API
	accounts(t, "me", "me")
	env, _ := envBackend(t, true)
	for _, args := range [][]string{
		{"me/real-project"},
		{},
	} {
		work := t.TempDir()
		var out, errb bytes.Buffer
		full := append([]string{"reset", "--owner", "me", "--work-dir", work, "--secrets", "env-file", "--secrets-file", env}, args...)
		if code := run(full, &out, &errb); code != 1 {
			t.Fatalf("%v: code %d, stderr %q", args, code, errb.String())
		}
		if _, err := os.Stat(filepath.Join(work, "deployment.toml")); !os.IsNotExist(err) {
			t.Errorf("%v: a refused reset wrote %s (stat err %v)", args, filepath.Join(work, "deployment.toml"), err)
		}
	}
}

// A bad --secrets still fails before any GitHub call, though the config is
// written later.
func TestI421_SetupInitChecksTheBackendUpFront(t *testing.T) {
	work := t.TempDir()
	if _, err := setupInit(os.Stderr, os.Stderr, work, "env-file", "", "", "agent-loop", nil); err == nil || !strings.Contains(err.Error(), "--secrets-file") {
		t.Fatalf("env-file without a file: err = %v", err)
	}
	if _, err := setupInit(os.Stderr, os.Stderr, work, "vault", "", "", "agent-loop", nil); err == nil {
		t.Fatal("an unknown backend was accepted")
	}
	if entries, _ := os.ReadDir(work); len(entries) != 0 {
		t.Errorf("setupInit wrote %v", entries)
	}
}

// The run's deployment config is its own: it is in the run's directory,
// and setup or a test writing the shared work dir's config doesn't change it.
func TestI421_RunWritesItsOwnDeploymentConfig(t *testing.T) {
	runDir := t.TempDir()
	env, _ := envBackend(t, true)
	o := runOptions{backend: "env-file", envFile: env}
	path, err := runDeployment(runDir, o)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(path, runDir+string(filepath.Separator)) {
		t.Fatalf("the run's config %s is not under its run dir %s", path, runDir)
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// What a concurrent `go test` or `setup` does to the shared work dir.
	shared, err := defaultWorkDir("")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := gateDeployment(shared, "keychain", ""); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != string(want) || !strings.Contains(string(got), `backend = "envfile"`) {
		t.Fatalf("the run's config changed (err %v):\n%s", err, got)
	}
	// An explicit --config is used as given.
	o.deployCfg = "/given/deployment.toml"
	if p, err := runDeployment(t.TempDir(), o); err != nil || p != o.deployCfg {
		t.Fatalf("explicit --config: %q, %v", p, err)
	}
	if _, err := runDeployment(t.TempDir(), runOptions{backend: "vault"}); err == nil {
		t.Fatal("an unknown backend was accepted")
	}
}

// The run's reset hook runs init with the run's own config, never the
// shared work dir's.
func TestI421_RunResetInitUsesTheRunsConfig(t *testing.T) {
	accounts(t, "me", "me")
	g := fakeGateBin(t, false)
	runDir, work := t.TempDir(), t.TempDir()
	env, b := envBackend(t, true)
	dep, err := runDeployment(runDir, runOptions{backend: "env-file", envFile: env})
	if err != nil {
		t.Fatal(err)
	}
	init, err := setupInit(os.Stderr, os.Stderr, work, "env-file", env, dep, "agent-loop", b)
	if err != nil {
		t.Fatal(err)
	}
	if err := init(context.Background(), "o/agent-loop-sandbox"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(g.log(t), " --config "+dep) {
		t.Errorf("init did not use the run's config %s:\n%s", dep, g.log(t))
	}
	if _, err := os.Stat(filepath.Join(work, "deployment.toml")); !os.IsNotExist(err) {
		t.Errorf("the shared work dir got a deployment config (stat err %v)", err)
	}
}
