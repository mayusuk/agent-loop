//go:build unix

package runners

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// InstanceLabel labels a run's containers with the ID of the worker
// process that made them (work plan #207 D5).
const InstanceLabel = "dev.agent-loop.instance"

// stateDir is where instance lock files live: StateDir, else a per-user
// state directory.
func (d *Docker) stateDir() (string, error) {
	if d.StateDir != "" {
		return d.StateDir, nil
	}
	if v := os.Getenv("XDG_STATE_HOME"); v != "" {
		return filepath.Join(v, "agent-loop", "instances"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".local", "state", "agent-loop", "instances"), nil
}

// Open gives this process its instance ID and takes its lock file for the
// rest of the process (work plan #207 D5, D7). The worker calls it once at
// start when docker is configured; if it fails the worker does not start.
// The lock is what tells another sweep that this process is alive.
func (d *Docker) Open() error {
	if d.Worker == "" {
		return nil
	}
	_, err := d.ensureInstance()
	return err
}

// held returns the instance ID Open took. A run or sweep before Open is an
// error: a container is never made without the instance label (D7).
func (d *Docker) held() (string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.instance == "" {
		return "", errors.New("instance lock: not taken at worker start")
	}
	return d.instance, nil
}

func (d *Docker) ensureInstance() (string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.instance != "" {
		return d.instance, nil
	}
	dir, err := d.stateDir()
	if err != nil {
		return "", fmt.Errorf("instance lock: %w", err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("instance lock: %w", err)
	}
	// A sweep may delete a lock file between its creation and our flock;
	// the lock is ours only if the path still names the file we hold.
	for try := 0; try < 5; try++ {
		var b [16]byte
		if _, err := rand.Read(b[:]); err != nil {
			return "", err
		}
		id := hex.EncodeToString(b[:])
		p := filepath.Join(dir, id+".lock")
		f, err := os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
		if err != nil {
			return "", fmt.Errorf("instance lock: %w", err)
		}
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			f.Close()
			os.Remove(p)
			return "", fmt.Errorf("instance lock: %w", err)
		}
		if !sameFile(p, f) {
			f.Close()
			continue
		}
		d.instance, d.lockFile, d.lockPath = id, f, p
		return id, nil
	}
	return "", errors.New("instance lock: lock file kept disappearing")
}

// sameFile reports whether path still names the open file f.
func sameFile(path string, f *os.File) bool {
	a, err := os.Stat(path)
	if err != nil {
		return false
	}
	b, err := f.Stat()
	return err == nil && os.SameFile(a, b)
}

// Close removes this process's lock file and releases the lock. A process
// that exits without it leaves the file for a later sweep to delete.
func (d *Docker) Close() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.lockFile == nil {
		return nil
	}
	var err error
	if e := os.Remove(d.lockPath); e != nil && !errors.Is(e, os.ErrNotExist) {
		err = e
	}
	if e := d.lockFile.Close(); err == nil {
		err = e
	}
	d.lockFile, d.instance, d.lockPath = nil, "", ""
	return err
}

// deadLock is a held lock on another instance's file, which proves that
// instance's process is gone.
type deadLock struct {
	path string
	f    *os.File
}

// lockDead returns the lock on instance's file if the file exists and no
// process holds it. A missing file, or a held one, is not dead: the
// instance may belong to another user's state directory.
func (d *Docker) lockDead(instance string) (*deadLock, bool) {
	if instance == "" || strings.ContainsAny(instance, `/\.`) {
		return nil, false
	}
	dir, err := d.stateDir()
	if err != nil {
		return nil, false
	}
	return lockFileDead(filepath.Join(dir, instance+".lock"))
}

// lockFileDead locks the file at p if it exists, no process holds it and
// the path still names the file we locked (another sweeper may have
// removed and replaced it meanwhile).
func lockFileDead(p string) (*deadLock, bool) {
	f, err := os.OpenFile(p, os.O_RDWR, 0)
	if err != nil {
		return nil, false
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, false
	}
	if !sameFile(p, f) {
		f.Close()
		return nil, false
	}
	return &deadLock{path: p, f: f}, true
}

// release removes the stale lock file when remove is set, then unlocks.
func (l *deadLock) release(remove bool) error {
	var err error
	if remove {
		if e := os.Remove(l.path); e != nil && !errors.Is(e, os.ErrNotExist) {
			err = e
		}
	}
	l.f.Close()
	return err
}
