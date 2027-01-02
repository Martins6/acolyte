// Package sidecar holds the daemon lifecycle primitives for the Acolyte
// sidecar: the per-home singleton lock, legacy-daemon detection, the serve
// migration marker, and detached process management.
package sidecar

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/martins6/acolyte/internal/paths"
	"golang.org/x/sys/unix"
)

// ErrDaemonRunning is returned when another Acolyte daemon already holds the
// singleton lock for this ACOLYTE_HOME.
var ErrDaemonRunning = errors.New("acolyte: another daemon is already running for this ACOLYTE_HOME")

// Lock is a held daemon singleton lock.
type Lock struct {
	file *os.File
}

// LockPath returns the daemon singleton lock path for a canonical home.
func LockPath(home string) string {
	return filepath.Join(home, "run", "daemon.lock")
}

// CanonicalHome resolves the canonical ACOLYTE_HOME used for lock/discovery
// keying. The directory is created with mode 0700.
func CanonicalHome(home string) (string, error) {
	if home == "" {
		var err error
		home, err = paths.Home()
		if err != nil {
			return "", err
		}
	}
	canonical, err := paths.Canonical(home)
	if err != nil {
		return "", err
	}
	dir := filepath.Join(canonical, "run")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("sidecar: create run dir: %w", err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return "", fmt.Errorf("sidecar: secure run dir: %w", err)
	}
	return canonical, nil
}

// AcquireLock takes the non-blocking singleton lock for home.
func AcquireLock(home string) (*Lock, error) {
	canonical, err := CanonicalHome(home)
	if err != nil {
		return nil, err
	}
	path := LockPath(canonical)
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("sidecar: open lock: %w", err)
	}
	if err := file.Chmod(0o600); err != nil {
		_ = file.Close()
		return nil, fmt.Errorf("sidecar: secure lock: %w", err)
	}
	if err := unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		_ = file.Close()
		if errors.Is(err, unix.EWOULDBLOCK) || errors.Is(err, unix.EAGAIN) {
			return nil, ErrDaemonRunning
		}
		return nil, fmt.Errorf("sidecar: acquire lock: %w", err)
	}
	return &Lock{file: file}, nil
}

// Release unlocks and closes the lock file.
func (l *Lock) Release() error {
	if l == nil || l.file == nil {
		return nil
	}
	unlockErr := unix.Flock(int(l.file.Fd()), unix.LOCK_UN)
	closeErr := l.file.Close()
	l.file = nil
	if unlockErr != nil {
		return unlockErr
	}
	return closeErr
}
