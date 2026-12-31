package claude

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// nameChars are the characters of the names agent-loop gives the directories in
// its work area.
const nameChars = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz_.-"

// HiddenPaths returns the permission rules that keep Claude's own reads out of
// what the sandbox denies its commands: for each denied directory of the
// settings file at path that holds allowed paths (the work area), a rule for
// every directory next to the run's own.
//
// What Claude Code itself reads, such as its file tools and CLAUDE.md files,
// follows permission rules, not the sandbox. A deny rule can't have an exception,
// so the rules spell out every name but the run's own, one character at a time
// (TECHNICAL-SPEC §7.2 "The work area", agent-loop work plan #689 D10).
//
// They must be passed with --disallowedTools. In a settings file they would also
// join the sandbox's own list, which macOS then refuses as too long.
func HiddenPaths(path string) ([]string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("sandbox settings %s: cannot read: %v", path, errors.Unwrap(err))
	}
	var s struct {
		Sandbox struct {
			Filesystem struct{ DenyRead, AllowRead []string }
		}
	}
	if err := json.Unmarshal(data, &s); err != nil {
		return nil, fmt.Errorf("sandbox settings %s: invalid JSON: %v", path, err)
	}
	var rules []string
	for _, area := range s.Sandbox.Filesystem.DenyRead {
		own := map[string][]string{} // the names to spare, by directory
		var dirs []string
		for _, p := range s.Sandbox.Filesystem.AllowRead {
			r, err := filepath.Rel(area, p)
			if err != nil || !filepath.IsLocal(r) || r == "." {
				continue
			}
			// The first two levels: <area>/runs/<the run's>.
			dir, parts := area, strings.Split(r, string(filepath.Separator))
			for _, name := range parts[:min(2, len(parts))] {
				if own[dir] == nil {
					dirs = append(dirs, dir)
				}
				if !slices.Contains(own[dir], name) {
					own[dir] = append(own[dir], name)
				}
				dir = filepath.Join(dir, name)
			}
		}
		for _, d := range dirs {
			rules = append(rules, otherNames(d, own[d])...)
		}
	}
	return rules, nil
}

// otherNames returns the Read rules for everything in dir but names.
func otherNames(dir string, names []string) []string {
	var rules []string
	rule := func(name string) { rules = append(rules, "Read(/"+globEscape(dir)+"/"+name+")") }
	seen := map[string]bool{}
	for _, n := range names {
		for i := 0; i <= len(n); i++ {
			prefix := n[:i]
			if seen[prefix] {
				continue
			}
			seen[prefix] = true
			if i > 0 && !slices.Contains(names, prefix) {
				rule(globEscape(prefix)) // a name that is the start of the run's own
			}
			// The characters that go on to one of names. Claude Code compares
			// without regard to case, so both cases are spared.
			next := ""
			for _, m := range names {
				if strings.HasPrefix(m, prefix) && len(m) > i {
					next += strings.ToLower(m[i:i+1]) + strings.ToUpper(m[i:i+1])
				}
			}
			others := strings.Map(func(r rune) rune {
				if strings.ContainsRune(next, r) {
					return -1
				}
				return r
			}, nameChars)
			rule(globEscape(prefix) + "[" + others + "]*")
		}
	}
	return rules
}

// globEscape escapes what has a meaning in a permission rule's path.
var globEscaper = strings.NewReplacer(`\`, `\\`, `*`, `\*`, `?`, `\?`, `[`, `\[`, `]`, `\]`, `!`, `\!`, `(`, `\(`, `)`, `\)`)

func globEscape(s string) string { return globEscaper.Replace(s) }
