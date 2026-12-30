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
	if target, err := filepath.EvalSymlinks(path); err == nil {
		path = target
	} else if !errors.Is(err, fs.ErrNotExist) {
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
