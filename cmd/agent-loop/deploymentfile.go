package main

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/mayusuk/agent-loop/internal/profile"
)

// replaceFile replaces the file at path with text in one step, keeping its
// mode: running servers and workers read the deployment config at any moment,
// and a half-written one can load with no projects (TECHNICAL-SPEC §6.4 "A
// half-written config", #665 D19). A link stays, and the file it names is
// replaced. A file that doesn't exist is created for the owner only.
func replaceFile(path string, text []byte) error {
	path, err := linkTarget(path)
	if err != nil {
		return err
	}
	mode := fs.FileMode(0o600)
	if fi, err := os.Stat(path); err == nil {
		mode = fi.Mode().Perm()
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".deployment-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(text)
	err = errors.Join(err, tmp.Chmod(mode), tmp.Sync(), tmp.Close())
	if err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// linkTarget is the file that path names, through any links, also when that
// file doesn't exist yet.
func linkTarget(path string) (string, error) {
	target, err := filepath.EvalSymlinks(path)
	if err == nil || !errors.Is(err, fs.ErrNotExist) {
		return target, err
	}
	// Links that go in a circle ended above, with another error.
	for {
		dir, err := filepath.EvalSymlinks(filepath.Dir(path))
		if err != nil {
			return "", err
		}
		link, err := os.Readlink(path)
		if err != nil {
			return path, nil // not a link: the file to create
		}
		if path = link; !filepath.IsAbs(link) {
			path = filepath.Join(dir, link)
		}
	}
}

// loadText loads text as the deployment config at cfg would load. It loads it
// from a file beside cfg, so that relative profile paths resolve as they do in
// cfg, which isn't changed.
func loadText(cfg string, text []byte) (*profile.Deployment, error) {
	tmp, err := os.CreateTemp(filepath.Dir(cfg), ".deployment-*.toml")
	if err != nil {
		return nil, err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(text)
	if err = errors.Join(err, tmp.Close()); err != nil {
		return nil, err
	}
	return profile.LoadDeployment(tmp.Name())
}
