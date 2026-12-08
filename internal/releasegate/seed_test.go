package releasegate

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mayusuk/agent-loop/internal/profile"
)

const seedDir = "../../testdata/e2e-project"

func TestT2_SeedIssuesLoad(t *testing.T) {
	is, err := SeedIssues()
	if err != nil {
		t.Fatal(err)
	}
	if len(is) != 3 {
		t.Fatalf("got %d issues", len(is))
	}
	if !strings.Contains(is[0].Title, "--version") || !strings.Contains(is[1].Title, "wordcount") || !strings.Contains(is[2].Title, "stats") {
		t.Errorf("unexpected order: %+v", is)
	}
}

func TestT2_EmbeddedIssuesMatchSeedCopy(t *testing.T) {
	b, err := os.ReadFile(filepath.Join(seedDir, "issues.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(b, issuesYAML) {
		t.Error("internal/releasegate/issues.yaml differs from testdata/e2e-project/issues.yaml: copy it over")
	}
}

func TestT2_MalformedIssues(t *testing.T) {
	three := "  - {title: a, body: b, check: c}\n"
	for _, tc := range []struct{ name, in, want string }{
		{"not yaml", "issues: [", "issues.yaml:"},
		{"unknown key", "issues: []\nextra: 1\n", "field extra not found"},
		{"wrong count", "issues:\n" + three, "want 3 issues, got 1"},
		{"missing check", "issues:\n" + three + three + "  - {title: a, body: b}\n", "issue 3 has no check"},
		{"blank title", "issues:\n" + three + three + "  - {title: ' ', body: b, check: c}\n", "issue 3 has no title"},
		{"blank body", "issues:\n" + three + three + "  - {title: a, body: '', check: c}\n", "issue 3 has no body"},
	} {
		_, err := ParseIssues([]byte(tc.in))
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: got %v, want error containing %q", tc.name, err, tc.want)
		}
	}
}

func TestT2_MalformedIssuesOrderDeterministic(t *testing.T) {
	_, err := ParseIssues([]byte("issues:\n  - {title: '', body: '', check: ''}\n  - {}\n  - {}\n"))
	if err == nil {
		t.Fatal("want error")
	}
	want := "issues.yaml: issue 1 has no title\nissues.yaml: issue 1 has no body\nissues.yaml: issue 1 has no check"
	if !strings.HasPrefix(err.Error(), want) {
		t.Errorf("got:\n%v", err)
	}
}

func goCmd(t *testing.T, args ...string) (string, error) {
	t.Helper()
	c := exec.Command("go", args...)
	c.Dir = seedDir
	c.Env = append(os.Environ(), "GOFLAGS=-mod=mod", "GOWORK=off")
	out, err := c.CombinedOutput()
	return string(out), err
}

func TestT2_SeedBuilds(t *testing.T) {
	if out, err := goCmd(t, "build", "-o", filepath.Join(t.TempDir(), "e2e-project"), "."); err != nil {
		t.Fatalf("seed does not build: %v\n%s", err, out)
	}
}

func TestT2_SeededWordcountTestFails(t *testing.T) {
	out, err := goCmd(t, "test", "-count=1", "./...")
	if err == nil {
		t.Fatalf("seed tests pass, but wordcount must have a bug:\n%s", out)
	}
	if !strings.Contains(out, "TestWordCount") {
		t.Errorf("failure is not TestWordCount:\n%s", out)
	}
}

func TestT2_ProfileTemplateValidates(t *testing.T) {
	if _, err := profile.LoadProfile(filepath.Join(seedDir, ".agent-loop.toml"), nil); err != nil {
		t.Fatal(err)
	}
}

func TestT2_RootModuleSkipsSeed(t *testing.T) {
	c := exec.Command("go", "list", "./...")
	c.Dir = "../.."
	out, err := c.Output()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out), "e2e-project") {
		t.Errorf("root ./... includes the seed:\n%s", out)
	}
}

func TestT2_SeedIgnoresBuiltBinary(t *testing.T) {
	b, err := os.ReadFile(filepath.Join(seedDir, ".gitignore"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "/e2e-project") {
		t.Errorf("seed .gitignore does not ignore the built binary:\n%s", b)
	}
}
