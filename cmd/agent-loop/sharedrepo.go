package main

import (
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/mayusuk/agent-loop/internal/ports"
	"github.com/mayusuk/agent-loop/internal/profile"
)

// Two projects can't share a repository, as tracker or as code host: they would
// fight over the same labels and branches (PRODUCT-SPEC FR-15 AC7).

// sharedRepoError is a repository that two projects use.
type sharedRepoError struct {
	a, b string // the projects, in name order
	repo string
}

func newSharedRepoError(p, q, repo string) sharedRepoError {
	return sharedRepoError{a: min(p, q), b: max(p, q), repo: repo}
}

func (e sharedRepoError) Error() string {
	return fmt.Sprintf("projects %s and %s both use the repository %s, and two projects can't share one", e.a, e.b, e.repo)
}

// sharedRepoFix is what the owner can do about a sharedRepoError.
const sharedRepoFix = "change the repository in one's profile, or remove one with agent-loop project remove <project>"

// reposOf are the repositories that a project works on.
func reposOf(p *profile.Profile) []string {
	return []string{p.Tracker.Repo, p.CodeHost.Repo}
}

// sharedRepo is the first of repos that is also in others, in any letter case,
// or "".
func sharedRepo(repos, others []string) string {
	for _, r := range repos {
		if slices.ContainsFunc(others, func(o string) bool { return strings.EqualFold(r, o) }) {
			return r
		}
	}
	return ""
}

// refuseSharedRepos prints every pair of registered projects that share a
// repository, and reports whether there is one. A project whose profile can't be
// read isn't compared (#665 D10).
func refuseSharedRepos(dep *profile.Deployment, command string, stderr io.Writer) bool {
	type project struct {
		name  string
		repos []string
	}
	var read []project
	found := false
	for _, name := range dep.ProjectNames() {
		prof, err := profile.LoadProfile(dep.Projects[name].Profile, dep)
		if err != nil {
			continue
		}
		p := project{name, reposOf(prof)}
		for _, q := range read {
			if repo := sharedRepo(p.repos, q.repos); repo != "" {
				found = true
				fmt.Fprintf(stderr, "agent-loop %s: %v: %s\n", command, newSharedRepoError(q.name, p.name, repo), sharedRepoFix)
			}
		}
		read = append(read, p)
	}
	return found
}

// repoUser is the registered project, among those that other accepts, that uses
// one of the repositories, and which one it is. Both are empty when there is
// none.
func repoUser(dep *profile.Deployment, repos []string, other func(name string) bool) (user, repo string) {
	for _, name := range dep.ProjectNames() {
		if !other(name) {
			continue
		}
		prof, err := profile.LoadProfile(dep.Projects[name].Profile, dep)
		if err != nil {
			continue
		}
		if repo := sharedRepo(repos, reposOf(prof)); repo != "" {
			return name, repo
		}
	}
	return "", ""
}

// repoProblem is the validation error of a project whose repository another
// registered project uses, or nil.
func repoProblem(lp *localProject) []ports.Problem {
	user, repo := repoUser(lp.dep, reposOf(lp.prof), func(name string) bool { return name != lp.name })
	if user == "" {
		return nil
	}
	return []ports.Problem{{Severity: ports.SeverityError, Code: "repository_shared", Message: newSharedRepoError(lp.name, user, repo).Error(), Hint: sharedRepoFix}}
}

// repoServed is the error for a project that this worker can't open because it
// already serves another one on the repository. The worker compares with the
// profiles it opened, since those are what it works on until it restarts
// (TECHNICAL-SPEC §6.4 "Two projects on one repository").
func repoServed(name string, prof *profile.Profile, served []workerProject) error {
	for _, s := range served {
		if repo := sharedRepo(reposOf(prof), reposOf(s.prof)); repo != "" {
			return fmt.Errorf("%w: %s. This worker serves %s on it: if you changed that profile since, restart the worker", newSharedRepoError(name, s.name, repo), sharedRepoFix, s.name)
		}
	}
	return nil
}

// repoFree refuses a project that init would register on a repository that
// another registered project uses: the checkout's own, or one that its profile
// names. Another project is one with another name or another profile, so a second
// checkout of a repository isn't the first one's project
// (INTEGRATION-SPEC §12.2 step 1).
func repoFree(dep *profile.Deployment, name, profPath, repo string, prof *profile.Profile) error {
	repos := []string{repo}
	if prof != nil {
		repos = append(repos, reposOf(prof)...)
	}
	user, repo := repoUser(dep, repos, func(other string) bool {
		return other != name || dep.Projects[other].Profile != profPath
	})
	if user == "" {
		return nil
	}
	at := dep.Projects[user].Profile
	hint := ""
	if at == profPath {
		hint = ": to set that project up again, run init with --name " + user
	}
	return fmt.Errorf("the repository %s is already used by project %s (%s), and two projects can't share one%s", repo, user, at, hint)
}
