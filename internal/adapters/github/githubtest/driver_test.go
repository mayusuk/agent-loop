package githubtest_test

import (
	"encoding/base64"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/mayusuk/agent-loop/internal/adapters/github/githubtest"
	"github.com/mayusuk/agent-loop/internal/ports"
)

// Issue #74 (review R2 on #80): the live scenario test adds a token while
// another goroutine's driver calls look tokens up. SetToken and the lookup
// must be synchronised, so go test -race reports no race here.
func TestIssue74_SetTokenWhileCallsRun(t *testing.T) {
	srv := githubtest.New("acme", "widgets")
	defer srv.Close()
	owner := srv.AddUser(1, "owner", "User")
	coder := srv.AddUser(2, "coder", "Bot")
	as := func(u *githubtest.User) ports.Actor {
		return ports.Actor{ID: strconv.FormatInt(u.ID, 10), Login: u.Login}
	}
	d := &githubtest.Driver{BaseURL: srv.URL, Repo: "acme/widgets", Owner: as(owner),
		Tokens: map[string]string{as(owner).ID: owner.Token}}

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for range 20 {
			if err := d.Call(as(owner), http.MethodGet, "", nil, nil); err != nil {
				t.Error(err)
				return
			}
		}
	}()
	for range 20 {
		d.SetToken(as(coder).ID, coder.Token)
	}
	wg.Wait()
	if err := d.Call(as(coder), http.MethodGet, "", nil, nil); err != nil {
		t.Fatalf("call with the token SetToken added: %v", err)
	}
}

// A call as an account with no token fails and names the account.
func TestIssue74_CallWithoutTokenFails(t *testing.T) {
	srv := githubtest.New("acme", "widgets")
	defer srv.Close()
	d := &githubtest.Driver{BaseURL: srv.URL, Repo: "acme/widgets"}
	err := d.Call(ports.Actor{ID: "9", Login: "nobody"}, http.MethodGet, "", nil, nil)
	if err == nil {
		t.Fatal("call with no token succeeded")
	}
}

// Issue #323: GitHub answers 422 "Reference update failed" to POST
// /git/refs for a moment after the commit exists. The driver retries that,
// boundedly, and nothing else.
func TestIssue323_PushRetriesReferenceLag(t *testing.T) {
	srv := githubtest.New("acme", "widgets")
	defer srv.Close()
	coder := srv.AddUser(2, "coder", "Bot")
	a := ports.Actor{ID: "2", Login: coder.Login}
	d := &githubtest.Driver{BaseURL: srv.URL, Repo: "acme/widgets", Owner: a, Tokens: map[string]string{"2": coder.Token}}
	srv.Fail("POST", `/git/refs$`, 422, nil, `{"message":"Reference update failed"}`, 2)
	if _, err := d.PushFiles(a, "agent/1-1", map[string]string{"x.txt": "x"}); err != nil {
		t.Fatalf("a lagging ref creation was not retried: %v", err)
	}
}

func TestIssue323_PushDoesNotRetryOtherRefErrors(t *testing.T) {
	srv := githubtest.New("acme", "widgets")
	defer srv.Close()
	coder := srv.AddUser(2, "coder", "Bot")
	a := ports.Actor{ID: "2", Login: coder.Login}
	d := &githubtest.Driver{BaseURL: srv.URL, Repo: "acme/widgets", Owner: a, Tokens: map[string]string{"2": coder.Token}}
	srv.Fail("POST", `/git/refs$`, 422, nil, `{"message":"Validation Failed"}`, 1)
	if _, err := d.PushFiles(a, "agent/1-1", map[string]string{"x.txt": "x"}); err == nil {
		t.Fatal("another 422 was retried away")
	}
}

// A reference lag that never clears is returned after the bound, not
// swallowed and not retried for ever.
func TestIssue323_PushReturnsRefLagErrorWhenTriesAreExhausted(t *testing.T) {
	srv := githubtest.New("acme", "widgets")
	defer srv.Close()
	coder := srv.AddUser(2, "coder", "Bot")
	a := ports.Actor{ID: "2", Login: coder.Login}
	d := &githubtest.Driver{BaseURL: srv.URL, Repo: "acme/widgets", Owner: a, Tokens: map[string]string{"2": coder.Token}}
	srv.Fail("POST", `/git/refs$`, 422, nil, `{"message":"Reference update failed"}`, 8)
	_, err := d.PushFiles(a, "agent/1-1", map[string]string{"x.txt": "x"})
	if err == nil || !strings.Contains(err.Error(), "Reference update failed") {
		t.Fatalf("got %v, want the Reference update failed error", err)
	}
}

// Issue #330 (review R1): a PUT of classic protection replaces the required
// approvals, as on GitHub; a null required_pull_request_reviews clears them.
func TestIssue330_ProtectionPutClearsRequiredApprovals(t *testing.T) {
	srv := githubtest.New("acme", "widgets")
	defer srv.Close()
	owner := srv.AddUser(1, "owner", "User")
	srv.SetPermission(owner, "admin")
	a := ports.Actor{ID: "1", Login: "owner"}
	d := &githubtest.Driver{BaseURL: srv.URL, Repo: "acme/widgets", Owner: a, Tokens: map[string]string{"1": owner.Token}}
	if err := d.RequireApprovals(1); err != nil {
		t.Fatal(err)
	}
	if n := srv.RequiredApprovals(); n != 1 {
		t.Fatalf("approvals %d, want 1", n)
	}
	put := func(rr any) {
		t.Helper()
		if err := d.Call(a, http.MethodPut, "/branches/main/protection", map[string]any{
			"required_status_checks": nil, "enforce_admins": false, "required_pull_request_reviews": rr, "restrictions": nil}, nil); err != nil {
			t.Fatal(err)
		}
	}
	put(map[string]any{"required_approving_review_count": 2})
	if n := srv.RequiredApprovals(); n != 2 {
		t.Fatalf("approvals %d, want 2 from the PUT", n)
	}
	put(nil)
	if n := srv.RequiredApprovals(); n != 0 {
		t.Fatalf("approvals %d after a null required_pull_request_reviews, want 0", n)
	}
}

// Issue #330 (review R2): the revert action undoes change and add_bypass on
// the stub, and the undo of a removal brings the ruleset back.
func TestIssue330_RulesetRevertUndoesChangeAndAddBypass(t *testing.T) {
	srv := githubtest.New("acme", "widgets")
	defer srv.Close()
	owner := srv.AddUser(1, "owner", "User")
	srv.SetPermission(owner, "admin")
	srv.AddRuleset(githubtest.Ruleset{Name: "loop", Target: "branch", Include: []string{"refs/heads/agent/*"},
		Rules: []string{"creation"}, Bypass: []githubtest.Bypass{{Type: "Integration", ID: 5}}})
	a := ports.Actor{ID: "1", Login: "owner"}
	d := &githubtest.Driver{BaseURL: srv.URL, Repo: "acme/widgets", Owner: a, Tokens: map[string]string{"1": owner.Token}}
	state := func() githubtest.Ruleset {
		t.Helper()
		rs := srv.Rulesets()
		if len(rs) != 1 {
			t.Fatalf("rulesets %+v", rs)
		}
		return rs[0]
	}
	for _, act := range []string{"change", "add_bypass"} {
		if err := d.SetRuleset("loop", act); err != nil {
			t.Fatal(err)
		}
	}
	if rs := state(); len(rs.Rules) != 2 || len(rs.Bypass) != 2 {
		t.Fatalf("after change and add_bypass: %+v", rs)
	}
	if err := d.SetRuleset("loop", "revert"); err != nil {
		t.Fatal(err)
	}
	if rs := state(); len(rs.Rules) != 1 || rs.Rules[0] != "creation" || len(rs.Bypass) != 1 || rs.Bypass[0].ID != 5 {
		t.Fatalf("after revert: %+v", rs)
	}
	if err := d.SetRuleset("loop", "remove"); err != nil {
		t.Fatal(err)
	}
	if len(srv.Rulesets()) != 0 {
		t.Fatal("remove left the ruleset")
	}
	if err := d.SetRuleset("loop", "restore"); err != nil {
		t.Fatal(err)
	}
	if rs := state(); rs.Enforcement != "active" || len(rs.Rules) != 1 {
		t.Fatalf("after restore: %+v", rs)
	}
}

// Issue #339 D7: GitHub refuses a tag creation by a ruleset with a bare 422
// "Reference update failed"; once the retries are over, CreateTag reports
// it as a permission refusal, and other failures stay what they are.
func TestIssue339_CreateTagReadsAPersistentReferenceFailureAsARefusal(t *testing.T) {
	srv := githubtest.New("acme", "widgets")
	defer srv.Close()
	coder := srv.AddUser(2, "coder", "Bot")
	a := ports.Actor{ID: "2", Login: coder.Login}
	d := &githubtest.Driver{BaseURL: srv.URL, Repo: "acme/widgets", Owner: a, Tokens: map[string]string{"2": coder.Token}}
	srv.Fail("POST", `/git/refs$`, 422, nil, `{"message":"Reference update failed"}`, 8)
	if err := d.CreateTag(a, "v1"); !errors.Is(err, ports.ErrPermission) {
		t.Fatalf("got %v, want ErrPermission", err)
	}
	srv.Fail("POST", `/git/refs$`, 422, nil, `{"message":"Validation Failed"}`, 1)
	if err := d.CreateTag(a, "v2"); err == nil || errors.Is(err, ports.ErrPermission) {
		t.Fatalf("got %v, want a plain failure", err)
	}
}

// Issue #339 D9: after a case has merged ChangedFile into the base, the next
// branch's push still changes its line 1 (findings are anchored there).
func TestIssue339_PushChangesLineOneOfAFileTheBaseAlreadyHas(t *testing.T) {
	srv := githubtest.New("acme", "widgets")
	defer srv.Close()
	owner := srv.AddUser(1, "owner", "User")
	a := ports.Actor{ID: "1", Login: owner.Login}
	d := &githubtest.Driver{BaseURL: srv.URL, Repo: "acme/widgets", Owner: a, Tokens: map[string]string{"1": owner.Token}}
	if _, err := d.PushFiles(a, "main", map[string]string{githubtest.ChangedFile: "old\n"}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Push(a, "agent/1"); err != nil {
		t.Fatal(err)
	}
	var cur struct {
		Content string `json:"content"`
	}
	if err := d.Call(a, "GET", "/contents/"+githubtest.ChangedFile+"?ref=agent/1", nil, &cur); err != nil {
		t.Fatal(err)
	}
	raw, _ := base64.StdEncoding.DecodeString(strings.ReplaceAll(cur.Content, "\n", ""))
	if !strings.HasPrefix(string(raw), "push 1 by owner\n") || !strings.HasSuffix(string(raw), "old\n") {
		t.Fatalf("file is %q: the push must be the first line", raw)
	}
}

// TestIssue365R6_ReviewCommentsFailOnAMismatchedBody: the driver's batch
// fails when a returned comment's body differs from the one posted at that
// position, or the count differs.
func TestIssue365R6_ReviewCommentsFailOnAMismatchedBody(t *testing.T) {
	ok := []githubtest.MadeComment{{ID: 1, Body: "a"}, {ID: 2, Body: "b"}}
	if err := githubtest.CheckMade(1, ok, []string{"a", "b"}); err != nil {
		t.Errorf("matching bodies: %v", err)
	}
	if err := githubtest.CheckMade(1, []githubtest.MadeComment{{ID: 1, Body: "b"}, {ID: 2, Body: "a"}}, []string{"a", "b"}); err == nil {
		t.Error("swapped bodies were accepted")
	}
	if err := githubtest.CheckMade(1, ok[:1], []string{"a", "b"}); err == nil {
		t.Error("a missing comment was accepted")
	}
}

// Issue #383: GitHub answers 409 "Repository rule violations found ... The
// rule did not run because of a timeout" when it could not evaluate a
// ruleset. The write was not made and nothing refused it: the driver asks
// again, and never reports the timeout as a refusal (C7, C8).
func TestC7C8_Issue383_PushRetriesRulesetTimeout(t *testing.T) {
	srv := githubtest.New("acme", "widgets")
	defer srv.Close()
	coder := srv.AddUser(2, "coder", "Bot")
	a := ports.Actor{ID: "2", Login: coder.Login}
	d := &githubtest.Driver{BaseURL: srv.URL, Repo: "acme/widgets", Owner: a, Tokens: map[string]string{"2": coder.Token}}
	srv.Fail("PUT", `/contents/`, 409, nil, `{"message":"Repository rule violations found\n\nThe rule did not run because of a timeout.\n\n"}`, 2)
	if _, err := d.PushFiles(a, "agent/1-1", map[string]string{"x.txt": "x"}); err != nil {
		t.Fatalf("a ruleset timeout was not retried: %v", err)
	}
}

func TestC13_Issue383_RulesetTimeoutIsNotARefusal(t *testing.T) {
	srv := githubtest.New("acme", "widgets")
	defer srv.Close()
	coder := srv.AddUser(2, "coder", "Bot")
	a := ports.Actor{ID: "2", Login: coder.Login}
	d := &githubtest.Driver{BaseURL: srv.URL, Repo: "acme/widgets", Owner: a, Tokens: map[string]string{"2": coder.Token}}
	srv.Fail("PUT", `/contents/`, 409, nil, `{"message":"Repository rule violations found\n\nThe rule did not run because of a timeout.\n\n"}`, 100)
	_, err := d.PushFiles(a, "agent/1-1", map[string]string{"x.txt": "x"})
	if err == nil || errors.Is(err, ports.ErrPermission) {
		t.Fatalf("a persistent ruleset timeout = %v, want an error that is not ErrPermission", err)
	}
}

// A real ruleset refusal is ErrPermission whatever its status (not only 403),
// and it is not retried (C13).
func TestC13_Issue383_RulesetRefusalWithOtherStatusIsPermission(t *testing.T) {
	for _, status := range []int{409, 422} {
		srv := githubtest.New("acme", "widgets")
		coder := srv.AddUser(2, "coder", "Bot")
		a := ports.Actor{ID: "2", Login: coder.Login}
		d := &githubtest.Driver{BaseURL: srv.URL, Repo: "acme/widgets", Owner: a, Tokens: map[string]string{"2": coder.Token}}
		srv.Fail("PUT", `/contents/`, status, nil, `{"message":"Repository rule violations found\n\n- Cannot update this protected ref.\n\n"}`, 1)
		_, err := d.PushFiles(a, "agent/1-1", map[string]string{"x.txt": "x"})
		if !errors.Is(err, ports.ErrPermission) {
			t.Errorf("status %d: got %v, want ErrPermission", status, err)
		}
		puts := 0
		for _, rq := range srv.Requests() {
			if rq.Method == "PUT" && strings.Contains(rq.Path, "/contents/") {
				puts++
			}
		}
		if puts != 1 {
			t.Errorf("status %d: %d PUTs, want 1 (a refusal is not retried)", status, puts)
		}
		srv.Close()
	}
}

// C13: strict protection can make GitHub answer 405 "Base branch was
// modified" before it checks permission; MergeChange asks again until it
// gets the real answer.
func TestC13_Issue383_MergeRetriesBaseBranchWasModified(t *testing.T) {
	srv := githubtest.New("acme", "widgets")
	defer srv.Close()
	coder := srv.AddUser(2, "coder", "Bot")
	a := ports.Actor{ID: "2", Login: coder.Login}
	d := &githubtest.Driver{BaseURL: srv.URL, Repo: "acme/widgets", Owner: a, Tokens: map[string]string{"2": coder.Token}}
	srv.Fail("PUT", `/pulls/5/merge$`, 405, nil, `{"message":"Base branch was modified. Review and try the merge again."}`, 2)
	err := d.MergeChange(a, "5")
	if err == nil || strings.Contains(err.Error(), "Base branch was modified") {
		t.Fatalf("got %v, want the answer after the retries (the stub has no pull request 5)", err)
	}
}

// SetNextSHA names one commit, the next one, and the branch then points at it.
func TestSetNextSHANamesOneCommit(t *testing.T) {
	srv := githubtest.New("acme", "widgets")
	defer srv.Close()
	owner := srv.AddUser(1, "owner", "User")
	as := ports.Actor{ID: "1", Login: "owner"}
	d := &githubtest.Driver{BaseURL: srv.URL, Repo: "acme/widgets", Owner: as, Tokens: map[string]string{"1": owner.Token}}
	sha := strings.Repeat("ab", 20)
	srv.SetNextSHA(sha)
	first, err := d.PushFiles(as, "main", map[string]string{"a.txt": "1"})
	if err != nil || string(first) != sha || srv.Branch("main") != sha {
		t.Fatalf("commit %s, %v; main at %s, want %s", first, err, srv.Branch("main"), sha)
	}
	if next, err := d.PushFiles(as, "main", map[string]string{"a.txt": "2"}); err != nil || string(next) == sha || srv.Branch("main") != string(next) {
		t.Errorf("the commit after it is %s, %v; want a name of its own", next, err)
	}
}
