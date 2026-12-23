// Package images holds the tests for the container images agent-loop
// publishes (TECHNICAL-SPEC T10). The images themselves are Dockerfiles
// under images/.
package images

import (
	"fmt"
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
	checkFlow  = "../.github/workflows/base-image-check.yml"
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
		"ARG CLAUDE_CODE_VERSION=2.1.326",
		"ARG GH_VERSION=2.106.0",
		"COPY --from=handlers /out/agent-loop-claude /usr/local/bin/agent-loop-claude",
		"RUN apt-get install -y git",
	}
	for _, src := range ok {
		if got := credentialProblems(parseDockerfile(src)); len(got) != 0 {
			t.Errorf("%q: reported as %q", src, got)
		}
	}
}

// TestT10_BaseImageContents: the image carries git, the GitHub CLI, Node,
// Claude Code at a pinned version and agent-loop-claude built from the
// checked-out tree (TECHNICAL-SPEC T10; D1, D3).
func TestT10_BaseImageContents(t *testing.T) {
	src := read(t, dockerfile)
	for _, want := range []string{
		"ca-certificates curl git ripgrep",
		`"@anthropic-ai/claude-code@${CLAUDE_CODE_VERSION}"`,
		"COPY contract ./contract",
		"COPY handlers ./handlers",
		"./handlers/cmd/agent-loop-claude",
		"/usr/local/bin/agent-loop-claude",
		`LABEL org.opencontainers.image.source="https://github.com/mayusuk/agent-loop"`,
		"ENV DISABLE_AUTOUPDATER=1",
		"WORKDIR /workspace",
	} {
		if !strings.Contains(src, want) {
			t.Errorf("Dockerfile has no %q", want)
		}
	}
	for _, re := range []string{
		`(?m)^ARG CLAUDE_CODE_VERSION=\d+\.\d+\.\d+$`,
		`(?m)^ARG GH_VERSION=\d+\.\d+\.\d+$`,
	} {
		if !regexp.MustCompile(re).MatchString(src) {
			t.Errorf("Dockerfile has no exact pin %s", re)
		}
	}
	// The handler is built from the tree, never fetched from the module
	// proxy at a moving ref (D1).
	if strings.Contains(src, "go install") || strings.Contains(src, "@main") {
		t.Error("agent-loop-claude must be built from the build context, not fetched with go install")
	}
	// The Go build cross-compiles instead of running under emulation (D3).
	if !strings.Contains(src, "FROM --platform=$BUILDPLATFORM golang@sha256:") {
		t.Error("the handler builder does not run on the build platform")
	}
}

// ghRelease is the cli/cli release tarball of the pinned GH_VERSION for the
// image's architecture (issue #451 D1).
const ghRelease = "https://github.com/cli/cli/releases/download/v${GH_VERSION}/gh_${GH_VERSION}_linux_${arch}.tar.gz"

// ghInstallProblems returns why the Dockerfile's gh install can't be rebuilt
// later at the pinned version: gh must come from the versioned release
// tarball, checked against a SHA-256 pinned per architecture, never from
// GitHub's apt repository, which keeps only the latest release (#451 D1).
func ghInstallProblems(src string) []string {
	var bad []string
	ins := parseDockerfile(src)
	args := map[string]string{}
	var run []string
	for _, in := range finalStage(ins) {
		switch in.op {
		case "ARG":
			name, val, _ := strings.Cut(in.args, "=")
			args[name] = val
		case "RUN":
			run = append(run, in.args)
		}
	}
	runs := strings.Join(run, "\n")
	if regexp.MustCompile(`apt-get install[^&;|]*\bgh(=|\b)`).MatchString(runs) || strings.Contains(src, "cli.github.com/packages") {
		bad = append(bad, "gh is installed from GitHub's apt repository, which keeps only the latest version")
	}
	if !regexp.MustCompile(`^\d+\.\d+\.\d+$`).MatchString(args["GH_VERSION"]) {
		bad = append(bad, "no exact ARG GH_VERSION in the final stage")
	}
	if !strings.Contains(runs, ghRelease) {
		bad = append(bad, "gh is not downloaded from "+ghRelease)
	}
	sha := regexp.MustCompile(`^[0-9a-f]{64}$`)
	for _, a := range []string{"amd64", "arm64"} {
		name := "GH_SHA256_" + strings.ToUpper(a)
		if !sha.MatchString(args[name]) {
			bad = append(bad, "no pinned ARG "+name)
		}
		if !strings.Contains(runs, a+") sum=\"$"+name+"\"") {
			bad = append(bad, "the "+a+" build doesn't check against "+name)
		}
	}
	if !strings.Contains(runs, `echo "${sum}  /tmp/gh.tar.gz" | sha256sum -c -`) {
		bad = append(bad, "the tarball is not checked with sha256sum -c")
	}
	return bad
}

// TestIssue451_GhInstalledFromAVersionedReleaseWithChecksum: the base image
// installs gh from the pinned version's release tarball, checked against a
// pinned SHA-256 per architecture, so the image builds at any later time
// from the tagged commit (TECHNICAL-SPEC T10, v0.2 plan D9; #451 D1).
func TestIssue451_GhInstalledFromAVersionedReleaseWithChecksum(t *testing.T) {
	if bad := ghInstallProblems(read(t, dockerfile)); len(bad) > 0 {
		t.Fatalf("gh install: %q", bad)
	}
}

func TestIssue451_GhInstallProblemsFindsTheAptPin(t *testing.T) {
	sha := strings.Repeat("a", 64)
	good := "FROM node@sha256:" + sha + "\n" +
		"ARG GH_VERSION=2.106.0\nARG GH_SHA256_AMD64=" + sha + "\nARG GH_SHA256_ARM64=" + sha + "\n" +
		"RUN arch=\"$(dpkg --print-architecture)\" \\\n" +
		" && case \"$arch\" in amd64) sum=\"$GH_SHA256_AMD64\" ;; arm64) sum=\"$GH_SHA256_ARM64\" ;; *) exit 1 ;; esac \\\n" +
		" && curl -fsSL -o /tmp/gh.tar.gz \"" + ghRelease + "\" \\\n" +
		" && echo \"${sum}  /tmp/gh.tar.gz\" | sha256sum -c -\n"
	if bad := ghInstallProblems(good); len(bad) != 0 {
		t.Fatalf("the tarball install reported: %q", bad)
	}
	for name, src := range map[string]string{
		"apt pin":                 "FROM n\nARG GH_VERSION=2.106.0\nRUN echo \"deb https://cli.github.com/packages stable main\" > x && apt-get install -y --no-install-recommends \"gh=${GH_VERSION}\"\n",
		"apt, no pin":             strings.Replace(good, "&& echo", "&& apt-get install -y gh && echo", 1),
		"no checksum":             strings.Replace(good, " | sha256sum -c -", "", 1),
		"short checksum":          strings.Replace(good, "ARG GH_SHA256_ARM64="+sha, "ARG GH_SHA256_ARM64=abc", 1),
		"one arch":                strings.Replace(good, `arm64) sum="$GH_SHA256_ARM64" ;; `, "", 1),
		"latest download":         strings.Replace(good, ghRelease, "https://github.com/cli/cli/releases/latest/download/gh_linux_${arch}.tar.gz", 1),
		"version not exact":       strings.Replace(good, "GH_VERSION=2.106.0", "GH_VERSION=2.106", 1),
		"ARG in an earlier stage": "ARG GH_SHA256_AMD64=" + sha + "\n" + strings.Replace(good, "ARG GH_SHA256_AMD64="+sha+"\n", "", 1),
	} {
		if bad := ghInstallProblems(src); len(bad) == 0 {
			t.Errorf("%s: not reported", name)
		}
	}
}

// npmCacheProblems returns why the Dockerfile's npm installs would warn on
// every build or leave npm's cache in the image: each must use a cache
// outside the image's home, removed in the same RUN, since npm cache clean
// works only with --force (#579).
func npmCacheProblems(ins []instruction) []string {
	var bad []string
	installs := 0
	for _, in := range finalStage(ins) {
		if in.op != "RUN" || !strings.Contains(in.args, "npm ") {
			continue
		}
		if strings.Contains(in.args, "--force") {
			bad = append(bad, "npm runs with --force: "+in.args)
		}
		_, after, ok := strings.Cut(in.args, "npm install ")
		if !ok {
			continue
		}
		installs++
		if !strings.Contains(after, "--cache /tmp/npm-cache") || !strings.Contains(after, "&& rm -rf /tmp/npm-cache") {
			bad = append(bad, "npm's cache stays in the layer: "+in.args)
		}
	}
	if installs == 0 {
		bad = append(bad, "no npm install in the final stage")
	}
	return bad
}

// TestIssue579_NpmCacheStaysOutOfTheImageWithoutForce: the Claude Code
// install leaves no npm cache in the image and doesn't log npm's --force
// warning.
func TestIssue579_NpmCacheStaysOutOfTheImageWithoutForce(t *testing.T) {
	if bad := npmCacheProblems(parseDockerfile(read(t, dockerfile))); len(bad) > 0 {
		t.Fatalf("npm install: %q", bad)
	}
}

func TestIssue579_NpmCacheProblemsFindsForceAndLeftovers(t *testing.T) {
	good := "FROM n\nRUN npm install -g --cache /tmp/npm-cache x \\\n && rm -rf /tmp/npm-cache\n"
	if bad := npmCacheProblems(parseDockerfile(good)); len(bad) != 0 {
		t.Fatalf("the good install reported: %q", bad)
	}
	for name, src := range map[string]string{
		"cache clean --force":    "FROM n\nRUN npm install -g x && npm cache clean --force\n",
		"force in its own RUN":   good + "RUN npm cache clean --force\n",
		"default cache":          "FROM n\nRUN npm install -g x\n",
		"cache not removed":      "FROM n\nRUN npm install -g --cache /tmp/npm-cache x\n",
		"removed in a later RUN": "FROM n\nRUN npm install -g --cache /tmp/npm-cache x\nRUN rm -rf /tmp/npm-cache\n",
		"no install":             "FROM n\n",
	} {
		if bad := npmCacheProblems(parseDockerfile(src)); len(bad) == 0 {
			t.Errorf("%s: not reported", name)
		}
	}
}

// baseLabelProblems returns why the final stage doesn't label the image with
// the version it is built as: ARG AGENT_LOOP_VERSION=dev, then LABEL
// dev.agent-loop.base with its value (#514). An ARG in an earlier stage, after
// the LABEL or without a default can give an empty label, and Docker keeps the
// last of several labels.
func baseLabelProblems(ins []instruction) []string {
	var bad []string
	arg, label := false, false
	for _, in := range finalStage(ins) {
		switch in.op {
		case "ARG":
			if name, _, _ := strings.Cut(in.args, "="); name != "AGENT_LOOP_VERSION" {
				continue
			}
			arg = true
			if in.args != "AGENT_LOOP_VERSION=dev" {
				bad = append(bad, "AGENT_LOOP_VERSION doesn't default to dev: ARG "+in.args)
			}
		case "LABEL":
			if in.args != "dev.agent-loop.base=$AGENT_LOOP_VERSION" {
				if strings.Contains(in.args, "dev.agent-loop.base") {
					bad = append(bad, "another version label: LABEL "+in.args)
				}
				continue
			}
			label = true
			if !arg {
				bad = append(bad, "no ARG AGENT_LOOP_VERSION before the label")
			}
		}
	}
	if !label {
		bad = append(bad, "no LABEL dev.agent-loop.base=$AGENT_LOOP_VERSION in the final stage")
	}
	return bad
}

// TestIssue514_BaseImageIsLabelledWithItsVersion: the image, and every image
// that extends it, carries dev.agent-loop.base=<version> (per-project
// container environments plan, D2 and T2).
func TestIssue514_BaseImageIsLabelledWithItsVersion(t *testing.T) {
	if bad := baseLabelProblems(parseDockerfile(read(t, dockerfile))); len(bad) > 0 {
		t.Fatalf("base label: %q", bad)
	}
}

func TestIssue514_BaseLabelProblemsFindsAMissingLabelOrArg(t *testing.T) {
	const arg, label = "ARG AGENT_LOOP_VERSION=dev\n", "LABEL dev.agent-loop.base=$AGENT_LOOP_VERSION\n"
	for src, want := range map[string]bool{ // Dockerfile → labelled
		"FROM a\n" + arg + label:                                              true,
		"FROM a\nARG AGENT_LOOP_VERSION\n" + label:                            false,
		"FROM a\nARG AGENT_LOOP_VERSION=\n" + label:                           false,
		"FROM a\n" + arg + label + "LABEL other=1\n":                          true,
		"FROM a\n" + arg + label + "LABEL x=1 \"dev.agent-loop.base\"=oops\n": false,
		"FROM a\n" + arg:                                     false,
		"FROM a\n" + label:                                   false,
		"FROM a\n" + label + arg:                             false,
		arg + "FROM a\n" + label:                             false,
		"FROM a\n" + arg + label + "FROM b\n":                false,
		"FROM a\n" + arg + "LABEL dev.agent-loop.base=1.0\n": false,
	} {
		if got := len(baseLabelProblems(parseDockerfile(src))) == 0; got != want {
			t.Errorf("%q: labelled = %v, want %v", src, got, want)
		}
	}
}

// fromDigestProblems returns the FROM instructions whose image isn't pinned
// by digest (D3).
func fromDigestProblems(ins []instruction) []string {
	var bad []string
	digest := regexp.MustCompile(`^[\w./-]+(:[\w.-]+)?@sha256:[0-9a-f]{64}$`)
	for _, in := range ins {
		if in.op != "FROM" {
			continue
		}
		var image string
		for _, f := range strings.Fields(in.args) {
			if !strings.HasPrefix(f, "--") {
				image = f
				break
			}
		}
		if !digest.MatchString(image) {
			bad = append(bad, in.op+" "+in.args)
		}
	}
	return bad
}

// TestT10_BaseImagesPinnedByDigest: every FROM names its image by digest,
// as the workflow's actions are pinned by commit SHA (D3).
func TestT10_BaseImagesPinnedByDigest(t *testing.T) {
	ins := parseDockerfile(read(t, dockerfile))
	if n := slices.IndexFunc(ins, func(in instruction) bool { return in.op == "FROM" }); n < 0 {
		t.Fatal("Dockerfile has no FROM")
	}
	if bad := fromDigestProblems(ins); len(bad) > 0 {
		t.Fatalf("FROM not pinned by digest: %q", bad)
	}
}

func TestT10_FromDigestProblemsFindsTags(t *testing.T) {
	sha := strings.Repeat("a", 64)
	cases := map[string]bool{ // Dockerfile → pinned
		"FROM node:22-bookworm-slim":                                    false,
		"FROM golang:1.25-bookworm AS handlers":                         false,
		"FROM node@sha256:abc":                                          false,
		"FROM node@sha256:" + sha:                                       true,
		"FROM node:22@sha256:" + sha:                                    true,
		"FROM --platform=$BUILDPLATFORM golang@sha256:" + sha + " AS b": true,
		"FROM --platform=$BUILDPLATFORM golang:1.25 AS b":               false,
		"FROM a@sha256:" + sha + " AS b\nFROM c:latest":                 false,
	}
	for src, want := range cases {
		if got := len(fromDigestProblems(parseDockerfile(src))) == 0; got != want {
			t.Errorf("%q: pinned = %v, want %v", src, got, want)
		}
	}
}

// TestT10_BuildContextIsLimited: the build context is the repository root,
// so its ignore file sends only what the handler build needs (D1).
func TestT10_BuildContextIsLimited(t *testing.T) {
	var lines []string
	for _, l := range strings.Split(read(t, dockerfile+".dockerignore"), "\n") {
		if l = strings.TrimSpace(l); l != "" && !strings.HasPrefix(l, "#") {
			lines = append(lines, l)
		}
	}
	for _, want := range []string{"*", "!go.mod", "!go.sum", "!contract/", "!handlers/"} {
		if !slices.Contains(lines, want) {
			t.Errorf("Dockerfile.dockerignore has no %q", want)
		}
	}
	if len(lines) == 0 || lines[0] != "*" {
		t.Error("Dockerfile.dockerignore must exclude everything before it allows the handler sources")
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
	On          map[string]any    `yaml:"on"`
	Permissions map[string]string `yaml:"permissions"`
	Jobs        map[string]struct {
		If          string            `yaml:"if"`
		Permissions map[string]string `yaml:"permissions"`
		Steps       []struct {
			Uses string            `yaml:"uses"`
			Env  map[string]string `yaml:"env"`
			With map[string]string `yaml:"with"`
		} `yaml:"steps"`
	} `yaml:"jobs"`
}

// TestT10_WorkflowPublishesAfterReleaseWithPinnedActions: the base-image
// workflow runs only when the release workflow completes, publishes only
// for a successful release of a v* tag, pins every action to a commit SHA,
// builds both platforms from the tagged tree and pushes the versioned,
// labelled base image (v0.2 plan D9; D1, D2, D6).
func TestT10_WorkflowPublishesAfterReleaseWithPinnedActions(t *testing.T) {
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
	if len(wf.On) != 1 {
		t.Errorf("workflow triggers %v, want workflow_run only", wf.On)
	}
	run, _ := wf.On["workflow_run"].(map[string]any)
	if fmt.Sprint(run["workflows"]) != "[release]" || fmt.Sprint(run["types"]) != "[completed]" {
		t.Errorf("workflow_run trigger %v, want workflows [release] types [completed]", run)
	}
	if want := map[string]string{"contents": "read", "packages": "write"}; len(wf.Permissions) != 2 ||
		wf.Permissions["contents"] != want["contents"] || wf.Permissions["packages"] != want["packages"] {
		t.Errorf("permissions %v, want %v", wf.Permissions, want)
	}
	if strings.Contains(src, "HOMEBREW_TAP_GITHUB_TOKEN") {
		t.Error("the base-image workflow must not see the Homebrew tap token (D6)")
	}
	if len(wf.Jobs) != 1 {
		t.Fatalf("jobs %d, want 1", len(wf.Jobs))
	}
	var push, checkout, version map[string]string
	for _, j := range wf.Jobs {
		for _, cond := range []string{
			"github.event.workflow_run.conclusion == 'success'",
			"github.event.workflow_run.event == 'push'",
			"startsWith(github.event.workflow_run.head_branch, 'v')",
		} {
			if !strings.Contains(j.If, cond) {
				t.Errorf("job if %q has no %q (D6)", j.If, cond)
			}
		}
		for _, s := range j.Steps {
			switch {
			case strings.HasPrefix(s.Uses, "docker/build-push-action@"):
				push = s.With
			case strings.HasPrefix(s.Uses, "actions/checkout@"):
				checkout = s.With
			case s.Env["TAG"] != "":
				version = s.Env
			}
		}
	}
	if checkout["ref"] != "${{ github.event.workflow_run.head_sha }}" {
		t.Errorf("checkout ref %q, want the released commit", checkout["ref"])
	}
	if version["TAG"] != "${{ github.event.workflow_run.head_branch }}" {
		t.Errorf("version step TAG %q, want the released tag", version["TAG"])
	}
	if !strings.Contains(src, `echo "version=${TAG#v}"`) {
		t.Error("the image tag is not the tag without its leading v (D2)")
	}
	if push == nil {
		t.Fatal("no docker/build-push-action step")
	}
	for k, want := range map[string]string{
		"context":   ".",
		"file":      "images/base/Dockerfile",
		"platforms": "linux/amd64,linux/arm64",
		"tags":      baseImage + ":${{ steps.version.outputs.version }}",
		"push":      "true",
		// The version label (#514).
		"build-args": "AGENT_LOOP_VERSION=${{ steps.version.outputs.version }}",
	} {
		if push[k] != want {
			t.Errorf("build-push %s = %q, want %q", k, push[k], want)
		}
	}
	for _, want := range []string{
		"org.opencontainers.image.source=https://github.com/mayusuk/agent-loop",
		"org.opencontainers.image.version=${{ steps.version.outputs.version }}",
	} {
		if !strings.Contains(push["labels"], want) {
			t.Errorf("build-push labels %q have no %q", push["labels"], want)
		}
	}
}

// TestIssue455_CheckWorkflowBuildsTheBaseImageWithoutPublishing: the check
// builds the image base-image.yml publishes, from scratch, on pull requests
// that touch images/base, every week and by hand. It can't push: it has read access
// only, no secret and no registry login.
func TestIssue455_CheckWorkflowBuildsTheBaseImageWithoutPublishing(t *testing.T) {
	src := read(t, checkFlow)
	if bad := unpinnedUses(src); len(bad) > 0 {
		t.Errorf("actions not pinned to a commit SHA with a version comment: %q", bad)
	}
	var wf workflowFile
	if err := yaml.Unmarshal([]byte(src), &wf); err != nil {
		t.Fatal(err)
	}
	if _, manual := wf.On["workflow_dispatch"]; len(wf.On) != 3 || !manual {
		t.Errorf("workflow triggers %v, want pull_request, schedule and workflow_dispatch only", wf.On)
	}
	pr, _ := wf.On["pull_request"].(map[string]any)
	if paths, _ := pr["paths"].([]any); !slices.Contains(paths, any("images/base/**")) {
		t.Errorf("pull_request %v, want paths with images/base/**", pr)
	}
	weekly := regexp.MustCompile(`^\d+ \d+ \* \* [0-6]$`)
	sched, _ := wf.On["schedule"].([]any)
	if len(sched) != 1 {
		t.Fatalf("schedule %v, want one entry", sched)
	}
	if e, _ := sched[0].(map[string]any); !weekly.MatchString(fmt.Sprint(e["cron"])) {
		t.Errorf("schedule %v, want once a week", e)
	}

	if len(wf.Permissions) != 1 || wf.Permissions["contents"] != "read" {
		t.Errorf("permissions %v, want contents: read only", wf.Permissions)
	}
	if regexp.MustCompile(`\$\{\{[^}]*(secrets\b|github\.token)`).MatchString(src) || strings.Contains(src, "docker/login-action") {
		t.Error("the check must use no secret and log in to no registry")
	}
	if len(wf.Jobs) != 1 {
		t.Fatalf("jobs %d, want 1", len(wf.Jobs))
	}
	var build map[string]string
	for name, j := range wf.Jobs {
		if j.If != "" {
			t.Errorf("job %s runs only if %q", name, j.If)
		}
		if j.Permissions != nil {
			t.Errorf("job %s sets its own permissions %v", name, j.Permissions)
		}
		for _, s := range j.Steps {
			if strings.HasPrefix(s.Uses, "docker/build-push-action@") {
				build = s.With
			}
		}
	}
	if build == nil {
		t.Fatal("no docker/build-push-action step")
	}
	for k, want := range map[string]string{
		"context":   ".",
		"file":      "images/base/Dockerfile",
		"platforms": "linux/amd64,linux/arm64", // what base-image.yml publishes
		"pull":      "true",
		"no-cache":  "true",
		"push":      "false",
		"outputs":   "type=cacheonly",
		"tags":      "",
	} {
		if build[k] != want {
			t.Errorf("build-push %s = %q, want %q", k, build[k], want)
		}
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
	root, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	run("build", "-t", tag, "--build-arg", "AGENT_LOOP_VERSION=0.0.0-test", "-f", filepath.Join(root, "images", dockerfile), root)
	t.Cleanup(func() { _ = exec.Command(docker, "rmi", "-f", tag).Run() })
	// An image that extends the base inherits its version label (#514).
	project := filepath.Join(t.TempDir(), "Dockerfile")
	if err := os.WriteFile(project, []byte("FROM "+tag+"\nENV PROJECT=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	derived := tag + "-project"
	run("build", "-t", derived, "-f", project, filepath.Dir(project))
	t.Cleanup(func() { _ = exec.Command(docker, "rmi", "-f", derived).Run() })
	for _, image := range []string{tag, derived} {
		if got := run("image", "inspect", "--format", `{{index .Config.Labels "dev.agent-loop.base"}}`, image); got != "0.0.0-test" {
			t.Errorf("%s: label dev.agent-loop.base = %q, want 0.0.0-test", image, got)
		}
	}
	if uid := run("run", "--rm", tag, "id", "-u"); uid != "10001" {
		t.Errorf("uid %s, want 10001", uid)
	}
	for _, c := range [][]string{{"git", "--version"}, {"gh", "--version"}, {"node", "--version"}, {"claude", "--version"}, {"agent-loop-claude", "version"}} {
		run(append([]string{"run", "--rm", tag}, c...)...)
	}
	if env := run("run", "--rm", tag, "env"); credentialName.MatchString(env) {
		t.Errorf("the image's environment names a credential:\n%s", env)
	}
}
