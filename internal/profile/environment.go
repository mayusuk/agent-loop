package profile

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

// The project validate codes for the environment (TECHNICAL-SPEC §11
// "Validating the environment").
const (
	CodeEnvironmentBase    = "environment_base"
	CodeEnvironmentMissing = "environment_missing"
	CodeDockerfileMissing  = "dockerfile_missing"
)

// environment builds [environment]. The schema has checked the values.
func environment(r *rawEnvironment, ps *problems) Environment {
	if r == nil {
		return Environment{}
	}
	e := Environment{Dockerfile: path.Clean(r.Dockerfile), Check: slices.Clone(r.Check), MaxFixes: num(r.MaxFixes, DefaultMaxEnvironmentFixes)}
	if e.Dockerfile == "." || strings.HasSuffix(r.Dockerfile, "/") {
		ps.add("environment.dockerfile", fmt.Sprintf("%q is a directory, not a Dockerfile", r.Dockerfile))
	}
	// The default is the Dockerfile's directory (TECHNICAL-SPEC §13).
	e.Context = path.Clean(str(r.Context, path.Dir(e.Dockerfile)))
	return e
}

// EnvironmentProblem is one thing wrong with the environment's files.
type EnvironmentProblem struct {
	Code string // CodeEnvironmentBase or CodeDockerfileMissing
	Key  string // the profile key, "environment.dockerfile" or "environment.context"
	// Line is the Dockerfile's line for CodeEnvironmentBase, else 0.
	Line    int
	Message string
	// Absent is true when the repository has nothing at the path, and false
	// when what is there, a symbolic link for example, can't be used.
	Absent bool
}

// CheckTree checks the environment against the repository tree at root: the
// Dockerfile is a regular file and the context a directory, both reached
// with no symbolic link below root, and the Dockerfile follows the base rule
// (TECHNICAL-SPEC §7.2). It returns the base image reference when there is
// no problem. It contacts nothing. A caller that already has the
// Dockerfile's content calls CheckDockerfile.
func (e Environment) CheckTree(root string) (base string, probs []EnvironmentProblem) {
	missing := func(key string, err error) {
		var absent absentError
		probs = append(probs, EnvironmentProblem{Code: CodeDockerfileMissing, Key: key, Message: err.Error(), Absent: errors.As(err, &absent)})
	}
	if err := checkRepoFile(root, e.Dockerfile, false); err != nil {
		missing("environment.dockerfile", err)
	} else if data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(e.Dockerfile))); err != nil {
		missing("environment.dockerfile", fmt.Errorf("%s can't be read: %w", e.Dockerfile, err))
	} else if base, err = CheckDockerfile(data); err != nil {
		p := EnvironmentProblem{Code: CodeEnvironmentBase, Key: "environment.dockerfile", Line: 1, Message: err.Error()}
		var re *BaseRuleError
		if errors.As(err, &re) {
			p.Line, p.Message = re.Line, re.Message
		}
		probs = append(probs, p)
	}
	if err := checkRepoFile(root, e.Context, true); err != nil {
		missing("environment.context", err)
	}
	if len(probs) > 0 {
		return "", probs
	}
	return base, nil
}

// absentError says that the repository has nothing at a path. A symbolic link
// on the way is something, wherever it leads.
type absentError string

func (e absentError) Error() string { return string(e) }

// checkRepoFile checks that rel, a cleaned slash path, is a directory (dir)
// or a regular file inside root, with no symbolic link on the way.
func checkRepoFile(root, rel string, dir bool) error {
	if !filepath.IsLocal(filepath.FromSlash(rel)) {
		return fmt.Errorf("%s isn't inside the repository", rel)
	}
	cur := root
	parts := strings.Split(rel, "/")
	for i, part := range parts {
		cur = filepath.Join(cur, part)
		fi, err := os.Lstat(cur)
		at := strings.Join(parts[:i+1], "/")
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return absentError(fmt.Sprintf("%s doesn't exist in the repository", rel))
		case err != nil:
			return fmt.Errorf("%s can't be read: %w", rel, err)
		case rel == ".":
			return nil // the root itself may be reached through a link
		case fi.Mode()&fs.ModeSymlink != 0:
			return fmt.Errorf("%s is a symbolic link: it must be in the repository itself", at)
		case i < len(parts)-1 && !fi.IsDir():
			return absentError(fmt.Sprintf("%s doesn't exist in the repository: %s isn't a directory", rel, at))
		case i == len(parts)-1 && dir && !fi.IsDir():
			return fmt.Errorf("%s isn't a directory", rel)
		case i == len(parts)-1 && !dir && !fi.Mode().IsRegular():
			return fmt.Errorf("%s isn't a regular file", rel)
		}
	}
	return nil
}
