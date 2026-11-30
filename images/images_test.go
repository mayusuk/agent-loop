// Package images holds the tests for the container images agent-loop
// publishes (TECHNICAL-SPEC T10). The images themselves are Dockerfiles
// under images/.
package images

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

const (
	dockerfile = "base/Dockerfile"
	workflow   = "../.github/workflows/base-image.yml"
	baseImage  = "ghcr.io/mayusuk/agent-loop-base"
)

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// instruction is one Dockerfile instruction, with continuation lines joined.
type instruction struct{ op, args string }

func parseDockerfile(src string) []instruction {
	var out []instruction
	var cur strings.Builder
	flush := func() {
		line := strings.TrimSpace(cur.String())
		cur.Reset()
		if line == "" {
			return
		}
		op, args, _ := strings.Cut(line, " ")
		out = append(out, instruction{strings.ToUpper(op), strings.TrimSpace(args)})
	}
	for _, l := range strings.Split(src, "\n") {
		t := strings.TrimSpace(l)
		if strings.HasPrefix(t, "#") {
			continue
		}
		if s, ok := strings.CutSuffix(t, "\\"); ok {
			cur.WriteString(s + " ")
			continue
		}
		cur.WriteString(t)
		flush()
	}
	flush()
	return out
}

// finalStage returns the instructions after the last FROM.
func finalStage(ins []instruction) []instruction {
	last := -1
	for i, in := range ins {
		if in.op == "FROM" {
			last = i
		}
	}
	return ins[last+1:]
}

// rootUser matches a USER value that means root.
var rootUser = regexp.MustCompile(`^(root|0)(:.*)?$`)

// lastUser returns the final stage's last USER, or "" if it sets none.
func lastUser(ins []instruction) string {
	u := ""
	for _, in := range finalStage(ins) {
		if in.op == "USER" {
			u = in.args
		}
	}
	return u
}

// TestT10_BaseImageRunsAsNonRoot: the base image's final stage ends as a
// non-root user (work plan #163 D4).
func TestT10_BaseImageRunsAsNonRoot(t *testing.T) {
	ins := parseDockerfile(read(t, dockerfile))
	u := lastUser(ins)
	if u == "" || rootUser.MatchString(u) {
		t.Fatalf("final USER is %q, want a non-root user", u)
	}
	if u != "agent" {
		t.Errorf("final USER is %q, want agent (D4)", u)
	}
	if !slices.ContainsFunc(finalStage(ins), func(in instruction) bool {
		return in.op == "RUN" && strings.Contains(in.args, "useradd --uid 10001")
	}) {
		t.Error("the final stage doesn't create the agent user with uid 10001")
	}
}

func TestT10_LastUserFindsRoot(t *testing.T) {
	cases := map[string]bool{ // Dockerfile → non-root
		"FROM a\nUSER agent\n":                       true,
		"FROM a\nUSER agent\nUSER root\n":            false,
		"FROM a\nUSER 0:0\n":                         false,
		"FROM a\n":                                   false,
		"FROM a AS b\nUSER agent\nFROM c\n":          false,
		"FROM a AS b\nUSER root\nFROM c\nUSER agent": true,
	}
	for src, want := range cases {
		u := lastUser(parseDockerfile(src))
		if got := u != "" && !rootUser.MatchString(u); got != want {
			t.Errorf("%q: non-root = %v, want %v", src, got, want)
		}
	}
}

// credentialName matches names that hold credentials.
var credentialName = regexp.MustCompile(`(?i)(token|secret|passw|api_?key|private_?key|credential|auth)`)

// credentialProblems returns the instructions that would put a credential
// in the image: an ENV or ARG named like one, a copied credential file, or
// a login.
func credentialProblems(ins []instruction) []string {
	var bad []string
	for _, in := range ins {
		switch in.op {
		case "ENV", "ARG":
			for _, f := range strings.Fields(in.args) {
				name, _, _ := strings.Cut(f, "=")
				if credentialName.MatchString(name) {
					bad = append(bad, in.op+" "+in.args)
				}
			}
		case "COPY", "ADD":
			if regexp.MustCompile(`(?i)(\.env\b|secrets?|\.netrc|\.npmrc|\.git-credentials|\.ssh|\.claude|credentials|id_rsa|id_ed25519|\.pem\b|\.key\b)`).MatchString(in.args) {
				bad = append(bad, in.op+" "+in.args)
			}
		case "RUN":
			if regexp.MustCompile(`(?i)(docker login|npm login|gh auth|claude (setup-token|login)|git config .*credential|--mount=type=secret)`).MatchString(in.args) {
				bad = append(bad, in.op+" "+in.args)
			}
		}
	}
	return bad
}

// TestT10_BaseImageHoldsNoCredentials: no instruction of the base image
// puts a credential in it. Credentials reach a run only as TECHNICAL-SPEC
// §7.3 says.
func TestT10_BaseImageHoldsNoCredentials(t *testing.T) {
	if bad := credentialProblems(parseDockerfile(read(t, dockerfile))); len(bad) > 0 {
		t.Fatalf("instructions that would put a credential in the image: %q", bad)
	}
}

func TestT10_CredentialProblemsFindsCredentials(t *testing.T) {
	bad := []string{
		"ENV ANTHROPIC_API_KEY=x",
		"ENV GITHUB_TOKEN=x",
		"ARG NPM_TOKEN",
		"ENV A=1 CLAUDE_CODE_OAUTH_TOKEN=x",
		"COPY .env /home/agent/.env",
		"COPY creds/.git-credentials /home/agent/",
		"ADD id_ed25519 /home/agent/.ssh/",
		"COPY .claude /home/agent/.claude",
		"RUN echo x | docker login ghcr.io",
		"RUN gh auth login --with-token",
	}
	for _, src := range bad {
		if got := credentialProblems(parseDockerfile(src)); len(got) != 1 {
			t.Errorf("%q: not reported", src)
		}
	}
	ok := []string{
		"ENV DISABLE_AUTOUPDATER=1",
		"ARG CLAUDE_CODE_VERSION=2.1.332",
		"COPY --from=handlers /go/bin/agent-loop-claude /usr/local/bin/agent-loop-claude",
		"RUN apt-get install -y git",
	}
	for _, src := range ok {
		if got := credentialProblems(parseDockerfile(src)); len(got) != 0 {
			t.Errorf("%q: reported as %q", src, got)
		}
	}
}

// TestT10_BaseImageContents: the image carries git, Node, Claude Code at a
// pinned version and agent-loop-claude (TECHNICAL-SPEC T10; D1, D3).
func TestT10_BaseImageContents(t *testing.T) {
	src := read(t, dockerfile)
	for _, want := range []string{
		"FROM node:22-bookworm-slim",
		"ca-certificates git ripgrep",
		`"@anthropic-ai/claude-code@${CLAUDE_CODE_VERSION}"`,
		"github.com/mayusuk/agent-loop/handlers/cmd/agent-loop-claude@${AGENT_LOOP_VERSION}",
		"/usr/local/bin/agent-loop-claude",
		"ENV DISABLE_AUTOUPDATER=1",
		"WORKDIR /workspace",
	} {
		if !strings.Contains(src, want) {
			t.Errorf("Dockerfile has no %q", want)
		}
	}
	if !regexp.MustCompile(`(?m)^ARG CLAUDE_CODE_VERSION=\d+\.\d+\.\d+$`).MatchString(src) {
		t.Error("Claude Code is not pinned to an exact version")
	}
}

// pinnedUse matches a uses: line pinned to a full commit SHA, with the
// version it stands for in a trailing comment (as cmd/agent-loop's
// release_test.go checks release.yml).
var pinnedUse = regexp.MustCompile(`^\s*-?\s*uses:\s*[\w.-]+/[\w./-]+@[0-9a-f]{40}\s+#\s*v\d+\.\d+\.\d+\s*$`)

func unpinnedUses(wf string) []string {
	var bad []string
	for _, l := range strings.Split(wf, "\n") {
		t := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(l), "-"))
		if strings.HasPrefix(t, "uses:") && !pinnedUse.MatchString(l) {
			bad = append(bad, strings.TrimSpace(l))
		}
	}
	return bad
}

type workflowFile struct {
	On struct {
		Push struct {
			Tags     []string `yaml:"tags"`
			Branches []string `yaml:"branches"`
		} `yaml:"push"`
	} `yaml:"on"`
	Permissions map[string]string `yaml:"permissions"`
	Jobs        map[string]struct {
		Steps []struct {
			Uses string            `yaml:"uses"`
			With map[string]string `yaml:"with"`
		} `yaml:"steps"`
	} `yaml:"jobs"`
}

// TestT10_WorkflowPublishesOnTagsWithPinnedActions: the base-image
// workflow runs only on v* tags, pins every action to a commit SHA, builds
// both platforms and pushes the versioned base image (v0.2 plan D9; D2, D6).
func TestT10_WorkflowPublishesOnTagsWithPinnedActions(t *testing.T) {
	src := read(t, workflow)
	if n := strings.Count(src, "uses:"); n < 5 {
		t.Fatalf("base-image.yml has %d uses: steps, want at least 5", n)
	}
	if bad := unpinnedUses(src); len(bad) > 0 {
		t.Fatalf("actions not pinned to a commit SHA with a version comment: %q", bad)
	}
	var wf workflowFile
	if err := yaml.Unmarshal([]byte(src), &wf); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(wf.On.Push.Tags, []string{"v*"}) || len(wf.On.Push.Branches) != 0 {
		t.Errorf("push trigger: tags %q branches %q, want tags [v*] only", wf.On.Push.Tags, wf.On.Push.Branches)
	}
	var top map[string]any
	if err := yaml.Unmarshal([]byte(src), &top); err != nil {
		t.Fatal(err)
	}
	if on, _ := top["on"].(map[string]any); len(on) != 1 {
		t.Errorf("workflow triggers %v, want push only", on)
	}
	if want := map[string]string{"contents": "read", "packages": "write"}; len(wf.Permissions) != 2 ||
		wf.Permissions["contents"] != want["contents"] || wf.Permissions["packages"] != want["packages"] {
		t.Errorf("permissions %v, want %v", wf.Permissions, want)
	}
	if strings.Contains(src, "HOMEBREW_TAP_GITHUB_TOKEN") {
		t.Error("the base-image workflow must not see the Homebrew tap token (D6)")
	}
	var push map[string]string
	for _, j := range wf.Jobs {
		for _, s := range j.Steps {
			if strings.HasPrefix(s.Uses, "docker/build-push-action@") {
				push = s.With
			}
		}
	}
	if push == nil {
		t.Fatal("no docker/build-push-action step")
	}
	for k, want := range map[string]string{
		"context":    "images/base",
		"platforms":  "linux/amd64,linux/arm64",
		"build-args": "AGENT_LOOP_VERSION=${{ github.ref_name }}",
		"tags":       baseImage + ":${{ steps.version.outputs.version }}",
		"push":       "true",
	} {
		if push[k] != want {
			t.Errorf("build-push %s = %q, want %q", k, push[k], want)
		}
	}
	if !strings.Contains(src, `echo "version=${GITHUB_REF_NAME#v}"`) {
		t.Error("the image tag is not the tag without its leading v (D2)")
	}
}

func TestT10_UnpinnedUsesRejectsTagsAndShortSHAs(t *testing.T) {
	cases := map[string]bool{
		"      - uses: docker/build-push-action@v7":                                                false,
		"      - uses: docker/login-action@8aa5831":                                                false,
		"      - uses: docker/login-action@8aa5831fb8d48d8f76594c7ddde61ae58019f550":               false,
		"      - uses: docker/login-action@8aa5831fb8d48d8f76594c7ddde61ae58019f550 # v4.8.0":      true,
		"        uses: docker/build-push-action@c3c9e263c25d99ce0380d002d59b67737d91b0dc # v7.4.0": true,
	}
	for line, ok := range cases {
		if got := len(unpinnedUses(line)) == 0; got != ok {
			t.Errorf("%q: pinned = %v, want %v", line, got, ok)
		}
	}
}

// TestT10_LiveBaseImageBuilds builds images/base with the local Docker and
// checks the image: a non-root user and the tools it promises. It needs
// AGENT_LOOP_LIVE=1, Docker and network access (risk "Docker in CI").
func TestT10_LiveBaseImageBuilds(t *testing.T) {
	if os.Getenv("AGENT_LOOP_LIVE") != "1" {
		t.Skip("set AGENT_LOOP_LIVE=1 to build the base image with Docker")
	}
	docker, err := exec.LookPath("docker")
	if err != nil {
		t.Fatal("AGENT_LOOP_LIVE=1 but docker is not on PATH")
	}
	tag := "agent-loop-base:live-test"
	run := func(args ...string) string {
		t.Helper()
		out, err := exec.Command(docker, args...).CombinedOutput()
		if err != nil {
			t.Fatalf("docker %s: %v\n%s", strings.Join(args, " "), err, out)
		}
		return strings.TrimSpace(string(out))
	}
	ctx, err := filepath.Abs("base")
	if err != nil {
		t.Fatal(err)
	}
	run("build", "-t", tag, ctx)
	t.Cleanup(func() { _ = exec.Command(docker, "rmi", "-f", tag).Run() })
	if uid := run("run", "--rm", tag, "id", "-u"); uid != "10001" {
		t.Errorf("uid %s, want 10001", uid)
	}
	for _, c := range [][]string{{"git", "--version"}, {"node", "--version"}, {"claude", "--version"}, {"agent-loop-claude", "version"}} {
		run(append([]string{"run", "--rm", tag}, c...)...)
	}
	if env := run("run", "--rm", tag, "env"); credentialName.MatchString(env) {
		t.Errorf("the image's environment names a credential:\n%s", env)
	}
}
