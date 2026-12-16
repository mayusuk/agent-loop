package github_test

import (
	"context"
	"testing"

	"github.com/mayusuk/agent-loop/internal/adapters/github"
	"github.com/mayusuk/agent-loop/internal/adapters/github/githubtest"
	"github.com/mayusuk/agent-loop/internal/ports"
)

// TestFR1AC4_ResolveBaseBranch: an empty base_branch is the repository's
// default branch, whatever it is called; an explicit one wins and costs no
// read (#389).
func TestFR1AC4_ResolveBaseBranch(t *testing.T) {
	srv := githubtest.New("acme", "widgets")
	t.Cleanup(srv.Close)
	u := srv.AddUser(1001, "owner", "User")
	c, err := github.NewClient(github.ClientConfig{BaseURL: srv.URL, Repo: "acme/widgets",
		Tokens: map[ports.Identity]github.TokenSource{ports.IdentityLoop: github.StaticToken(u.Token)}})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, tc := range []struct{ name, def, configured, want string }{
		{"empty on main", "main", "", "main"},
		{"empty on trunk", "trunk", "", "trunk"},
		{"explicit wins", "trunk", "develop", "develop"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv.SetDefaultBranch(tc.def)
			before := len(srv.Requests())
			got, err := github.ResolveBaseBranch(ctx, c, tc.configured)
			if err != nil || got != tc.want {
				t.Fatalf("got %q, %v; want %q", got, err, tc.want)
			}
			if tc.configured != "" && len(srv.Requests()) != before {
				t.Error("an explicit base branch read the repository")
			}
		})
	}
}
