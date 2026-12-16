package releasegate

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

// ErrNotFound is returned for a GitHub 404.
var ErrNotFound = errors.New("not found")

// Repo is one repository's REST API, called with the owner's token. It is
// the only GitHub client in this package; tests point it at githubtest.
type Repo struct {
	API   string // the API base, such as https://api.github.com
	Full  string // owner/name
	Token string
	HTTP  *http.Client // a 30 s client when nil
}

func (r *Repo) call(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimSuffix(r.API, "/")+"/repos/"+r.Full+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+r.Token)
	req.Header.Set("Accept", "application/vnd.github+json")
	hc := r.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 30 * time.Second}
	}
	resp, err := hc.Do(req)
	if err != nil {
		return fmt.Errorf("%s %s: %w", method, path, err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return fmt.Errorf("%s %s on %s: %w", method, path, r.Full, ErrNotFound)
	case resp.StatusCode >= 300:
		// The body is GitHub's message, never a credential.
		return fmt.Errorf("%s %s on %s: %s: %.200s", method, path, r.Full, resp.Status, data)
	}
	if out != nil && len(data) > 0 {
		return json.Unmarshal(data, out)
	}
	return nil
}

// list reads every page of a list endpoint.
func (r *Repo) list(ctx context.Context, path string, each func(json.RawMessage) error) error {
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	for page := 1; ; page++ {
		var items []json.RawMessage
		if err := r.call(ctx, http.MethodGet, fmt.Sprintf("%s%sper_page=100&page=%d", path, sep, page), nil, &items); err != nil {
			return err
		}
		for _, it := range items {
			if err := each(it); err != nil {
				return err
			}
		}
		if len(items) < 100 {
			return nil
		}
	}
}

// File returns a file's content and blob SHA on the default branch. A file
// that isn't there is ErrNotFound.
func (r *Repo) File(ctx context.Context, path string) (content, sha string, err error) {
	var f struct {
		Content string `json:"content"`
		SHA     string `json:"sha"`
	}
	if err := r.call(ctx, http.MethodGet, "/contents/"+escapePath(path), nil, &f); err != nil {
		return "", "", err
	}
	raw, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(f.Content, "\n", ""))
	if err != nil {
		return "", "", fmt.Errorf("%s on %s: %w", path, r.Full, err)
	}
	return string(raw), f.SHA, nil
}

// PutFile commits a file to the default branch, replacing the blob oldSHA
// (empty for a new file).
func (r *Repo) PutFile(ctx context.Context, path, content, oldSHA string) error {
	in := map[string]any{"message": "release gate seed: " + path, "content": base64.StdEncoding.EncodeToString([]byte(content))}
	if oldSHA != "" {
		in["sha"] = oldSHA
	}
	return r.call(ctx, http.MethodPut, "/contents/"+escapePath(path), in, nil)
}

func escapePath(p string) string {
	parts := strings.Split(p, "/")
	for i, s := range parts {
		parts[i] = url.PathEscape(s)
	}
	return strings.Join(parts, "/")
}

// Ref returns the SHA of "heads/x" or "tags/x", or ErrNotFound.
func (r *Repo) Ref(ctx context.Context, name string) (string, error) {
	var ref struct {
		Object struct {
			SHA string `json:"sha"`
		} `json:"object"`
	}
	if err := r.call(ctx, http.MethodGet, "/git/ref/"+name, nil, &ref); err != nil {
		return "", err
	}
	return ref.Object.SHA, nil
}

// SetRef points "heads/x" or "tags/x" at sha, creating the ref when it is
// absent and forcing the move when it isn't.
func (r *Repo) SetRef(ctx context.Context, name, sha string) error {
	if _, err := r.Ref(ctx, name); errors.Is(err, ErrNotFound) {
		return r.call(ctx, http.MethodPost, "/git/refs", map[string]any{"ref": "refs/" + name, "sha": sha}, nil)
	} else if err != nil {
		return err
	}
	return r.call(ctx, http.MethodPatch, "/git/refs/"+name, map[string]any{"sha": sha, "force": true}, nil)
}

// FastForward moves "heads/x" to sha without force: GitHub refuses it unless
// sha has the branch's tip as an ancestor.
func (r *Repo) FastForward(ctx context.Context, name, sha string) error {
	return r.call(ctx, http.MethodPatch, "/git/refs/"+name, map[string]any{"sha": sha, "force": false}, nil)
}

// CommitTree returns the tree SHA of a commit.
func (r *Repo) CommitTree(ctx context.Context, sha string) (string, error) {
	var c struct {
		Tree struct {
			SHA string `json:"sha"`
		} `json:"tree"`
	}
	if err := r.call(ctx, http.MethodGet, "/git/commits/"+sha, nil, &c); err != nil {
		return "", err
	}
	return c.Tree.SHA, nil
}

// CreateCommit creates a commit of an existing tree on parents, moving no
// ref, and returns its SHA.
func (r *Repo) CreateCommit(ctx context.Context, message, tree string, parents []string) (string, error) {
	var c struct {
		SHA string `json:"sha"`
	}
	if err := r.call(ctx, http.MethodPost, "/git/commits", map[string]any{"message": message, "tree": tree, "parents": parents}, &c); err != nil {
		return "", err
	}
	return c.SHA, nil
}

// DeleteBranch deletes a branch.
func (r *Repo) DeleteBranch(ctx context.Context, name string) error {
	return r.call(ctx, http.MethodDelete, "/git/refs/heads/"+name, nil, nil)
}

// Branches returns the names of the branches that start with prefix.
func (r *Repo) Branches(ctx context.Context, prefix string) ([]string, error) {
	var out []string
	err := r.list(ctx, "/git/matching-refs/heads/"+prefix, func(raw json.RawMessage) error {
		var ref struct {
			Ref string `json:"ref"`
		}
		if err := json.Unmarshal(raw, &ref); err != nil {
			return err
		}
		out = append(out, strings.TrimPrefix(ref.Ref, "refs/heads/"))
		return nil
	})
	return out, err
}

// Protect puts classic protection on the default branch: it requires the
// status checks, requires branches to be up to date (strict, INTEGRATION-SPEC
// §9.7, the setting init turns on) and leaves admins free to bypass it
// (release-gate plan D9). A PUT replaces the whole protection, so strict must
// be sent as true or every restore turns it off (issue #371).
func (r *Repo) Protect(ctx context.Context, branch string, checks []string) error {
	return r.call(ctx, http.MethodPut, "/branches/"+url.PathEscape(branch)+"/protection", map[string]any{
		"required_status_checks":        map[string]any{"strict": true, "contexts": checks},
		"enforce_admins":                false,
		"allow_force_pushes":            false,
		"required_pull_request_reviews": nil,
		"restrictions":                  nil,
	}, nil)
}

// Topics returns the repository's topics.
func (r *Repo) Topics(ctx context.Context) ([]string, error) {
	var out struct {
		Names []string `json:"names"`
	}
	if err := r.call(ctx, http.MethodGet, "/topics", nil, &out); err != nil {
		return nil, err
	}
	return out.Names, nil
}

// AddTopic adds a topic and keeps the others.
func (r *Repo) AddTopic(ctx context.Context, topic string) error {
	have, err := r.Topics(ctx)
	if err != nil {
		return err
	}
	if slices.Contains(have, topic) {
		return nil
	}
	return r.call(ctx, http.MethodPut, "/topics", map[string]any{"names": append(have, topic)}, nil)
}

// Item is an issue or a pull request.
type Item struct {
	Number int
	Pull   bool
	Labels []string
}

// Items lists issues and pull requests in a state ("open" or "closed").
func (r *Repo) Items(ctx context.Context, state string) ([]Item, error) {
	var out []Item
	err := r.list(ctx, "/issues?state="+state, func(raw json.RawMessage) error {
		var v struct {
			Number int `json:"number"`
			Pull   *struct {
			} `json:"pull_request"`
			Labels []struct {
				Name string `json:"name"`
			} `json:"labels"`
		}
		if err := json.Unmarshal(raw, &v); err != nil {
			return err
		}
		it := Item{Number: v.Number, Pull: v.Pull != nil}
		for _, l := range v.Labels {
			it.Labels = append(it.Labels, l.Name)
		}
		out = append(out, it)
		return nil
	})
	return out, err
}

// Close closes an issue or a pull request.
func (r *Repo) Close(ctx context.Context, it Item) error {
	if it.Pull {
		return r.call(ctx, http.MethodPatch, fmt.Sprintf("/pulls/%d", it.Number), map[string]any{"state": "closed"}, nil)
	}
	return r.call(ctx, http.MethodPatch, fmt.Sprintf("/issues/%d", it.Number), map[string]any{"state": "closed", "state_reason": "not_planned"}, nil)
}

// RemoveLabel removes a label from an issue or a pull request.
func (r *Repo) RemoveLabel(ctx context.Context, number int, label string) error {
	return r.call(ctx, http.MethodDelete, fmt.Sprintf("/issues/%d/labels/%s", number, url.PathEscape(label)), nil, nil)
}

// Collaborator is an account with access to the repository.
type Collaborator struct {
	Login string
	Push  bool
}

// Collaborators lists the accounts with access.
func (r *Repo) Collaborators(ctx context.Context) ([]Collaborator, error) {
	var out []Collaborator
	err := r.list(ctx, "/collaborators", func(raw json.RawMessage) error {
		var v struct {
			Login       string `json:"login"`
			Permissions struct {
				Push bool `json:"push"`
			} `json:"permissions"`
		}
		if err := json.Unmarshal(raw, &v); err != nil {
			return err
		}
		out = append(out, Collaborator{Login: v.Login, Push: v.Permissions.Push})
		return nil
	})
	return out, err
}

// Exists reports whether the repository exists.
func (r *Repo) Exists(ctx context.Context) (bool, error) {
	err := r.call(ctx, http.MethodGet, "", nil, nil)
	if errors.Is(err, ErrNotFound) {
		return false, nil
	}
	return err == nil, err
}
