package workflows

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/worker"
	"go.temporal.io/sdk/workflow"
)

// corpusFile is one history of a corpus, as corpus.json lists it (work
// plan #531 D1). The recorder (record_corpus_test.go) writes the list.
type corpusFile struct {
	File       string `json:"file"`
	WorkflowID string `json:"workflow_id"`
	State      string `json:"state"`
}

// corpusRoot holds a directory per release version.
var corpusRoot = filepath.Join("testdata", "histories")

// changelogVersions are the X.Y.Z of CHANGELOG's "## " headings, newest
// first, whatever follows them ("(unreleased)").
func changelogVersions(changelog string) []string {
	var out []string
	for _, m := range regexp.MustCompile(`(?m)^## (\d+\.\d+\.\d+)\b`).FindAllStringSubmatch(changelog, -1) {
		out = append(out, m[1])
	}
	return out
}

// previousRelease is N-1: CHANGELOG.md's second version heading, the first
// being this code's version (work plan #531 D2).
func previousRelease(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "CHANGELOG.md"))
	if err != nil {
		t.Fatal(err)
	}
	vs := changelogVersions(string(b))
	if len(vs) < 2 {
		t.Fatalf("CHANGELOG.md names %v, want this version and the previous one", vs)
	}
	return vs[1]
}

// versionAtLeast reports whether version a is b or later.
func versionAtLeast(a, b string) bool {
	pa, pb := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < 3; i++ {
		x, _ := strconv.Atoi(pa[i])
		y, _ := strconv.Atoi(pb[i])
		if x != y {
			return x > y
		}
	}
	return true
}

// corpusVersions are the corpus directories from N-1 on.
func corpusVersions(t *testing.T, prev string) []string {
	t.Helper()
	des, err := os.ReadDir(corpusRoot)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	semver := regexp.MustCompile(`^\d+\.\d+\.\d+$`)
	for _, d := range des {
		if d.IsDir() && semver.MatchString(d.Name()) && versionAtLeast(d.Name(), prev) {
			out = append(out, d.Name())
		}
	}
	return out
}

// readCorpus reads a version's corpus.json.
func readCorpus(t *testing.T, version string) []corpusFile {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(corpusRoot, version, "corpus.json"))
	if err != nil {
		t.Fatal(err)
	}
	var fs []corpusFile
	if err := json.Unmarshal(b, &fs); err != nil {
		t.Fatalf("%s/corpus.json: %v", version, err)
	}
	return fs
}

// replayCorpusFile replays one corpus history on this code, as the server
// runs workflows (with the project scope), under its workflow ID. A
// divergence is named by its history file and event.
func replayCorpusFile(version string, f corpusFile) error {
	r, err := worker.NewWorkflowReplayerWithOptions(worker.WorkflowReplayerOptions{Interceptors: ScopeInterceptors()})
	if err != nil {
		return err
	}
	RegisterWorkflows(r)
	fh, err := os.Open(filepath.Join(corpusRoot, version, f.File))
	if err != nil {
		return err
	}
	defer fh.Close()
	h, err := client.HistoryFromJSON(fh, client.HistoryJSONOptions{})
	if err != nil {
		return fmt.Errorf("%s/%s: %w", version, f.File, err)
	}
	if err := r.ReplayWorkflowHistoryWithOptions(nil, h, worker.ReplayWorkflowHistoryOptions{OriginalExecution: workflow.Execution{ID: f.WorkflowID}}); err != nil {
		return fmt.Errorf("%s/%s (%s, %s) doesn't replay on this code: %s\n%w", version, f.File, f.WorkflowID, f.State, divergedEvent(err.Error()), err)
	}
	return nil
}

// TestFR12AC5_ReplayPreviousReleaseCorpus replays every history of every
// corpus from the previous release (N-1) on, on this code (TECHNICAL-SPEC
// §14 "Upgrade compatibility"). The previous release's corpus must be
// there, and must cover every state the spec lists. A change that a
// release's open workflows can't take, such as a workflow.GetVersion guard
// removed, fails here naming the history and the event that diverged.
func TestFR12AC5_ReplayPreviousReleaseCorpus(t *testing.T) {
	prev := previousRelease(t)
	versions := corpusVersions(t, prev)
	found := false
	for _, v := range versions {
		found = found || v == prev
	}
	if !found {
		t.Fatalf("no history corpus for the previous release %s in %s (scripts/record-histories.sh v%s)", prev, corpusRoot, prev)
	}
	for _, v := range versions {
		fs := readCorpus(t, v)
		checkCorpusStates(t, v, fs)
		for _, f := range fs {
			t.Run(v+"/"+f.File, func(t *testing.T) {
				if err := replayCorpusFile(v, f); err != nil {
					t.Fatal(err)
				}
			})
		}
	}
}

// corpusStates are the stop states every corpus covers (TECHNICAL-SPEC §14
// "History corpus"), by the start of the state corpus.json gives.
var corpusStates = []string{
	"implementing", "checking", "in_review", "addressing", "merging",
	"escalated round_limit", "escalated gate_failed", "paused", "waiting_limit",
	"implementing waiting for a slot", "minting", "materialise_escalated",
	"item run ended by continue-as-new", "project run ended by continue-as-new",
	"deployment",
}

// checkCorpusStates fails when a corpus lacks a state.
func checkCorpusStates(t *testing.T, version string, fs []corpusFile) {
	t.Helper()
	for _, want := range corpusStates {
		ok := false
		for _, f := range fs {
			ok = ok || f.State == want || strings.HasPrefix(f.State, want+" ") || strings.HasPrefix(f.State, want+",")
		}
		if !ok {
			t.Errorf("corpus %s has no history in state %q", version, want)
		}
	}
}

// TestFR12AC5_PreviousReleaseIsTheSecondChangelogVersion: N-1 is read from
// the changelog's headings (work plan #531 D2), and versions compare by
// number.
func TestFR12AC5_PreviousReleaseIsTheSecondChangelogVersion(t *testing.T) {
	got := changelogVersions("# Changelog\n\n## 0.10.0 (unreleased)\n\n### Added\n\n## 0.9.1\n\n## 0.9.0\n")
	if strings.Join(got, " ") != "0.10.0 0.9.1 0.9.0" {
		t.Fatalf("versions %v", got)
	}
	for _, c := range []struct {
		a, b string
		want bool
	}{{"0.10.0", "0.9.0", true}, {"0.4.0", "0.4.0", true}, {"0.3.9", "0.4.0", false}, {"1.0.0", "0.99.99", true}} {
		if got := versionAtLeast(c.a, c.b); got != c.want {
			t.Errorf("%s >= %s: %v", c.a, c.b, got)
		}
	}
}

// TestFR12AC5_RecorderBuilds: the corpus recorder and the upgrade test's
// old-build worker are behind build tags, so the normal build doesn't
// compile them; this vets them, so a change can't leave either broken
// for the next release (work plan #531).
func TestFR12AC5_RecorderBuilds(t *testing.T) {
	if testing.Short() {
		t.Skip("vets the package again")
	}
	out, err := exec.Command("go", "vet", "-tags", "recordhistories,upgradeworker", ".").CombinedOutput()
	if err != nil {
		t.Fatalf("go vet -tags recordhistories,upgradeworker: %v\n%s", err, out)
	}
}
