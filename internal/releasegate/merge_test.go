package releasegate

import (
	"strings"
	"testing"
	"time"
)

func part(commit string, subs []string, tiers ...int) Result {
	r := Result{Commit: commit, Subs: subs, Started: time.Unix(100, 0), Duration: time.Minute, Tools: map[string]string{"go": "1"}}
	for _, n := range tiers {
		r.Tiers = append(r.Tiers, TierResult{N: n, Name: "t", Status: Pass, Duration: time.Second,
			Tests: []TestResult{{Name: "x", Status: Pass}}})
	}
	return r
}

func allParts(commit string) []Result {
	return []Result{part(commit, nil, 0), part(commit, nil, 1), part(commit, nil, 2), part(commit, nil, 3),
		part(commit, []string{"local"}, 4), part(commit, []string{"docker"}, 4), part(commit, []string{"mint"}, 4), part(commit, []string{"projects"}, 4)}
}

func TestT7_MergeCombinesEveryTier(t *testing.T) {
	res, err := Merge(allParts("abc"), ReleaseMajor)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Complete || !res.Passed || res.Commit != "abc" || len(res.Tiers) != 5 {
		t.Fatalf("got %+v", res)
	}
	if got := len(res.Tiers[4].Tests); got != 4 {
		t.Errorf("tier 4 has %d tests, want the four runs' 4", got)
	}
	if _, err := PostableDescription(res, "abc", []byte("r")); err != nil {
		t.Errorf("a merged full pass must be postable: %v", err)
	}
}

func TestT7_MergeAcceptsABareTier4(t *testing.T) {
	p := allParts("abc")
	p = append(p[:4], part("abc", nil, 4))
	if res, err := Merge(p, ReleaseMajor); err != nil || !res.Passed {
		t.Fatalf("%v %+v", err, res)
	}
}

// Without the real mint's job, tier 4 is incomplete (#430 D1).
func TestIssue430_MergeNeedsTheMintRun(t *testing.T) {
	p := allParts("abc")
	p = append(p[:6], p[7:]...)
	if _, err := Merge(p, ReleaseMinor); err == nil || !strings.Contains(err.Error(), "tier 4 mint run") {
		t.Fatalf("merge without 4mint: %v", err)
	}
	p = append(allParts("abc"), part("abc", []string{"mint"}, 4))
	if _, err := Merge(p, ReleaseMajor); err == nil {
		t.Error("the mint run twice must fail")
	}
}

func TestIssue430_MergeAcceptsTheMintRun(t *testing.T) {
	p := allParts("abc")
	p = append(p[:4], part("abc", []string{"local", "docker", "projects"}, 4), part("abc", []string{"mint"}, 4))
	if res, err := Merge(p, ReleaseMajor); err != nil || !res.Passed {
		t.Fatalf("%v %+v", err, res)
	}
}

func TestT7_MergeFailsOnAMissingTier(t *testing.T) {
	for i := range allParts("abc") {
		p := allParts("abc")
		p = append(p[:i], p[i+1:]...)
		if _, err := Merge(p, ReleaseMajor); err == nil || !strings.Contains(err.Error(), "missing") {
			t.Errorf("without part %d: %v", i, err)
		}
	}
	if _, err := Merge(nil, ReleaseMajor); err == nil {
		t.Error("no input must fail")
	}
}

func TestT7_MergeFailsOnMismatchedCommitsAndDuplicates(t *testing.T) {
	p := allParts("abc")
	p[2].Commit = "def"
	if _, err := Merge(p, ReleaseMajor); err == nil || !strings.Contains(err.Error(), "commit") {
		t.Errorf("mismatched commits: %v", err)
	}
	p = append(allParts("abc"), part("abc", nil, 2))
	if _, err := Merge(p, ReleaseMajor); err == nil {
		t.Error("tier twice must fail")
	}
	p = append(allParts("abc"), part("abc", []string{"local"}, 4))
	if _, err := Merge(p, ReleaseMajor); err == nil {
		t.Error("runner twice must fail")
	}
	p = allParts("abc")
	p[0].Commit = ""
	if _, err := Merge(p, ReleaseMajor); err == nil {
		t.Error("no commit must fail")
	}
}

func TestT7_MergeKeepsAFailureAndADirtyRun(t *testing.T) {
	p := allParts("abc")
	p[3].Tiers[0].Status, p[3].Tiers[0].Failure = Fail, "boom"
	res, err := Merge(p, ReleaseMajor)
	if err != nil || res.Passed || !strings.Contains(res.FirstFailure, "tier 3") {
		t.Fatalf("%v %+v", err, res)
	}
	p = allParts("abc")
	p[5].Tiers[0].Status, p[5].Tiers[0].Failure = Fail, "docker"
	if res, _ := Merge(p, ReleaseMajor); res.Passed || res.Tiers[4].Status != Fail {
		t.Errorf("a failed runner must fail tier 4: %+v", res.Tiers[4])
	}
	p = allParts("abc")
	p[1].Dirty = true
	if res, _ := Merge(p, ReleaseMajor); res.Passed || !res.Dirty {
		t.Errorf("dirty must not pass: %+v", res)
	}
}

func TestT7_ExecuteRecordsItsSubs(t *testing.T) {
	r := Runner{Subs: []string{"docker"}}
	if res := r.Execute(t.Context(), []int{}, "abc", nil); len(res.Subs) != 1 || res.Subs[0] != "docker" {
		t.Errorf("Subs = %v", res.Subs)
	}
}
