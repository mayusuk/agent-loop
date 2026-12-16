package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/mayusuk/agent-loop/internal/releasegate"
)

// mergeCmd is `release-gate merge --out <dir> <file|dir>...`: it combines the
// per-tier results of the Actions jobs into one result and report (work plan
// #276 D8). A directory is searched for release-gate-result.json files.
func mergeCmd(args []string, stdout, stderr io.Writer) int {
	fs_ := flag.NewFlagSet("merge", flag.ContinueOnError)
	fs_.SetOutput(stderr)
	out := fs_.String("out", ".", "where the merged release-gate-report.md and release-gate-result.json go")
	release := fs_.String("release", releasegate.ReleaseMinor, "the release kind whose tiers must all be merged: major, minor or a tag vX.Y.Z (#392)")
	if err := fs_.Parse(args); err != nil {
		return 2
	}
	if fs_.NArg() == 0 {
		fmt.Fprintln(stderr, "usage: release-gate merge [--release major|minor|<tag>] --out <dir> <result.json | dir>...")
		return 2
	}
	var files []string
	for _, a := range fs_.Args() {
		found, err := resultFiles(a)
		if err != nil {
			return report(stderr, err)
		}
		files = append(files, found...)
	}
	var parts []releasegate.Result
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			return report(stderr, err)
		}
		var r releasegate.Result
		if err := json.Unmarshal(b, &r); err != nil {
			return report(stderr, fmt.Errorf("%s: %w", f, err))
		}
		parts = append(parts, r)
	}
	res, err := releasegate.Merge(parts, *release)
	if err != nil {
		return report(stderr, err)
	}
	if err := os.MkdirAll(*out, 0o755); err != nil {
		return report(stderr, err)
	}
	if err := releasegate.WriteReport(*out, res, nil); err != nil {
		return report(stderr, err)
	}
	fmt.Fprintf(stdout, "merged %d results into %s\n", len(parts), *out)
	if !res.Passed {
		return report(stderr, fmt.Errorf("the merged gate did not pass: %s", res.FirstFailure))
	}
	return 0
}

// resultFiles is path itself, or every release-gate-result.json under it.
func resultFiles(path string) ([]string, error) {
	st, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !st.IsDir() {
		return []string{path}, nil
	}
	var out []string
	err = filepath.WalkDir(path, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && d.Name() == "release-gate-result.json" {
			out = append(out, p)
		}
		return err
	})
	if err == nil && len(out) == 0 {
		err = fmt.Errorf("%s holds no release-gate-result.json", path)
	}
	return out, err
}
