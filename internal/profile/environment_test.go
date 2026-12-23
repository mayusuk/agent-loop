package profile

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const envTable = "[environment]\ndockerfile = \"agent/Dockerfile\"\ncheck = [\"scripts/check.sh\"]\n"

// TestFR3AC4_EnvironmentKeys: [environment] loads with its defaults, and its
// paths are cleaned (TECHNICAL-SPEC §13, INTEGRATION-SPEC §3.6).
func TestFR3AC4_EnvironmentKeys(t *testing.T) {
	if p := mustLoad(t, "", ""); p.Environment.Set() || p.Environment.MaxFixes != 0 {
		t.Errorf("a profile with no [environment] has %+v", p.Environment)
	}
	for _, c := range []struct{ table, dockerfile, context string }{
		{envTable, "agent/Dockerfile", "agent"},
		{"[environment]\ndockerfile = \"Dockerfile\"\ncheck = [\"x\"]", "Dockerfile", "."},
		{"[environment]\ndockerfile = \"./agent//Dockerfile\"\ncontext = \"./\"\ncheck = [\"x\"]", "agent/Dockerfile", "."},
		{"[environment]\ndockerfile = \"agent/Dockerfile\"\ncontext = \"images/\"\ncheck = [\"x\"]", "agent/Dockerfile", "images"},
	} {
		e := mustLoad(t, "", c.table).Environment
		if !e.Set() || e.Dockerfile != c.dockerfile || e.Context != c.context || e.MaxFixes != 2 {
			t.Errorf("%s\n= %+v", c.table, e)
		}
	}
	for _, n := range []string{"1", "10"} {
		mustLoad(t, "", envTable+"max_fixes = "+n)
	}
	e := mustLoad(t, "", "[environment]\ndockerfile = \"D\"\ncheck = [\"go\", \"\", \"./...\"]").Environment
	if !slices.Equal(e.Check, []string{"go", "", "./..."}) {
		t.Errorf("check = %q", e.Check)
	}
}

func TestFR3AC4_EnvironmentKeysRefused(t *testing.T) {
	for _, c := range []struct{ name, table, key string }{
		{"no dockerfile", "[environment]\ncheck = [\"x\"]", "environment.dockerfile"},
		{"no check", "[environment]\ndockerfile = \"D\"", "environment.check"},
		{"empty check", "[environment]\ndockerfile = \"D\"\ncheck = []", "environment.check"},
		{"check with an empty program", "[environment]\ndockerfile = \"D\"\ncheck = [\"\"]", "environment.check[0]"},
		{"check as a string", "[environment]\ndockerfile = \"D\"\ncheck = \"x\"", "environment.check"},
		{"max_fixes 0", envTable + "max_fixes = 0", "environment.max_fixes"},
		{"max_fixes 11", envTable + "max_fixes = 11", "environment.max_fixes"},
		{"max_fixes 1.5", envTable + "max_fixes = 1.5", "environment.max_fixes"},
		{"unknown key", envTable + "image = \"x\"", "environment.image"},
		{"absolute dockerfile", "[environment]\ndockerfile = \"/D\"\ncheck = [\"x\"]", "environment.dockerfile"},
		{"dockerfile outside", "[environment]\ndockerfile = \"a/../../D\"\ncheck = [\"x\"]", "environment.dockerfile"},
		{"dockerfile with a backslash", "[environment]\ndockerfile = 'a\\D'\ncheck = [\"x\"]", "environment.dockerfile"},
		{"dockerfile is the root", "[environment]\ndockerfile = \".\"\ncheck = [\"x\"]", "environment.dockerfile"},
		{"dockerfile is a directory", "[environment]\ndockerfile = \"agent/\"\ncheck = [\"x\"]", "environment.dockerfile"},
		{"empty dockerfile", "[environment]\ndockerfile = \"\"\ncheck = [\"x\"]", "environment.dockerfile"},
		{"context outside", envTable + "context = \"..\"", "environment.context"},
		{"absolute context", envTable + "context = \"/\"", "environment.context"},
		{"empty context", envTable + "context = \"\"", "environment.context"},
	} {
		_, err := load(t, "", c.table)
		if err == nil {
			t.Errorf("%s: loaded", c.name)
			continue
		}
		wantProblem(t, err, testFile, c.key)
	}
}

// TestD53_DockerStageNeedsAnImageOrAnEnvironment: a docker stage with
// neither is environment_missing; with [environment] it needs no image, and
// may still name one (TECHNICAL-SPEC §7.2 "Which image a docker stage uses").
func TestD53_DockerStageNeedsAnImageOrAnEnvironment(t *testing.T) {
	const mint = "[stages.mint]\ncommand = [\"m\"]\ncontract = \"1.2\"\nrunner = \"docker\"\n"
	_, err := load(t, "", mint)
	if ps := problemsOf(t, err); len(ps) != 1 || ps[0].Code != CodeEnvironmentMissing || ps[0].Key != "stages.mint.image" {
		t.Errorf("problems %+v", ps)
	}
	if st := mustLoad(t, "", envTable+mint).Stages[StageMint]; st.Runner != RunnerDocker || st.Image != "" {
		t.Errorf("stage %+v", st)
	}
	if st := mustLoad(t, "", envTable+mint+"image = \"x:1\"").Stages[StageMint]; st.Image != "x:1" {
		t.Errorf("stage %+v", st)
	}
}

// TestD53_CheckTree: the Dockerfile and context must be a regular file and a
// directory inside the tree with no symbolic link on the way, and the
// Dockerfile follows the base rule (TECHNICAL-SPEC §7.2 "The context").
func TestD53_CheckTree(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	for _, d := range []string{"agent", "dir"} {
		if err := os.Mkdir(filepath.Join(root, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	writeFile(t, filepath.Join(root, "agent", "Dockerfile"), "FROM "+good+"\n")
	writeFile(t, filepath.Join(root, "Bad"), "FROM "+good+" AS x\nRUN true\nFROM evil\n")
	writeFile(t, filepath.Join(outside, "Dockerfile"), "FROM "+good+"\n")
	for link, to := range map[string]string{"link": "agent/Dockerfile", "linkdir": "agent", "out": outside} {
		if err := os.Symlink(to, filepath.Join(root, link)); err != nil {
			t.Fatal(err)
		}
	}
	type want struct {
		code, key string
		line      int
		msg       string
	}
	for _, c := range []struct {
		dockerfile, context string
		want                []want
	}{
		{"agent/Dockerfile", "agent", nil},
		{"agent/Dockerfile", ".", nil},
		{"Bad", ".", []want{{CodeEnvironmentBase, "environment.dockerfile", 3, "evil"}}},
		{"none", "nodir", []want{{CodeDockerfileMissing, "environment.dockerfile", 0, "doesn't exist"}, {CodeDockerfileMissing, "environment.context", 0, "doesn't exist"}}},
		{"dir", "Bad", []want{{CodeDockerfileMissing, "environment.dockerfile", 0, "isn't a regular file"}, {CodeDockerfileMissing, "environment.context", 0, "isn't a directory"}}},
		{"Bad/Dockerfile", ".", []want{{CodeDockerfileMissing, "environment.dockerfile", 0, "Bad isn't a directory"}}},
		{"link", ".", []want{{CodeDockerfileMissing, "environment.dockerfile", 0, "link is a symbolic link"}}},
		{"linkdir/Dockerfile", "linkdir", []want{{CodeDockerfileMissing, "environment.dockerfile", 0, "linkdir is a symbolic link"}, {CodeDockerfileMissing, "environment.context", 0, "symbolic link"}}},
		{"out/Dockerfile", ".", []want{{CodeDockerfileMissing, "environment.dockerfile", 0, "out is a symbolic link"}}},
		{"../Dockerfile", ".", []want{{CodeDockerfileMissing, "environment.dockerfile", 0, "isn't inside"}}},
	} {
		base, probs := Environment{Dockerfile: c.dockerfile, Context: c.context}.CheckTree(root)
		if len(probs) != len(c.want) || (len(probs) == 0) != (base == good) {
			t.Errorf("%s in %s: base %q, problems %+v", c.dockerfile, c.context, base, probs)
			continue
		}
		for i, w := range c.want {
			if p := probs[i]; p.Code != w.code || p.Key != w.key || p.Line != w.line || !strings.Contains(p.Message, w.msg) {
				t.Errorf("%s in %s: problem %+v, want %+v", c.dockerfile, c.context, p, w)
			}
		}
	}
	// Only a path with nothing at it is absent.
	for dockerfile, want := range map[string]bool{"none": true, "no/Dockerfile": true, "Bad/Dockerfile": true,
		"dir": false, "link": false, "linkdir/none": false, "out/none": false, "../Dockerfile": false} {
		if _, probs := (Environment{Dockerfile: dockerfile, Context: "."}).CheckTree(root); len(probs) != 1 || probs[0].Absent != want {
			t.Errorf("%s: problems %+v, want absent %t", dockerfile, probs, want)
		}
	}
	// The tree's own path may go through a link, as macOS's /tmp does.
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(root, alias); err != nil {
		t.Fatal(err)
	}
	if base, probs := (Environment{Dockerfile: "agent/Dockerfile", Context: "."}).CheckTree(alias); base != good || probs != nil {
		t.Errorf("linked root: %q, %+v", base, probs)
	}
}
