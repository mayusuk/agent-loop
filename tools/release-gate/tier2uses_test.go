package main

import (
	"testing"

	"github.com/mayusuk/agent-loop/internal/ports"
	"github.com/mayusuk/agent-loop/internal/secrets"
)

// #322: tier 2's CODER token was minted with the push use (pull_requests
// read), so OpenChange got 403. Each identity needs its worker scope.
func TestI322_Tier2MintsEachIdentityWithItsWorkerScope(t *testing.T) {
	want := map[string]struct {
		id  ports.Identity
		use secrets.Use
	}{
		"CODER":    {ports.IdentityCoder, secrets.UseCoderWorker},
		"REVIEWER": {ports.IdentityReviewer, secrets.UseReviewerWorker},
		"LOOP":     {ports.IdentityLoop, secrets.UseLoop},
	}
	if len(tier2Uses) != len(want) {
		t.Fatalf("tier 2 mints %d tokens, want %d", len(tier2Uses), len(want))
	}
	for _, a := range tier2Uses {
		w, ok := want[a.role]
		if !ok || a.id != w.id || a.use != w.use {
			t.Errorf("%s: identity %s use %s, want %s %s", a.role, a.id, a.use, w.id, w.use)
		}
	}
}

func TestI322_Tier2CoderScopeCanOpenAChangeAndPush(t *testing.T) {
	for _, a := range tier2Uses {
		if a.role != "CODER" {
			continue
		}
		_, scope, err := secrets.ScopeFor(a.use, "o/r")
		if err != nil {
			t.Fatal(err)
		}
		if scope.Permissions["pull_requests"] != "write" || scope.Permissions["contents"] != "write" {
			t.Errorf("CODER scope %v lacks pull_requests/contents write", scope.Permissions)
		}
	}
}
