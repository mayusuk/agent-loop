package claude

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/mayusuk/agent-loop/handlers/internal/gitx"
)

// Claude Code reads a repository's own configuration from the run's tree. A
// sandboxed run uses only some of it, and starts only after ProjectFiles has gone
// through it (TECHNICAL-SPEC §7.2 "The repository's own Claude Code files",
// agent-loop work plan #689 D8).

// keptSettings are the keys of the repository's settings files that a sandboxed
// run keeps. A nil value keeps the whole key, a map only the keys in it. They
// are listed, not the others, so a key that a later Claude Code adds is left out
// until someone has looked at it.
var keptSettings = map[string]any{
	"permissions": map[string]any{
		"deny": nil, "ask": nil, "disableBypassPermissionsMode": nil,
		"blockReadsOutsideWorkingDirectories": nil, "blockWritesOutsideWorkingDirectories": nil,
	},
	"sandbox": map[string]any{
		"filesystem": map[string]any{"denyRead": nil, "denyWrite": nil},
		"network":    map[string]any{"deniedDomains": nil},
	},
	"model": nil, "effortLevel": nil, "alwaysThinkingEnabled": nil, "outputStyle": nil, "language": nil,
	"attribution": nil, "includeCoAuthoredBy": nil, "includeGitInstructions": nil,
	"claudeMdExcludes": nil, "respectGitignore": nil,
}

// settingsFiles are the repository's settings files in .claude. A clone has the
// local one only when it is committed.
var settingsFiles = []string{"settings.json", "settings.local.json"}

// ProjectFiles leaves only those of the repository's own Claude Code files in the
// run's tree dir that a sandboxed run uses. CLAUDE.md, rules, agents, and skills
// without hooks stay as they are.
//
//   - The settings files keep only keptSettings, and go when nothing is left.
//   - .mcp.json is removed.
//   - A skill or command that declares hooks is removed.
//   - A link in .claude that leads out of the tree is removed.
//   - A link to a skill or command in the tree becomes a copy, so that a run
//     uses the skills it started with.
//
// Git doesn't show or commit the changes (skip-worktree). notes says what was
// changed, for the run log.
func ProjectFiles(ctx context.Context, dir string) (notes []string, err error) {
	root, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, err
	}
	p := &project{root: root}
	if err := p.prepare(); err != nil {
		return nil, fmt.Errorf("the repository's Claude Code files: %w", err)
	}
	if err := p.hide(ctx); err != nil {
		return nil, fmt.Errorf("the repository's Claude Code files: %w", err)
	}
	return p.notes, nil
}

type project struct {
	root    string
	notes   []string
	changed []string // files and links that were changed or removed
	copied  []string // directories that took a link's place
}

func (p *project) rel(path string) string {
	r, err := filepath.Rel(p.root, path)
	if err != nil {
		return path
	}
	return filepath.ToSlash(r)
}

func (p *project) note(path, format string, a ...any) {
	p.notes = append(p.notes, fmt.Sprintf("%q: ", p.rel(path))+fmt.Sprintf(format, a...))
}

// remove deletes the file or link at path.
func (p *project) remove(path, why string) error {
	if err := os.Remove(path); err != nil {
		return err
	}
	p.changed = append(p.changed, path)
	p.note(path, "not used: %s", why)
	return nil
}

func (p *project) prepare() error {
	mcp, fi, err := entry(p.root, ".mcp.json")
	if err != nil {
		return err
	}
	if fi != nil && !fi.IsDir() {
		if err := p.remove(mcp, "a local run starts only your own MCP servers"); err != nil {
			return err
		}
	}
	dot, fi, err := entry(p.root, ".claude")
	if err != nil || fi == nil {
		return err
	}
	if fi.Mode()&fs.ModeSymlink != 0 {
		if err := p.unlink(dot); err != nil {
			return err
		}
	}
	if fi, err := os.Lstat(dot); err != nil || !fi.IsDir() {
		return ignoreMissing(err)
	}
	for _, name := range settingsFiles {
		if err := p.settings(dot, name); err != nil {
			return err
		}
	}
	for _, name := range []string{"skills", "commands"} {
		path, fi, err := entry(dot, name)
		if err != nil {
			return err
		}
		if fi != nil {
			if err := p.skills(path); err != nil {
				return err
			}
		}
	}
	return p.outside(dot)
}

// settings rewrites the settings file name in dot with only keptSettings.
func (p *project) settings(dot, name string) error {
	path, fi, err := entry(dot, name)
	if err != nil || fi == nil || fi.IsDir() {
		return err
	}
	var data []byte
	if target, ok := p.resolve(path); ok {
		if data, err = os.ReadFile(target); err != nil {
			return err
		}
	}
	kept, dropped, err := keepSettings(data)
	if err != nil {
		p.note(path, "not used: %v", err)
	} else if len(dropped) > 0 {
		p.note(path, "these settings are not used: %s", strings.Join(dropped, ", "))
	}
	// Always a new, regular file: never the target of a link.
	if err := os.Remove(path); err != nil {
		return err
	}
	p.changed = append(p.changed, path)
	if len(kept) == 0 {
		return nil // so that git can still merge a change of it
	}
	return os.WriteFile(path, kept, 0o644)
}

// keepSettings returns the settings in data with only keptSettings, or nothing
// when none is left, and the names of the others. Settings that are not a JSON
// object are an error.
func keepSettings(data []byte) (kept []byte, dropped []string, err error) {
	var in map[string]any
	d := json.NewDecoder(bytes.NewReader(data))
	d.UseNumber()
	if err := d.Decode(&in); err != nil || in == nil {
		return nil, nil, errors.New("it is not a JSON object")
	}
	var keep func(in map[string]any, allowed map[string]any, prefix string) map[string]any
	keep = func(in, allowed map[string]any, prefix string) map[string]any {
		out := map[string]any{}
		for k, v := range in {
			sub, ok := allowed[k]
			if !ok {
				dropped = append(dropped, fmt.Sprintf("%q", prefix+k))
				continue
			}
			if sub == nil {
				out[k] = v
			} else if m, ok := v.(map[string]any); ok {
				out[k] = keep(m, sub.(map[string]any), prefix+k+".")
			}
		}
		return out
	}
	out := keep(in, keptSettings, "")
	slices.Sort(dropped)
	if len(out) == 0 {
		return nil, dropped, nil
	}
	kept, err = json.MarshalIndent(out, "", "  ")
	return append(kept, '\n'), dropped, err
}

// skills goes through .claude/skills or .claude/commands at path: links become
// copies, and a Markdown file whose front matter declares hooks is removed.
func (p *project) skills(path string) error {
	fi, err := os.Lstat(path)
	if err != nil {
		return ignoreMissing(err)
	}
	if fi.Mode()&fs.ModeSymlink != 0 {
		if err := p.unlink(path); err != nil {
			return err
		}
		if fi, err = os.Lstat(path); err != nil {
			return ignoreMissing(err)
		}
	}
	if fi.IsDir() {
		es, err := os.ReadDir(path)
		if err != nil {
			return err
		}
		for _, e := range es {
			if err := p.skills(filepath.Join(path, e.Name())); err != nil {
				return err
			}
		}
		return nil
	}
	if !fi.Mode().IsRegular() || !strings.EqualFold(filepath.Ext(path), ".md") {
		return nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if declaresHooks(data) {
		return p.remove(path, "it declares hooks, and a local run uses only your own")
	}
	return nil
}

// declaresHooks reports whether a skill's front matter may declare hooks. It
// doesn't parse the YAML: the word anywhere in it counts, and so does a
// backslash, because of YAML's escapes. The front matter ends at a line that is
// exactly "---", as in Claude Code.
func declaresHooks(data []byte) bool {
	text := strings.TrimPrefix(string(data), "\ufeff")
	first, rest, _ := strings.Cut(text, "\n")
	if !strings.HasPrefix(strings.TrimSpace(first), "---") {
		return false
	}
	var front strings.Builder
	front.WriteString(first)
	for line := range strings.Lines(rest) {
		if strings.TrimSuffix(line, "\n") == "---" {
			break
		}
		front.WriteString(line)
	}
	return strings.Contains(strings.ToLower(front.String()), "hooks") || strings.Contains(front.String(), `\`)
}

// outside removes the links under dir that lead out of the tree.
func (p *project) outside(dir string) error {
	return filepath.WalkDir(dir, func(path string, e fs.DirEntry, err error) error {
		if err != nil || e.Type()&fs.ModeSymlink == 0 {
			return err
		}
		if _, ok := p.resolve(path); ok {
			return nil
		}
		return p.remove(path, "it links out of the repository")
	})
}

// resolve returns what the file or link at path leads to. ok is false when that
// doesn't exist, or is outside the tree, in its .git, or the tree itself.
func (p *project) resolve(path string) (target string, ok bool) {
	target, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", false
	}
	r, err := filepath.Rel(p.root, target)
	if err != nil || !filepath.IsLocal(r) || r == "." {
		return "", false
	}
	first, _, _ := strings.Cut(filepath.ToSlash(r), "/")
	return target, !strings.EqualFold(first, ".git")
}

// maxCopy bounds what the copies of linked skills take, in files.
const maxCopy = 5000

// unlink puts a copy of what the link at path leads to in its place, or removes
// the link when that is outside the tree. Links in the copied directory are
// followed in the same way, but not those in a directory reached through one:
// they could go round in circles.
func (p *project) unlink(path string) error {
	target, ok := p.resolve(path)
	if !ok {
		return p.remove(path, "it links out of the repository")
	}
	if within(target, path) {
		return p.remove(path, "it links to a directory that holds it")
	}
	if err := os.Remove(path); err != nil {
		return err
	}
	p.changed = append(p.changed, path)
	if fi, err := os.Stat(target); err != nil {
		return err
	} else if fi.IsDir() {
		p.copied = append(p.copied, path)
	}
	n := 0
	return p.copy(target, path, 1, &n)
}

func (p *project) copy(src, dst string, links int, n *int) error {
	fi, err := os.Lstat(src)
	if err != nil {
		return err
	}
	if *n++; *n > maxCopy {
		return fmt.Errorf("%q links to more than %d files", p.rel(dst), maxCopy)
	}
	switch {
	case fi.Mode()&fs.ModeSymlink != 0:
		target, ok := p.resolve(src)
		if !ok || links == 0 || within(target, src) {
			p.note(dst, "not used: it links out of the repository, or through too many links")
			return nil
		}
		return p.copy(target, dst, links-1, n)
	case fi.IsDir():
		if err := os.Mkdir(dst, 0o755); err != nil {
			return err
		}
		es, err := os.ReadDir(src)
		if err != nil {
			return err
		}
		for _, e := range es {
			if err := p.copy(filepath.Join(src, e.Name()), filepath.Join(dst, e.Name()), links, n); err != nil {
				return err
			}
		}
	case fi.Mode().IsRegular():
		data, err := os.ReadFile(src)
		if err != nil {
			return err
		}
		return os.WriteFile(dst, data, fi.Mode().Perm())
	}
	return nil
}

// hide keeps the changes out of git status and out of the agent's commits.
func (p *project) hide(ctx context.Context) error {
	if len(p.copied) > 0 {
		out, err := gitx.Git(ctx, p.root, "rev-parse", "--path-format=absolute", "--git-path", "info/exclude")
		if err != nil {
			return err
		}
		exclude := strings.TrimSuffix(string(out), "\n")
		if err := os.MkdirAll(filepath.Dir(exclude), 0o755); err != nil {
			return err
		}
		f, err := os.OpenFile(exclude, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			return err
		}
		for _, d := range p.copied {
			fmt.Fprintf(f, "\n/%s/\n", ignoreEscaper.Replace(p.rel(d)))
		}
		if err := f.Close(); err != nil {
			return err
		}
	}
	if len(p.changed) == 0 {
		return nil
	}
	args := []string{"ls-files", "-z", "--"}
	for _, c := range p.changed {
		// On a disk that ignores case, git may know the file by another case.
		args = append(args, ":(top,literal,icase)"+p.rel(c))
	}
	out, err := gitx.Git(ctx, p.root, args...)
	if err != nil {
		return err
	}
	args = []string{"update-index", "--skip-worktree", "--"}
	n := len(args)
	for _, f := range strings.Split(string(out), "\x00") {
		if f != "" {
			args = append(args, f)
		}
	}
	if len(args) == n {
		return nil
	}
	_, err = gitx.Git(ctx, p.root, args...)
	return err
}

// ignoreEscaper escapes a path for a line of a gitignore file.
var ignoreEscaper = strings.NewReplacer(`\`, `\\`, `*`, `\*`, `?`, `\?`, `[`, `\[`, ` `, `\ `)

// entry finds name in dir as Claude Code would open it, and returns its path as
// it is on disk, which on a disk that ignores case may be spelled differently.
// fi is nil when there is none.
func entry(dir, name string) (path string, fi fs.FileInfo, err error) {
	fi, err = os.Lstat(filepath.Join(dir, name))
	if err != nil {
		return "", nil, ignoreMissing(err)
	}
	es, err := os.ReadDir(dir)
	if err != nil {
		return "", nil, err
	}
	for _, e := range es {
		if i, err := e.Info(); err == nil && os.SameFile(i, fi) && (e.Name() == name || strings.EqualFold(e.Name(), name)) {
			return filepath.Join(dir, e.Name()), fi, nil
		}
	}
	return filepath.Join(dir, name), fi, nil
}

// within reports whether path is dir or in it.
func within(dir, path string) bool {
	r, err := filepath.Rel(dir, path)
	return err == nil && filepath.IsLocal(r)
}

func ignoreMissing(err error) error {
	if os.IsNotExist(err) {
		return nil
	}
	return err
}
