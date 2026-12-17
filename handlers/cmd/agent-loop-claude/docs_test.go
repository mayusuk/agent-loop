package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/mayusuk/agent-loop/handlers/internal/run"
)

// readRepoFile reads name from handlers/, the handlers' tree.
func readRepoFile(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// readRootFile reads name from the repository root, which holds the release
// config and workflows for both programs since the merge (#179).
func readRootFile(t *testing.T, name string) string {
	t.Helper()
	return readRepoFile(t, filepath.Join("..", name))
}

// TestI12_4_ChangelogNamesTheRelease: the newest CHANGELOG.md section is
// this release, and it names the contract versions `version` reports
// (INTEGRATION-SPEC §12.4, work plan #11 D1).
func TestI12_4_ChangelogNamesTheRelease(t *testing.T) {
	log := readRepoFile(t, "CHANGELOG.md")
	m := regexp.MustCompile(`(?m)^## (\S+)`).FindStringSubmatch(log)
	if m == nil || m[1] != Release {
		t.Fatalf("newest CHANGELOG.md section = %v, want ## %s", m, Release)
	}
	section := log[strings.Index(log, m[0]):]
	if next := strings.Index(section[len(m[0]):], "\n## "); next >= 0 {
		section = section[:len(m[0])+next]
	}
	if want := "Contract versions: " + strings.Join(run.Contracts, ", ") + "\n"; !strings.Contains(section, want) {
		t.Errorf("CHANGELOG.md %s section lacks %q", Release, want)
	}
}

// TestI12_4_ReadmeNamesTheReleaseAndProfiles: the README names the
// release and contract versions, and its profile has every required stage
// with the §12.4 command and contract (work plan #11 D4).
func TestI12_4_ReadmeNamesTheReleaseAndProfiles(t *testing.T) {
	readme := readRepoFile(t, "README.md")
	for _, want := range []string{
		"Release: **" + Release + "**",
		"for contract version **" + strings.Join(run.Contracts, ", ") + "**",
	} {
		if !strings.Contains(readme, want) {
			t.Errorf("README.md lacks %q", want)
		}
	}
	for _, stage := range []string{"implement", "review", "address"} {
		block := regexp.MustCompile(`(?m)^\[stages\.` + stage + `\]\ncommand +=\s+\["agent-loop-claude", "` + stage + `"\]\ncontract +=\s+"1\.0"\n`)
		if !block.MatchString(readme) {
			t.Errorf("README.md has no [stages.%s] entry with command [\"agent-loop-claude\", %q] and contract \"1.0\"", stage, stage)
		}
	}
}

// TestI12_4_ReadmeProfileLeavesMintOut: the README profile has no
// [stages.mint] entry, until the 0.2.1 docs add one with the real mint
// (work plan #11 D4, D11; review R4; real-mint plan T7).
func TestI12_4_ReadmeProfileLeavesMintOut(t *testing.T) {
	readme := readRepoFile(t, "README.md")
	if regexp.MustCompile(`(?m)^\[stages\.mint\]`).MatchString(readme) {
		t.Error("README.md profile has a [stages.mint] entry; mint is not supported in this release")
	}
	if regexp.MustCompile(`(?m)^command +=\s+\["agent-loop-claude", "mint"`).MatchString(readme) {
		t.Error(`README.md profile has a command ["agent-loop-claude", "mint"]; mint is not supported in this release`)
	}
}
