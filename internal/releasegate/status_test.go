package releasegate

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// fakeStatuses serves GET /repos/o/r/commits/<ref>/statuses.
func fakeStatuses(t *testing.T, sts []map[string]any) *Repo {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/o/r/commits/v0.3.0/statuses" {
			http.NotFound(w, r)
			return
		}
		json.NewEncoder(w).Encode(sts)
	}))
	t.Cleanup(srv.Close)
	return &Repo{API: srv.URL, Full: "o/r", Token: "t"}
}

func st(login, state string) map[string]any {
	return map[string]any{"context": "release-gate", "state": state, "creator": map[string]any{"login": login}}
}

const changelog = "# Changelog\n\n## 0.3.0\n\nText.\n\n## 0.2.0\n\nrelease-gate-waived: only 0.2.0\n"

func TestT6_CheckOwnerSuccessPasses(t *testing.T) {
	r := fakeStatuses(t, []map[string]any{st("Owner", "success")})
	if err := CheckTag(context.Background(), r, "owner", "v0.3.0", changelog); err != nil {
		t.Fatal(err)
	}
}

func TestT6_CheckOtherAccountSuccessFails(t *testing.T) {
	r := fakeStatuses(t, []map[string]any{st("collaborator", "success")})
	err := CheckTag(context.Background(), r, "owner", "v0.3.0", changelog)
	if err == nil || !strings.Contains(err.Error(), GateCommand) {
		t.Fatalf("want a failure naming the gate command, got %v", err)
	}
}

func TestT6_CheckNewestOwnerStatusDecides(t *testing.T) {
	// Newest first: the owner's failure hides the older success.
	r := fakeStatuses(t, []map[string]any{st("owner", "failure"), st("owner", "success")})
	err := CheckTag(context.Background(), r, "owner", "v0.3.0", changelog)
	if err == nil || !strings.Contains(err.Error(), "failure") || !strings.Contains(err.Error(), GateCommand) {
		t.Fatalf("got %v", err)
	}
}

func TestT6_CheckMissingStatusFails(t *testing.T) {
	r := fakeStatuses(t, nil)
	err := CheckTag(context.Background(), r, "owner", "v0.3.0", changelog)
	if err == nil || !strings.Contains(err.Error(), GateCommand) {
		t.Fatalf("got %v", err)
	}
}

func TestT6_CheckPatchTagPassesWithoutCallingGitHub(t *testing.T) {
	r := &Repo{API: "http://127.0.0.1:1", Full: "o/r"}
	for _, tag := range []string{"v0.3.1", "v1.2.10"} {
		if err := CheckTag(context.Background(), r, "", tag, ""); err != nil {
			t.Fatalf("%s: %v", tag, err)
		}
	}
	for _, tag := range []string{"v0.3.0", "v1.0.0", "v0.3.00", "0.3.1", "v0.3", "v0.3.1-rc1"} {
		if err := CheckTag(context.Background(), r, "owner", tag, ""); err == nil {
			t.Fatalf("%s passed", tag)
		}
	}
}

func TestT6_CheckWaiverPassesAndEmptyWaiverFails(t *testing.T) {
	r := fakeStatuses(t, nil)
	ok := "## 0.3.0\n\nrelease-gate-waived: gate is down, tested by hand\n"
	if err := CheckTag(context.Background(), r, "owner", "v0.3.0", ok); err != nil {
		t.Fatal(err)
	}
	for _, empty := range []string{"## 0.3.0\n\nrelease-gate-waived:\n", "## 0.3.0\n\nrelease-gate-waived:   \n"} {
		err := CheckTag(context.Background(), r, "owner", "v0.3.0", empty)
		if err == nil || !strings.Contains(err.Error(), "no reason") {
			t.Fatalf("%q: got %v", empty, err)
		}
	}
	// Another version's waiver does not count.
	if err := CheckTag(context.Background(), r, "owner", "v0.3.0", "## 0.2.0\n\nrelease-gate-waived: x\n## 0.3.0\n\nText\n"); err == nil {
		t.Fatal("a waiver of another version passed")
	}
}

func TestT6_CheckWithoutOwnerFails(t *testing.T) {
	r := fakeStatuses(t, []map[string]any{st("", "success")})
	if err := CheckTag(context.Background(), r, "", "v0.3.0", changelog); err == nil {
		t.Fatal("an unset owner variable passed")
	}
}

func fullResult(commit string) Result {
	res := Result{Commit: commit, Complete: true, Passed: true}
	for _, n := range RequiredTiers {
		res.Tiers = append(res.Tiers, TierResult{N: n, Status: Pass})
	}
	return res
}

func TestT6_PostRefusals(t *testing.T) {
	good := fullResult("abc")
	if d, err := PostableDescription(good, "abc", []byte("report")); err != nil || !strings.Contains(d, "tiers 0-4 passed") || !strings.Contains(d, "sha256:") || len(d) > 140 {
		t.Fatalf("%q, %v", d, err)
	}
	mut := func(f func(*Result)) Result { r := fullResult("abc"); f(&r); return r }
	for name, res := range map[string]Result{
		"partial":  mut(func(r *Result) { r.Complete, r.Passed = false, false }),
		"failed":   mut(func(r *Result) { r.Passed = false; r.FirstFailure = "tier 2" }),
		"dirty":    mut(func(r *Result) { r.Dirty = true }),
		"other":    fullResult("def"),
		"nocommit": fullResult(""),
		"missing":  mut(func(r *Result) { r.Tiers = r.Tiers[:4] }),
		"tierfail": mut(func(r *Result) { r.Tiers[3].Status = Fail }),
	} {
		if _, err := PostableDescription(res, "abc", nil); err == nil {
			t.Errorf("%s: posted", name)
		}
	}
}

func TestT6_WaiverReason(t *testing.T) {
	if r, ok := Waiver(changelog, "0.2.0"); !ok || r != "only 0.2.0" {
		t.Fatalf("%q %v", r, ok)
	}
	if _, ok := Waiver(changelog, "0.3.0"); ok {
		t.Fatal("found a waiver in 0.3.0")
	}
}
