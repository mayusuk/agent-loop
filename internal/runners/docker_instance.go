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

// ensureInstance gives this process its instance ID and takes its lock
// file for the rest of the process (work plan #207 D5). The lock is what
// tells another sweep that this process is alive.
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
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	id := hex.EncodeToString(b[:])
	f, err := os.OpenFile(filepath.Join(dir, id+".lock"), os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if err != nil {
		return "", fmt.Errorf("instance lock: %w", err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return "", fmt.Errorf("instance lock: %w", err)
	}
	d.instance, d.lockFile = id, f
	return id, nil
}

// Close releases this process's instance lock. A process that exits does
// it implicitly.
func (d *Docker) Close() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.lockFile == nil {
		return nil
	}
	err := d.lockFile.Close()
	d.lockFile, d.instance = nil, ""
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
	p := filepath.Join(dir, instance+".lock")
	f, err := os.OpenFile(p, os.O_RDWR, 0)
	if err != nil {
		return nil, false
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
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
