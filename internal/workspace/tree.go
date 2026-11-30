package workspace

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"os/exec"
	"strconv"
	"strings"

	"github.com/mayusuk/agent-loop/internal/ports"
)

// TreeFile is one entry of a directory's tree at a commit (#157 D6).
type TreeFile struct {
	// Path is relative to the directory asked for, with "/" separators.
	Path string
	// Mode is 0 for a regular file, fs.ModeSymlink for a symbolic link
	// and fs.ModeIrregular for a submodule.
	Mode fs.FileMode
	Size int64
	// Data is the content of a regular file or the target of a link, at
	// most ports.MaxPlanFile+1 bytes. A submodule has none.
	Data []byte
}

// hasCommit reports whether c is a commit in the run's tree.
func (g *Git) hasCommit(ctx context.Context, d ports.Dir, c ports.Commit) bool {
	if !shaRe.MatchString(string(c)) {
		return false
	}
	_, err := g.git(ctx, d.Path, nil, "cat-file", "-e", string(c)+"^{commit}")
	return err == nil
}

// ChangedPaths returns every path that differs between the merge base of
// base and head, and head (git diff --name-only base...head, with no rename
// detection, #157 D5). A commit the run's tree doesn't have is
// ports.ErrNotFound.
func (g *Git) ChangedPaths(ctx context.Context, d ports.Dir, base, head ports.Commit) ([]string, error) {
	for _, c := range []ports.Commit{base, head} {
		if !g.hasCommit(ctx, d, c) {
			return nil, fmt.Errorf("workspace: commit %s: %w", c, ports.ErrNotFound)
		}
	}
	out, err := g.git(ctx, d.Path, nil, "diff", "--name-only", "--no-renames", "-z", string(base)+"..."+string(head))
	if err != nil {
		return nil, err
	}
	var paths []string
	for _, p := range strings.Split(out, "\x00") {
		if p != "" {
			paths = append(paths, p)
		}
	}
	return paths, nil
}

// TreeFiles returns every entry under dir in commit's tree, recursively and
// sorted by path. A dir that commit doesn't have has none; a commit the
// run's tree doesn't have is ports.ErrNotFound.
func (g *Git) TreeFiles(ctx context.Context, d ports.Dir, commit ports.Commit, dir string) ([]TreeFile, error) {
	dir = strings.Trim(dir, "/")
	if dir == "" || strings.Contains("/"+dir+"/", "/../") {
		return nil, fmt.Errorf("workspace: tree directory %q: %w", dir, ports.ErrConflict)
	}
	if !g.hasCommit(ctx, d, commit) {
		return nil, fmt.Errorf("workspace: commit %s: %w", commit, ports.ErrNotFound)
	}
	out, err := g.git(ctx, d.Path, nil, "ls-tree", "-r", "-l", "-z", "--full-tree", string(commit), "--", dir+"/")
	if err != nil {
		return nil, err
	}
	var files []TreeFile
	for _, ent := range strings.Split(out, "\x00") {
		if ent == "" {
			continue
		}
		meta, p, ok := strings.Cut(ent, "\t")
		f := strings.Fields(meta)
		if !ok || len(f) != 4 {
			return nil, fmt.Errorf("workspace: ls-tree: unexpected entry %q", ent)
		}
		rel, ok := strings.CutPrefix(p, dir+"/")
		if !ok {
			continue
		}
		tf := TreeFile{Path: rel}
		if f[1] == "commit" {
			tf.Mode = fs.ModeIrregular
			files = append(files, tf)
			continue
		}
		if f[0] == "120000" {
			tf.Mode = fs.ModeSymlink
		}
		if tf.Size, err = strconv.ParseInt(f[3], 10, 64); err != nil {
			return nil, fmt.Errorf("workspace: ls-tree: size of %q: %w", p, err)
		}
		if tf.Data, err = g.blob(ctx, d, f[2], ports.MaxPlanFile+1); err != nil {
			return nil, err
		}
		files = append(files, tf)
	}
	return files, nil
}

// blob reads at most limit bytes of the blob obj.
func (g *Git) blob(ctx context.Context, d ports.Dir, obj string, limit int64) ([]byte, error) {
	bin := g.GitPath
	if bin == "" {
		bin = "git"
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "cat-file", "blob", obj)
	cmd.Dir = d.Path
	cmd.Env = gitEnv()
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("workspace: read %s: %w", obj, err)
	}
	data, rerr := io.ReadAll(io.LimitReader(pipe, limit))
	if rerr == nil && int64(len(data)) >= limit {
		cancel() // the rest isn't wanted
		cmd.Wait()
		return data, nil
	}
	if werr := cmd.Wait(); rerr == nil {
		rerr = werr
	}
	if rerr != nil {
		return nil, fmt.Errorf("workspace: read %s: %w", obj, rerr)
	}
	return data, nil
}
