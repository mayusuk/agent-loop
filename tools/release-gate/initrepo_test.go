package main

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mayusuk/agent-loop/internal/releasegate"
)

// gateBin puts fake gh, git and agent-loop binaries first on PATH. Each
// logs its arguments to calls; the fake agent-loop also copies the clone's
// profile at the time it runs, and the fake git's ls-files succeeds only
// when tracked is true.
type gateBin struct {
	dir, calls, init string
}

func fakeGateBin(t *testing.T, tracked bool) *gateBin {
	t.Helper()
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh is not installed")
	}
	dir := t.TempDir()
	g := &gateBin{dir: dir, calls: filepath.Join(dir, "calls"), init: filepath.Join(dir, "init-saw")}
	track := "1"
	if tracked {
		track = "0"
	}
	scripts := map[string]string{
		"gh":         "echo \"gh $*\" >> " + g.calls + "\n[ \"$1 $2\" = \"repo clone\" ] && mkdir -p \"$4/.git\"\nexit 0\n",
		"git":        "echo \"git $*\" >> " + g.calls + "\n[ \"$1\" = ls-files ] && exit " + track + "\nexit 0\n",
		"agent-loop": "echo \"agent-loop $*\" >> " + g.calls + "\nfor a; do [ \"$prev\" = --repo-dir ] && cat \"$a/.agent-loop.toml\" > " + g.init + "; prev=$a; done\nexit 0\n",
	}
	for n, s := range scripts {
		if err := os.WriteFile(filepath.Join(dir, n), []byte("#!/bin/sh\n"+s), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return g
}

func (g *gateBin) log(t *testing.T) string {
	t.Helper()
	b, _ := os.ReadFile(g.calls)
	return string(b)
}

const perProjectRefs = `[tracker]
repo = "o/agent-loop-sandbox"
[code_host]
repo = "o/agent-loop-sandbox"
[identities]
coder    = "secret://github-app/agent-loop-sandbox/coder"
reviewer = "secret://github-app/agent-loop-sandbox/reviewer"
loop     = "secret://github-app/agent-loop-sandbox/loop"
owners   = [{ login = "o", id = 1 }]
[stages.implement]
command  = ["agent-loop-claude", "implement"]
contract = "1.0"
[stages.review]
command  = ["agent-loop-claude", "review"]
contract = "1.0"
[stages.address]
command  = ["agent-loop-claude", "address"]
contract = "1.0"
`

func shared(s string) bool {
	return strings.Contains(s, `coder    = "secret://github-app/coder"`) && !strings.Contains(s, "agent-loop-sandbox/")
}

// Review R2: a fresh clone has no profile; init must see the shared refs.
func TestI309_SetupWritesTheSharedRefsIntoAFreshClone(t *testing.T) {
	accounts(t, "me", "me")
	g := fakeGateBin(t, false)
	work := t.TempDir()
	if err := initRepo(context.Background(), os.Stderr, os.Stderr, work, "agent-loop", "/gate/deployment.toml", "o/agent-loop-sandbox"); err != nil {
		t.Fatal(err)
	}
	saw, _ := os.ReadFile(g.init)
	if !shared(string(saw)) || !strings.Contains(string(saw), `login = "me", id = 1`) || !strings.Contains(string(saw), `repo = "o/agent-loop-sandbox"`) {
		t.Errorf("init saw:\n%s", saw)
	}
	log := g.log(t)
	if !strings.Contains(log, "gh repo clone o/agent-loop-sandbox") || strings.Contains(log, "git pull") || !strings.Contains(log, "agent-loop init --yes --repo-dir") {
		t.Errorf("calls:\n%s", log)
	}
}

// An existing clone with per-project refs is healed before init, and an
// untracked profile is not restored with git checkout (review R5).
func TestI309_SetupHealsAnExistingCloneWithPerProjectRefs(t *testing.T) {
	accounts(t, "me", "me")
	g := fakeGateBin(t, false)
	work := t.TempDir()
	dir := cloneDir(work, "o/agent-loop-sandbox")
	if err := os.MkdirAll(filepath.Join(dir, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".agent-loop.toml"), []byte(perProjectRefs), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := initRepo(context.Background(), os.Stderr, os.Stderr, work, "agent-loop", "/gate/deployment.toml", "o/agent-loop-sandbox"); err != nil {
		t.Fatal(err)
	}
	saw, _ := os.ReadFile(g.init)
	if !shared(string(saw)) || !strings.Contains(string(saw), `id = 1 }`) {
		t.Errorf("init saw:\n%s", saw)
	}
	log := g.log(t)
	if strings.Contains(log, "git checkout") || !strings.Contains(log, "git pull --ff-only") || strings.Contains(log, "gh repo clone") {
		t.Errorf("calls:\n%s", log)
	}
}

func TestI309_SetupRestoresATrackedProfileBeforeThePull(t *testing.T) {
	accounts(t, "me", "me")
	g := fakeGateBin(t, true)
	work := t.TempDir()
	dir := cloneDir(work, "o/agent-loop-e2e-project")
	if err := os.MkdirAll(filepath.Join(dir, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".agent-loop.toml"), []byte(perProjectRefs), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := initRepo(context.Background(), os.Stderr, os.Stderr, work, "agent-loop", "/gate/deployment.toml", "o/agent-loop-e2e-project"); err != nil {
		t.Fatal(err)
	}
	log := g.log(t)
	if i, j := strings.Index(log, "git checkout -- .agent-loop.toml"), strings.Index(log, "git pull"); i < 0 || j < i {
		t.Errorf("calls:\n%s", log)
	}
}

// Review R1 and R3 for the gate's wiring: tier 0's init --check heals the
// clone's profile, then runs init --check with a config that registers the
// project under that profile.
func TestI309_PreflightInitCheckHealsTheProfileAndRegistersTheProject(t *testing.T) {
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
	// The fake binary prints the check config it was given.
	script := "#!/bin/sh\necho \"agent-loop $*\" >> " + g.calls + "\nwhile [ $# -gt 0 ]; do [ \"$1\" = --config ] && cat \"$2\" > " + g.init + "; shift; done\n"
	bin := filepath.Join(g.dir, "agent-loop")
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	r := &releasegate.Runner{Dir: filepath.Join(t.TempDir(), "w"), Base: base,
		Secrets: releasegate.SecretsSource{Backend: "envfile", Path: filepath.Join(work, "s.env")}}
	var out bytes.Buffer
	var found bool
	for _, c := range preflightChecks(context.Background(), runOptions{cfg: cfg}, r, nil, nil, nil, bin, work, &out, &out) {
		if c.Name != "agent-loop init --check on o/agent-loop-sandbox" {
			continue
		}
		found = true
		if err := c.Do(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if !found {
		t.Fatal("no init --check check")
	}
	got, _ := os.ReadFile(base)
	if !shared(string(got)) {
		t.Errorf("profile not healed:\n%s", got)
	}
	depText, _ := os.ReadFile(g.init)
	if !strings.Contains(string(depText), `[projects."agent-loop-sandbox"]`) || !strings.Contains(string(depText), "profile = "+`"`+base+`"`) {
		t.Errorf("check config:\n%s", depText)
	}
	if !strings.Contains(g.log(t), "init --check --repo-dir "+dir) {
		t.Errorf("calls:\n%s", g.log(t))
	}
}

// Issue #371: a failed command of the reset puts its scrubbed output tail in
// the error, so the report says why.
func TestI371_FailedInitCarriesItsOutputScrubbed(t *testing.T) {
	accounts(t, "me", "me")
	g := fakeGateBin(t, false)
	body := "#!/bin/sh\necho \"init: cannot reach GitHub\"\necho \"token ghp_abcdefghijklmnopqrstuvwxyz0123456789\" >&2\nexit 1\n"
	if err := os.WriteFile(filepath.Join(g.dir, "agent-loop"), []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	err := initRepo(context.Background(), io.Discard, io.Discard, t.TempDir(), "agent-loop", "/gate/deployment.toml", "o/agent-loop-sandbox")
	if err == nil || !strings.Contains(err.Error(), "init: cannot reach GitHub") {
		t.Fatalf("err %v: init's output is missing", err)
	}
	if strings.Contains(err.Error(), "ghp_abc") {
		t.Fatalf("the token was not redacted: %v", err)
	}
}

func TestI371_FailedCloneCarriesItsOutputAndTheTailIsCut(t *testing.T) {
	accounts(t, "me", "me")
	g := fakeGateBin(t, false)
	body := "#!/bin/sh\ni=1\nwhile [ $i -le 100 ]; do echo \"line $i\"; i=$((i+1)); done\necho \"fatal: clone failed\" >&2\nexit 1\n" // the reason is on stderr, written last
	if err := os.WriteFile(filepath.Join(g.dir, "gh"), []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	err := initRepo(context.Background(), io.Discard, io.Discard, t.TempDir(), "agent-loop", "/gate/deployment.toml", "o/agent-loop-sandbox")
	if err == nil || !strings.Contains(err.Error(), "fatal: clone failed") || strings.Contains(err.Error(), "line 1\n") || !strings.Contains(err.Error(), "line 100") {
		t.Fatalf("err %v", err)
	}
}

// Issue #371 R1: the cut lands inside a key whose BEGIN line is outside the
// 40-line window; no part of the key reaches the error.
func TestI371_TailCutInsideAKeyLeaksNothing(t *testing.T) {
	accounts(t, "me", "me")
	g := fakeGateBin(t, false)
	// Everything goes to stdout: stdout and stderr are separate pipes, so a
	// stderr line can land inside the key block, where redaction (rightly)
	// removes it.
	body := "#!/bin/sh\necho '-----BEGIN RSA PRIVATE KEY-----'\ni=1\nwhile [ $i -le 60 ]; do echo \"KEYBODY$i\"; i=$((i+1)); done\necho '-----END RSA PRIVATE KEY-----'\necho 'fatal: clone failed'\nexit 1\n"
	if err := os.WriteFile(filepath.Join(g.dir, "gh"), []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	err := initRepo(context.Background(), io.Discard, io.Discard, t.TempDir(), "agent-loop", "/gate/deployment.toml", "o/agent-loop-sandbox")
	if err == nil || !strings.Contains(err.Error(), "fatal: clone failed") {
		t.Fatalf("err %v", err)
	}
	if strings.Contains(err.Error(), "KEYBODY") || strings.Contains(err.Error(), "PRIVATE KEY") {
		t.Fatalf("key leaked: %v", err)
	}
}

// Issue #371 D2: the output in the error is at most 4000 bytes.
func TestI371_TailIsCappedAt4000Bytes(t *testing.T) {
	accounts(t, "me", "me")
	g := fakeGateBin(t, false)
	long := strings.Repeat("x", 200)
	body := "#!/bin/sh\ni=1\nwhile [ $i -le 30 ]; do echo \"" + long + "$i\"; i=$((i+1)); done\necho 'fatal: the end'\nexit 1\n" // one stream, so the last line is last
	if err := os.WriteFile(filepath.Join(g.dir, "gh"), []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	err := initRepo(context.Background(), io.Discard, io.Discard, t.TempDir(), "agent-loop", "/gate/deployment.toml", "o/agent-loop-sandbox")
	if err == nil || !strings.Contains(err.Error(), "fatal: the end") {
		t.Fatalf("err %v", err)
	}
	_, tail, _ := strings.Cut(err.Error(), "\n")
	if len(tail) > 4000 || len(tail) < 3000 {
		t.Fatalf("tail is %d bytes, want 3000..4000", len(tail))
	}
}

// Issue #371 R3: output of a failed git checkout and git pull reaches the error.
func TestI371_FailedCheckoutAndPullCarryTheirOutput(t *testing.T) {
	for _, sub := range []string{"checkout", "pull"} {
		t.Run(sub, func(t *testing.T) {
			accounts(t, "me", "me")
			g := fakeGateBin(t, true)
			body := "#!/bin/sh\n[ \"$1\" = ls-files ] && exit 0\n[ \"$1\" = " + sub + " ] && { echo \"git said: " + sub + " broke\" >&2; exit 1; }\nexit 0\n"
			if err := os.WriteFile(filepath.Join(g.dir, "git"), []byte(body), 0o755); err != nil {
				t.Fatal(err)
			}
			work := t.TempDir()
			if err := os.MkdirAll(filepath.Join(cloneDir(work, "o/agent-loop-sandbox"), ".git"), 0o755); err != nil {
				t.Fatal(err)
			}
			err := initRepo(context.Background(), io.Discard, io.Discard, work, "agent-loop", "/gate/deployment.toml", "o/agent-loop-sandbox")
			if err == nil || !strings.Contains(err.Error(), "git said: "+sub+" broke") {
				t.Fatalf("err %v", err)
			}
		})
	}
}

// Issue #316 (review R6 of #315): a relative --work-dir is made absolute, so
// tier 0 runs init --check on an absolute clone path and the check config
// registers the clone's absolute profile.
func TestI316_RelativeWorkDirIsMadeAbsolute(t *testing.T) {
	cwd := t.TempDir()
	t.Chdir(cwd)
	got, err := defaultWorkDir("w")
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(cwd, "w"); got != want {
		t.Fatalf("defaultWorkDir(%q) = %q, want %q", "w", got, want)
	}
	if def, err := defaultWorkDir(""); err != nil || !filepath.IsAbs(def) {
		t.Fatalf("defaultWorkDir(\"\") = %q, %v", def, err)
	}

	g := fakeGateBin(t, false)
	cfg := releasegate.Config{Owner: "o", Sandbox: "agent-loop-sandbox", E2E: "agent-loop-e2e-project", API: "https://api.github.com"}
	dir := cloneDir(got, "o/agent-loop-sandbox")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	base := filepath.Join(dir, ".agent-loop.toml")
	if err := os.WriteFile(base, []byte(perProjectRefs), 0o600); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\necho \"agent-loop $*\" >> " + g.calls + "\nwhile [ $# -gt 0 ]; do [ \"$1\" = --config ] && cat \"$2\" > " + g.init + "; shift; done\n"
	bin := filepath.Join(g.dir, "agent-loop")
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	r := &releasegate.Runner{Dir: filepath.Join(t.TempDir(), "w"), Base: base,
		Secrets: releasegate.SecretsSource{Backend: "envfile", Path: filepath.Join(cwd, "s.env")}}
	check := preflightCheck(t, preflightChecks(context.Background(), runOptions{cfg: cfg}, r, nil, nil, nil, bin, got, io.Discard, io.Discard), "agent-loop init --check on o/agent-loop-sandbox")
	if err := check.Do(context.Background()); err != nil {
		t.Fatal(err)
	}
	depText, _ := os.ReadFile(g.init)
	if !strings.Contains(string(depText), "profile = "+`"`+base+`"`) {
		t.Errorf("check config does not register the absolute profile %s:\n%s", base, depText)
	}
	if !strings.Contains(g.log(t), "init --check --repo-dir "+dir) {
		t.Errorf("calls:\n%s", g.log(t))
	}
}

// Issue #316 (review R7 of #315): tier 0's init --check on a clone with no
// profile says to run release-gate setup.
func TestI316_PreflightInitCheckWithoutAProfileHintsAtSetup(t *testing.T) {
	work := t.TempDir()
	cfg := releasegate.Config{Owner: "o", Sandbox: "agent-loop-sandbox", E2E: "agent-loop-e2e-project", API: "https://api.github.com"}
	r := &releasegate.Runner{Dir: filepath.Join(t.TempDir(), "w")}
	check := preflightCheck(t, preflightChecks(context.Background(), runOptions{cfg: cfg}, r, nil, nil, nil, "agent-loop", work, io.Discard, io.Discard), "agent-loop init --check on o/agent-loop-sandbox")
	err := check.Do(context.Background())
	if err == nil || !strings.Contains(err.Error(), "run release-gate setup") || !strings.Contains(err.Error(), ".agent-loop.toml") {
		t.Fatalf("err = %v, want the setup hint", err)
	}
}

func preflightCheck(t *testing.T, cs []releasegate.Check, name string) releasegate.Check {
	t.Helper()
	for _, c := range cs {
		if c.Name == name {
			return c
		}
	}
	t.Fatalf("no check %q", name)
	return releasegate.Check{}
}
