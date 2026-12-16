package githubtest

import (
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
)

// Git references and classic protection as the release gate's setup and
// reset use them: list, read, move and delete refs, and PUT protection.

// refSHA returns the SHA of "heads/x" or "tags/x".
func (s *Server) refSHA(name string) (string, bool) {
	if b, ok := strings.CutPrefix(name, "heads/"); ok {
		sha, ok := s.branches[b]
		return sha, ok
	}
	if t, ok := strings.CutPrefix(name, "tags/"); ok {
		sha, ok := s.tags[t]
		return sha, ok
	}
	return "", false
}

func (s *Server) matchingRefs(_ *User, m []string, _ url.Values, _ map[string]any) response {
	prefix, _ := url.PathUnescape(m[1])
	var names []string
	for b := range s.branches {
		names = append(names, "heads/"+b)
	}
	for t := range s.tags {
		names = append(names, "tags/"+t)
	}
	sort.Strings(names)
	list := []any{}
	for _, n := range names {
		if strings.HasPrefix(n, prefix) {
			sha, _ := s.refSHA(n)
			list = append(list, map[string]any{"ref": "refs/" + n, "object": map[string]any{"sha": sha}})
		}
	}
	return response{list: list}
}

func (s *Server) getRef(_ *User, m []string, _ url.Values, _ map[string]any) response {
	name, _ := url.PathUnescape(m[1])
	sha, ok := s.refSHA(name)
	if !ok {
		return errorResponse(http.StatusNotFound, "Not Found")
	}
	return response{body: map[string]any{"ref": "refs/" + name, "object": map[string]any{"sha": sha}}}
}

// patchRef moves a branch or tag to a commit. Like GitHub, it refuses a
// move that isn't a fast-forward unless force is set.
func (s *Server) patchRef(u *User, m []string, _ url.Values, in map[string]any) response {
	name, _ := url.PathUnescape(m[1])
	if _, ok := s.refSHA(name); !ok {
		return errorResponse(http.StatusNotFound, "Not Found")
	}
	sha, _ := in["sha"].(string)
	c := s.commits[sha]
	if c == nil {
		return errorResponse(http.StatusUnprocessableEntity, "Object does not exist")
	}
	if r, no := s.refused(u, "refs/"+name, "update"); no {
		return r
	}
	force, _ := in["force"].(bool)
	if b, ok := strings.CutPrefix(name, "heads/"); ok {
		if !s.ancestors(sha)[s.branches[b]] {
			if !force {
				return errorResponse(http.StatusUnprocessableEntity, "Update is not a fast forward")
			}
			// Classic protection blocks force pushes unless it allows them,
			// admins included: GitHub refused the release gate owner's
			// force move of main with enforce_admins off (issue #404).
			if b == s.defaultBranch && s.classic && !s.allowForce {
				return errorResponse(http.StatusUnprocessableEntity, "Cannot force-push to this branch")
			}
		}
		s.moveBranch(b, c)
	} else {
		s.tags[strings.TrimPrefix(name, "tags/")] = sha
	}
	return response{body: map[string]any{"ref": "refs/" + name, "object": map[string]any{"sha": sha}}}
}

func (s *Server) deleteRef(u *User, m []string, _ url.Values, _ map[string]any) response {
	name, _ := url.PathUnescape(m[1])
	if _, ok := s.refSHA(name); !ok {
		return errorResponse(http.StatusUnprocessableEntity, "Reference does not exist")
	}
	if r, no := s.refused(u, "refs/"+name, "deletion"); no {
		return r
	}
	if b, ok := strings.CutPrefix(name, "heads/"); ok {
		if b == s.defaultBranch {
			return errorResponse(http.StatusUnprocessableEntity, "Cannot delete the default branch")
		}
		delete(s.branches, b)
	} else {
		delete(s.tags, strings.TrimPrefix(name, "tags/"))
	}
	return response{status: http.StatusNoContent}
}

// putProtection replaces the default branch's classic protection with the
// required status checks in the body.
func (s *Server) putProtection(u *User, m []string, _ url.Values, in map[string]any) response {
	if r, no := s.admin(u); no {
		return r
	}
	name, _ := url.PathUnescape(m[1])
	if name != s.defaultBranch {
		return errorResponse(http.StatusNotFound, "Branch not found")
	}
	s.classic, s.classicChecks, s.strict = true, nil, false
	if rsc, ok := in["required_status_checks"].(map[string]any); ok {
		s.strict, _ = rsc["strict"].(bool)
		cs, _ := rsc["contexts"].([]any)
		for _, c := range cs {
			if v, ok := c.(string); ok {
				s.classicChecks = append(s.classicChecks, v)
			}
		}
	}
	// Like GitHub, a PUT replaces the whole protection: a null or missing
	// required_pull_request_reviews clears the required approvals.
	s.approvals = 0
	if rr, ok := in["required_pull_request_reviews"].(map[string]any); ok {
		n, _ := rr["required_approving_review_count"].(float64)
		s.approvals = int(n)
	}
	s.enforceAdmins, _ = in["enforce_admins"].(bool)
	s.allowForce, _ = in["allow_force_pushes"].(bool)
	return s.getProtection(u, m, nil, nil)
}

// RequiredApprovals returns the approving reviews classic protection requires.
func (s *Server) RequiredApprovals() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.approvals
}

// Tag returns the SHA a tag names, or "".
func (s *Server) Tag(name string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.tags[name]
}

// ClassicChecks returns the required checks of classic protection and
// whether admins are subject to it.
func (s *Server) ClassicChecks() (checks []string, enforceAdmins bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.classicChecks...), s.enforceAdmins
}

func (s *Server) getTopics(_ *User, _ []string, _ url.Values, _ map[string]any) response {
	names := append([]string{}, s.topics...)
	return response{body: map[string]any{"names": names}}
}

// putTopics replaces the repository's topics.
func (s *Server) putTopics(u *User, _ []string, _ url.Values, in map[string]any) response {
	if r, no := s.admin(u); no {
		return r
	}
	s.topics = nil
	names, _ := in["names"].([]any)
	for _, n := range names {
		if v, ok := n.(string); ok {
			s.topics = append(s.topics, v)
		}
	}
	return s.getTopics(u, nil, nil, nil)
}

// Topics returns the repository's topics.
func (s *Server) Topics() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.topics...)
}

// treeSHA names a commit's file snapshot, as git's tree SHA does: equal
// files, equal tree.
func treeSHA(files map[string]string) string {
	names := make([]string, 0, len(files))
	for n := range files {
		names = append(names, n)
	}
	sort.Strings(names)
	h := sha1.New()
	for _, n := range names {
		fmt.Fprintf(h, "%s\x00%s\x00", n, blobSHA(files[n]))
	}
	return hex.EncodeToString(h.Sum(nil))
}

// getGitCommit answers GET /git/commits/{sha}: its tree and parents.
func (s *Server) getGitCommit(_ *User, m []string, _ url.Values, _ map[string]any) response {
	c := s.commits[m[1]]
	if c == nil {
		return errorResponse(http.StatusNotFound, "Not Found")
	}
	parents := []any{}
	for _, p := range c.parents {
		parents = append(parents, map[string]any{"sha": p})
	}
	return response{body: map[string]any{"sha": c.sha, "tree": map[string]any{"sha": treeSHA(c.files)}, "parents": parents}}
}

// createGitCommit answers POST /git/commits: a commit of an existing tree
// on the given parents, which moves no ref.
func (s *Server) createGitCommit(u *User, _ []string, _ url.Values, in map[string]any) response {
	tree, _ := in["tree"].(string)
	var files map[string]string
	for _, c := range s.commits {
		if treeSHA(c.files) == tree {
			files = copyFiles(c.files)
			break
		}
	}
	if files == nil {
		return errorResponse(http.StatusUnprocessableEntity, "Tree SHA does not exist")
	}
	var parents []string
	ps, _ := in["parents"].([]any)
	for _, p := range ps {
		sha, _ := p.(string)
		if s.commits[sha] == nil {
			return errorResponse(http.StatusUnprocessableEntity, "Parent SHA does not exist")
		}
		parents = append(parents, sha)
	}
	c := s.newCommit(parents, files, u)
	return response{status: http.StatusCreated, body: map[string]any{"sha": c.sha, "tree": map[string]any{"sha": tree}}}
}
