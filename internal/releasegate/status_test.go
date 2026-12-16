package releasegate

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
)

// fakeStatuses serves GET /repos/o/r/commits/<ref>/statuses.
// It serves ?page=N of 100 entries, like GitHub.
func fakeStatuses(t *testing.T, sts []map[string]any) *Repo {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/o/r/commits/abc/statuses" {
			http.NotFound(w, r)
			return
		}
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		lo, hi := (page-1)*100, page*100
		if lo > len(sts) {
			lo = len(sts)
		}
		if hi > len(sts) {
			hi = len(sts)
		}
		json.NewEncoder(w).Encode(append([]map[string]any{}, sts[lo:hi]...))
	}))
	t.Cleanup(srv.Close)
	return &Repo{API: srv.URL, Full: "o/r", Token: "t"}
}

// st is a release-gate status; its description is the pre-#392 form
// "tiers 0-4", which still lists every tier.
func st(login, state string) map[string]any {
	return stDesc(login, state, "tiers 0-4 passed; report sha256:ab")
}

func stDesc(login, state, desc string) map[string]any {
	return map[string]any{"context": "release-gate", "state": state, "description": desc, "creator": map[string]any{"login": login}}
}

// atAbc resolves every tag to the commit "abc".
func atAbc(string) (string, error) { return "abc", nil }

const changelog = "# Changelog\n\n## 0.3.0\n\nText.\n\n## 0.2.0\n\nrelease-gate-waived: only 0.2.0\n"

func TestT6_CheckOwnerSuccessPasses(t *testing.T) {
	r := fakeStatuses(t, []map[string]any{st("Owner", "success")})
	if err := CheckTag(context.Background(), r, "owner", "v0.3.0", "abc", atAbc, changelog); err != nil {
		t.Fatal(err)
	}
}

func TestT6_CheckOtherAccountSuccessFails(t *testing.T) {
	r := fakeStatuses(t, []map[string]any{st("collaborator", "success")})
	err := CheckTag(context.Background(), r, "owner", "v0.3.0", "abc", atAbc, changelog)
	if err == nil || !strings.Contains(err.Error(), GateCommand) {
		t.Fatalf("want a failure naming the gate command, got %v", err)
	}
}

func TestT6_CheckNewestOwnerStatusDecides(t *testing.T) {
	// Newest first: the owner's failure hides the older success.
	r := fakeStatuses(t, []map[string]any{st("owner", "failure"), st("owner", "success")})
	err := CheckTag(context.Background(), r, "owner", "v0.3.0", "abc", atAbc, changelog)
	if err == nil || !strings.Contains(err.Error(), "failure") || !strings.Contains(err.Error(), GateCommand) {
		t.Fatalf("got %v", err)
	}
}

func TestT6_CheckMissingStatusFails(t *testing.T) {
	r := fakeStatuses(t, nil)
	err := CheckTag(context.Background(), r, "owner", "v0.3.0", "abc", atAbc, changelog)
	if err == nil || !strings.Contains(err.Error(), GateCommand) {
		t.Fatalf("got %v", err)
	}
}

func TestT6_CheckPatchTagPassesWithoutCallingGitHub(t *testing.T) {
	r := &Repo{API: "http://127.0.0.1:1", Full: "o/r"}
	for _, tag := range []string{"v0.3.1", "v1.2.10"} {
		if err := CheckTag(context.Background(), r, "", tag, "abc", atAbc, ""); err != nil {
			t.Fatalf("%s: %v", tag, err)
		}
	}
	for _, tag := range []string{"v0.3.0", "v1.0.0", "v0.3.00", "0.3.1", "v0.3", "v0.3.1-rc1"} {
		if err := CheckTag(context.Background(), r, "owner", tag, "abc", atAbc, ""); err == nil {
			t.Fatalf("%s passed", tag)
		}
	}
}

func TestT6_CheckWaiverPassesAndEmptyWaiverFails(t *testing.T) {
	r := fakeStatuses(t, nil)
	ok := "## 0.3.0\n\nrelease-gate-waived: gate is down, tested by hand\n"
	if err := CheckTag(context.Background(), r, "owner", "v0.3.0", "abc", atAbc, ok); err != nil {
		t.Fatal(err)
	}
	for _, empty := range []string{"## 0.3.0\n\nrelease-gate-waived:\n", "## 0.3.0\n\nrelease-gate-waived:   \n"} {
		err := CheckTag(context.Background(), r, "owner", "v0.3.0", "abc", atAbc, empty)
		if err == nil || !strings.Contains(err.Error(), "no reason") {
			t.Fatalf("%q: got %v", empty, err)
		}
	}
	// Another version's waiver does not count.
	if err := CheckTag(context.Background(), r, "owner", "v0.3.0", "abc", atAbc, "## 0.2.0\n\nrelease-gate-waived: x\n## 0.3.0\n\nText\n"); err == nil {
		t.Fatal("a waiver of another version passed")
	}
}

func TestT6_CheckWithoutOwnerFails(t *testing.T) {
	r := fakeStatuses(t, []map[string]any{st("", "success")})
	if err := CheckTag(context.Background(), r, "", "v0.3.0", "abc", atAbc, changelog); err == nil {
		t.Fatal("an unset owner variable passed")
	}
}

func fullResult(commit string) Result {
	res := Result{Commit: commit, Complete: true, Passed: true}
	for _, n := range AllTiers {
		res.Tiers = append(res.Tiers, TierResult{N: n, Status: Pass})
	}
	return res
}

func TestT6_PostRefusals(t *testing.T) {
	good := fullResult("abc")
	if d, err := PostableDescription(good, "abc", []byte("report")); err != nil || !strings.Contains(d, "tiers 0,1,2,3,4 passed") || !strings.Contains(d, "sha256:") || len(d) > 140 {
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

func page(login, state string, n int) []map[string]any {
	var out []map[string]any
	for i := 0; i < n; i++ {
		out = append(out, st(login, state))
	}
	return out
}

func TestT6_CheckMixedCreators(t *testing.T) {
	cases := []struct {
		name string
		sts  []map[string]any
		ok   bool
	}{
		{"collaborator success over owner failure", []map[string]any{st("collab", "success"), st("owner", "failure")}, false},
		{"collaborator failure over owner success", []map[string]any{st("collab", "failure"), st("owner", "success")}, true},
		{"owner success in another context", []map[string]any{{"context": "other", "state": "success", "creator": map[string]any{"login": "owner"}}}, false},
		{"owner newer failure over older success", []map[string]any{st("owner", "failure"), st("owner", "success")}, false},
		{"owner newer success over older failure", []map[string]any{st("owner", "success"), st("owner", "failure")}, true},
	}
	for _, tc := range cases {
		err := CheckTag(context.Background(), fakeStatuses(t, tc.sts), "owner", "v0.3.0", "abc", atAbc, changelog)
		if (err == nil) != tc.ok {
			t.Errorf("%s: got %v", tc.name, err)
		}
	}
}

func TestT6_CheckPaginatesPastPageOne(t *testing.T) {
	flood := page("collab", "success", 100)
	for state, ok := range map[string]bool{"failure": false, "success": true} {
		sts := append(append([]map[string]any{}, flood...), st("owner", state))
		err := CheckTag(context.Background(), fakeStatuses(t, sts), "owner", "v0.3.0", "abc", atAbc, changelog)
		if (err == nil) != ok {
			t.Errorf("owner %s on page 2: got %v", state, err)
		}
	}
}

func TestT6_CheckWaiverIsEnoughOnItsOwn(t *testing.T) {
	// No owner, no API (it would fail), no tag lookup.
	r := &Repo{API: "http://127.0.0.1:1", Full: "o/r"}
	boom := func(string) (string, error) { t.Fatal("tag resolved"); return "", nil }
	if err := CheckTag(context.Background(), r, "", "v0.3.0", "", boom, "## 0.3.0\n\nrelease-gate-waived: gate down\n"); err != nil {
		t.Fatal(err)
	}
	// The statuses API failing (502) does not block a waived release either.
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "no", 502) }))
	defer bad.Close()
	r = &Repo{API: bad.URL, Full: "o/r"}
	if err := CheckTag(context.Background(), r, "owner", "v0.3.0", "abc", atAbc, "## 0.3.0\n\nrelease-gate-waived: gate down\n"); err != nil {
		t.Fatal(err)
	}
	// Without a waiver the failure shows.
	if err := CheckTag(context.Background(), r, "owner", "v0.3.0", "abc", atAbc, "## 0.3.0\n"); err == nil {
		t.Fatal("passed with a failing API and no waiver")
	}
}

func TestT6_CheckRefusesAMovedTag(t *testing.T) {
	// The tag now points at B, which has the owner's success; A is built.
	r := fakeStatuses(t, []map[string]any{st("owner", "success")})
	moved := func(string) (string, error) { return "bbb", nil }
	err := CheckTag(context.Background(), r, "owner", "v0.3.0", "abc", moved, changelog)
	if err == nil || !strings.Contains(err.Error(), "moved") {
		t.Fatalf("got %v", err)
	}
	if err := CheckTag(context.Background(), r, "owner", "v0.3.0", "", atAbc, changelog); err == nil {
		t.Fatal("passed with no commit")
	}
}

// TestT6_WaiverFollowsReleaseNotesFences: a "## " line in a fence is not a
// heading, as in release-notes.sh section().
func TestT6_WaiverFollowsReleaseNotesFences(t *testing.T) {
	f := "```"
	inside := "## 0.3.0\n\n" + f + "md\n## Notes\n" + f + "\n\nrelease-gate-waived: gate down\n\n## 0.2.0\n"
	if r, ok := Waiver(inside, "0.3.0"); !ok || r != "gate down" {
		t.Fatalf("%q %v", r, ok)
	}
	// A fenced "## 0.3.0" inside 0.2.0 is not 0.3.0's heading.
	other := "## 0.2.0\n\n" + f + "\n## 0.3.0\nrelease-gate-waived: fake\n" + f + "\n\n## 0.3.0\n\nText\n"
	if r, ok := Waiver(other, "0.3.0"); ok {
		t.Fatalf("found %q in a fenced heading", r)
	}
	if _, ok := Waiver(other, "0.2.0"); !ok {
		t.Fatal("0.2.0's fenced waiver line is in its section, as the notes show")
	}
	// An unclosed fence swallows the next heading, as in the notes.
	if _, ok := Waiver("## 0.3.0\n"+f+"\n## 0.2.0\nrelease-gate-waived: x\n", "0.2.0"); ok {
		t.Fatal("0.2.0 is inside an open fence")
	}
}
