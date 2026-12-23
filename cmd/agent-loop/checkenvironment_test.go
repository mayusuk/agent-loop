package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mayusuk/agent-loop/internal/profile"
)

const (
	testBase       = profile.BaseImage + ":0.4.0"
	testEnvProfile = "\n[environment]\ndockerfile = \"agent/Dockerfile\"\ncheck = [\"scripts/check.sh\"]\n"
)

func writeDockerfile(t *testing.T, repo, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(repo, "agent"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "agent", "Dockerfile"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestD53_CheckEnvironment: project check-environment exits 0 on a valid
// Dockerfile, 1 with one line per problem otherwise and 2 on a usage error.
// It needs no deployment config and never runs docker (TECHNICAL-SPEC §11).
func TestD53_CheckEnvironment(t *testing.T) {
	// A docker that records any call, first on PATH and as validate's CLI.
	bin := t.TempDir()
	called := filepath.Join(bin, "called")
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte("#!/bin/sh\ntouch '"+called+"'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	t.Setenv("HOME", t.TempDir())

	for _, c := range []struct {
		name, profile, dockerfile string
		code                      int
		out                       string
	}{
		{"valid", cleanProfile + testEnvProfile, "FROM golang AS go\nFROM " + testBase, 0, "agent/Dockerfile: extends " + testBase + "\n"},
		{"broken rule", cleanProfile + testEnvProfile, "FROM " + testBase + " AS x\nFROM evil", 1, "error   environment_base: agent/Dockerfile:2: "},
		{"no Dockerfile", cleanProfile + testEnvProfile, "", 1, "error   dockerfile_missing: environment.dockerfile: "},
		{"no context", cleanProfile + testEnvProfile + "context = \"none\"\n", "FROM " + testBase, 1, "error   dockerfile_missing: environment.context: "},
		{"no environment", cleanProfile, "FROM " + testBase, 1, "error   environment_missing: environment: "},
		{"docker stage and no environment", strings.Replace(cleanProfile, "[stages.review]\n", "[stages.review]\nrunner = \"docker\"\n", 1), "FROM " + testBase, 1, "error   environment_missing: environment: "},
		{"profile that doesn't load", "wip = 99\n" + cleanProfile + testEnvProfile, "FROM " + testBase, 1, ": wip: "},
		{"no profile", "", "FROM " + testBase, 1, "error   profile: "},
	} {
		dir := t.TempDir()
		if c.profile != "" {
			if err := os.WriteFile(filepath.Join(dir, profile.ProfileFileName), []byte(c.profile), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if c.dockerfile != "" {
			writeDockerfile(t, dir, c.dockerfile)
		} else if err := os.Mkdir(filepath.Join(dir, "agent"), 0o755); err != nil {
			t.Fatal(err)
		}
		code, out, errOut := runCLI("project", "check-environment", dir)
		if code != c.code || !strings.Contains(out, c.out) || errOut != "" || strings.Count(out, "\n") != 1 {
			t.Errorf("%s: code %d, want %d with %q\nstdout %s\nstderr %s", c.name, code, c.code, c.out, out, errOut)
		}
		t.Chdir(dir)
		if again, _, _ := runCLI("project", "check-environment"); again != c.code {
			t.Errorf("%s: code %d with the default directory, want %d", c.name, again, c.code)
		}
	}
	if _, err := os.Stat(called); err == nil {
		t.Error("check-environment ran docker")
	}
	for _, args := range [][]string{{"a", "b"}, {"--config", "x"}, {"--nope"}} {
		if code, _, errOut := runCLI(append([]string{"project", "check-environment"}, args...)...); code != 2 || !strings.Contains(errOut, "check-environment [<dir>]") {
			t.Errorf("%v: code %d, stderr %s", args, code, errOut)
		}
	}
}

// fakeDocker installs a docker CLI with this server version ("" for a
// daemon that is down) and local images with this base label.
func fakeDocker(t *testing.T, version, label string) {
	t.Helper()
	script := "#!/bin/sh\ncase \"$1 $4\" in\n" +
		"version*) [ -n '" + version + "' ] && echo '" + version + "' && exit 0 ;;\n" +
		"*Labels*) echo '" + label + "'; exit 0 ;;\n" +
		"image*) echo sha256:abc; exit 0 ;;\nesac\nexit 1\n"
	path := filepath.Join(t.TempDir(), "docker")
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	old := dockerCommand
	dockerCommand = []string{path}
	t.Cleanup(func() { dockerCommand = old })
}

// TestD53_ValidateChecksTheEnvironment: project validate reports each
// problem of [environment] with its own code, whatever runner the stages use
// (TECHNICAL-SPEC §11 "Validating the environment").
func TestD53_ValidateChecksTheEnvironment(t *testing.T) {
	dockerReview := strings.Replace(cleanProfile, "[stages.review]\n", "[stages.review]\nrunner = \"docker\"\n", 1)
	withImage := strings.Replace(cleanProfile, "[stages.review]\n", "[stages.review]\nrunner = \"docker\"\nimage = \"acme:1\"\n", 1)
	for _, c := range []struct {
		name, profile, dockerfile, version, label string
		want                                      []string
	}{
		{"valid, local stages", cleanProfile + testEnvProfile, "FROM " + testBase, "29.5.2", "x", nil},
		{"valid, docker stage with no image", dockerReview + testEnvProfile, "FROM " + testBase, "23.0.0", "x", nil},
		{"broken rule", cleanProfile + testEnvProfile, "FROM evil", "29.5.2", "x", []string{"error   environment_base: environment.dockerfile: agent/Dockerfile:1: "}},
		{"no Dockerfile", cleanProfile + testEnvProfile, "", "29.5.2", "x", []string{"error   dockerfile_missing: environment.dockerfile: ", "error   dockerfile_missing: environment.context: "}},
		{"docker stage and no environment", dockerReview, "", "29.5.2", "x", []string{"error   environment_missing: "}},
		{"daemon down, local stages", cleanProfile + testEnvProfile, "FROM " + testBase, "", "x", []string{"error   docker_unreachable: [environment]"}},
		{"old daemon, local stages", cleanProfile + testEnvProfile, "FROM " + testBase, "20.10.24", "x", []string{"error   docker_too_old: environment builds need Docker Engine 23.0 or later; this daemon is 20.10.24"}},
		{"daemon with an odd version", cleanProfile + testEnvProfile, "FROM " + testBase, "dev", "x", []string{"error   docker_too_old: "}},
		{"old daemon and no environment", withImage, "", "20.10.24", "0.6.0", nil},
		{"local image with no base label", withImage, "", "29.5.2", "", []string{"error   environment_base: stages.review.image: image acme:1 doesn't extend the agent-loop base image"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			fakeDocker(t, c.version, c.label)
			tp := newTestProject(t, c.profile)
			if c.dockerfile != "" {
				writeDockerfile(t, filepath.Join(tp.dir, "repo"), c.dockerfile)
			}
			code, out, _ := runCLI("project", "validate", "--config", tp.cfg, "widgets")
			if (code != 0) != (len(c.want) > 0) || strings.Count(out, "error   ") != len(c.want) || strings.Contains(out, "warning ") {
				t.Errorf("code %d, want %d error(s)\n%s", code, len(c.want), out)
			}
			for _, w := range c.want {
				if !strings.Contains(out, w) {
					t.Errorf("missing %q in\n%s", w, out)
				}
			}
		})
	}
}

// guideBlock returns the guide's first code block of a language that has text.
func guideBlock(t *testing.T, guide, lang, text string) string {
	t.Helper()
	for _, b := range strings.Split(guide, "```"+lang+"\n")[1:] {
		if b, _, _ = strings.Cut(b, "\n```"); strings.Contains(b, text) {
			return b + "\n"
		}
	}
	t.Fatalf("GETTING-STARTED.md has no %s example with %s", lang, text)
	return ""
}

// TestD53_GuideHereDocuments: the base rule refuses each here-document the
// guide calls refused, and accepts the two it offers instead (#520).
func TestD53_GuideHereDocuments(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "docs", "GETTING-STARTED.md"))
	if err != nil {
		t.Fatal(err)
	}
	guide := string(data)
	const accepted = "COPY <<EOF /etc/app.conf"
	if !strings.Contains(guide, "`"+accepted+"`") {
		t.Fatalf("GETTING-STARTED.md doesn't offer %s", accepted)
	}
	// Each is in an earlier stage, so a FROM line follows it.
	check := func(instruction string) error {
		_, err := profile.CheckDockerfile([]byte("FROM alpine AS x\n" + instruction + "\nFROM " + testBase + "\n"))
		return err
	}
	refused := strings.Split(strings.TrimSpace(guideBlock(t, guide, "text", "<<EOF")), "\n")
	if len(refused) != 3 {
		t.Errorf("%d refused examples, want 3: %q", len(refused), refused)
	}
	for _, r := range refused {
		var re *profile.BaseRuleError
		if err := check(r + "\ntext\nEOF"); !errors.As(err, &re) || re.Line != 2 {
			t.Errorf("%s: got %v, want a refusal on line 2", r, err)
		}
	}
	for _, a := range []string{accepted + "\ntext\nEOF", strings.TrimSpace(guideBlock(t, guide, "dockerfile", "RUN <<'EOF'"))} {
		if err := check(a); err != nil {
			t.Errorf("%s: %v", a, err)
		}
	}
}

// TestD53_GuideEnvironmentExample: the guide's example Dockerfile and profile
// pass project check-environment and project validate as written, and every
// stage runs in the environment, gets its fixes and has a key (#520).
func TestD53_GuideEnvironmentExample(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "docs", "GETTING-STARTED.md"))
	if err != nil {
		t.Fatal(err)
	}
	block := func(lang, text string) string { return guideBlock(t, string(data), lang, text) }
	dockerfile := block("dockerfile", "FROM "+profile.BaseImage+":")
	// The example has every required stage, so it replaces the profile's.
	head, _, _ := strings.Cut(cleanProfile, "[stages.")
	prof := head + block("toml", "[environment]\n")

	fakeDocker(t, "23.0.0", "x")
	tp := newTestProject(t, prof)
	t.Setenv("AGENT_LOOP_SECRET_ANTHROPIC_API_KEY", "sk-test")
	repo := filepath.Join(tp.dir, "repo")
	p, err := profile.LoadProfile(filepath.Join(repo, profile.ProfileFileName), nil)
	if err != nil {
		t.Fatal(err)
	}
	if !p.Environment.Set() {
		t.Fatal("the example has no [environment]")
	}
	for _, name := range []string{"implement", "review", "address"} {
		s, ok := p.Stages[name]
		if !ok || s.Runner != profile.RunnerDocker || s.Image != "" || s.Contract != "1.2" || len(s.AgentSecrets) == 0 {
			t.Errorf("stages.%s: runner %q, image %q, contract %q, %d agent secret(s); want docker, no image, 1.2 and at least one",
				name, s.Runner, s.Image, s.Contract, len(s.AgentSecrets))
		}
	}
	path := filepath.Join(repo, filepath.FromSlash(p.Environment.Dockerfile))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(dockerfile), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, out, errOut := runCLI("project", "check-environment", repo); code != 0 || !strings.HasPrefix(out, ".agent-loop/Dockerfile: extends "+profile.BaseImage+":") {
		t.Errorf("check-environment: code %d\n%s%s", code, out, errOut)
	}
	if code, out, errOut := runCLI("project", "validate", "--config", tp.cfg, "widgets"); code != 0 || strings.Contains(out, "error   ") || strings.Contains(out, "warning ") {
		t.Errorf("validate: code %d\n%s%s", code, out, errOut)
	}
}
