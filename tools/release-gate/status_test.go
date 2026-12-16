package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mayusuk/agent-loop/internal/releasegate"
)

// writeRun writes a result and report into a new directory.
func writeRun(t *testing.T, res releasegate.Result) string {
	t.Helper()
	dir := t.TempDir()
	b, _ := json.Marshal(res)
	if err := os.WriteFile(filepath.Join(dir, "release-gate-result.json"), b, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "release-gate-report.md"), []byte("# report\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func full(commit string) releasegate.Result {
	res := releasegate.Result{Commit: commit, Complete: true, Passed: true}
	for _, n := range releasegate.AllTiers {
		res.Tiers = append(res.Tiers, releasegate.TierResult{N: n, Status: releasegate.Pass})
	}
	return res
}

// fakeAPI records the statuses posted to it.
func fakeAPI(t *testing.T) (*httptest.Server, *[]map[string]string) {
	t.Helper()
	return fakeAPIFor(t, "me/agent-loop")
}

// hermetic blanks the environment the status command reads, so a CI
// runner's GITHUB_REPOSITORY or GITHUB_TOKEN cannot change a test.
func hermetic(t *testing.T) {
	t.Helper()
	for _, k := range []string{"GITHUB_REPOSITORY", "GITHUB_TOKEN", "AGENT_LOOP_GATE_OWNER", "AGENT_LOOP_GITHUB_API", "GITHUB_SHA", "AGENT_LOOP_GITHUB_OWNER_TOKEN"} {
		t.Setenv(k, "")
	}
}

// fakeAPIFor is fakeAPI for the repository full (owner/name).
func fakeAPIFor(t *testing.T, full string) (*httptest.Server, *[]map[string]string) {
	t.Helper()
	var posted []map[string]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/repos/"+full+"/statuses/abc" {
			var m map[string]string
			json.NewDecoder(r.Body).Decode(&m)
			posted = append(posted, m)
			w.WriteHeader(http.StatusCreated)
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv, &posted
}

func setHead(t *testing.T, sha string) {
	old := headCommit
	headCommit = func(context.Context) (string, error) { return sha, nil }
	t.Cleanup(func() { headCommit = old })
}

func TestT6_StatusPostPostsAfterAFullRunOfHEAD(t *testing.T) {
	hermetic(t)
	srv, posted := fakeAPI(t)
	t.Setenv("AGENT_LOOP_GITHUB_OWNER_TOKEN", "tok")
	accounts(t, "me", "me")
	setHead(t, "abc")
	dir := writeRun(t, full("abc"))
	var out, errb bytes.Buffer
	code := run([]string{"status", "--post", "--owner", "me", "--api", srv.URL, "--dir", dir}, &out, &errb)
	if code != 0 || len(*posted) != 1 {
		t.Fatalf("code %d, posted %v, stderr %q", code, *posted, errb.String())
	}
	p := (*posted)[0]
	if p["state"] != "success" || p["context"] != "release-gate" || !strings.Contains(p["description"], "tiers 0,1,2,3,4 passed") || !strings.Contains(p["description"], "sha256:") {
		t.Fatalf("posted %v", p)
	}
}

func TestT6_StatusPostHonoursGITHUB_REPOSITORYWithoutRepoFlag(t *testing.T) {
	hermetic(t)
	srv, posted := fakeAPIFor(t, "org/other-name")
	t.Setenv("AGENT_LOOP_GITHUB_OWNER_TOKEN", "tok")
	t.Setenv("GITHUB_REPOSITORY", "org/other-name")
	accounts(t, "me", "me")
	setHead(t, "abc")
	var out, errb bytes.Buffer
	code := run([]string{"status", "--post", "--owner", "me", "--api", srv.URL, "--dir", writeRun(t, full("abc"))}, &out, &errb)
	if code != 0 || len(*posted) != 1 {
		t.Fatalf("code %d, posted %v, stderr %q", code, *posted, errb.String())
	}
}

func TestT6_StatusPostRefusesPartialFailedAndOtherCommitRuns(t *testing.T) {
	hermetic(t)
	srv, posted := fakeAPI(t)
	t.Setenv("AGENT_LOOP_GITHUB_OWNER_TOKEN", "tok")
	accounts(t, "me", "me")
	setHead(t, "abc")
	partial := full("abc")
	partial.Complete, partial.Passed = false, false
	failed := full("abc")
	failed.Passed, failed.FirstFailure = false, "tier 3"
	for name, res := range map[string]releasegate.Result{"partial": partial, "failed": failed, "other commit": full("def")} {
		var out, errb bytes.Buffer
		code := run([]string{"status", "--post", "--owner", "me", "--api", srv.URL, "--dir", writeRun(t, res)}, &out, &errb)
		if code != 1 || !strings.Contains(errb.String(), "not posting") {
			t.Errorf("%s: code %d, stderr %q", name, code, errb.String())
		}
	}
	if len(*posted) != 0 {
		t.Fatalf("posted %v", *posted)
	}
}

func TestT6_StatusPostRefusesATokenThatIsNotTheOwner(t *testing.T) {
	hermetic(t)
	srv, posted := fakeAPI(t)
	t.Setenv("AGENT_LOOP_GITHUB_OWNER_TOKEN", "tok")
	accounts(t, "someone", "someone")
	setHead(t, "abc")
	var out, errb bytes.Buffer
	code := run([]string{"status", "--post", "--owner", "me", "--api", srv.URL, "--dir", writeRun(t, full("abc"))}, &out, &errb)
	if code != 1 || len(*posted) != 0 || !strings.Contains(errb.String(), "owner") {
		t.Fatalf("code %d, posted %v, stderr %q", code, *posted, errb.String())
	}
}

func TestT6_StatusUsage(t *testing.T) {
	hermetic(t)
	var out, errb bytes.Buffer
	if run([]string{"status"}, &out, &errb) != 2 || run([]string{"status", "--post", "--check", "v1.0.0"}, &out, &errb) != 2 {
		t.Fatal("want exit 2")
	}
}

func TestT6_StatusCheckThroughTheCLI(t *testing.T) {
	hermetic(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer gh-token" {
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		w.Write([]byte(`[{"context":"release-gate","state":"success","description":"tiers 0,1,2,4 passed; report sha256:ab","creator":{"login":"me"}}]`))
	}))
	defer srv.Close()
	t.Setenv("GITHUB_TOKEN", "gh-token")
	t.Setenv("GITHUB_SHA", "abc")
	oldTC := tagCommit
	tagCommit = func(string) (string, error) { return "abc", nil }
	t.Cleanup(func() { tagCommit = oldTC })
	cl := filepath.Join(t.TempDir(), "CHANGELOG.md")
	os.WriteFile(cl, []byte("## 0.3.0\n"), 0o644)
	var out, errb bytes.Buffer
	args := []string{"status", "--check", "v0.3.0", "--owner", "me", "--repo", "me/agent-loop", "--api", srv.URL, "--changelog", cl}
	if code := run(args, &out, &errb); code != 0 {
		t.Fatalf("code %d, stderr %q", code, errb.String())
	}
	args[4] = "other"
	out.Reset()
	if code := run(args, &out, &errb); code != 1 || !strings.Contains(errb.String(), "release-gate run") {
		t.Fatalf("code %d, stderr %q", code, errb.String())
	}
}

// TestT6_CheckScriptPassesTheTagToTheTool runs scripts/check-release-gate.sh
// with a fake go on PATH, so nothing is built or called.
func TestT6_CheckScriptPassesTheTagToTheTool(t *testing.T) {
	bin := t.TempDir()
	log := filepath.Join(bin, "args")
	os.WriteFile(filepath.Join(bin, "go"), []byte("#!/bin/sh\necho \"$@\" > '"+log+"'\nexit ${FAKE_GO_EXIT:-0}\n"), 0o755)
	script, _ := filepath.Abs(filepath.Join("..", "..", "scripts", "check-release-gate.sh"))
	run := func(env string, args ...string) error {
		cmd := exec.Command("sh", append([]string{script}, args...)...)
		cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), env)
		return cmd.Run()
	}
	if err := run("FAKE_GO_EXIT=0", "v0.3.0"); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(log); strings.TrimSpace(string(b)) != "run ./tools/release-gate status --check v0.3.0" {
		t.Fatalf("go ran with %q", b)
	}
	if err := run("FAKE_GO_EXIT=1", "v0.3.0"); err == nil {
		t.Fatal("a failing check passed")
	}
	if err := run("X=1"); err == nil {
		t.Fatal("no tag passed")
	}
}

// TestT6_StatusCheckIgnoresAWaiverInHandlersChangelog: only CHANGELOG.md's
// waiver counts (work plan D2); with none there and no owner status the
// check exits 1. The same waiver in CHANGELOG.md passes with no owner.
func TestT6_StatusCheckIgnoresAWaiverInHandlersChangelog(t *testing.T) {
	hermetic(t)
	root := t.TempDir()
	os.MkdirAll(filepath.Join(root, "handlers"), 0o755)
	core, handlers := filepath.Join(root, "CHANGELOG.md"), filepath.Join(root, "handlers", "CHANGELOG.md")
	os.WriteFile(core, []byte("## 0.3.0\n\nCore.\n"), 0o644)
	os.WriteFile(handlers, []byte("## 0.3.0\n\nrelease-gate-waived: x\n"), 0o644)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`[]`)) }))
	defer srv.Close()
	oldTC := tagCommit
	tagCommit = func(string) (string, error) { return "abc", nil }
	t.Cleanup(func() { tagCommit = oldTC })
	args := []string{"status", "--check", "v0.3.0", "--owner", "me", "--repo", "me/agent-loop", "--api", srv.URL, "--sha", "abc", "--changelog", core}
	var out, errb bytes.Buffer
	if code := run(args, &out, &errb); code != 1 {
		t.Fatalf("code %d, stderr %q", code, errb.String())
	}
	os.WriteFile(core, []byte("## 0.3.0\n\nrelease-gate-waived: x\n"), 0o644)
	args = append(args[:len(args)-2:len(args)-2], "--owner", "", "--changelog", core)
	if code := run(args, &out, &errb); code != 0 {
		t.Fatalf("waiver in CHANGELOG.md, no owner: code %d, stderr %q", code, errb.String())
	}
}

// Issue #392: the check release.yml runs rejects a minor run's status for a
// major tag.
func TestIssue392_StatusCheckRejectsAMajorTagWithoutTier3(t *testing.T) {
	hermetic(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`[{"context":"release-gate","state":"success","description":"tiers 0,1,2,4 passed; report sha256:ab","creator":{"login":"me"}}]`))
	}))
	defer srv.Close()
	t.Setenv("GITHUB_SHA", "abc")
	oldTC := tagCommit
	tagCommit = func(string) (string, error) { return "abc", nil }
	t.Cleanup(func() { tagCommit = oldTC })
	cl := filepath.Join(t.TempDir(), "CHANGELOG.md")
	os.WriteFile(cl, []byte("## 1.0.0\n\n## 1.1.0\n"), 0o644)
	var out, errb bytes.Buffer
	args := []string{"status", "--check", "v1.0.0", "--owner", "me", "--repo", "me/agent-loop", "--api", srv.URL, "--changelog", cl}
	if code := run(args, &out, &errb); code != 1 || !strings.Contains(errb.String(), "lacks tier 3") {
		t.Fatalf("code %d, stderr %q", code, errb.String())
	}
	args[2] = "v1.1.0"
	errb.Reset()
	if code := run(args, &out, &errb); code != 0 {
		t.Fatalf("a minor tag: code %d, stderr %q", code, errb.String())
	}
}

func TestIssue392_RunRefusesABadReleaseKind(t *testing.T) {
	hermetic(t)
	var out, errb bytes.Buffer
	code := run([]string{"run", "--owner", "o", "--human", "h", "--bot", "b", "--release", "patch", "--work-dir", t.TempDir(), "--out", t.TempDir()}, &out, &errb)
	if code == 0 || !strings.Contains(errb.String(), "--release") {
		t.Fatalf("code %d, stderr %q", code, errb.String())
	}
}
