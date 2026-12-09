package main

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// credentialShape matches anything shaped like a GitHub token, a private key
// or an Anthropic API key (work plan #274 D9).
var credentialShape = regexp.MustCompile(`gh[pousr]_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,}|-----BEGIN [A-Z ]*PRIVATE KEY-----|sk-ant-[A-Za-z0-9_-]{10,}`)

// credentialCheck is the step-8 check shared by the live scenario and the
// real-delivery test (PRODUCT-SPEC §8 item 7): no log, run log or posted text
// holds a known token or anything shaped like one.
type credentialCheck struct {
	Files  []string // log files
	Dirs   []string // directories of run logs; a handler's own "out" directory is skipped
	Tokens []string // the values that must not appear
	// MinTokens is how many known tokens the check needs to prove anything.
	MinTokens int
	TooFew    string
	Texts     map[string]string // posted texts, by where they were posted
}

// run checks every source, fails the test for each leak and returns how many
// sources it checked.
func (c credentialCheck) run(t *testing.T) int {
	t.Helper()
	if len(c.Tokens) < c.MinTokens {
		t.Fatal(c.TooFew)
	}
	leaks, n := c.find()
	for _, l := range leaks {
		t.Error(l)
	}
	return n
}

// find returns what leaked, and how many sources it read.
func (c credentialCheck) find() (leaks []string, n int) {
	files := append([]string(nil), c.Files...)
	for _, dir := range c.Dirs {
		filepath.Walk(dir, func(p string, fi os.FileInfo, err error) error {
			if err == nil && fi.IsDir() && fi.Name() == "out" {
				return filepath.SkipDir // the handler's own files (work plan #25 D5)
			}
			if err == nil && !fi.IsDir() {
				files = append(files, p)
			}
			return nil
		})
	}
	sources := map[string]string{}
	for k, v := range c.Texts {
		sources[k] = v
	}
	for _, f := range files {
		if data, err := os.ReadFile(f); err == nil {
			sources[f] = string(data)
		}
	}
	for name, text := range sources {
		if credentialShape.MatchString(text) {
			leaks = append(leaks, name+" has a credential-shaped string")
		}
		for _, tok := range c.Tokens {
			if tok != "" && strings.Contains(text, tok) {
				leaks = append(leaks, name+" has a token")
			}
		}
	}
	slices.Sort(leaks)
	return leaks, len(sources)
}

// TestScenario11_1_LiveCredentialCheckFindsLeaks proves the shared check
// finds a known token, a token-shaped string and an Anthropic key, in a log
// or a posted text, skips a handler's out directory, and passes clean
// sources.
func TestScenario11_1_LiveCredentialCheckFindsLeaks(t *testing.T) {
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "run1", "out"), 0o755)
	os.WriteFile(filepath.Join(dir, "run1", "out", "q.md"), []byte("token=known-secret-value"), 0o644)
	os.WriteFile(filepath.Join(dir, "run1", "log"), []byte("clean"), 0o644)
	c := credentialCheck{Dirs: []string{dir}, Tokens: []string{"known-secret-value"}, MinTokens: 1,
		Texts: map[string]string{"item 1": "no secrets here"}}
	if leaks, n := c.find(); len(leaks) != 0 || n != 2 {
		t.Fatalf("clean sources: leaks %v, checked %d, want none and 2 (the out directory is the handler's)", leaks, n)
	}
	os.WriteFile(filepath.Join(dir, "run1", "log"), []byte("has known-secret-value in it"), 0o644)
	c.Texts = map[string]string{
		"ghp":       "ghp_" + strings.Repeat("a", 24),
		"anthropic": "key sk-ant-api03-abcdefghijkl",
		"pem":       "-----BEGIN RSA PRIVATE KEY-----",
		"fine":      "ordinary text",
	}
	leaks, _ := c.find()
	want := []string{"anthropic has a credential-shaped string", "ghp has a credential-shaped string", "pem has a credential-shaped string", filepath.Join(dir, "run1", "log") + " has a token"}
	slices.Sort(want)
	if !slices.Equal(leaks, want) {
		t.Fatalf("leaks %v, want %v", leaks, want)
	}
}
