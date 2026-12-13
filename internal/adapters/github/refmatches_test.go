package github

import "testing"

// TestI329_RefMatchesFollowsGitHub: a trailing ** not followed by / behaves
// like *, and **/ spans zero or more segments (live probes, work plan #329
// D3, which corrects #71 D2).
func TestI329_RefMatchesFollowsGitHub(t *testing.T) {
	for _, tc := range []struct {
		p, ref string
		want   bool
	}{
		{"refs/heads/agent/**", "refs/heads/agent/x", true},
		{"refs/heads/agent/**", "refs/heads/agent/plan/x", false},
		{"refs/heads/agent/**", "refs/heads/agent/a/b/c", false},
		{"refs/heads/agent/**/*", "refs/heads/agent/x", true},
		{"refs/heads/agent/**/*", "refs/heads/agent/plan/x", true},
		{"refs/heads/agent/**/*", "refs/heads/agent/a/b/c", true},
		{"refs/heads/agent/**/*", "refs/heads/main", false},
		{"refs/tags/**", "refs/tags/v1", true},
		{"refs/tags/**", "refs/tags/rel/v1", false},
		{"refs/tags/**/*", "refs/tags/rel/v1", true},
		{"refs/heads/**/main", "refs/heads/main", true},
		{"refs/heads/**/main", "refs/heads/a/main", true},
		{"~ALL", "refs/heads/agent/plan/x", true},
	} {
		if got := refMatches(tc.p, tc.ref); got != tc.want {
			t.Errorf("refMatches(%q, %q) = %v, want %v", tc.p, tc.ref, got, tc.want)
		}
	}
}
